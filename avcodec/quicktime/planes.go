// QuickTime Planar RGB (8BPS) Video Decoder
// Copyright (C) 2003 Roberto Togni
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

// Ported to Go from libavcodec/8bps.c in FFmpeg 9.1.

package quicktime

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// planes decodes Planar RGB, in which each color has its own plane, and each row has its own compression.
type planes struct {
	picture.Base
	order   []int // The plane in the frame for each plane in the packet.
	palette [256]uint32
}

// openPlanes makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openPlanes(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	p := &planes{Base: picture.NewBase(stream)}
	switch stream.BitsPerCodedSample {
	case 8:
		p.Stream.PixelFormat, p.order = avutil.PixelFormatPAL8, []int{0}
	case 24:
		p.Stream.PixelFormat, p.order = avutil.PixelFormatGBRP, []int{2, 0, 1}
	case 32:
		p.Stream.PixelFormat, p.order = avutil.PixelFormatGBRAP, []int{2, 0, 1, 3}
	default:
		return nil, picture.Invalid("number of bits")
	}
	return p, nil
}

// ReadPicture implements [picture.Reader].
func (p *planes) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	width, height := p.Stream.Width, p.Stream.Height
	sizes := 2 * len(p.order) * height // Each row has a size with two bytes.
	if len(packet.Data) < sizes+sizes*((width+128)/129) {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := p.NewFrame()
	if err != nil {
		return nil, err
	}
	lengths, r := bitio.NewBytes(packet.Data[:sizes]), bitio.NewBytes(packet.Data[sizes:])
	for _, plane := range p.order {
		for y := range height {
			if !readRow(picture.Row(f, plane, y), uint32(lengths.Big16()), &r) {
				f.Release()
				return nil, picture.Invalid("size of a row")
			}
		}
	}
	if len(p.order) == 1 {
		picture.UpdatePalette(&p.palette, packet)
		copy(picture.Palette(f), p.palette[:])
	}
	return f, nil
}

// readRow decodes one row of a plane. The result is false if the packet ends before the row.
//
// Parameters:
//   - row: the pixels. A run that does not fit is the end of the row.
//   - left: the number of bytes in the row.
//   - r: the data.
func readRow(row []byte, left uint32, r *bitio.Bytes) bool {
	for left > 0 {
		if r.Left() <= 1 {
			return false
		}
		size := int(r.Byte())
		if size < 128 {
			size++
			left -= uint32(size) + 1 // If the size is not correct, the number becomes very large, as in FFmpeg.
			if len(row) < size {
				break
			}
			if r.Left() < size {
				return false
			}
			r.Read(row[:size])
		} else {
			size = 257 - size
			if len(row) < size {
				break
			}
			value := r.Byte()
			for i := range row[:size] {
				row[i] = value
			}
			left -= 2
		}
		row = row[size:]
	}
	return true
}
