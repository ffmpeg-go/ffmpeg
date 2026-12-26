// Segments of the DASH muxer
// Copyright (c) 2014 Martin Storsjo
// Copyright (c) 2018 Akamai Technologies, Inc.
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

// Ported to Go from libavformat/dashenc.c in FFmpeg 9.1.

package dash

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/m3u8"
	"github.com/avsuite-go/ffmpeg/internal/publish"
)

// segmentType is the first box of an MP4 segment.
const segmentType = "\x00\x00\x00\x18stypmsdh\x00\x00\x00\x00msdhmsix"

// segment is one part of a stream. The times are in the time base of the stream.
type segment struct {
	file            string // The name in the manifest.
	start, duration int64
	m3u8.Range
	index int64   // The size of the index at the start of the segment, or zero.
	date  float64 // The date in the playlist in seconds since 1970, or zero.
}

// representation is one stream of the output with its segments. The word is from the DASH standard.
type representation struct {
	m         *muxer
	index     int
	stream    *avformat.Stream
	group     *group
	container container
	inner     *avformat.Output // It makes the segments, in memory or in the single file.

	parser       *avcodec.Parser // It finds the types of the pictures, or nil.
	parserFormat avcodec.Parameters

	extension           string
	initName, mediaName string // The templates for the names in the manifest.
	initFile            string // The name of the file with the header, or of the single file.

	length, fragmentLength int64 // In microseconds.
	fragments              fragmentation
	codec                  string          // The name of the codec for the player.
	pixel                  avutil.Rational // The shape of one pixel.
	dependent              bool            // Some frames need other frames.

	segments []*segment
	number   int64  // The number of the present segment.
	file     string // The name of the present segment.
	growing  *publish.Growing
	sent     int   // The number of bytes of the present segment that the player can already get.
	packets  int   // The number of packets in the present segment.
	position int64 // The position of the present segment in the output of the stream.
	header   int64 // The size of the header, or zero if it is not in the file yet.

	firstPTS, start, end int64 // The times of the first packet, and of the present segment, or avutil.NoTimestamp.
	lastDTS, lastPTS     int64
	lastKey              bool  // The last packet was a key frame.
	size                 int64 // The size of the packets in the present segment.
	duration             int64 // The duration of these packets.
	longest              int64 // The duration of the longest segment in microseconds.
	keyDistance          int64 // The time between two key frames in microseconds, or zero.

	bitRate, firstBitRate, overhead int64   // In bits per second. The overhead is the part that does not come from the packets.
	offset                          float64 // The time in seconds by which a player can get the segment before it is complete.

	producer     avcodec.ProducerTime // The time of the first packet.
	producerDate string
}

// newRepresentation makes the description of a stream.
//
// Parameters:
//   - m: the muxer.
//   - index: the number of the stream.
//   - s: the stream.
func newRepresentation(m *muxer, index int, s *avformat.Stream) *representation {
	r := &representation{
		m: m, index: index, stream: s, container: m.container, number: 1, bitRate: s.BitRate,
		firstPTS: avutil.NoTimestamp, start: avutil.NoTimestamp, end: avutil.NoTimestamp,
		lastDTS: avutil.NoTimestamp, lastPTS: avutil.NoTimestamp,
	}
	if r.container == automatic {
		r.container = mp4
		if slices.Contains([]avcodec.ID{avcodec.Opus, avcodec.Vorbis, avcodec.VP8, avcodec.VP9}, s.ID) {
			r.container = webm
		}
	}
	if r.extension = r.container.String(); r.container == mp4 && !m.single {
		r.extension = "m4s"
	}
	return r
}

// name replaces the identifier for the extension in a template.
//
// Parameters:
//   - template: the template.
func (r *representation) name(template string) string {
	const identifier = "$ext$"
	var name strings.Builder
	for i := 0; i < len(template); i++ {
		if end := i + len(identifier); end <= len(template) && strings.EqualFold(template[i:end], identifier) {
			name.WriteString(r.extension)
			i = end - 1
			continue
		}
		name.WriteByte(template[i])
	}
	return name.String()
}

