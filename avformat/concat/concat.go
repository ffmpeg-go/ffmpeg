// Demuxer that reads several files as one file
// Copyright (c) 2012 Nicolas George
//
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

// Ported to Go from libavformat/concatdec.c in FFmpeg 9.1.

// Package concat reads a script with a list of files. The result is the same as one file with the contents of all files.
package concat

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"

	_ "github.com/avsuite-go/ffmpeg/avcodec/bsf"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{
			Name: "concat", LongName: "Virtual concatenation script",
			Options: []string{"safe", "auto_convert", "segment_time_metadata", "chapter_per_file"},
		},
		Probe: probe, Open: open,
	})
}

// mapped is a stream of a file.
type mapped struct {
	filter avcodec.BitstreamFilter // Changes the packets. It can be nil.
	outer  int                     // The number of the stream in the result, or -1.
}

// file is a file of the list. The times are in microseconds, or avutil.NoTimestamp if they are not known.
type file struct {
	address  string
	start    int64 // The time of the file in the result.
	first    int64 // The time of the first packet in the file.
	from     int64 // The time in the file at which the program starts to read.
	duration int64
	given    int64 // The duration from the script.
	nextTime int64 // The time after the last packet.
	in, out  int64 // The limits from the script.
	streams  []mapped
	metadata avutil.Dict // The metadata for each packet.
	options  map[string]string
}

// demuxer reads the files one after the other.
type demuxer struct {
	outer   *avformat.Input // The input for the caller.
	inner   *avformat.Input // The present file. It is nil if the program could not open the file.
	files   []*file
	present int // The number of the present file.

	safe         bool // Permit only files in the directory of the script.
	convert      bool // Convert H.264 streams to a form that does not need the header of the file.
	timeMetadata bool // Add the time and the duration of the file to the metadata of the packets.
	exactCodes   bool // Find the streams with their numbers in the file.
	seekable     bool
	ended        bool
}

func probe(start []byte) int {
	if strings.HasPrefix(string(start[:min(len(start), 20)]), "ffconcat version 1.0") {
		return avformat.ProbeScoreMax
	}
	return 0
}

// open reads the script and opens the first file.
//
// Parameters:
//   - in: the script.
//   - options: the options of the user.
func open(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	d := &demuxer{
		outer: in, safe: options.Bool("safe", true), convert: options.Bool("auto_convert", true),
		timeMetadata: options.Bool("segment_time_metadata", false),
	}
	if err := d.start(options.Bool("chapter_per_file", false)); err != nil {
		return nil, errors.Join(err, d.Close())
	}
	return d, nil
}

// start does the work of the function open.
//
// Parameters:
//   - chapters: true to add a chapter for each file.
func (d *demuxer) start(chapters bool) error {
	if err := d.readScript(); err != nil {
		return err
	}
	if len(d.files) == 0 {
		return fmt.Errorf("no files to concat: %w", avutil.ErrInvalidData)
	}
	d.exactCodes = len(d.outer.Streams) > 0
	if chapters {
		if err := d.addChapters(); err != nil {
			return err
		}
	}
	if err := d.placeFiles(); err != nil {
		return err
	}
	return d.openFile(0)
}

// placeFiles calculates the times of the files. If all durations are known, the program can go to each time.
func (d *demuxer) placeFiles() error {
	time := int64(0)
	for _, f := range d.files {
		if f.start == avutil.NoTimestamp {
			f.start = time
		} else {
			time = f.start
		}
		if f.given == avutil.NoTimestamp {
			if f.in == avutil.NoTimestamp || f.out == avutil.NoTimestamp || f.out-f.in != avutil.AddSaturated(f.out, -f.in) {
				return nil
			}
			f.given = f.out - f.in
		}
		f.duration = f.given
		if uint64(time)+uint64(f.given) > math.MaxInt64 {
			return fmt.Errorf("the duration is too long: %w", avutil.ErrInvalidData)
		}
		time += f.given
	}
	d.outer.SetDuration(time)
	d.seekable = true
	return nil
}

// Close implements [io.Closer].
func (d *demuxer) Close() error {
	if d.inner == nil {
		return nil
	}
	err := d.inner.Close()
	d.inner = nil
	return err
}

