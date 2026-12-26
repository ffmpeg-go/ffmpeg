// Pictures that other pictures refer to
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegpicture.c in FFmpeg 9.1.

package mpegdec

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// kind has the properties of a macroblock.
type kind uint16

const (
	kindIntra  kind = 1 << iota
	kindSkip        // The macroblock is not in the stream.
	kindFour        // Each block of the luma has a vector.
	kindField       // Each field has a vector.
	kindDirect      // The vectors are from the subsequent picture.
	kindGlobal      // The motion is that of the complete picture.
	kindForward
	kindBackward
	kindInterlaced // The rows of a block are from one field.
	kindACPredicted
	kindPattern   // The header has a pattern of coded blocks.
	kindQuantizer // The header has a quantizer.
)

// has tells if a macroblock has one of some properties.
//
// Parameters:
//   - k: the properties.
func (m kind) has(k kind) bool { return m&k != 0 }

// vector is a motion vector in the tables of a picture.
type vector struct{ x, y int16 }

// point returns the vector for a calculation.
func (v vector) point() point { return point{int(v.x), int(v.y)} }

// point is a vector or a position.
type point struct{ x, y int }

// vector returns the vector for a table.
func (p point) vector() vector { return vector{int16(p.x), int16(p.y)} }

// add returns the sum of two vectors.
//
// Parameters:
//   - q: the other vector.
func (p point) add(q point) point { return point{p.x + q.x, p.y + q.y} }

// shown is a picture with the information about its macroblocks. The number of a macroblock is its position from the top left, row
// after row. Refer to [layout] for the numbers of the blocks.
type shown struct {
	frame  *avutil.Frame // Its size is that of all macroblocks.
	planes [3]blocks.Plane

	kinds      []kind
	quantizers []uint8
	vectors    [2][]vector // The vectors of the luma blocks, forward and backward.
	fields     [][2]uint8  // The fields to which the two vectors of a macroblock refer.
	skipped    []bool      // For MPEG-4, the macroblocks for which a B-picture between the references has no data.

	// The distances between the references, and from the previous one to the B-picture.
	distance, position int

	time, duration int64
	isDiscarded    bool // The user does not want the picture.
}

// layout has the size of the picture, and the sizes of the tables for the prediction. These tables have one more row above the
// picture, and one more column. The luma has four blocks in a macroblock, and each chroma plane has one.
type layout struct {
	width, height     int // The size in pixels.
	mbWidth, mbHeight int
	blockStride       int // The distance between two rows of luma blocks.
	mbStride          int // The distance between two rows of chroma blocks.
}

// newLayout returns the layout for a size.
//
// Parameters:
//   - width, height: the size in pixels.
func newLayout(width, height int) layout {
	w, h := (width+15)/16, (height+15)/16
	return layout{width: width, height: height, mbWidth: w, mbHeight: h, blockStride: 2*w + 1, mbStride: w + 1}
}

// lumaCount returns the size of a table with the luma blocks.
func (l *layout) lumaCount() int { return l.blockStride * (2*l.mbHeight + 1) }

// blockCount returns the size of a table with all blocks.
func (l *layout) blockCount() int { return l.lumaCount() + 2*l.mbStride*(l.mbHeight+1) }

// blockAt returns the index of a block in the tables.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - n: the number of the block. The numbers 4 and 5 are the chroma.
func (l *layout) blockAt(x, y, n int) int {
	if n < 4 {
		return l.blockStride*(2*y+n>>1+1) + 1 + 2*x + n&1
	}
	return l.lumaCount() + l.mbStride*(y+1+(n-4)*(l.mbHeight+1)) + 1 + x
}

// newPicture returns a picture with the information of a packet. The kinds and the vectors are zero.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) newPicture(packet *avcodec.Packet) (*shown, error) {
	f, err := d.NewBlockFrame(16*d.mbWidth, 16*d.mbHeight)
	if err != nil {
		return nil, err
	}
	var p *shown
	if last := len(d.unused) - 1; last >= 0 {
		p, d.unused = d.unused[last], d.unused[:last]
		clear(p.kinds)
		clear(p.quantizers)
		clear(p.vectors[0])
		clear(p.vectors[1])
		clear(p.fields)
		clear(p.skipped)
	} else {
		count := d.mbWidth * d.mbHeight
		p = &shown{
			kinds: make([]kind, count), quantizers: make([]uint8, count), fields: make([][2]uint8, count), skipped: make([]bool, count),
			vectors: [2][]vector{make([]vector, d.lumaCount()), make([]vector, d.lumaCount())},
		}
	}
	p.frame, p.time, p.duration, p.isDiscarded = f, packet.PTS, packet.Duration, packet.Discard
	format := f.PixelFormat.Descriptor()
	for i := range p.planes {
		p.planes[i] = blocks.Plane{Pix: f.Data[i], Stride: f.Linesize[i], Width: f.Width, Height: f.Height}
		if i > 0 {
			p.planes[i].Width, p.planes[i].Height = f.Width>>format.ChromaShiftX, f.Height>>format.ChromaShiftY
		}
	}
	return p, nil
}

// newDummy returns a gray picture that replaces an absent reference. It has the time of the last packet, because the decoder can
// also show it.
//
// Parameters:
//   - luma: the value of the luma.
func (d *decoder) newDummy(luma byte) (*shown, error) {
	p, err := d.newPicture(&d.lastPacket)
	if err != nil {
		return nil, err
	}
	for i, value := range [...]byte{luma, 128, 128} {
		pix := p.planes[i].Pix
		for j := range pix {
			pix[j] = value
		}
	}
	return p, nil
}

// replace changes one of the pictures of the decoder. If the decoder does not use the old one any more, the memory is free.
//
// Parameters:
//   - place: the variable with the picture.
//   - p: the new picture, or nil.
func (d *decoder) replace(place **shown, p *shown) {
	old := *place
	*place = p
	if old == nil || old == d.current || old == d.previous || old == d.next {
		return
	}
	old.frame.Release()
	old.frame = nil
	if len(old.kinds) == d.mbWidth*d.mbHeight {
		d.unused = append(d.unused, old)
	}
}

// removePictures removes all pictures.
func (d *decoder) removePictures() {
	d.replace(&d.current, nil)
	d.replace(&d.previous, nil)
	d.replace(&d.next, nil)
}