// fields returns the values for a template.
//
// Parameters:
//   - number: the number of the segment.
//   - time: the time of the segment.
func (r *representation) fields(number, time int64) *fields {
	return &fields{strconv.Itoa(r.index), number, r.bitRate, time}
}

// open selects the names and makes the muxer for the segments.
//
// Parameters:
//   - base: the name of the manifest without its extension.
func (r *representation) open(base string) error {
	m, s, g := r.m, r.stream, r.group
	if r.bitRate == 0 {
		message := fmt.Sprintf("No bit rate set for stream %d", r.index)
		if m.out.Strict >= avutil.ComplianceStrict {
			return errors.New(message)
		}
		m.out.Warn(message)
	}
	for _, key := range []string{"language", "role"} {
		_, known := g.metadata.Get(key)
		if value, given := s.Metadata.Get(key); given && !known {
			g.metadata.Set(key, value)
		}
	}
	r.initName, r.mediaName = r.name(m.initName), r.name(m.mediaName)
	switch {
	case !m.single:
		r.initFile = fill(r.initName, r.fields(0, 0))
	case m.singleName != "":
		r.initFile = fill(r.name(m.singleName), r.fields(0, 0))
	default:
		r.initFile = fmt.Sprintf("%s-stream%d.%s", base, r.index, r.container)
	}
	if r.container == webm {
		names := []string{r.initName, r.mediaName}
		if m.single {
			names = []string{r.initFile}
		}
		if slices.ContainsFunc(names, func(name string) bool { return !strings.HasSuffix(strings.ToLower(name), ".webm") }) {
			m.out.Warn("One or many segment file names doesn't end with .webm. Override -init_seg_name and/or -media_seg_name " +
				"and/or -single_file_name to end with the extension .webm")
		}
		if m.streaming {
			m.out.Warn("One or more streams in WebM output format. Streaming option will be ignored")
			m.streaming = false
		}
	}
	if r.parser = avcodec.NewParser(s.ID); r.parser != nil {
		r.parser.Complete, r.parserFormat = true, s.Parameters
	}
	if err := r.selectFragments(); err != nil {
		return err
	}
	if err := r.openInner(); err != nil {
		return err
	}
	own := r.inner.Streams[0]
	s.SetTimeBase(own.WrapBits, int64(own.TimeBase.Num), int64(own.TimeBase.Den))
	// The times in the manifest must agree with the times in the segments. Thus this muxer gets the times without negative values.
	m.out.Avoid = r.inner.Avoid
	if s.Type == avcodec.Video {
		if r.pixel = s.Aspect; r.pixel.Num == 0 {
			r.pixel = avutil.Rational{Num: 1, Den: 1}
		}
		m.videos++
		if err := g.measure(r); err != nil {
			return err
		}
	}
	r.codec = isom.CodecString(&own.Parameters, s.AverageRate)
	return nil
}

