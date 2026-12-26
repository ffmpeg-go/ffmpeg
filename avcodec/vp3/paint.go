// Pixels of VP3, VP4 and Theora
// Copyright (C) 2003-2004 The FFmpeg project
// Copyright (C) 2019 Peter Ross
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

// Ported to Go from libavcodec/vp3.c in FFmpeg 9.1.

package vp3

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// painter makes the pixels of one plane.
type painter struct {
	*decoder
	*plane
	index       int
	pixels      []byte // The plane of the frame.
	stride      int
	coded       []uint8            // The types of the blocks.
	vectors     []vector           // The vectors of the blocks.
	sources     [references][]byte // The planes of the references.
	means       []int16
	spare       []byte // Memory for the pixels of a reference.
	coefficient blocks.Block
}

// paintPlane makes the pixels of a plane.
//
// Parameters:
//   - f: gets the pixels.
//   - index: the number of the plane.
func (d *decoder) paintPlane(f *avutil.Frame, index int) {
	p := &painter{decoder: d, plane: &d.planes[index], index: index, pixels: f.Data[index], stride: f.Linesize[index]}
	count := p.columns * p.rows
	p.coded, p.means, p.vectors = d.kinds[p.first:][:count], d.means[p.first:][:count], d.vectors[min(index, 1)]
	if !d.isKey {
		p.sources[previous], p.sources[golden] = d.previous.Data[index], d.golden.Data[index]
	}
	p.spare = make([]byte, 12*p.stride)
	hasFilter := d.version < firstVP4 && d.limit != 0
	superColumns, superRows := p.size(32)
	filtered := 0
	for y := range superRows {
		for x := range superColumns {
			for _, position := range hilbert {
				if column, row := 4*x+position[0], 4*y+position[1]; column < p.columns && row < p.rows {
					p.paintBlock(column, row)
				}
			}
		}
		if hasFilter {
			// The filter of a row changes pixels of the next one.
			for ; filtered < min(4*y+3, p.rows-1); filtered++ {
				p.filterRow(filtered)
			}
		}
	}
	if hasFilter {
		p.filterRow(p.rows - 1)
	}
}

// paintBlock makes the pixels of a block.
//
// Parameters:
//   - x, y: the position of the block.
func (p *painter) paintBlock(x, y int) {
	at := y*p.columns + x
	position := 8 * (y*p.stride + x)
	dst := p.pixels[position:]
	kind := p.coded[at]
	reference := kindReferences[kind]
	factors := &p.factors[p.choices[p.first+at]]
	switch kind {
	case kindCopy:
		blocks.CopyBlock(dst, p.sources[previous][position:], p.stride, p.stride, 8, 8)
		return
	case kindInside:
		b, table := &p.coefficient, &factors[0][p.index]
		if last := p.takeBlock(b, p.index, p.means[at]*table[0], table); last <= 1 {
			blocks.WriteFirstOn2(dst, p.stride, b)
		} else {
			blocks.WriteOn2(dst, p.stride, b)
		}
		return
	case kindStill, kindGoldenStill:
		blocks.CopyBlock(dst, p.sources[reference][position:], p.stride, p.stride, 8, 8)
	default:
		p.move(dst, p.sources[reference], x, y, p.vectors[at])
	}
	b, table := &p.coefficient, &factors[1][p.index]
	switch last := p.takeBlock(b, p.index, p.means[at]*table[0], table); last {
	case 0:
		blocks.AddMeanOn2(dst, p.stride, b)
	case 1:
		blocks.AddFirstOn2(dst, p.stride, b)
	default:
		blocks.AddOn2(dst, p.stride, b)
	}
}

// move makes a block from the pixels of a reference.
//
// Parameters:
//   - dst: gets the pixels.
//   - reference: the plane of the reference.
//   - x, y: the position of the block.
//   - v: the vector.
func (p *painter) move(dst, reference []byte, x, y int, v vector) {
	const side = 9 // The number of columns and rows for a position between the pixels.
	complete := v
	isVP4 := p.version >= firstVP4
	if isVP4 && p.index > 0 {
		v.x, v.y = halve(v.x), halve(v.y)
	}
	sourceX, sourceY := 8*x+int(v.x>>1), 8*y+int(v.y>>1)
	source := blocks.Plane{Pix: reference, Stride: p.stride, Width: p.width, Height: p.height}
	var src []byte
	if isVP4 {
		src = p.filterReference4(&source, complete, p.index > 0, 8*x, 8*y, sourceX, sourceY, p.spare)
	}
	if src == nil {
		src, _ = source.Block(sourceX, sourceY, side, side, p.spare, p.stride)
	}
	position := int(v.x&1 | v.y&1<<1)
	if position != 3 {
		blocks.HalfPels[blocks.PutNoRound][blocks.Size8][position].Best(dst, src, p.stride, 8)
		return
	}
	// The codec does not use all four pixels around the position. The direction of the vector selects two of them.
	first, second := 0, p.stride+1
	if (v.x ^ v.y) < 0 {
		first, second = 1, p.stride
	}
	blocks.AverageNoRound(dst, p.stride, src[first:], p.stride, src[second:], p.stride)
}

// filterRow filters the edges of the blocks in a row. The sequence is important, because some pixels change two times.
//
// Parameters:
//   - y: the number of the row.
func (p *painter) filterRow(y int) {
	kinds := p.coded[y*p.columns:]
	left, above := blocks.FilterLeftOn2.Best, blocks.FilterAboveOn2.Best
	for x := range p.columns {
		if kinds[x] == kindCopy {
			continue
		}
		position := 8 * (y*p.stride + x)
		if x > 0 {
			left(p.pixels[position-2:], p.stride, p.limit)
		}
		if y > 0 {
			above(p.pixels[position-2*p.stride:], p.stride, p.limit)
		}
		// The next blocks filter these edges if they are in the packet.
		if x+1 < p.columns && kinds[x+1] == kindCopy {
			left(p.pixels[position+8-2:], p.stride, p.limit)
		}
		if y+1 < p.rows && kinds[p.columns+x] == kindCopy {
			above(p.pixels[position+(8-2)*p.stride:], p.stride, p.limit)
		}
	}
}
