// The muxer that divides an output into files
// Copyright (c) 2011, Luca Barbato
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

// Ported to Go from libavformat/segment.c in FFmpeg 9.1.

// Package segment divides an output into files, which all have the same format. It can also write a list of the files.
package segment

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
	"github.com/avsuite-go/ffmpeg/internal/strftime"
)

func init() {
	register("segment", "segment", true)
	for _, name := range []string{"stream_segment", "ssegment"} {
		register(name, "streaming segment muxer", false)
	}
}

// register adds a muxer.
//
// Parameters:
//   - name, longName: the names of the muxer.
//   - globalHeader: the encoders put their headers into the description of the stream, and not into the packets.
func register(name, longName string, globalHeader bool) {
	avformat.RegisterMuxer(&avformat.MuxerDescriptor{
		Descriptor:     avformat.Descriptor{Name: name, LongName: longName, Options: avformat.OptionNames(new(options).read)},
		CodecsFromName: true, NoFile: true, GlobalHeader: globalHeader, New: newMuxer,
	})
}

// usualLength is the usual duration of a segment in microseconds.
const usualLength = 2_000_000

// options has the options of the muxer. The times are in microseconds.
type options struct {
	listOptions
	reference string // Selects the stream that gives the start of the segments.
	format    string
	private   map[string]string // The options for the format of the segments.
	header    string            // The address of a file with only the header, or empty.

	length, delta, shortest int64
	times                   []int64 // The times of the cuts, or nil.
	frames                  []int   // The numbers of the frames of the cuts, or nil.
	anyFrame                bool    // A segment can start with a frame that is not a key frame.
	writeEmpty              bool    // Write segments without packets.

	byClock                 bool // Cut at regular times of the day.
	clockOffset, clockLimit int64

	number   int // The number of the segment in its name.
	wrap     int // The number after which the names start again, or zero.
	wrapped  int // This tells how many times the names started again.
	useDate  bool
	timecode bool // Increase the timecode for each segment.

	complete   bool // Each segment has a header and a trailer.
	envelope   bool // The first segment has a header, and the last segment has a trailer.
	resetTimes bool
	offset     int64 // The time to add to all packets.
}

// read reads the options.
//
// Parameters:
//   - o: the options.
func (s *options) read(o *avutil.Options) {
	s.listOptions.read(o)
	s.reference, s.format = o.String("reference_stream", "auto"), o.String("segment_format", "")
	s.private, s.header = o.Pairs("segment_format_options"), o.String("segment_header_filename", "")
	s.length = o.Duration("segment_time", usualLength)
	s.delta, s.shortest = max(o.Duration("segment_time_delta", 0), 0), max(o.Duration("min_seg_duration", 0), 0)
	s.times = avutil.List(o, "segment_times", ",", avutil.ParseDuration)
	s.frames = avutil.List(o, "segment_frames", ",", parseFrame)
	s.anyFrame, s.writeEmpty = o.Bool("break_non_keyframes", false), o.Bool("write_empty_segments", false)
	s.byClock = o.Bool("segment_atclocktime", false)
	s.clockOffset = o.Duration("segment_clocktime_offset", 0)
	s.clockLimit = o.Duration("segment_clocktime_wrap_duration", math.MaxInt64)
	s.number, s.wrap = o.Int("segment_start_number", 0, 0, math.MaxInt32), o.Int("segment_wrap", 0, 0, math.MaxInt32)
	s.wrapped = o.Int("segment_wrap_number", 0, 0, math.MaxInt32)
	s.useDate, s.timecode = o.Bool("strftime", false), o.Bool("increment_tc", false)
	s.complete, s.envelope = o.Bool("individual_header_trailer", true), o.Bool("write_header_trailer", true)
	s.resetTimes, s.offset = o.Bool("reset_timestamps", false), o.Duration("initial_offset", 0)
}

// parseFrame reads the number of a frame.
//
// Parameters:
//   - text: the number.
func parseFrame(text string) (int, error) {
	n, err := strconv.Atoi(text)
	if err != nil || n <= 0 || n >= math.MaxInt32 {
		return 0, fmt.Errorf("%q is not the number of a frame, which must be larger than zero", text)
	}
	return n, nil
}

