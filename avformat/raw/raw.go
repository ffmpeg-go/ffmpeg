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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Options lists the options that [New] reads.
var Options = []string{"raw_packet_size"}

// Demuxer reads a file in blocks. The parser of the codec finds the packets in these blocks.
type Demuxer struct {
	in        *avformat.Input
	blockSize int
	origin    int64 // The position from which FFmpeg reads parts of partSize bytes.
	next      int64 // The position after the last packet.
}

// partSize is the number of bytes that FFmpeg reads at a time. A packet does not continue in the subsequent part. This is important for codecs
// without a parser, because they get the packets as they are.
const partSize = 32768

// New makes a demuxer. The reader of the input must be at the first packet.
//
// Parameters:
//   - in: the input.
//   - stream: the stream. The function selects the parser for it.
//   - options: the private options.
func New(in *avformat.Input, stream *avformat.Stream, options *avutil.Options) *Demuxer {
	stream.Parsing = avformat.ParseRaw
	return &Demuxer{in: in, blockSize: options.Int("raw_packet_size", 1024, 1, math.MaxInt32)}
}

// ReadPacket implements [avformat.Demuxer].
func (d *Demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	p.Position = r.Tell()
	if p.Position != d.next && d.next != 0 {
		d.origin = p.Position // The program went to a different position.
	}
	size := int(min(int64(d.blockSize), partSize-(p.Position-d.origin)%partSize))
	if r.Seekable() {
		size = len(r.Peek(size))
	} else {
		size = min(size, r.Available()) // Do not wait for a full block, because the data can come from a live stream.
	}
	d.next = p.Position + int64(size)
	if size == 0 {
		r.Next(1) // Record the end of the input. A demuxer that repeats the file examines it.
		if err := r.Err(); err != nil {
			return err
		}
		return io.EOF
	}
	return r.ReadPacket(p, size)
}
