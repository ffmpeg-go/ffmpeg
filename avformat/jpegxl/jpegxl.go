// The demuxer for animated JPEG XL files
// Copyright (c) 2023 Leo Izen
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

// Ported to Go from libavformat/jpegxl_anim_dec.c in FFmpeg 9.1.

// Package jpegxl reads animated JPEG XL files.
package jpegxl

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	header "github.com/avsuite-go/ffmpeg/internal/jpegxl"
)

func init() {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor:   avformat.Descriptor{Name: "jpegxl_anim", LongName: "Animated JPEG XL"},
		GenericIndex: true, NoTimestamps: true, Probe: probe, Open: open,
	})
}

// probe implements the function Probe of the descriptor.
//
// Parameters:
//   - start: the start of the file.
func probe(start []byte) int {
	const most = 4096 // The largest number of bytes of the header in a container.
	n, level := len(header.Container), header.Level5
	if len(start) >= n && string(start[:n]) == header.Container {
		collector := header.Collector{Most: most}
		if _, err := collector.Collect(start); err != nil {
			return 0
		}
		start, level = collector.Stream, header.Level10
	} else if len(start) < 2 || string(start[:2]) != header.Codestream {
		return 0
	}
	if h, err := header.Parse(start, level); err != nil || !h.Animated {
		return 0
	}
	return avformat.ProbeScoreMax
}

// demuxer reads the full file in one packet, because the decoder needs it.
type demuxer struct {
	in    *avformat.Input
	start []byte // The bytes that open read. They belong to the first packet.
}

// open implements the function Open of the descriptor.
//
// Parameters:
//   - in: the input.
func open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	const headerSize, blockSize, boxSize = 256, 4096, 12
	r := in.Reader
	d := &demuxer{in: in}
	var stream []byte
	if string(r.Peek(2)) == header.Codestream {
		d.start = append(d.start, r.Next(headerSize)...)
		stream = d.start
	} else if string(r.Peek(len(header.Container))) == header.Container {
		r.Skip(boxSize)
		d.start = append(d.start, header.Container+"\r\n\x87\n"...) // As in FFmpeg, the first box is always correct.
		collector := header.Collector{Most: headerSize}
		for len(collector.Stream) < headerSize {
			block := r.Next(blockSize)
			d.start = append(d.start, block...)
			collector.Collect(block)
			if len(block) < blockSize {
				break
			}
		}
		stream = collector.Stream
	}
	h, err := header.Parse(stream, header.NoTests)
	if err != nil || !h.Animated {
		return nil, avutil.ErrInvalidData
	}
	s := in.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: "jpegxl_anim"}, avutil.Rational{Num: 1, Den: 90000})
	s.SetTimeBase(1, int64(h.TimeBase.Num), int64(h.TimeBase.Den))
	s.Parsing = avformat.ParseFull
	return d, nil
}

// ReadPacket implements [avformat.Demuxer].
func (d *demuxer) ReadPacket(p *avcodec.Packet) error {
	r := d.in.Reader
	size := r.Size()
	if size < 0 || size > math.MaxInt32 {
		return avutil.ErrInvalidData
	}
	position := r.Tell() - int64(len(d.start))
	left := int(size) - len(d.start)
	if d.start != nil {
		p.SetBuffer(nil, d.start)
		d.start = nil
	}
	p.Position = position
	if left == 0 {
		if r.EOF() {
			// As in FFmpeg, a small file in a container has no packet, because open reached its end.
			return io.EOF
		}
		return nil
	}
	return r.AppendPacket(p, left)
}
