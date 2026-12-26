// Planes of bits for VC-1
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1.c in FFmpeg 9.1.

package vc1

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// plane has one bit for each macroblock of a picture.
type plane struct {
	bits  []uint8
	isRaw bool // The bits are not in the header of the picture, but in the data of the macroblocks.
}

// at reads or finds the bit of a macroblock.
//
// Parameters:
//   - r: the bitstream at the macroblock.
//   - position: the index of the macroblock.
func (p *plane) at(r *bitio.Reader, position int) bool {
	if p.isRaw {
		return r.Flag()
	}
	return p.bits[position] != 0
}

// These are the methods that compress a [plane].
const (
	planeRaw = iota
	planePairs
	planePairDifferences
	planeSixes
	planeSixDifferences
	planeRows
	planeColumns
)

// planeReader reads a [plane] from the header of a picture.
type planeReader struct {
	r                     *bitio.Reader
	codes                 *codeTables
	width, height, stride int
}

// read reads a plane. It returns false if the data is damaged.
//
// Parameters:
//   - p: gets the bits.
func (d *planeReader) read(p *plane) bool {
	r, width, height, stride := d.r, d.width, d.height, d.stride
	invert := uint8(r.Bit())
	mode := r.VLC(d.codes.planeMode)
	p.isRaw = mode == planeRaw
	switch mode {
	case planeRaw:
		return true
	case planePairs, planePairDifferences:
		d.readPairs(p.bits)
	case planeSixes, planeSixDifferences:
		if !d.readSixes(p.bits) {
			return false
		}
	case planeRows:
		d.readRows(p.bits, width, height)
	case planeColumns:
		d.readColumns(p.bits, width)
	}
	if mode != planePairDifferences && mode != planeSixDifferences {
		if invert != 0 {
			for i := range p.bits[:height*stride] {
				p.bits[i] ^= 1
			}
		}
		return true
	}
	// Each bit is the difference to an adjacent bit. The inverted value is the prediction if the adjacent bits are different.
	for y := range height {
		row := p.bits[y*stride:][:width]
		for x := range row {
			prediction := invert
			switch {
			case x == 0 && y > 0:
				prediction = p.bits[(y-1)*stride]
			case x > 0 && (y == 0 || row[x-1] == p.bits[(y-1)*stride+x]):
				prediction = row[x-1]
			}
			row[x] ^= prediction
		}
	}
	return true
}

// readPairs reads the bits in pairs, as if the plane is one long row.
//
// Parameters:
//   - bits: gets the bits.
func (d *planeReader) readPairs(bits []uint8) {
	count, start := d.width*d.height, 0
	put := func(at int, bit int32) { bits[at/d.width*d.stride+at%d.width] = uint8(bit) }
	if count&1 != 0 {
		put(0, int32(d.r.Bit()))
		start = 1
	}
	for at := start; at < count; at += 2 {
		code := d.r.VLC(d.codes.pair)
		put(at, code&1)
		put(at+1, code>>1)
	}
}

// readSixes reads the bits in rectangles with six bits, and the remaining rows and columns separately. It returns false if the data
// is damaged.
//
// Parameters:
//   - bits: gets the bits.
func (d *planeReader) readSixes(bits []uint8) bool {
	columns, rows := 3, 2
	if d.height%3 == 0 && d.width%3 != 0 {
		columns, rows = 2, 3
	}
	left, top := d.width%columns, d.height%rows
	for y := top; y < d.height; y += rows {
		for x := left; x < d.width; x += columns {
			code := d.r.VLC(d.codes.six)
			if code < 0 {
				return false
			}
			for row := range rows {
				for column := range columns {
					bits[(y+row)*d.stride+x+column] = uint8(code & 1)
					code >>= 1
				}
			}
		}
	}
	if left > 0 {
		d.readColumns(bits, left)
	}
	if top > 0 {
		d.readRows(bits[left:], d.width-left, 1)
	}
	return true
}

// readRows reads rows that can be empty.
//
// Parameters:
//   - bits: gets the bits.
//   - width, height: the number of columns and rows.
func (d *planeReader) readRows(bits []uint8, width, height int) {
	for y := range height {
		isPresent := d.r.Flag()
		for x := range width {
			bit := uint8(0)
			if isPresent {
				bit = uint8(d.r.Bit())
			}
			bits[y*d.stride+x] = bit
		}
	}
}

// readColumns reads columns that can be empty.
//
// Parameters:
//   - bits: gets the bits.
//   - width: the number of columns.
func (d *planeReader) readColumns(bits []uint8, width int) {
	for x := range width {
		isPresent := d.r.Flag()
		for y := range d.height {
			bit := uint8(0)
			if isPresent {
				bit = uint8(d.r.Bit())
			}
			bits[y*d.stride+x] = bit
		}
	}
}
