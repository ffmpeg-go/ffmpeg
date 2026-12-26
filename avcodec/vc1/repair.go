// Concealment of errors in VC-1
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

// Ported to Go from libavcodec/mpeg_er.c and libavcodec/mpegvideo_motion.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// repairer gives the data of a picture to the package conceal. It implements [conceal.TryCodec].
type repairer struct{ *decoder }

// blockOf returns the index of a luma block in the tables.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - n: the index of the block in the macroblock.
func (r repairer) blockOf(mb, n int) int { return r.blockIndex(mb%r.mbWidth, mb/r.mbWidth, n) }

// positionOf returns the index of a macroblock in the tables.
//
// Parameters:
//   - mb: the number of the macroblock.
func (r repairer) positionOf(mb int) int { return mb/r.mbWidth*r.mbStride + mb%r.mbWidth }

// IsIntra implements [conceal.Codec].
func (r repairer) IsIntra(mb int) bool { return r.current.isIntra[r.positionOf(mb)] }

// SetType implements [conceal.Codec].
func (r repairer) SetType(mb int, intra bool) { r.current.isIntra[r.positionOf(mb)] = intra }

// Motion implements [conceal.Codec].
func (r repairer) Motion(mb, quarter int) (conceal.Vector, int) {
	v := r.current.vectors[0][r.blockOf(mb, quarter)]
	return conceal.Vector{X: int(v.x), Y: int(v.y)}, 0
}

// CopyMotion implements [conceal.Codec].
func (r repairer) CopyMotion(mb int) {
	at := r.blockOf(mb, 0)
	r.current.vectors[0][at] = r.previous.vectors[0][at]
}

// SetMotion implements [conceal.Codec].
func (r repairer) SetMotion(mb int, v conceal.Vector, _ int) {
	for n := range 4 {
		r.current.vectors[0][r.blockOf(mb, n)] = point{v.X, v.Y}.vector()
	}
}

// TryMotion implements [conceal.TryCodec].
func (r repairer) TryMotion(mb int, v conceal.Vector) {
	r.current.vectors[0][r.blockOf(mb, 0)] = point{v.X, v.Y}.vector()
}

// Predict implements [conceal.Codec].
func (r repairer) Predict(mb int, v conceal.Vector, _ int) {
	if r.isBackward() {
		if r.previous != nil {
			r.copyMacroblock(mb, r.previous, point{}, blocks.Put)
		}
		r.copyMacroblock(mb, r.next, point{}, blocks.Average)
		r.skipped.bits[r.positionOf(mb)] = 1 // As in FFmpeg. This has an effect only on the next repair.
		return
	}
	if r.previous != nil {
		r.copyMacroblock(mb, r.previous, point{v.X, v.Y}, blocks.Put)
	}
}

// copyMacroblock copies a macroblock from another picture. As in FFmpeg, it uses the filters of MPEG-4.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - source: the other picture.
//   - v: the vector.
//   - mode: how to write the result.
func (r repairer) copyMacroblock(mb int, source *shown, v point, mode blocks.Mode) {
	at := point{16 * (mb % r.mbWidth), 16 * (mb / r.mbWidth)}
	// pixels returns the source and the target of a block.
	pixels := func(plane int, target, from point, size int) (dst, src []byte, stride int) {
		p := &r.current.planes[plane]
		a := area{plane: &source.planes[plane], x: from.x, y: from.y, step: 1}
		return p.Pix[target.y*p.Stride+target.x:], r.fetch(&a, size+1), p.Stride
	}
	var chroma, whole point // The position of the chroma in half pixels, and the pixels.
	if r.hasQuarters {
		dst, src, stride := pixels(0, at, point{at.x + v.x>>2, at.y + v.y>>2}, 16)
		var filter blocks.QuarterFilter
		filter.Move(mode, dst, src, stride, 16, v.y&3<<2|v.x&3)
		// Two shorter steps give half pixels of the chroma.
		half := point{v.x / 2, v.y / 2}
		half = point{half.x>>1 | half.x&1, half.y>>1 | half.y&1}
		chroma, whole = point{half.x & 1, half.y & 1}, point{at.x>>1 + half.x>>1, at.y>>1 + half.y>>1}
	} else {
		from := point{at.x + v.x>>1, at.y + v.y>>1}
		dst, src, stride := pixels(0, at, from, 16)
		blocks.HalfPels[mode][blocks.Size16][v.y&1<<1|v.x&1].Best(dst, src, stride, 16)
		chroma, whole = point{v.x&1 | v.x>>1&1, v.y&1 | v.y>>1&1}, point{from.x >> 1, from.y >> 1}
	}
	for plane := 1; plane < 3; plane++ {
		dst, src, stride := pixels(plane, point{at.x >> 1, at.y >> 1}, whole, 8)
		blocks.HalfPels[mode][blocks.Size8][chroma.y<<1|chroma.x].Best(dst, src, stride, 8)
	}
}

// repair makes the macroblocks that are damaged or absent in the present picture.
func (d *decoder) repair() {
	if !d.status.Damaged() {
		return
	}
	d.isReducedRange = false // The filters use the pixels as they are.
	for mb := range d.status.Skipped {
		d.status.Skipped[mb] = d.skipped.bits[repairer{d}.positionOf(mb)] != 0
	}
	kind := d.current.frame.Picture
	damaged := conceal.Picture[uint8]{
		Most: 255, HasNext: d.next != nil, Intra: kind == avutil.PictureI, Bidirectional: kind == avutil.PictureB,
	}
	for i := range d.current.planes {
		p, size := &d.current.planes[i], 1
		if i == 0 {
			size = 2
		}
		damaged.Planes = append(damaged.Planes, conceal.Plane[uint8]{Pix: p.Pix, Stride: p.Stride, Columns: size, Rows: size})
	}
	if d.previous != nil {
		damaged.Previous = d.previous.planes[0].Pix
	}
	conceal.Repair(&d.status, repairer{d}, &damaged)
	if damaged.Bidirectional {
		return
	}
	// The next picture can be an I-picture, which does not have this plane. The old one then has an effect on its concealment.
	for mb, isSkipped := range d.status.Skipped {
		if !isSkipped {
			d.skipped.bits[repairer{d}.positionOf(mb)] = 0
		}
	}
}
