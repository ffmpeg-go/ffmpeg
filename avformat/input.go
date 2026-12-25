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
	"fmt"
	"maps"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// Input is an open media file.
type Input struct {
	Format   *DemuxerDescriptor
	Reader   *Reader
	Streams  []*Stream
	Metadata avutil.Dict

	// Warn gets messages about problems that do not stop the operation. It is never nil.
	Warn func(message string)

	demuxer Demuxer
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
	resource, err := OpenResource(address, false)
	if err != nil {
		return nil, err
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
	in := &Input{Format: options.Format, Reader: NewReader(resource), Warn: options.Warn}
	if in.Warn == nil {
		in.Warn = func(string) {}
	}
	if in.Format == nil {
		if in.Format = in.findFormat(name); in.Format == nil {
			if err := in.Reader.Err(); err != nil {
				return nil, err
			}
			return nil, avutil.ErrInvalidData
		}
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
	in.demuxer = demuxer
	return in, nil
}

// findFormat finds the format from the start of the file. It uses more and more data until it is sure.
//
// Parameters:
//   - name: the name of the file.
func (in *Input) findFormat(name string) *DemuxerDescriptor {
	const most = 1 << 20
	for size := 2048; ; size *= 2 {
		start := in.Reader.Peek(size)
		d, score := probe(name, start)
		last := size >= most || len(start) < size
		if d != nil && (score > probeScoreRetry || last) || last {
			return d
		}
	}
}

// AddStream adds a stream to the input. Demuxers use it.
//
// Parameters:
//   - parameters: the format of the stream.
//   - timeBase: the unit of its times.
func (in *Input) AddStream(parameters avcodec.Parameters, timeBase avutil.Rational) *Stream {
	s := &Stream{Parameters: parameters, TimeBase: timeBase}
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
	p.PTS, p.Duration = avutil.NoTimestamp, 0
	if err := in.demuxer.ReadPacket(p); err != nil {
		return err
	}
	s := in.Streams[0]
	if p.PTS == avutil.NoTimestamp {
		p.PTS = s.next
	}
	if p.Duration == 0 {
		if s.Type == avcodec.Audio && s.SampleRate > 0 {
			p.Duration = avutil.RescaleTime(s.SamplesIn(len(p.Data)), avutil.Rational{Num: 1, Den: s.SampleRate}, s.TimeBase)
		} else if s.Type == avcodec.Video {
			p.Duration = 1
		}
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
	s := in.Streams[0]
	next, err := seeker.SeekTo(avutil.RescaleTime(microseconds, avutil.Microseconds, s.TimeBase))
	if err == nil {
		s.next = next
	}
	return err
}

// Close closes the file.
func (in *Input) Close() error { return in.Reader.resource.Close() }