// innerOptions returns the options to open a file. The file has the same limits for protocols as the script.
//
// Parameters:
//   - f: the file.
func (d *demuxer) innerOptions(f *file) avformat.InputOptions {
	const allowed = "protocol_whitelist"
	hints := maps.Clone(f.options) // An unknown option must not be an error.
	for _, name := range []string{allowed, "protocol_blacklist", "fflags"} {
		if value, given := d.outer.Access.Options[name]; given && hints[name] == "" {
			hints[name] = value
		}
	}
	if hints[allowed] == "" {
		if p, err := avformat.ProtocolOf(d.outer.Address); err == nil && p.Allowed != "" {
			hints[allowed] = p.Allowed
		}
	}
	return avformat.InputOptions{Context: d.outer.Access.Context, Warn: d.outer.Warn, Hints: hints}
}

// probe opens a file and calculates its times. It does not change the streams of the result.
//
// Parameters:
//   - number: the number of the file.
func (d *demuxer) probe(number int) error {
	if err := d.Close(); err != nil {
		return err
	}
	f := d.files[number]
	in, err := avformat.OpenInput(f.address, d.innerOptions(f))
	if err != nil {
		return fmt.Errorf("impossible to open %q: %w", f.address, err)
	}
	d.inner, d.present = in, number
	d.warnUnused(f)
	if f.start = 0; number > 0 {
		previous := d.files[number-1]
		f.start = previous.start + previous.duration
	}
	if f.first = in.Start; f.first == avutil.NoTimestamp {
		f.first = 0
	}
	if f.from = f.in; f.from == avutil.NoTimestamp {
		f.from = f.first
	}
	f.duration = d.bestDuration(f)
	return nil
}

// warnUnused tells the user about options that the file does not have.
//
// Parameters:
//   - f: the file.
func (d *demuxer) warnUnused(f *file) {
	p, err := avformat.ProtocolOf(f.address)
	for name := range f.options {
		if !d.inner.Format.HasOption(name) && !slices.Contains(avformat.InputOptionNames, name) && (err != nil || !p.HasOption(name)) {
			d.outer.Warn(fmt.Sprintf("Unused options for '%s'.", f.address))
			return
		}
	}
}

// bestDuration returns the best known duration of the present file, or avutil.NoTimestamp.
//
// Parameters:
//   - f: the file.
func (d *demuxer) bestDuration(f *file) int64 {
	switch duration := d.inner.Duration(); {
	case f.given != avutil.NoTimestamp:
		return f.given
	case f.out != avutil.NoTimestamp:
		return avutil.AddSaturated(f.out, -f.from)
	case duration > 0:
		return avutil.AddSaturated(duration, f.first-f.from)
	case f.nextTime != avutil.NoTimestamp:
		return f.nextTime - f.from
	}
	return avutil.NoTimestamp
}

// openFile opens a file and goes to the time at which the program must start to read.
//
// Parameters:
//   - number: the number of the file.
func (d *demuxer) openFile(number int) error {
	if err := d.probe(number); err != nil {
		return err
	}
	f := d.files[number]
	if d.timeMetadata {
		f.metadata.Set("lavf.concatdec.start_time", strconv.FormatInt(f.start, 10))
		if f.duration != avutil.NoTimestamp {
			f.metadata.Set("lavf.concatdec.duration", strconv.FormatInt(f.duration, 10))
		}
	}
	if err := d.matchStreams(); err != nil {
		return err
	}
	if f.in != avutil.NoTimestamp {
		return d.inner.SeekRange(nil, math.MinInt64, f.in, f.in, 0)
	}
	return nil
}

// openNext opens the subsequent file. The error is [io.EOF] after the last file.
func (d *demuxer) openNext() error {
	f := d.files[d.present]
	f.duration = d.bestDuration(f)
	if d.present+1 >= len(d.files) {
		d.ended = true
		return io.EOF
	}
	return d.openFile(d.present + 1)
}

