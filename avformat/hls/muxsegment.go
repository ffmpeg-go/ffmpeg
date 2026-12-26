// Segments of a stream
// Copyright (c) 2012, Luca Barbato
// Copyright (c) 2017 Akamai Technologies, Inc.
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavformat/hlsenc.c in FFmpeg 9.1.

package hls

import (
	"fmt"
	"maps"
	"math"
	"strconv"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/m3u8"
	"github.com/avsuite-go/ffmpeg/internal/publish"
	"github.com/avsuite-go/ffmpeg/internal/strftime"
)

// segmentType is the first box of an MP4 segment.
const segmentType = "\x00\x00\x00\x18stypmsdh\x00\x00\x00\x00msdhmsix"

// noPeriod is the largest time between two tables of a transport stream. The muxer writes the tables at the start of each segment.
const noPeriod = math.MaxInt32/2 - 1

// feed is one variant of the stream: the streams in it, their segments and their playlist.
type feed struct {
	m         *muxer
	index     int
	streams   []*avformat.Stream
	videos    int              // The number of video streams.
	subtitles int              // The number of subtitle streams.
	reference *avformat.Stream // The first video stream, or nil. Its frames select the start of a segment.

	name, subtitleName, language            string
	audioGroup, subtitleGroup, captionGroup string
	isDefault                               bool
	codecs                                  string // The names of the codecs for the master playlist.

	inner       *avformat.Output  // It makes the data of the segments in memory.
	subtitle    *avformat.Output  // It writes the present segment with subtitles, or nil.
	single      avformat.Resource // The file with all segments, or nil.
	playlist    string            // The address of the playlist.
	pattern     string            // The pattern for the addresses of the segments.
	file        string            // The address of the present segment. The size and the duration are not in it yet.
	initName    string            // The address of the header in the playlist.
	initAddress string
	init        []byte // The header, if the program must write it again.
	initSize    int64

	subtitlePattern, subtitlePlaylist string
	subtitleFile                      string

	number    int64 // The number of the present segment since the start of the program.
	sequence  int64 // The number of the present segment in the playlist.
	packets   int   // The number of packets after the header.
	started   bool  // The segments have a packet of the reference stream.
	fromAudio bool  // The start is the time of an audio packet.
	start     int64 // The time of the first packet in microseconds, or avutil.NoTimestamp.
	cutTime   int64 // The time of the first packet in the segment in the time base of the stream, or avutil.NoTimestamp.
	position  int64 // The position of the segment in its file.
	duration  float64
	frame     float64 // The duration of the first packet in seconds.

	segments      []*entry
	old           []*entry // The segments that are no longer in the playlist. The newest one is the first.
	discontinuity bool     // The next segment does not continue the segment before.
	date          float64  // The date of the first segment in the playlist in seconds since 1970.
	totalSize     int64
	totalDuration float64
	average, most int  // The average and the largest bit rate.
	written       bool // The playlist exists.

	key key
	pieces
}

// newFeed makes a variant.
//
// Parameters:
//   - m: the muxer.
//   - index: the position of the variant in the list.
func newFeed(m *muxer, index int) *feed {
	return &feed{
		m: m, index: index, start: avutil.NoTimestamp, cutTime: avutil.NoTimestamp, date: float64(time.Now().UnixMicro()) / 1e6,
	}
}

// dated puts the present date into a pattern.
//
// Parameters:
//   - pattern: a pattern of the function strftime.
func dated(pattern string) string { return strftime.Format(pattern, time.Now()) }

// open makes the muxer for the segments and starts the first segment.
func (r *feed) open() error {
	r.sequence = r.m.start
	if err := r.selectNames(); err != nil {
		return err
	}
	if !r.m.useDate && r.m.has(indexInName|durationInName|sizeInName) {
		return fmt.Errorf("the flags second_level_segment_* need the option strftime")
	}
	if r.m.has(appendList) {
		if err := r.load(); err != nil {
			r.m.out.Warn(fmt.Sprintf("the program does not continue the playlist %s: %v", r.playlist, err))
		}
		r.discontinuity = true
		if r.m.startLength > 0 {
			r.m.out.Warn("append_list mode does not support hls_init_time, hls_init_time value will have no effect")
			r.m.startLength, r.m.present = 0, r.m.length
		}
	}
	if err := r.openInner(); err != nil {
		return err
	}
	r.number = 1
	return r.next()
}