// selectFragments calculates the durations of the segments and of the fragments.
func (r *representation) selectFragments() error {
	m, g := r.m, r.group
	if g.length == 0 {
		g.length = m.length
	}
	if g.fragmentLength == 0 {
		g.fragmentLength = m.fragmentLength
	}
	if g.fragments == inherited {
		g.fragments = m.fragments
	}
	r.length, r.fragmentLength, r.fragments = g.length, g.fragmentLength, g.fragments
	m.longestSegment = max(m.longestSegment, r.length)
	const shortestDVB, longestDVB = 960_000, 15 * second
	if m.has(profileDVB) && (r.length < shortestDVB || r.length > longestDVB) {
		return fmt.Errorf("the segment duration %d is outside the allowed range for the DVB-DASH profile", r.length)
	}
	usual := oneFragment
	if m.streaming {
		usual = eachFrame
	}
	switch {
	case r.fragments == byDuration && r.fragmentLength == 0:
		m.out.Warn(fmt.Sprintf("frag_type set to duration for stream %d but no frag_duration set", r.index))
		r.fragments = usual
	case r.fragments == byDuration && r.fragmentLength > r.length:
		return fmt.Errorf("the fragment duration %d is longer than the segment duration %d", r.fragmentLength, r.length)
	case r.fragments == atPredictedFrames && (r.stream.Type != avcodec.Video || r.parser == nil):
		if r.stream.Type == avcodec.Video {
			m.out.Warn(fmt.Sprintf("frag_type set to P-Frame reordering, but no parser found for stream %d", r.index))
		}
		r.fragments = usual
	}
	r.dependent = r.fragments != atPredictedFrames && g.trick < 0 // If it is false, the parser finds the value.
	return nil
}

// openInner makes the muxer for the segments.
func (r *representation) openInner() error {
	m := r.m
	format, err := avformat.MuxerByName(r.container.String())
	if err != nil {
		return err
	}
	inner := m.out.Nested(format)
	inner.AddStream(r.stream.Parameters, r.stream.TimeBase)
	inner.Streams[0].Aspect, inner.Streams[0].AverageRate = r.stream.Aspect, r.stream.AverageRate
	if m.single {
		inner.Address = m.directory + r.initFile
		file, err := m.Create(inner.Address)
		if err != nil {
			return err
		}
		inner.Writer = avformat.NewWriter(file)
	} else if publish.IsFile(m.out.Address) {
		// This finds an incorrect name before the first packet.
		if err := m.Write(m.directory+r.initFile, false); err != nil {
			return err
		}
	}
	r.inner = inner
	options := maps.Clone(m.format)
	options["avoid_negative_ts"] = strconv.Itoa(int(m.out.Avoid))
	if r.container == mp4 {
		options["movflags"] += r.movieFlags()
		if r.fragments == byDuration {
			options["frag_duration"] = strconv.FormatInt(r.fragmentLength, 10)
		}
		if m.producer > 0 {
			options["write_prft"] = "wallclock"
		}
	} else {
		const largest = 5 << 20 // The size of a cluster. The duration is the usual limit.
		options["cluster_time_limit"], options["cluster_size_limit"] = strconv.FormatInt(m.length/1000, 10), strconv.Itoa(largest)
		options["dash"], options["dash_track_number"], options["live"] = "1", strconv.Itoa(r.index+1), "1"
	}
	if err := m.out.StartNested(inner, options); err != nil {
		return err
	}
	if r.container == webm {
		return r.writeHeader() // An MP4 file gets its header after the first packet.
	}
	return nil
}

// movieFlags returns the flags for the MP4 muxer.
func (r *representation) movieFlags() string {
	flags := "+dash+delay_moov+skip_trailer"
	switch {
	case r.m.streaming:
		flags += "+skip_sidx" // The index makes the stream larger, and a player does not need it.
	case r.m.globalIndex:
		flags += "+global_sidx"
	}
	if r.fragments == eachFrame {
		return flags + "+frag_every_frame"
	}
	return flags + "+frag_custom"
}

// writeHeader writes the header that is common to all segments.
func (r *representation) writeHeader() error {
	if err := r.inner.FlushPackets(); err != nil {
		return err
	}
	if !r.m.single {
		if err := r.m.Write(r.m.directory+r.initFile, false, r.inner.Writer.Contents()); err != nil {
			return r.m.Tolerate(err)
		}
	}
	r.header = r.inner.Writer.Tell()
	r.position = r.header
	if !r.m.single {
		r.inner.Writer.Reset()
	}
	return nil
}

