// Pictures of the VC-1 decoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/mpegpicture.c and libavcodec/vc1dec.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/intrax8"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// shown is a picture with the information that other pictures use. Refer to [layout] for the indexes.
type shown struct {
	frame     *avutil.Frame // Its size is that of all macroblocks.
	planes    [3]blocks.Plane
	hasFields bool // The two fields are separate pictures.

	vectors [2][]vector // The vectors of the luma blocks, to the previous and the next picture.
	isIntra []bool      // This is for each macroblock.

	time, duration int64
	isDiscarded    bool // The user does not want the picture.
}

// layout has the sizes of the tables. The tables for blocks have one more row above the picture, and one more column. The luma has
// four blocks in a macroblock, and each chroma plane has one. The tables for macroblocks have one more column.
type layout struct {
	width, height int // The size in pixels. It is zero if there are no tables.
	tableHeight   int // The number of rows of macroblocks. It is an even number, because the rows can be from two fields.
	blockStride   int // The distance between two rows of luma blocks.
}

// lumaCount returns the size of a table with the luma blocks.
func (l *layout) lumaCount() int { return l.blockStride * (2*l.tableHeight + 1) }

// blockIndex returns the index of a block in the tables.
//
// Parameters:
//   - x, y: the position of the macroblock.
//   - n: the index of the block in the macroblock.
func (d *decoder) blockIndex(x, y, n int) int {
	if n < 4 {
		return d.blockStride*(2*y+n>>1+1) + 1 + 2*x + n&1
	}
	return d.lumaCount() + d.mbStride*(y+1+(n-4)*(d.tableHeight+1)) + 1 + x
}

// resize removes all pictures and makes the tables for the size in the stream.
func (d *decoder) resize() error {
	d.removePictures()
	d.unused, d.width = nil, 0
	width, height := d.Stream.Width, d.Stream.Height
	if err := d.setSize(width, height); err != nil {
		return err
	}
	if d.profile == profileAdvanced && (width == 1 || height == 1) {
		return errSize
	}
	d.mbWidth, d.mbHeight = (width+15)>>4, (height+15)>>4
	d.mbStride = d.mbWidth + 1
	d.layout = layout{width: width, height: height, tableHeight: (d.mbHeight + 1) &^ 1, blockStride: 2*d.mbWidth + 1}
	for n := range d.blockStrides {
		d.blockStrides[n] = d.blockStride
		if n > 3 {
			d.blockStrides[n] = d.mbStride
		}
	}
	d.newPlanes()

	count := d.lumaCount() + 2*d.mbStride*(d.tableHeight+1)
	d.means, d.edges = make([]int16, count), make([]edgeValues, count)
	for i := range d.means {
		d.means[i] = 1024
	}
	d.isIntraBlock, d.isCodedBlock, d.hasFieldVector = make([]bool, count), make([]bool, count), make([]bool, count)
	for direction := range 2 {
		d.opposite[direction], d.nextOpposite[direction] = make([]bool, count), make([]bool, count)
		d.coefficients[direction] = make([]coefficients, d.mbWidth)
	}
	macroblocks := d.mbStride * d.tableHeight
	d.quantizers, d.information = make([]int8, macroblocks), make([]information, macroblocks)
	d.status.Skipped = make([]bool, d.mbWidth*d.mbHeight)
	d.x8 = intrax8.New(d.mbWidth, d.mbHeight)
	return nil
}

// newPicture returns a picture with the information of a packet. The tables are zero.
//
// Parameters:
//   - packet: the packet.
func (d *decoder) newPicture(packet *avcodec.Packet) (*shown, error) {
	f, err := d.NewBlockFrame(16*d.mbWidth, 16*d.tableHeight)
	if err != nil {
		return nil, err
	}
	var p *shown
	if last := len(d.unused) - 1; last >= 0 {
		p, d.unused = d.unused[last], d.unused[:last]
		clear(p.vectors[0])
		clear(p.vectors[1])
		clear(p.isIntra)
		p.hasFields = false
	} else {
		p = &shown{
			vectors: [2][]vector{make([]vector, d.lumaCount()), make([]vector, d.lumaCount())},
			isIntra: make([]bool, d.mbStride*d.tableHeight),
		}
	}
	p.frame, p.time, p.duration, p.isDiscarded = f, packet.PTS, packet.Duration, packet.Discard
	width, height := 16*d.mbWidth, 16*((d.height+15)>>4)
	if d.profile == profileAdvanced {
		width, height = d.width, d.height
	}
	for i := range p.planes {
		p.planes[i] = blocks.Plane{Pix: f.Data[i], Stride: f.Linesize[i], Width: width, Height: height}
		if i > 0 {
			p.planes[i].Width, p.planes[i].Height = width>>1, height>>1
		}
	}
	return p, nil
}

// newDummy returns a picture with one color that replaces an absent reference.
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
	if len(old.vectors[0]) == d.lumaCount() {
		d.unused = append(d.unused, old)
	}
}

// removePictures removes all pictures.
func (d *decoder) removePictures() {
	d.replace(&d.current, nil)
	d.replace(&d.previous, nil)
	d.replace(&d.next, nil)
}

// startPicture prepares the pictures for the type in the header.
func (d *decoder) startPicture() error {
	p, err := d.newPicture(&d.lastPacket)
	if err != nil {
		return err
	}
	if d.sprites != nil { // There is no repair for these pictures, thus parts of them can be absent.
		for _, plane := range p.planes {
			clear(plane.Pix)
		}
	}
	p.hasFields = d.coding == twoFields
	f := p.frame
	f.Picture, f.Key = d.kind, d.kind == avutil.PictureI
	if d.isBackward() {
		f.Picture = avutil.PictureB
	}
	f.Interlaced, f.TopFieldFirst = d.coding != progressive, d.isTopFirst
	f.ExtraFields = 2 * d.repeats
	if d.repeatsField {
		f.ExtraFields = 1
	}
	d.replace(&d.current, p)
	if !d.isBackward() {
		d.replace(&d.previous, d.next)
		d.replace(&d.next, p)
	}
	if d.previous == nil && d.kind != avutil.PictureI {
		if d.previous, err = d.newDummy(128); err != nil {
			return err
		}
	}
	if d.next == nil {
		if d.next, err = d.newDummy(0); err != nil {
			return err
		}
	}
	const rows = 40 // This is sufficient for the rows of the largest block in a field.
	if size := rows * p.planes[0].Stride; len(d.spare) < size {
		d.spare, d.buffer = make([]byte, size), make([]byte, size)
	}
	d.status.Start(d.mbWidth, d.mbHeight)
	return nil
}
