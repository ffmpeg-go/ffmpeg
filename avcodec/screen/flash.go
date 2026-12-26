// Flash Screen Video decoder
// Copyright (C) 2004 Alex Beregszaszi
// Copyright (C) 2006 Benjamin Larsson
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

// Ported to Go from libavcodec/flashsv.c in FFmpeg 9.1.

package screen

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/inflate"
)

// flash decodes the two versions of Flash Screen Video. A picture has blocks, and a packet replaces some of them.
type flash struct {
	unpacker
	second                  bool // The stream has the second version.
	blockWidth, blockHeight int
	data                    []byte // The pixels of a block.

	// These fields are only for the second version.
	key    []byte   // The pixels of the last independent picture.
	blocks [][]byte // The compressed blocks of the last independent picture.
}

// openFlash makes the decoder of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func openFlash(stream *avcodec.Parameters, _ *avutil.Options) (picture.Reader, error) {
	u, err := newUnpacker(stream, nil)
	u.Stream.PixelFormat, u.pixelSize = avutil.PixelFormatBGR24, 3
	return &flash{unpacker: u, second: stream.ID == "flashsv2"}, err
}

// flashBlock is a block of a picture.
type flashBlock struct {
	index                int
	x, y, width, height  int
	hasColors, usesFirst bool // The block uses the palette. The compression continues after the block of the independent picture.
}

// ReadPicture implements [picture.Reader].
func (d *flash) ReadPicture(packet *avcodec.Packet) (*avutil.Frame, error) {
	r := bitio.NewReader(packet.Data)
	if err := d.readHeader(&r); err != nil {
		return nil, err
	}
	isKey := d.second && packet.Key
	width, height := d.Stream.Width, d.Stream.Height
	columns, rows := (width+d.blockWidth-1)/d.blockWidth, (height+d.blockHeight-1)/d.blockHeight
	if isKey || d.second && d.blocks == nil {
		d.blocks = make([][]byte, columns*rows)
	}
	f, err := d.Previous()
	if err != nil {
		return nil, err
	}
	for i := range columns * rows {
		x, y := i%columns*d.blockWidth, i/columns*d.blockHeight
		b := flashBlock{index: i, x: x, y: y, width: min(d.blockWidth, width-x), height: min(d.blockHeight, height-y)}
		size := int(r.Bits(16))
		if 8*size > r.Left() {
			d.Close()
			return nil, picture.Invalid("size of a block")
		}
		if size == 0 {
			continue // The block does not change.
		}
		if d.second {
			if size, err = d.readBlockHeader(&r, f, &b, size); err != nil {
				return nil, err
			}
			if size == 0 {
				continue
			}
		}
		start := r.Position() / 8
		src := packet.Data[min(start, len(packet.Data)):min(start+size, len(packet.Data))]
		d.readBlock(f, b, src)
		if isKey && size > 0 {
			d.blocks[i] = slices.Clone(src)
		}
		r.Skip(8 * size)
	}
	if isKey {
		d.key = append(d.key[:0], f.Data[0]...)
	}
	return d.Show()
}

// readHeader reads the start of a packet.
//
// Parameters:
//   - r: the packet.
func (d *flash) readHeader(r *bitio.Reader) error {
	if r.Left() < 32 {
		return picture.Invalid("size of the packet")
	}
	blockWidth := 16 * (int(r.Bits(4)) + 1)
	width := int(r.Bits(12))
	blockHeight := 16 * (int(r.Bits(4)) + 1)
	height := int(r.Bits(12))
	if blockWidth != d.blockWidth || blockHeight != d.blockHeight {
		d.blocks = nil
		d.blockWidth, d.blockHeight = blockWidth, blockHeight
	}
	if d.second {
		r.Skip(6)
		if r.Bits(2) != 0 {
			return picture.Unsupported("picture inside a picture, or new palette")
		}
	}
	if width/blockWidth*(height/blockHeight)*16 > r.Left() {
		return picture.Invalid("size of the packet")
	}
	d.data = slices.Grow(d.data[:0], 3*blockWidth*blockHeight)[:3*blockWidth*blockHeight]
	if d.Stream.Width == 0 && d.Stream.Height == 0 {
		if err := d.SetSize(width, height); err != nil {
			return err
		}
	}
	if d.Stream.Width != width || d.Stream.Height != height {
		return picture.Invalid("size of the picture")
	}
	return nil
}

// readBlockHeader reads the properties of a block of the second version. If the block has only some rows, the function also
// copies the block from the last independent picture.
//
// Parameters:
//   - r: the packet.
//   - f: the picture.
//   - b: the block, which the function changes.
//   - size: the size of the block in the packet.
//
// The result is the size of the remaining part.
func (d *flash) readBlockHeader(r *bitio.Reader, f *avutil.Frame, b *flashBlock, size int) (int, error) {
	r.Skip(3)
	depth := r.Bits(2)
	isPart, usesOther := r.Flag(), r.Flag()
	b.usesFirst = r.Flag()
	b.hasColors = depth != 0
	if depth != 0 && depth != 2 {
		return 0, picture.Invalid("number of colors")
	}
	complete := *b
	if isPart {
		if size < 3 || d.key == nil {
			return 0, picture.Invalid("part of a block")
		}
		first, count := int(r.Bits(8)), int(r.Bits(8))
		if first+count > b.height {
			return 0, picture.Invalid("size of a part")
		}
		b.y, b.height = b.y+first, count
		size -= 2
	}
	if usesOther {
		return 0, picture.Unsupported("compression that continues after another block")
	}
	if isPart {
		for i := range complete.height {
			at := (f.Height-1-complete.y-i)*f.Linesize[0] + b.x*3
			copy(f.Data[0][at:][:b.width*3], d.key[at:])
		}
	}
	return size - 1, nil
}