// openInner makes the muxer for the segments.
func (r *feed) openInner() error {
	m := r.m
	name, options := "mpegts", maps.Clone(m.format)
	if m.mp4 {
		name = "mp4"
		options["fflags"] = "-autobsf"
		options["movflags"] += "+frag_custom+dash+delay_moov"
		if m.partLength > 0 {
			options["movflags"] += "+skip_sidx" // The index supposes that a fragment starts with its earliest frame.
		}
	} else {
		for _, period := range []string{"sdt_period", "pat_period"} {
			if options[period] == "" {
				options[period] = strconv.Itoa(noPeriod)
			}
		}
	}
	format, err := avformat.MuxerByName(name)
	if err != nil {
		return err
	}
	r.inner = m.out.Nested(format)
	r.inner.Metadata.Merge(&m.out.Metadata)
	for _, s := range r.streams {
		if s.Type == avcodec.Subtitle {
			s.SetTimeBase(64, 1, 1000)
			continue
		}
		m.routes[s.Index].stream = r.inner.Copy(s).Index
	}
	for _, p := range m.out.Programs {
		own := r.inner.AddProgram(p.Code)
		own.Metadata.Merge(&p.Metadata)
		for _, stream := range p.Streams {
			if to := m.routes[stream]; to.feed == r && m.out.Streams[stream].Type != avcodec.Subtitle {
				r.inner.AddToProgram(p.Code, to.stream)
			}
		}
	}
	if err := m.out.StartNested(r.inner, options); err != nil {
		return err
	}
	for _, s := range r.streams {
		if s.Type != avcodec.Subtitle {
			own := r.inner.Streams[m.routes[s.Index].stream]
			s.SetTimeBase(own.WrapBits, int64(own.TimeBase.Num), int64(own.TimeBase.Den))
		}
	}
	return nil
}

// next selects the names and the key for the next segment.
func (r *feed) next() error {
	m := r.m
	number := func(pattern string) (string, error) {
		name, found := expandNumber(pattern, 'd', r.sequence)
		if !found {
			return "", fmt.Errorf("the name %s of the segments has no number, such as %%d. The option -strftime 1 permits a date", pattern)
		}
		return name, nil
	}
	var err error
	switch {
	case m.has(singleFile):
		r.file = r.pattern
	case m.useDate && m.limit == 0:
		r.file = dated(r.pattern)
		if m.has(indexInName) {
			var found bool
			if r.file, found = expandNumber(r.file, 'd', r.sequence); !found {
				return fmt.Errorf("the name %s of the segments must have %%%%d because of second_level_segment_index", r.pattern)
			}
		}
		if _, err := r.finalName(0, 0); err != nil {
			return err
		}
		if m.makeDirectory {
			err = m.MakeDirectory(r.file)
		}
	default:
		r.file, err = number(r.pattern)
	}
	if err != nil {
		return err
	}
	if err := r.selectKey(); err != nil {
		return err
	}
	if tables, ok := r.inner.Muxer().(interface{ ResendTables() }); ok {
		tables.ResendTables()
	}
	if r.subtitles == 0 || r.subtitle != nil {
		return nil
	}
	if r.subtitleFile = r.subtitlePattern; !m.has(singleFile) {
		if r.subtitleFile, err = number(r.subtitlePattern); err != nil {
			return err
		}
	}
	return r.openSubtitle()
}

// openSubtitle starts a file with subtitles.
func (r *feed) openSubtitle() error {
	format, err := avformat.MuxerByName("webvtt")
	if err != nil {
		return err
	}
	file, err := r.m.Create(r.subtitleFile)
	if err != nil {
		if r.m.IgnoreErrors {
			return nil
		}
		return err
	}
	subtitle := r.m.out.Nested(format)
	subtitle.Metadata.Merge(&r.m.out.Metadata)
	subtitle.Writer = avformat.NewWriter(file)
	for _, s := range r.streams {
		if s.Type == avcodec.Subtitle {
			subtitle.Copy(s)
		}
	}
	if err := r.m.out.StartNested(subtitle, map[string]string{}); err != nil {
		file.Close()
		return err
	}
	r.subtitle = subtitle
	return nil
}

// closeSubtitle completes a file with subtitles.
func (r *feed) closeSubtitle() error {
	if r.subtitle == nil {
		return nil
	}
	err := r.subtitle.Close()
	r.subtitle = nil
	if r.m.IgnoreErrors {
		return nil
	}
	return err
}