// write adds a packet, and starts a new segment before it if this is necessary.
//
// Parameters:
//   - p: the packet.
func (r *representation) write(p *avcodec.Packet) error {
	m := r.m
	r.readExtradata(p)
	r.correctTimes(p)
	if m.producer > 0 {
		r.setProducer(p)
	}
	if r.firstPTS == avutil.NoTimestamp {
		r.firstPTS = p.PTS
	}
	r.lastPTS = p.PTS
	if m.available == "" {
		m.started = time.Now()
		available := m.started
		if m.start != 0 {
			available = time.UnixMicro(m.start)
		}
		m.available = date(available)
	}
	r.findOffset(p)
	r.parse(p)
	if p.Key && r.packets > 0 && r.isComplete(p) {
		if err := r.cut(p); err != nil {
			return err
		}
	}
	if r.packets == 0 {
		if r.start = p.PTS; r.end != avutil.NoTimestamp {
			r.start = r.end // As in the MP4 muxer, there is no gap between two segments.
		}
	}
	if r.end = max(r.end, p.PTS+p.Duration); r.packets > 0 && r.startsFragment(p) {
		if err := r.inner.FlushPackets(); err != nil {
			return err
		}
		if r.offset == 0 {
			r.setOffset(avutil.RescaleTime(r.duration, r.stream.TimeBase, avutil.Microseconds))
		}
	}
	if p.Key && (r.packets > 0 || len(r.segments) > 0) && r.keyDistance == 0 && r.group.trick < 0 {
		r.keyDistance = r.longest + avutil.RescaleTime(r.duration, r.stream.TimeBase, avutil.Microseconds)
		m.longestStep = max(m.longestStep, r.keyDistance)
	}
	size, duration, key := len(p.Data), p.Duration, p.Key // The muxer can take the packet.
	p.Stream = 0
	if err := r.inner.WritePacket(p); err != nil {
		return err
	}
	r.packets++
	r.size, r.duration, r.lastKey = r.size+int64(size), r.duration+duration, key
	if r.header == 0 {
		if err := r.writeHeader(); err != nil {
			return err
		}
	}
	if !m.single && r.packets == 1 {
		if err := r.startSegment(); err != nil {
			return err
		}
	}
	return m.Tolerate(r.send())
}

// readExtradata gets the headers of the codec from a packet if the stream does not have them.
//
// Parameters:
//   - p: the packet.
func (r *representation) readExtradata(p *avcodec.Packet) {
	own := &r.inner.Streams[0].Parameters
	if len(own.Extradata) > 0 {
		return
	}
	if data := p.SideData.Get(avcodec.SideNewExtradata); len(data) > 0 {
		own.Extradata = bytes.Clone(data)
		r.codec = isom.CodecString(own, r.stream.AverageRate)
	}
}

// correctTimes completes the times of a packet. The muxer for the segments then does not change them, and the times in the
// manifest are correct.
//
// Parameters:
//   - p: the packet.
func (r *representation) correctTimes(p *avcodec.Packet) {
	if p.Duration == 0 && r.lastDTS != avutil.NoTimestamp {
		p.Duration = p.DTS - r.lastDTS
	}
	r.lastDTS = p.DTS
	if r.firstPTS == avutil.NoTimestamp && r.m.out.Avoid == avformat.AvoidNonZero {
		p.PTS, p.DTS = p.PTS-p.DTS, 0
	}
}

// setProducer adds the present time to a packet, if the encoder did not do this.
//
// Parameters:
//   - p: the packet.
func (r *representation) setProducer(p *avcodec.Packet) {
	const captured = 24 // The value of the flags for the time at which the program got the frame.
	made, ok := avcodec.UnpackSideData[avcodec.ProducerTime](p.SideData.Get(avcodec.SideProducerTime))
	if !ok || made.Flags != 0 && made.Flags != captured {
		made = avcodec.ProducerTime{Wallclock: time.Now().UnixMicro(), Flags: captured}
		p.SideData.Set(avcodec.SideProducerTime, avcodec.PackSideData(made))
	}
	if r.firstPTS == avutil.NoTimestamp {
		r.producer = made
		if r.m.latencyStream < 0 {
			r.m.latencyStream = r.index
		}
	}
}