// check examines the combination of the options.
func (s *options) check() error {
	ways := 0
	for _, given := range []bool{s.length != usualLength, s.times != nil, s.frames != nil} {
		if given {
			ways++
		}
	}
	switch {
	case ways > 1:
		return errors.New("segment_time, segment_times, and segment_frames options are mutually exclusive, select just one of them")
	case !slices.IsSorted(s.times) || !slices.IsSorted(s.frames):
		return errors.New("the times or the frames for the segments are not in order")
	case s.times != nil || s.frames != nil:
		s.shortest = 0
	case s.byClock && s.length <= 0:
		return errors.New("invalid negative segment_time with segment_atclocktime option set")
	case s.shortest > s.length:
		return errors.New("min_seg_duration cannot be greater than segment_time")
	case s.byClock:
		if s.clockOffset < 0 || s.clockOffset > 24*time.Hour.Microseconds() {
			return errors.New("the option segment_clocktime_offset must be between zero and one day")
		}
		s.clockOffset = s.length - s.clockOffset%s.length
	}
	if s.complete = s.complete && s.envelope; s.header != "" {
		s.envelope, s.complete = true, false
	}
	return nil
}

// muxer writes the segments. If the segments are not complete files, one muxer writes all of them, and only its file changes.
type muxer struct {
	options
	out     *avformat.Output
	within  *avformat.MuxerDescriptor // The format of the segments.
	inner   *avformat.Output
	list    list
	present entry
	file    string // The address of the present segment.

	stream       int   // The position of the reference stream.
	first        int64 // The first time of the reference stream, or avutil.NoTimestamp.
	lastDuration int64 // The duration of the last packet of the reference stream.
	count        int   // The number of complete segments.
	framesBefore int   // The number of packets of the reference stream before the present packet.
	framesInside int   // The same, for the present segment.
	clock        int64 // The time since the last regular time of the day.
	cutAtClock   bool
}

// newMuxer makes a muxer.
//
// Parameters: refer to [avformat.MuxerDescriptor].
func newMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &muxer{out: out, first: avutil.NoTimestamp}
	m.options.read(options)
	if err := errors.Join(options.Err(), m.check()); err != nil {
		return nil, err
	}
	if m.offset > 0 {
		out.Warn("NOTE: the option initial_offset is deprecated, you can use output_ts_offset instead of it")
	}
	var err error
	if m.stream, err = m.findReference(); err != nil {
		return nil, err
	}
	if m.within, err = avformat.FindMuxer(m.format, out.Address); err != nil {
		return nil, err
	}
	if m.within.NoFile {
		return nil, fmt.Errorf("format %s not supported", m.within.Name)
	}
	if err = m.list.start(out, m.listOptions); err != nil {
		return nil, err
	}
	if err = m.open(); err != nil {
		return nil, errors.Join(err, m.list.close())
	}
	for i, s := range out.Streams {
		own := m.inner.Streams[i]
		s.SetTimeBase(own.WrapBits, int64(own.TimeBase.Num), int64(own.TimeBase.Den))
	}
	return m, nil
}

// findReference returns the position of the stream that gives the start of the segments.
func (m *muxer) findReference() (int, error) {
	streams := m.out.Streams
	if m.reference == "auto" {
		for _, kind := range []avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle, avcodec.Data, avcodec.Attachment} {
			for i, s := range streams {
				if s.Type == kind && !s.Attached() {
					return i, nil
				}
			}
		}
	} else {
		specifier, rest, err := cmdutil.ParseSpecifier(m.reference)
		if err != nil || rest != "" {
			return 0, errors.Join(err, fmt.Errorf("invalid stream specifier: %s", m.reference))
		}
		for i := range streams {
			if specifier.Matches(&m.out.Contents, i) {
				return i, nil
			}
		}
	}
	return 0, fmt.Errorf("could not select stream matching identifier '%s'", m.reference)
}

// open starts the first segment.
func (m *muxer) open() error {
	if err := m.selectName(); err != nil {
		return err
	}
	switch {
	case m.header != "":
		// The first file has only the header.
		if err := m.startInner(m.header); err != nil {
			return err
		}
		return errors.Join(m.inner.FlushPackets(), m.inner.Writer.Close(), m.startFile(m.file))
	case m.envelope:
		return m.startInner(m.file)
	}
	// No file has the header.
	if err := m.startInner(""); err != nil {
		return err
	}
	return m.startFile(m.file)
}

