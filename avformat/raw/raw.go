// RAW demuxers
// Copyright (c) 2001 Fabrice Bellard
// Copyright (c) 2005 Alex Beregszaszi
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

// Ported to Go from libavformat/rawdec.c in FFmpeg 9.1.

// Package raw contains the common part of the demuxers for files that contain only the packets of one codec.
package raw

import (
	"io"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// Options lists the options that [New] reads.
var Options = []string{"raw_packet_size"}

// Demuxer reads a file in blocks. The parser of the codec finds the packets in these blocks.
type Demuxer struct {
	in     *avformat.Input
	stream *avformat.Stream
	parser *avcodec.Parser

	block    []byte
	rest     []byte // The part of the block that the parser did not examine.
	position int64  // The position of the block in the file, or -1 if the parser knows it.
	ended    bool
	ahead    *avcodec.Packet // The first packet, which the demuxer reads to know the format of the stream.
}

// New makes a demuxer. The reader of the input must be at the first packet.
//
// Parameters:
//   - in: the input.
//   - stream: the stream. The parser corrects its format.
//   - options: the private options.
func New(in *avformat.Input, stream *avformat.Stream, options *avutil.Options) (*Demuxer, error) {
	d := &Demuxer{in: in, stream: stream, parser: avcodec.NewParser(stream.ID)}
	d.block = make([]byte, options.Int("raw_packet_size", 1024, 1, math.MaxInt32))
	d.parser.CodecTimes = true
	first := new(avcodec.Packet)
	if err := d.read(first); err != nil && err != io.EOF {
		return nil, err
	} else if err == nil {
		d.ahead = first
	}
	return d, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *Demuxer) ReadPacket(p *avcodec.Packet) error {
	if d.ahead != nil {
		number := p.Stream
		*p, d.ahead = *d.ahead, nil
		p.Stream = number
		return nil
	}
	return d.read(p)
}

// read reads the next packet.
//
// Parameters:
//   - p: the packet.
func (d *Demuxer) read(p *avcodec.Packet) error {
	for {
		if len(d.rest) == 0 && !d.ended {
			d.position = d.in.Reader.Tell()
			d.rest = d.block[:d.in.Reader.Read(d.block)]
			d.ended = len(d.rest) == 0
		}
		frame, used := d.parser.Parse(&d.stream.Parameters, d.rest, avutil.NoTimestamp, avutil.NoTimestamp, d.position)
		d.rest, d.position = d.rest[used:], -1
		if len(frame) > 0 {
			d.fill(p, frame)
			return nil
		}
		if d.ended {
			if err := d.in.Reader.Err(); err != nil {
				return err
			}
			return io.EOF
		}
	}
}

// fill makes a packet from a frame.
//
// Parameters:
//   - p: the packet.
//   - frame: the data of the frame. The packet gets a copy.
func (d *Demuxer) fill(p *avcodec.Packet, frame []byte) {
	p.Allocate(len(frame))
	copy(p.Data, frame)
	p.PTS, p.DTS, p.Position = d.parser.PTS, d.parser.DTS, d.parser.Position
	if p.DTS == avutil.NoTimestamp {
		p.DTS = p.PTS
	}
	p.Key = d.parser.Key != avcodec.KeyNo
	if rate := d.stream.SampleRate; rate > 0 {
		p.Duration = avutil.Rescale(int64(d.parser.Duration)*int64(d.stream.TimeBase.Den), 1,
			int64(d.stream.TimeBase.Num)*int64(rate), avutil.RoundDown)
	}
}