// finalName puts the size and the duration of a segment into its name.
//
// Parameters:
//   - size: the size in bytes.
//   - duration: the duration in seconds.
func (r *feed) finalName(size int64, duration float64) (string, error) {
	name := r.file
	for _, part := range []struct {
		flag   muxFlags
		letter byte
		value  int64
	}{{sizeInName, 's', size}, {durationInName, 't', int64(math.Round(duration * 1e6))}} {
		if r.m.has(part.flag) && r.m.limit == 0 && !r.m.has(singleFile) {
			var found bool
			if name, found = expandNumber(name, part.letter, part.value); !found {
				return "", fmt.Errorf("the name %s of the segments must have %%%%%c", r.file, part.letter)
			}
		}
	}
	return name, nil
}

// write adds a packet, and starts a new segment before it if this is necessary.
//
// Parameters:
//   - p: the packet.
//   - stream: the position of the stream in the segments.
func (r *feed) write(p *avcodec.Packet, stream int) error {
	s := r.m.out.Streams[p.Stream]
	p.Stream = stream
	if s.Type == avcodec.Subtitle {
		if r.subtitle == nil {
			return nil
		}
		return r.subtitle.WritePacket(p)
	}
	if r.isEnd(p, s) {
		if r.isReference(s) {
			r.endFragment(p)
		}
		if err := r.cut(float64(p.PTS-r.cutTime) * s.TimeBase.Float()); err != nil {
			return err
		}
		r.cutTime = p.PTS
	} else if err := r.divide(p, s); err != nil {
		if err := r.m.Tolerate(err); err != nil {
			return err
		}
	}
	r.measurePart(p, s)
	r.packets++
	err := r.inner.WritePacket(p)
	if r.m.IgnoreErrors {
		return nil
	}
	return err
}

// isReference tells if a stream gives the duration of the segments.
//
// Parameters:
//   - s: the stream.
func (r *feed) isReference(s *avformat.Stream) bool { return r.reference == nil || r.reference == s }

// isEnd measures the present segment, and tells if it is complete.
//
// Parameters:
//   - p: the next packet.
//   - s: its stream.
func (r *feed) isEnd(p *avcodec.Packet, s *avformat.Stream) bool {
	m, end := r.m, r.m.present*r.number
	if m.startLength > 0 && r.sequence-int64(len(r.segments)) > m.start {
		// The short segments are no longer in the playlist.
		m.present = m.length
		listed := int64(len(r.segments))
		end = m.startLength*listed + (r.sequence-m.start-listed)*m.length
	}
	time := avutil.RescaleTime(p.PTS, s.TimeBase, avutil.Microseconds)
	switch {
	case r.start == avutil.NoTimestamp:
		r.start, r.fromAudio = time, s.Type == avcodec.Audio
	case r.fromAudio && s.Type == avcodec.Video && time < r.start:
		r.start, r.fromAudio = time, false
	}
	if p.PTS == avutil.NoTimestamp {
		return false
	}
	if r.isReference(s) {
		r.measure(p, s)
	}
	possible := r.reference == nil || s.Type == avcodec.Video && (p.Key || m.has(splitByTime))
	return possible && p.PTS > r.cutTime && r.packets > 0 && time-r.start >= end
}

// measure adds a packet of the reference stream to the duration of the segment.
//
// Parameters:
//   - p: the packet.
//   - s: its stream.
func (r *feed) measure(p *avcodec.Packet, s *avformat.Stream) {
	if r.cutTime == avutil.NoTimestamp {
		r.cutTime = p.PTS
	}
	elapsed, own := float64(float64(p.PTS-r.cutTime)*s.TimeBase.Float()), float64(float64(p.Duration)*s.TimeBase.Float())
	switch {
	case !r.started:
		r.started, r.duration, r.frame = true, elapsed, own
	case p.Duration != 0:
		r.duration += own
	default:
		r.duration = elapsed
		r.m.out.Warn(fmt.Sprintf("Stream %d packet with pts %d has duration 0. The segment duration may not be precise.", s.Index, p.PTS))
	}
}

