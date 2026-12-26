// QuickTime RPZA Video Decoder
// Copyright (C) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/rpza.c in FFmpeg 9.1.

package quicktime

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// video decodes QuickTime Video, in which each block has 1, 4 or 16 colors with 15 bits.
type video struct{ picture.Kept }

// The kinds of an instruction. If its high bit is zero, the instruction is the first part of a color.
const (
	skipBlocks  = 0x80
	fillBlocks  = 0xA0
	paintBlocks = 0xC0
)

// ReadPicture implements [picture.Reader].
func (v *video) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		headerSize = 4
		most       = 32 // The largest number of blocks for one instruction.
	)
	r := bitio.NewBytes(packet.Data)
	r.Skip(headerSize)
	at := newCursor(v.Stream.Width, v.Stream.Height)
	if at.left/most > r.Left() {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := v.Previous()
	if err != nil {
		return nil, err
	}
	if err := readVideo(avutil.View[uint16](f.Data[0]), f.Linesize[0]/2, at, &r); err != nil {
		return nil, err
	}
	return v.Show()
}

// readVideo changes a picture.
//
// Parameters:
//   - pixels: the picture.
//   - stride: the number of pixels in a row of the memory.
//   - at: the position of the first block.
//   - r: the instructions.
func readVideo(pixels []uint16, stride int, at cursor, r *bitio.Bytes) error {
	const smallestSize = 30 // The size of the colors of a block with 16 colors, without the first color.
	at.stride = stride
	var block picture.Block[uint16]
	for r.Left() > 0 {
		code := r.Byte()
		count := min(int(code&0x1F)+1, at.left)
		var first uint16
		if code&0x80 == 0 {
			first = uint16(code)<<8 | uint16(r.Byte())
			if r.PeekByte()&0x80 == 0 {
				if r.Left() < smallestSize || at.left == 0 {
					return picture.Invalid("block with 16 colors")
				}
				block[0] = first
				for i := range block[1:] {
					block[i+1] = r.Big16()
				}
				block.Put(pixels[at.at():], stride)
				at.skip(1)
				continue
			}
			code, count = paintBlocks, min(1, at.left)
		} else if code&0x60 != 0 {
			first = r.Big16()
		}
		switch code & 0xE0 {
		case skipBlocks:
			at.skip(count)
		case fillBlocks:
			block.Fill(first)
			for range count {
				block.Put(pixels[at.at():], stride)
				at.skip(1)
			}
		case paintBlocks:
			last := r.Big16()
			if r.Left() < 4*count {
				return picture.Invalid("size of the packet")
			}
			colors := [4]uint16{last, mix(first, last), mix(last, first), first}
			for range count {
				indexes := r.Big32()
				for i := range block {
					block[i] = colors[indexes>>(30-2*i)&3]
				}
				block.Put(pixels[at.at():], stride)
				at.skip(1)
			}
		default:
			return picture.Invalid("instruction")
		}
	}
	return nil
}

// mix returns a color between two colors that have five bits for each component.
//
// Parameters:
//   - far, near: the colors. Approximately two thirds of the result comes from near.
func mix(far, near uint16) uint16 {
	const mask = 0x1F
	var color uint16
	for shift := 0; shift < 15; shift += 5 {
		color |= (11*(far>>shift&mask) + 21*(near>>shift&mask)) >> 5 << shift
	}
	return color
}
