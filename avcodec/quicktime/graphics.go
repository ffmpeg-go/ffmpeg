// QuickTime Graphics (SMC) Video Decoder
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

// Ported to Go from libavcodec/smc.c in FFmpeg 9.1.

package quicktime

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// graphics decodes QuickTime Graphics, in which each block has 1, 2, 4, 8 or 16 colors of a palette.
type graphics struct {
	picture.Kept
	palette [256]uint32
	// The last groups of 2, 4 and 8 colors. An instruction can use an old group again.
	pairs, quads, octets [256][8]byte
}

// ReadPicture implements [picture.Reader].
func (g *graphics) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	const (
		headerSize = 4
		most       = 1024 // The largest number of blocks for one byte.
	)
	at := newCursor(g.Stream.Width, g.Stream.Height)
	if at.left/most > len(packet.Data) {
		return nil, picture.Invalid("size of the packet")
	}
	f, err := g.Previous()
	if err != nil {
		return nil, err
	}
	picture.UpdatePalette(&g.palette, packet)
	copy(picture.Palette(f), g.palette[:])
	r := bitio.NewBytes(packet.Data)
	r.Skip(headerSize)
	at.stride = f.Linesize[0]
	if err := g.read(f.Data[0], at, &r); err != nil {
		return nil, err
	}
	return g.Show()
}

// read changes a picture.
//
// Parameters:
//   - pixels: the picture.
//   - at: the position of the first block.
//   - r: the instructions.
func (g *graphics) read(pixels []byte, at cursor, r *bitio.Bytes) error {
	var (
		block                picture.Block[byte]
		pairs, quads, octets byte // The indexes for the next new groups.
	)
	for at.left > 0 {
		if r.Left() < 1 {
			return picture.Invalid("size of the packet")
		}
		code := r.Byte()
		count := int(code&15) + 1
		if code < 0x80 && code&0x10 != 0 {
			count = int(r.Byte()) + 1
		}
		var colors *[8]byte
		var paint func()
		switch code >> 5 {
		case 0:
			paint = func() {}
		case 1, 2: // The instruction copies the previous block, or the two previous blocks.
			size := int(code >> 5)
			count *= size
			if at.row == 0 && at.column < size*picture.BlockSize {
				return picture.Invalid("block to repeat")
			}
			from := previous(&at, size)
			turn := 0
			paint = func() {
				copyBlock(pixels, at.at(), from[turn], at.stride)
				turn = (turn + 1) % size
			}
		case 3:
			block.Fill(r.Byte())
			paint = func() { block.Put(pixels[at.at():], at.stride) }
		case 4:
			colors = group(&g.pairs, &pairs, code, r, 2)
			paint = func() {
				flags := r.Big16()
				for i := range block {
					block[i] = colors[flags>>(15-i)&1]
				}
				block.Put(pixels[at.at():], at.stride)
			}
		case 5:
			colors = group(&g.quads, &quads, code, r, 4)
			paint = func() {
				flags := r.Big32()
				for i := range block {
					block[i] = colors[flags>>(30-2*i)&3]
				}
				block.Put(pixels[at.at():], at.stride)
			}
		case 6:
			colors = group(&g.octets, &octets, code, r, 8)
			paint = func() {
				flags := readOctets(r)
				for i := range block {
					block[i] = colors[flags>>(45-3*i)&7]
				}
				block.Put(pixels[at.at():], at.stride)
			}
		case 7:
			paint = func() {
				clear(block[r.Read(block[:]):])
				block.Put(pixels[at.at():], at.stride)
			}
		}
		for range min(count, at.left) {
			paint()
			at.skip(1)
			count--
		}
		if count > 0 {
			return picture.Invalid("number of blocks")
		}
	}
	return nil
}

// group returns the colors for some blocks.
//
// Parameters:
//   - table: the last groups.
//   - next: the index for a new group.
//   - code: the instruction. It tells if the group is new.
//   - r: the colors of the group, or the index of an old group.
//   - size: the number of colors.
func group(table *[256][8]byte, next *byte, code byte, r *bitio.Bytes, size int) *[8]byte {
	if code&0x10 != 0 {
		return &table[r.Byte()]
	}
	colors := &table[*next]
	*next++
	for i := range colors[:size] {
		colors[i] = r.Byte()
	}
	return colors
}

// readOctets reads 16 indexes with three bits. In the data, the fourth part of each group of 16 bits is not in its position.
//
// Parameters:
//   - r: the data.
func readOctets(r *bitio.Bytes) uint64 {
	a, b, c := uint64(r.Big16()), uint64(r.Big16()), uint64(r.Big16())
	return a>>4<<36 | b>>4<<24 | c>>4<<12 | a&15<<8 | b&15<<4 | c&15
}

// previous returns the indexes of the blocks that an instruction repeats. If these blocks are in the previous row, FFmpeg
// uses the size of the picture and not the size of the memory. The result agrees with FFmpeg.
//
// Parameters:
//   - at: the current position.
//   - size: the number of blocks: 1 or 2.
func previous(at *cursor, size int) [2]int {
	const width = picture.BlockSize
	above := at.row - at.width*width
	switch {
	case at.column >= size*width:
		return [2]int{at.at() - size*width, at.at() - width}
	case at.column > 0:
		return [2]int{above + at.stride - width, at.at() - width}
	}
	return [2]int{above + at.width - size*width, above + at.stride - width}
}

// copyBlock copies a block of the same picture.
//
// Parameters:
//   - pixels: the picture.
//   - to, from: the indexes of the first pixels.
//   - stride: the number of pixels in a row of the memory.
func copyBlock(pixels []byte, to, from, stride int) {
	for range picture.BlockSize {
		copy(pixels[to:][:picture.BlockSize], pixels[from:])
		to, from = to+stride, from+stride
	}
}