// findOffset calculates the time by which a player can get the segment earlier, from the duration of the fragments.
//
// Parameters:
//   - p: the next packet.
func (r *representation) findOffset(p *avcodec.Packet) {
	if r.packets == 0 {
		r.offset = 0
	}
	if r.offset != 0 {
		return
	}
	switch {
	case r.fragments == byDuration && r.length != r.fragmentLength:
		r.setOffset(r.fragmentLength)
	case r.fragments == eachFrame && p.Duration != 0:
		r.setOffset(avutil.RescaleTime(p.Duration, r.stream.TimeBase, avutil.Microseconds))
	}
}

// setOffset calculates the time by which a player can get the segment earlier.
//
// Parameters:
//   - fragment: the duration of a fragment in microseconds.
func (r *representation) setOffset(fragment int64) {
	r.offset = float64(r.length-fragment) / second
	r.group.longestFragment = max(r.group.longestFragment, fragment)
}

// parse finds the type of a picture, if the segments or the manifest need it.
//
// Parameters:
//   - p: the packet.
func (r *representation) parse(p *avcodec.Packet) {
	if r.parser == nil || r.fragments != atPredictedFrames && r.group.trick < 0 {
		return
	}
	r.parser.Parse(&r.parserFormat, p.Data, p.PTS, p.DTS, p.Position)
	r.dependent = r.dependent || r.parser.Picture != avutil.PictureI
}

// isComplete tells if the present segment is long enough.
//
// Parameters:
//   - p: the first packet of the next segment.
func (r *representation) isComplete(p *avcodec.Packet) bool {
	elapsed, end := p.PTS-r.start, r.length
	if r.m.template && !r.m.timeline {
		// The player calculates the times from the numbers. Thus an error must not increase.
		elapsed, end = p.PTS-r.firstPTS, r.number*r.length
	}
	return avutil.CompareTimes(elapsed, r.stream.TimeBase, end, avutil.Microseconds) >= 0
}

// cut completes the present segment.
//
// Parameters:
//   - p: the first packet of the next segment.
func (r *representation) cut(p *avcodec.Packet) error {
	m, base := r.m, r.stream.TimeBase
	if m.videos == 0 || r.stream.Type == avcodec.Video {
		m.lastLength = avutil.RescaleTime(p.PTS-r.start, base, avutil.Microseconds)
		m.total = avutil.RescaleTime(p.PTS-r.firstPTS, base, avutil.Microseconds)
		if (!m.timeline || !m.template) && r.longest != 0 && (m.lastLength < r.longest*9/10 || m.lastLength > r.longest*11/10) {
			m.out.Warn("Segment durations differ too much, enable use_timeline and use_template, or keep a stricter keyframe interval")
		}
	}
	if m.producer > 0 && r.producer.Wallclock != 0 && r.producerDate == "" {
		r.producerDate = date(time.UnixMicro(r.producer.Wallclock))
	}
	return m.flush(r)
}

// startsFragment tells if a new fragment starts because of the type of the picture.
//
// Parameters:
//   - p: the next packet.
func (r *representation) startsFragment(p *avcodec.Packet) bool {
	return r.fragments == atPredictedFrames &&
		(p.Key || r.parser.Picture == avutil.PictureP && r.stream.VideoDelay > 0 && !r.lastKey)
}

// startSegment selects the name of a segment after its first packet. If a player can get the segment immediately, the function
// also opens the file and writes the manifest.
func (r *representation) startSegment() error {
	m := r.m
	if r.container == mp4 {
		r.inner.Writer.WriteString(segmentType)
	}
	r.file = fill(r.mediaName, r.fields(r.number, r.start))
	if !m.streaming {
		return nil
	}
	growing, err := m.Grow(m.directory + r.file)
	if err != nil {
		return m.Tolerate(err)
	}
	r.growing = growing
	if err := m.publish(false); err != nil {
		return err
	}
	if !m.lowLatencyHLS {
		return nil
	}
	next := ""
	if !publish.IsFile(m.out.Address) {
		next = r.file // A file of this computer has a different name until it is complete.
	}
	return r.publishPlaylist(false, next)
}