// selectName selects the name of the present segment.
func (m *muxer) selectName() (err error) {
	if m.wrap > 0 {
		m.number %= m.wrap
	}
	if m.useDate {
		m.file = strftime.Format(m.out.Address, time.Now())
	} else if m.file, err = avformat.NumberedAddress(m.out.Address, int64(m.number)); err != nil {
		return fmt.Errorf("invalid segment filename template: %w", err)
	}
	m.present.name = m.prefix + m.file[strings.LastIndexByte(m.file, '/')+1:]
	return nil
}

// startInner makes the muxer for the segments, and writes its header.
//
// Parameters:
//   - address: the address of the file for the header. If it is empty, the program discards the header.
func (m *muxer) startInner(address string) error {
	m.inner, _ = m.out.Mirror(m.within, nil)
	m.inner.AdaptTags()
	m.inner.InOrder = m.offset == 0 && !m.resetTimes
	m.inner.Address = address
	m.inner.Writer.Restart(nil)
	if address != "" {
		if err := m.startFile(address); err != nil {
			return err
		}
	}
	private := map[string]string{"strict": "normal"} // As in FFmpeg, this option of the output has no effect.
	for name, value := range m.private {
		private[name] = value
	}
	private["fflags"] = "-autobsf"
	if err := m.out.StartNested(m.inner, private); err != nil {
		return errors.Join(err, m.inner.Writer.Close())
	}
	return nil
}

// stream is a file that the muxer cannot go back in, because the header of a different file describes it.
type stream struct{ avformat.Resource }

// Seekable implements [avformat.Resource].
func (stream) Seekable() bool { return false }

// startFile opens a file for the muxer of the segments.
//
// Parameters:
//   - address: the address of the file.
func (m *muxer) startFile(address string) error {
	file, err := m.out.Access.With(avformat.ForWriting, nil).Open(address)
	if err != nil {
		return fmt.Errorf("failed to open segment '%s': %w", address, err)
	}
	if !m.complete {
		file = stream{file}
	}
	m.inner.Writer.Restart(file)
	return nil
}

// next starts the next segment.
func (m *muxer) next() error {
	m.number++
	if m.wrap > 0 && m.number%m.wrap == 0 {
		m.wrapped++
	}
	if err := m.selectName(); err != nil {
		return err
	}
	var err error
	if m.complete {
		err = m.startInner(m.file)
	} else {
		err = m.startFile(m.file)
	}
	if err != nil {
		return err
	}
	if tables, ok := m.inner.Muxer().(interface{ ResendTables() }); ok {
		tables.ResendTables()
	}
	m.framesInside = 0
	return nil
}

// end completes the present segment and adds it to the list.
//
// Parameters:
//   - trailer: write the trailer of the format.
//   - last: this is the last segment.
func (m *muxer) end(trailer, last bool) error {
	err := m.inner.FlushPackets()
	if trailer {
		err = errors.Join(err, m.inner.Finish())
	}
	err = errors.Join(err, m.list.add(m.present, last))
	m.count++
	if m.timecode {
		m.increaseTimecodes()
	}
	return errors.Join(err, m.inner.Writer.Close())
}

// increaseTimecodes adds the duration of the segment to the timecodes in the metadata.
func (m *muxer) increaseTimecodes() {
	increase := func(metadata *avutil.Dict, rate avutil.Rational) {
		text, given := metadata.Get(timecodeKey)
		if !given {
			return
		}
		timecode, err := avutil.ParseTimecode(rate, text)
		if err != nil {
			m.out.Warn(fmt.Sprintf("could not increment the timecode: %v", err))
			return
		}
		frames := int(float64(float64(m.present.end-m.present.start) * rate.Float()))
		metadata.Set(timecodeKey, timecode.Text(frames))
	}
	global := false
	if _, given := m.out.Metadata.Get(timecodeKey); !given {
		m.out.Warn("could not increment global timecode, no global timecode metadata found")
		global = true
	}
	for _, s := range m.out.Streams {
		if s.Type != avcodec.Video {
			continue
		}
		if !global {
			increase(&m.out.Metadata, s.AverageRate) // The first video stream gives the frame rate.
			global = true
		}
		increase(&s.Metadata, s.AverageRate)
	}
}

// timecodeKey is the name of the timecode in the metadata.
const timecodeKey = "timecode"

// WriteHeader implements [avformat.Muxer]. The function newMuxer already wrote the header.
func (m *muxer) WriteHeader() error { return nil }