// cut completes a segment, writes the playlist and starts the next segment.
//
// Parameters:
//   - duration: the duration of the segment in seconds.
func (r *feed) cut(duration float64) error {
	m := r.m
	if err := r.flushHeader(); err != nil {
		return r.m.Tolerate(err)
	}
	if err := r.storePart(r.partEnd); err != nil {
		return r.m.Tolerate(err)
	}
	size := r.inner.Writer.Tell() - r.position
	full := m.limit == 0 || size+r.position >= m.limit
	if full {
		if !m.has(singleFile) {
			if err := r.closeSubtitle(); err != nil {
				return err
			}
		}
		var err error
		if size, err = r.store(duration); err != nil {
			return r.m.Tolerate(err)
		}
	}
	r.duration = 0
	if err := r.add(duration, size); err != nil {
		return err
	}
	if m.kind != m3u8.Fixed { // A fixed playlist appears only when it is complete.
		if err := r.publish(false); err != nil {
			return r.m.Tolerate(err)
		}
	}
	if m.repeatInit && m.mp4 && !m.has(singleFile) {
		if err := m.Write(r.initAddress, false, r.init); err != nil {
			return r.m.Tolerate(err)
		}
	}
	r.number++
	switch {
	case m.has(singleFile):
		r.position += size
	case !full:
		r.position = r.inner.Writer.Tell()
		return nil
	default:
		r.position = 0
		if m.limit > 0 {
			r.sequence++
		}
	}
	return r.next()
}

// flushHeader completes the data in memory. If the segments have a common header, the function writes it.
func (r *feed) flushHeader() error {
	if err := r.inner.FlushPackets(); err != nil {
		return err
	}
	if !r.m.mp4 || r.initSize != 0 {
		return nil
	}
	header := r.inner.Writer.Contents()
	if r.m.has(singleFile) {
		if err := r.appendTo(header); err != nil {
			return err
		}
	} else if err := r.m.Write(r.initAddress, false, header); err != nil {
		return err
	}
	if r.m.repeatInit {
		r.init = append(r.init, header...)
	}
	r.initSize, r.position, r.packets = int64(len(header)), int64(len(header)), 0
	r.inner.Writer.Reset()
	return r.inner.FlushPackets()
}

// appendTo adds data to the file with all segments.
//
// Parameters:
//   - data: the data.
func (r *feed) appendTo(data []byte) error {
	if r.single == nil {
		file, err := r.m.Create(r.file)
		if err != nil {
			return err
		}
		r.single = file
	}
	_, err := r.single.Write(data)
	return err
}

// store writes the data in memory to the file of the segment. The result is the size of the data.
//
// Parameters:
//   - duration: the duration of the segment in seconds.
func (r *feed) store(duration float64) (int64, error) {
	m, plain := r.m, r.inner.Writer.Contents()
	data, err := r.key.encrypt(plain)
	if err != nil {
		return 0, err
	}
	size := int64(len(plain))
	if m.has(singleFile) {
		size, err = int64(len(data)), r.appendTo(data)
	} else {
		var start []byte
		if m.mp4 {
			start = []byte(segmentType)
		}
		if r.file, err = r.finalName(r.position+size, duration); err != nil {
			return 0, err
		}
		err = m.Write(r.file, m.has(temporaryFiles), start, data)
	}
	if err == nil {
		r.inner.Writer.Reset()
	}
	return size, err
}

// finish writes the last segment and the final playlist.
func (r *feed) finish() error {
	err := r.flushHeader()
	duration := r.duration + r.frame
	size := int64(0)
	if err == nil {
		err = r.storePart(r.partEnd)
	}
	if err == nil {
		size, err = r.store(duration)
	}
	// The data is complete, thus the inner muxer only closes its state.
	closeErr := r.inner.Close()
	if err == nil {
		err = closeErr
	}
	if subtitleErr := r.closeSubtitle(); err == nil {
		err = subtitleErr
	}
	if r.single != nil {
		if closeErr := r.single.Close(); err == nil {
			err = closeErr
		}
	}
	// The playlist must show the end of the stream, also if the last segment is not good.
	if addErr := r.add(duration, size); err == nil {
		err = addErr
	}
	if publishErr := r.publish(true); err == nil {
		err = publishErr
	}
	if err != nil {
		return r.m.Tolerate(err)
	}
	return nil
}

// segmentDirectory returns the directory of the segments.
func (r *feed) segmentDirectory() string {
	directory, _ := publish.Split(r.pattern)
	return directory
}