// matchStreams connects the new streams of the present file with the streams of the result.
func (d *demuxer) matchStreams() error {
	f := d.files[d.present]
	first := len(f.streams)
	for _, s := range d.inner.Streams[min(first, len(d.inner.Streams)):] {
		filter, err := d.converter(s)
		if err != nil {
			return err
		}
		f.streams = append(f.streams, mapped{filter: filter, outer: -1})
	}
	for i := first; i < len(f.streams); i++ {
		s := d.inner.Streams[i]
		if d.exactCodes {
			for _, to := range d.outer.Streams {
				if to.Code == s.Code {
					copyProperties(to, s)
					f.streams[i].outer = to.Index
				}
			}
			continue
		}
		if i >= len(d.outer.Streams) {
			d.outer.AddStream(avcodec.Parameters{}, avutil.Rational{Num: 1, Den: 90000})
		}
		copyProperties(d.outer.Streams[i], s)
		f.streams[i].outer = i
	}
	return nil
}

// converter returns the filter for a stream, or nil if it does not need one. It changes the format of the stream to the format
// after the filter.
//
// Parameters:
//   - s: the stream.
func (d *demuxer) converter(s *avformat.Stream) (avcodec.BitstreamFilter, error) {
	const startCode = "\x00\x00\x00\x01"
	header := string(s.Extradata)
	if !d.convert || s.ID != avcodec.H264 || header == "" || strings.HasPrefix(header, startCode) || strings.HasPrefix(header, startCode[1:]) {
		return nil, nil
	}
	format := avcodec.BitstreamFormat{Parameters: s.Parameters, TimeBase: s.TimeBase, Warn: d.outer.Warn}
	filter, err := avcodec.NewBitstreamFilter("h264_mp4toannexb", &format, nil)
	if err != nil {
		return nil, err
	}
	s.Parameters = format.Parameters
	return filter, nil
}

// copyProperties copies the properties of a stream. If the stream of the result has a codec, it gets only the extradata.
//
// Parameters:
//   - to: the stream of the result.
//   - from: the stream of the file.
func copyProperties(to, from *avformat.Stream) {
	hasCodec := func(s *avformat.Stream) bool { return s.ID != "" && s.ID != avcodec.None }
	if hasCodec(to) || !hasCodec(from) {
		// As in FFmpeg, longer extradata keeps its end.
		extradata := make([]byte, max(len(to.Extradata), len(from.Extradata)))
		if len(to.Extradata) >= len(from.Extradata) {
			copy(extradata, to.Extradata)
		}
		copy(extradata, from.Extradata)
		to.Extradata = extradata
		return
	}
	to.Parameters = from.Parameters
	to.BaseRate, to.AverageRate, to.Aspect = from.BaseRate, from.AverageRate, from.Aspect
	to.SetTimeBase(64, int64(from.TimeBase.Num), int64(from.TimeBase.Den))
	to.Metadata.Merge(&from.Metadata)
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.ended {
		return io.EOF
	}
	if d.inner == nil {
		return errors.New("the present file is not open")
	}
	var s mapped
	for {
		err := d.inner.ReadPacket(p)
		if err == nil {
			if err := d.matchStreams(); err != nil {
				return err
			}
			if !d.isAfterEnd(p) {
				if s = d.files[d.present].streams[p.Stream]; s.outer >= 0 {
					break
				}
				p.Release()
				continue
			}
			p.Release()
			err = io.EOF
		}
		if err != io.EOF {
			return err
		}
		if err := d.openNext(); err != nil {
			return err
		}
	}
	if s.filter != nil {
		if err := s.filter.Filter(p, func(out *avcodec.Packet) error { *p = *out; return nil }); err != nil {
			return err
		}
	}
	return d.finishPacket(p, s.outer)
}

// isAfterEnd tells if a packet is after the end of the file that the script gives.
//
// Parameters:
//   - p: the packet.
func (d *demuxer) isAfterEnd(p *avcodec.Packet) bool {
	end := d.files[d.present].out
	return end != avutil.NoTimestamp && p.DTS != avutil.NoTimestamp &&
		avutil.CompareTimes(p.DTS, d.inner.Streams[p.Stream].TimeBase, end, avutil.Microseconds) >= 0
}

