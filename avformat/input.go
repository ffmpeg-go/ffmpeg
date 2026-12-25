// Core demuxing component
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/demux.c and libavformat/format.c in FFmpeg 9.1.

package avformat

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// Input is an open media file.
type Input struct {
	Format   *DemuxerDescriptor
	Address  string
	Reader   *Reader // It is at the end of an empty file if the format does not use a file.
	Streams  []*Stream
	Metadata avutil.Dict
	Start    int64 // The time of the first packet in microseconds. Zero if it is not known.
	Score    int   // The probe score of the format. Zero if the user selected the format.

	// Warn gets messages about problems that do not stop the operation. It is never nil.
	Warn func(message string)

	demuxer   Demuxer
	dataStart int64             // The size of the header.
	ahead     []*avcodec.Packet // The packets that the search for the start time read.
}

// InputOptions controls [OpenInput]. The zero value selects the format from the contents of the file.
type InputOptions struct {
	Format  *DemuxerDescriptor
	Private map[string]string    // The private options of the demuxer.
	Hints   map[string]string    // More private options. They have no effect if the demuxer does not have them.
	Warn    func(message string) // Refer to [Input].
}

// OpenInput opens a media file and reads its header.
//
// Parameters:
//   - address: the address of the file. Refer to [OpenResource].
//   - options: the options.
func OpenInput(address string, options InputOptions) (*Input, error) {
	var resource Resource = nowhere{}
	if options.Format == nil || !options.Format.NoFile {
		var err error
		if resource, err = OpenResource(address, false); err != nil {
			return nil, err
		}
	}
	in, err := NewInput(resource, address, options)
	if err != nil {
		resource.Close()
	}
	return in, err
}

// NewInput reads the header of a media file that is already open.
//
// Parameters:
//   - resource: the file. Close closes it.
//   - name: the name of the file. Its extension helps to find the format.
//   - options: the options.
func NewInput(resource Resource, name string, options InputOptions) (*Input, error) {
	in := &Input{Format: options.Format, Address: name, Reader: NewReader(resource), Warn: options.Warn}
	if in.Warn == nil {
		in.Warn = func(string) {}
	}
	if in.Format == nil {
		if in.Format, in.Score = in.findFormat(name); in.Format == nil {
			if err := in.Reader.Err(); err != nil {
				return nil, err
			}
			return nil, avutil.ErrInvalidData
		}
	} else if in.Format.NoFile {
		in.Score = probeScoreRetry
	}
	values := maps.Clone(options.Private)
	for name, value := range options.Hints {
		if in.Format.HasOption(name) {
			if values == nil {
				values = map[string]string{}
			}
			values[name] = value
		}
	}
	private := avutil.NewOptions(values)
	demuxer, err := in.Format.Open(in, private)
	// A bad option is frequently the cause of the other error. Thus report it first.
	if optionErr := private.Err(); optionErr != nil {
		return nil, optionErr
	}
	if err != nil {
		return nil, err
	}
	in.demuxer, in.dataStart = demuxer, in.Reader.Tell()
	if in.Format.FindStart {
		in.findStart()
	}
	in.estimateDurations()
	return in, nil
}

// Size returns the number of bytes in the file. It is zero if the size is not known.
func (in *Input) Size() int64 { return max(in.Reader.Size(), 0) }

// Duration returns the time from the start of the first stream to the end of the last one, in microseconds. It is
// zero if it is not known.
func (in *Input) Duration() int64 {
	first, last, longest := int64(math.MaxInt64), int64(math.MinInt64), int64(0)
	for _, s := range in.Streams {
		if s.Duration == 0 {
			continue
		}
		duration := avutil.RescaleTime(s.Duration, s.TimeBase, avutil.Microseconds)
		longest = max(longest, duration)
		if s.Start != avutil.NoTimestamp {
			start := avutil.RescaleTime(s.Start, s.TimeBase, avutil.Microseconds)
			first, last = min(first, start), max(last, start+duration)
		}
	}
	if last > first {
		return max(longest, last-first)
	}
	return longest
}

// BitRate returns the mean number of bits in one second. It is zero if it is not known.
func (in *Input) BitRate() int64 {
	if size, duration := in.Size(), in.Duration(); size > 0 && duration > 0 {
		return int64(float64(size) * 8 * 1e6 / float64(duration))
	}
	sum := int64(0)
	for _, s := range in.Streams {
		sum += s.BitRate
	}
	return sum
}