// CheckStream implements [avformat.StreamChecker]. The muxer for the segments knows which filter is necessary.
func (m *muxer) CheckStream(s *avformat.Stream, p *avcodec.Packet) (bool, error) {
	return avformat.CheckNested(m.inner, s, p)
}

// WritePacket implements [avformat.Muxer].
func (m *muxer) WritePacket(p *avcodec.Packet) error {
	s, index := m.out.Streams[p.Stream], p.Stream
	if len(s.Extradata) == 0 {
		// The next segments need the header of the codec too.
		s.Extradata = slices.Clone(p.SideData.Get(avcodec.SideNewExtradata))
	}
	isReference := index == m.stream
	time := int64(avutil.NoTimestamp)
	if p.PTS != avutil.NoTimestamp {
		time = avutil.RescaleTime(p.PTS, s.TimeBase, avutil.Microseconds)
	}
	if isReference && m.first == avutil.NoTimestamp {
		m.first = time
	}
	for m.isCut(p, time) {
		if err := m.cut(float64(float64(p.PTS)*s.TimeBase.Float()), time); err != nil {
			return err
		}
		// An empty segment is possible if the packet is after the next cut too.
		if m.times == nil && (m.frames != nil || m.byClock || !m.writeEmpty) {
			break
		}
	}
	if isReference {
		if p.PTS != avutil.NoTimestamp {
			m.present.end = max(m.present.end, float64(float64(p.PTS+p.Duration)*s.TimeBase.Float()))
		}
		m.lastDuration = p.Duration
		m.framesBefore++
		m.framesInside++
	}
	shift := m.offset
	if m.resetTimes {
		shift -= m.present.time
	}
	p.Shift(avutil.RescaleTime(shift, avutil.Microseconds, s.TimeBase))
	return avformat.Forward(m.inner, index, p, s.TimeBase)
}

// isCut tells if a new segment starts before a packet.
//
// Parameters:
//   - p: the packet.
//   - time: its presentation time in microseconds, or avutil.NoTimestamp.
func (m *muxer) isCut(p *avcodec.Packet, time int64) bool {
	end, frame := int64(math.MaxInt64), math.MaxInt32
	switch {
	case m.times != nil:
		if m.count < len(m.times) {
			end = m.times[m.count]
		}
	case m.frames != nil:
		if m.count < len(m.frames) {
			frame = m.frames[m.count]
		}
	case m.byClock:
		m.examineClock()
	default:
		end = m.length * int64(m.count+1)
	}
	if p.Stream != m.stream || !p.Key && !m.anyFrame || m.framesInside == 0 && !m.writeEmpty {
		return false
	}
	if m.cutAtClock || m.framesBefore >= frame {
		return true
	}
	if time == avutil.NoTimestamp {
		return false
	}
	if end > math.MaxInt64-max(m.first, 0) {
		end = math.MaxInt64
	} else {
		end += m.first
	}
	return time-m.present.time >= m.shortest &&
		avutil.CompareTimes(p.PTS, m.out.Streams[p.Stream].TimeBase, end-m.delta, avutil.Microseconds) >= 0
}

// examineClock examines if a regular time of the day occurred after the last packet.
func (m *muxer) examineClock() {
	now := time.Now()
	hour, minute, second := now.Clock()
	today := int64(hour*3600+minute*60+second)*1e6 + int64(now.Nanosecond()/1000)
	since := (today + m.clockOffset) % m.length
	if since < m.clock && since < m.clockLimit {
		m.cutAtClock = true
	}
	m.clock = since
}

// cut completes the present segment and starts the next one.
//
// Parameters:
//   - seconds, time: the start of the next segment in seconds and in microseconds.
func (m *muxer) cut(seconds float64, time int64) error {
	if m.lastDuration == 0 {
		m.present.end = seconds // The end of the last packet is not known.
	}
	if err := m.end(m.complete, false); err != nil {
		return err
	}
	if err := m.next(); err != nil {
		return err
	}
	m.cutAtClock = false
	m.present.index = m.number + m.wrap*m.wrapped
	m.present.start, m.present.end, m.present.time = seconds, seconds, time
	return nil
}

// WriteTrailer implements [avformat.Muxer].
func (m *muxer) WriteTrailer() error {
	err := m.end(m.envelope, true)
	if !m.envelope {
		// The trailer goes to no file.
		m.inner.Writer.Restart(nil)
		err = errors.Join(err, m.inner.Finish())
	}
	return errors.Join(err, m.list.close())
}