// finishPacket changes the times and the stream of a packet, and adds the metadata.
//
// Parameters:
//   - p: the packet.
//   - outer: the number of its stream in the result.
func (d *demuxer) finishPacket(p *avcodec.Packet, outer int) error {
	f, s := d.files[d.present], d.inner.Streams[p.Stream]
	delta := avutil.RescaleTime(f.start-f.from, avutil.Microseconds, s.TimeBase)
	for _, time := range []*int64{&p.PTS, &p.DTS} {
		if *time != avutil.NoTimestamp {
			*time += delta
		}
	}
	if f.metadata.Len() > 0 {
		p.SideData = p.AllSideData() // Keep the samples to skip before the strings, as in FFmpeg.
		p.SideData.Set(avcodec.SideStrings, avcodec.PackStrings(&f.metadata))
	}
	if next := s.NextTime(); f.duration == avutil.NoTimestamp && next != avutil.NoTimestamp {
		next = avutil.RescaleTime(next, s.TimeBase, avutil.Microseconds)
		if f.nextTime == avutil.NoTimestamp || next > f.nextTime {
			f.nextTime = next
		}
	}
	p.Stream = outer
	return nil
}

// SeekRange implements [avformat.RangeSeeker].
func (d *demuxer) SeekRange(s *avformat.Stream, low, time, high int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 {
		return avutil.ErrUnsupported
	}
	stream := -1
	if s != nil {
		stream = s.Index
		low, time, high = rescaleRange(s.TimeBase, avutil.Microseconds, low, time, high)
	}
	// The program closes the present file only if the seek operation is successful.
	saved, savedNumber := d.inner, d.present
	d.inner = nil
	if err := d.seek(saved, stream, low, time, high, flags); err != nil {
		if d.inner != saved {
			err = errors.Join(err, d.Close())
		}
		d.inner, d.present = saved, savedNumber
		return err
	}
	d.ended = false
	if d.inner != saved && saved != nil {
		return saved.Close()
	}
	return nil
}

// rescaleRange converts a time and its limits to a different time base.
//
// Parameters:
//   - from, to: the time bases.
//   - low, time, high: the time and its limits.
func rescaleRange(from, to avutil.Rational, low, time, high int64) (int64, int64, int64) {
	time = avutil.RescaleTime(time, from, to)
	if low != math.MinInt64 {
		low = avutil.RescaleTimeRounded(low, from, to, avutil.RoundUp)
	}
	if high != math.MaxInt64 {
		high = avutil.RescaleTimeRounded(high, from, to, avutil.RoundDown)
	}
	return low, max(min(time, high), low), high // The rounding of the time can be different.
}

// seek finds the file with a time and goes to the time in it.
//
// Parameters:
//   - present: the file that is open now.
//   - stream: the number of the stream, or -1.
//   - low, time, high, flags: refer to [avformat.RangeSeeker]. The times are in microseconds.
func (d *demuxer) seek(present *avformat.Input, stream int, low, time, high int64, flags avformat.SeekFlags) error {
	left, right := 0, len(d.files)
	if time <= 0 {
		right = 1 // This is always possible.
	} else if !d.seekable {
		return errors.New("the durations of the files are not known")
	}
	for right-left > 1 {
		if middle := (left + right) / 2; time < d.files[middle].start {
			right = middle
		} else {
			left = middle
		}
	}
	savedNumber := d.present
	if d.present == left {
		d.inner = present
	} else if err := d.openFile(left); err != nil {
		return err
	}
	err := d.seekInFile(stream, low, time, high, flags)
	if err != nil && left < len(d.files)-1 && d.files[left+1].start < high {
		if savedNumber == left {
			d.inner = nil // The caller still needs this file after an error.
		}
		if err := d.openFile(left + 1); err != nil {
			return err
		}
		return d.seekInFile(stream, low, time, high, flags)
	}
	return err
}

// seekInFile goes to a time in the present file.
//
// Parameters: refer to seek.
func (d *demuxer) seekInFile(stream int, low, time, high int64, flags avformat.SeekFlags) error {
	f := d.files[d.present]
	shift := f.start - f.from
	time -= shift
	if low != math.MinInt64 {
		low -= shift
	}
	if high != math.MaxInt64 {
		high -= shift
	}
	var s *avformat.Stream
	if stream >= 0 {
		if stream >= len(d.inner.Streams) {
			return fmt.Errorf("the file has no stream %d", stream)
		}
		s = d.inner.Streams[stream]
		low, time, high = rescaleRange(avutil.Microseconds, s.TimeBase, low, time, high)
	}
	return d.inner.SeekRange(s, low, time, high, flags)
}