// estimateDurations calculates the durations from the size of the file, if the file does not contain a duration.
func (in *Input) estimateDurations() {
	bitRate := int64(0)
	for _, s := range in.Streams {
		if s.Duration != 0 {
			return
		}
		bitRate += s.BitRate
	}
	size := in.Size() - in.dataStart
	if bitRate == 0 || size <= 0 {
		return
	}
	for _, s := range in.Streams {
		s.Duration = avutil.Rescale(size, 8*int64(s.TimeBase.Den), bitRate*int64(s.TimeBase.Num), avutil.RoundNearest)
	}
}

// findStart reads packets until the time of the first packet in each stream is known.
func (in *Input) findStart() {
	const limit = 5_000_000 // The largest time to read, in microseconds.
	first := int64(avutil.NoTimestamp)
	found := map[int]bool{}
	for len(found) < len(in.Streams) {
		var p avcodec.Packet
		if in.read(&p) != nil {
			break
		}
		in.ahead = append(in.ahead, &p)
		time := avutil.RescaleTime(p.PTS, in.Streams[p.Stream].TimeBase, avutil.Microseconds)
		if first == avutil.NoTimestamp || time < first {
			first = time
		}
		if !found[p.Stream] {
			in.Streams[p.Stream].Start = p.PTS
		}
		if found[p.Stream] = true; time > first+limit {
			break
		}
	}
	if first != avutil.NoTimestamp {
		in.Start = first
	}
}

// findFormat finds the format from the start of the file. It uses more and more data until it is sure.
//
// Parameters:
//   - name: the name of the file.
//
// The result is the format and its score.
func (in *Input) findFormat(name string) (*DemuxerDescriptor, int) {
	const most = 1 << 20
	for size := 2048; ; size *= 2 {
		start := in.Reader.Peek(size)
		d, score := probe(name, start)
		last := size >= most || len(start) < size
		if d != nil && (score > probeScoreRetry || last) || last {
			return d, score
		}
	}
}

// AddStream adds a stream to the input. Demuxers use it.
//
// Parameters:
//   - parameters: the format of the stream.
//   - timeBase: the unit of its times.
func (in *Input) AddStream(parameters avcodec.Parameters, timeBase avutil.Rational) *Stream {
	s := &Stream{Parameters: parameters, TimeBase: timeBase, Start: avutil.NoTimestamp}
	in.Streams = append(in.Streams, s)
	return s
}

// ReadPacket reads the next packet. If the format has no timestamps, it calculates them.
//
// Parameters:
//   - p: the packet. The caller must release it.
//
// The error is io.EOF at the end of the file.
func (in *Input) ReadPacket(p *avcodec.Packet) error {
	if len(in.ahead) > 0 {
		*p, in.ahead = *in.ahead[0], in.ahead[1:]
		return nil
	}
	return in.read(p)
}

// read gets the next packet from the demuxer and adds the information that the demuxer does not have.
//
// Parameters:
//   - p: the packet.
func (in *Input) read(p *avcodec.Packet) error {
	p.PTS, p.DTS, p.Duration, p.Stream, p.Key, p.Position = avutil.NoTimestamp, avutil.NoTimestamp, 0, 0, true, -1
	if err := in.demuxer.ReadPacket(p); err != nil {
		return err
	}
	s := in.Streams[p.Stream]
	if p.PTS == avutil.NoTimestamp {
		p.PTS = s.next
	}
	if p.DTS == avutil.NoTimestamp {
		p.DTS = p.PTS
	}
	if p.Duration == 0 {
		p.Duration = s.usualDuration(len(p.Data), avutil.RoundDown)
	}
	s.next = p.PTS + p.Duration
	return nil
}

// SeekTo goes to a time, or to the nearest possible time before it.
//
// Parameters:
//   - microseconds: the time from the start of the file.
func (in *Input) SeekTo(microseconds int64) error {
	seeker, ok := in.demuxer.(Seeker)
	if !ok {
		return fmt.Errorf("seek in format %s: %w", in.Format.Name, avutil.ErrUnsupported)
	}
	for _, p := range in.ahead {
		p.Release()
	}
	in.ahead = nil
	s := in.Streams[0]
	next, err := seeker.SeekTo(avutil.RescaleTime(microseconds, avutil.Microseconds, s.TimeBase))
	if err == nil {
		s.next = next
	}
	return err
}

// Close closes the file.
func (in *Input) Close() error {
	for _, p := range in.ahead {
		p.Release()
	}
	in.ahead = nil
	if c, ok := in.demuxer.(io.Closer); ok {
		return errors.Join(c.Close(), in.Reader.resource.Close())
	}
	return in.Reader.resource.Close()
}