// send writes the new data of a segment to its file, if a player can already get the file.
func (r *representation) send() error {
	if r.growing == nil {
		return nil
	}
	contents := r.inner.Writer.Contents()
	if len(contents) == r.sent {
		return nil
	}
	_, err := r.growing.Write(contents[r.sent:])
	r.sent = len(contents)
	return err
}

// finishSegment completes the present segment and adds it to the list.
//
// Parameters:
//   - expected: the number that the next segment must have at least, or -1.
func (r *representation) finishSegment(expected int64) error {
	m := r.m
	if err := r.inner.FlushPackets(); err != nil {
		return err
	}
	s := &segment{file: r.file, start: r.start, duration: r.end - r.start}
	s.Position, s.Size = r.position, r.inner.Writer.Tell()
	switch {
	case m.single:
		s.Size -= r.position
		s.index = m.indexSize(m.directory+r.initFile, r.position)
	case r.growing != nil:
		err := errors.Join(r.send(), r.growing.Finish())
		r.growing, r.sent = nil, 0
		if err := m.Tolerate(err); err != nil {
			return err
		}
	default:
		if err := m.Tolerate(m.Write(m.directory+r.file, true, r.inner.Writer.Contents())); err != nil {
			return err
		}
	}
	if !m.single {
		r.inner.Writer.Reset()
	}
	if duration := avutil.RescaleTime(s.duration, r.stream.TimeBase, avutil.Microseconds); duration > 0 {
		r.longest = max(r.longest, duration)
		if r.overhead == 0 {
			r.overhead = (s.Size - r.size) * 8 * second / duration
		}
		if r.bitRate == 0 && r.firstBitRate == 0 {
			r.firstBitRate = s.Size * 8 * second / duration
		}
	}
	r.packets, r.size, r.duration = 0, 0, 0
	if s.start < 0 { // The edit list of the header removes this part.
		s.start, s.duration = 0, s.duration+s.start
	}
	r.segments = append(r.segments, s)
	r.position += s.Size
	if r.number++; r.number < expected {
		m.out.Warn(fmt.Sprintf("Correcting the segment index after file %s: current=%d corrected=%d", s.file, r.number, expected))
		r.number = expected
	}
	return nil
}

// indexSize returns the size of the index at the start of a segment, or zero if there is no index.
//
// Parameters:
//   - address: the file.
//   - position: the position of the segment.
func (m *muxer) indexSize(address string, position int64) int64 {
	var box [8]byte
	if err := m.Peek(address, position, box[:]); err != nil || string(box[4:]) != "sidx" {
		return 0
	}
	return int64(binary.BigEndian.Uint32(box[:]))
}

// deleteSegments removes the oldest segments from the list, and deletes their files.
//
// Parameters:
//   - count: the number of segments. If it is not positive, the function does nothing.
func (r *representation) deleteSegments(count int) error {
	var err error
	for range count {
		if !r.m.single {
			err = errors.Join(err, r.m.Tolerate(r.m.Delete(r.m.directory+r.segments[0].file)))
		}
		r.segments = r.segments[1:]
	}
	return err
}

// close completes the output of the stream. An index at the start of the file changes the positions of all segments.
func (r *representation) close() error {
	end := r.inner.Writer.Tell()
	if err := r.inner.Close(); err != nil {
		return r.m.Tolerate(err)
	}
	if !r.m.globalIndex || r.container != mp4 {
		return nil
	}
	added := r.inner.Writer.Tell() - end
	r.header += added
	for _, s := range r.segments {
		s.Position += added
	}
	return nil
}