// readBlock changes the pixels of a block. A block with an error does not change.
//
// Parameters:
//   - f: the picture.
//   - b: the block.
//   - src: the compressed pixels.
func (d *flash) readBlock(f *avutil.Frame, b flashBlock, src []byte) {
	n := 0
	if b.usesFirst {
		if d.blocks[b.index] == nil {
			return
		}
		d.stream.Reset(inflate.Zlib)
		n, _, err := d.stream.Continue(d.data, d.blocks[b.index])
		if err != nil {
			return
		}
		d.stream.Prime(d.data[:n])
	} else {
		d.stream.Reset(inflate.Zlib)
	}
	n, _, _ = d.stream.Decode(d.data, src)
	pixels := d.data[:n]
	if b.hasColors {
		readColors(f, b, pixels)
		return
	}
	size := b.width * 3
	if n < size*b.height {
		return
	}
	for y := range b.height {
		copy(flippedRow(f, b.x*3, b.y+y, size), pixels[y*size:])
	}
}

// readColors reads pixels that have 15 bits, or the index of a color with 7 bits.
//
// Parameters:
//   - f: the picture.
//   - b: the block.
//   - src: the pixels. The block changes until the end of this data.
func readColors(f *avutil.Frame, b flashBlock, src []byte) {
	// extend makes a value with eight bits from a value with five bits.
	extend := func(v byte) byte { return v<<3 | v>>2 }
	for y := range b.height {
		row := flippedRow(f, b.x*3, b.y+y, b.width*3)
		for ; len(row) > 0; row = row[3:] {
			switch {
			case len(src) == 0:
				return
			case src[0]&0x80 == 0:
				color := flashPalette[src[0]]
				row[0], row[1], row[2] = byte(color), byte(color>>8), byte(color>>16)
				src = src[1:]
			case len(src) == 1:
				return
			default:
				color := uint16(src[0])<<8 | uint16(src[1])
				row[0], row[1], row[2] = extend(byte(color&31)), extend(byte(color>>5&31)), extend(byte(color>>10&31))
				src = src[2:]
			}
		}
	}
}

// flashPalette has the usual colors of the second version, with the blue value in the low bits.
var flashPalette = [128]uint32{
	0x000000, 0x333333, 0x666666, 0x999999, 0xCCCCCC, 0xFFFFFF,
	0x330000, 0x660000, 0x990000, 0xCC0000, 0xFF0000, 0x003300,
	0x006600, 0x009900, 0x00CC00, 0x00FF00, 0x000033, 0x000066,
	0x000099, 0x0000CC, 0x0000FF, 0x333300, 0x666600, 0x999900,
	0xCCCC00, 0xFFFF00, 0x003333, 0x006666, 0x009999, 0x00CCCC,
	0x00FFFF, 0x330033, 0x660066, 0x990099, 0xCC00CC, 0xFF00FF,
	0xFFFF33, 0xFFFF66, 0xFFFF99, 0xFFFFCC, 0xFF33FF, 0xFF66FF,
	0xFF99FF, 0xFFCCFF, 0x33FFFF, 0x66FFFF, 0x99FFFF, 0xCCFFFF,
	0xCCCC33, 0xCCCC66, 0xCCCC99, 0xCCCCFF, 0xCC33CC, 0xCC66CC,
	0xCC99CC, 0xCCFFCC, 0x33CCCC, 0x66CCCC, 0x99CCCC, 0xFFCCCC,
	0x999933, 0x999966, 0x9999CC, 0x9999FF, 0x993399, 0x996699,
	0x99CC99, 0x99FF99, 0x339999, 0x669999, 0xCC9999, 0xFF9999,
	0x666633, 0x666699, 0x6666CC, 0x6666FF, 0x663366, 0x669966,
	0x66CC66, 0x66FF66, 0x336666, 0x996666, 0xCC6666, 0xFF6666,
	0x333366, 0x333399, 0x3333CC, 0x3333FF, 0x336633, 0x339933,
	0x33CC33, 0x33FF33, 0x663333, 0x993333, 0xCC3333, 0xFF3333,
	0x003366, 0x336600, 0x660033, 0x006633, 0x330066, 0x663300,
	0x336699, 0x669933, 0x993366, 0x339966, 0x663399, 0x996633,
	0x6699CC, 0x99CC66, 0xCC6699, 0x66CC99, 0x9966CC, 0xCC9966,
	0x99CCFF, 0xCCFF99, 0xFF99CC, 0x99FFCC, 0xCC99FF, 0xFFCC99,
	0x111111, 0x222222, 0x444444, 0x555555, 0xAAAAAA, 0xBBBBBB,
	0xDDDDDD, 0xEEEEEE,
}
