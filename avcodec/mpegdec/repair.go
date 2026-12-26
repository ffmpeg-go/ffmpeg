// Repair of damaged pictures
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2003-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg_er.c and libavcodec/error_resilience.c in FFmpeg 9.1.

package mpegdec

import (
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// repairer gives the data of a picture to the package conceal. It implements [conceal.PartCodec] and [conceal.TryCodec].
type repairer struct{ *decoder }

// blockOf returns the index of a luma block in the tables.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - n: the number of the block.
func (r repairer) blockOf(mb, n int) int { return r.blockAt(mb%r.mbWidth, mb/r.mbWidth, n) }

// IsIntra implements [conceal.Codec].
func (r repairer) IsIntra(mb int) bool { return r.current.kinds[mb].has(kindIntra) }

// SetType implements [conceal.Codec].
func (r repairer) SetType(mb int, intra bool) {
	r.current.kinds[mb] = kindForward
	if intra {
		r.current.kinds[mb] = kindIntra
	}
}

// Motion implements [conceal.Codec]. As in FFmpeg, the number of the reference is that of the field.
func (r repairer) Motion(mb, quarter int) (conceal.Vector, int) {
	v := r.current.vectors[0][r.blockOf(mb, quarter)]
	return conceal.Vector{X: int(v.x), Y: int(v.y)}, int(r.current.fields[mb][0])
}

// CopyMotion implements [conceal.Codec].
func (r repairer) CopyMotion(mb int) {
	at := r.blockOf(mb, 0)
	r.current.vectors[0][at] = r.previous.vectors[0][at]
	r.current.fields[mb][0] = r.previous.fields[mb][0]
}

// SetMotion implements [conceal.Codec].
func (r repairer) SetMotion(mb int, v conceal.Vector, _ int) {
	r.goTo(mb%r.mbWidth, mb/r.mbWidth)
	r.setVectors(0, point{v.X, v.Y})
}

// TryMotion implements [conceal.TryCodec].
func (r repairer) TryMotion(mb int, v conceal.Vector) {
	r.current.vectors[0][r.blockOf(mb, 0)] = point{v.X, v.Y}.vector()
}

// Predict implements [conceal.Codec].
func (r repairer) Predict(mb int, v conceal.Vector, _ int) {
	r.forward, r.backward, r.parts = true, false, 0
	r.vectors[0][0] = point{v.X, v.Y}
	if r.current.frame.Picture == avutil.PictureB {
		r.backward, r.vectors[0][0], r.vectors[1][0] = true, point{}, point{}
		if r.current.distance != 0 {
			r.vectors[0][0], r.vectors[1][0] = r.current.divideVector(r.next.vectors[0][r.blockOf(mb, 0)].point())
		}
	}
	r.paint(mb)
}

// PredictCorrect implements [conceal.PartCodec].
func (r repairer) PredictCorrect(mb int) {
	r.forward, r.backward, r.parts = true, false, 0
	count := 1
	if r.current.kinds[mb].has(kindFour) {
		r.parts, count = kindFour, 4
	}
	for n := range count {
		r.vectors[0][n] = r.current.vectors[0][r.blockOf(mb, n)].point()
	}
	r.paint(mb)
}

// paint makes a macroblock that has no coefficients.
//
// Parameters:
//   - mb: the number of the macroblock.
func (r repairer) paint(mb int) {
	if r.previous == nil {
		return
	}
	r.goTo(mb%r.mbWidth, mb/r.mbWidth)
	r.intra, r.isGlobal, r.isCoded = false, false, true
	r.noCoefficients()
	r.reconstruct()
}

// Mean implements [conceal.PartCodec].
func (r repairer) Mean(plane, block int) int32 {
	if plane == 0 {
		return int32(r.means[r.blockStride*(block/(2*r.mbWidth)+1)+1+block%(2*r.mbWidth)])
	}
	return int32(r.means[r.blockAt(block%r.mbWidth, block/r.mbWidth, 3+plane)])
}

// repair makes the macroblocks that are damaged or absent in the current picture.
func (d *decoder) repair() {
	if !d.status.Damaged() {
		return
	}
	kind := d.current.frame.Picture // The decoder can have the header of the next picture already.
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
	for i := range d.isIntra {
		d.isIntra[i] = true // The next picture must not use the predictions of this one.
	}
}

// divideVector returns the vectors of the B-picture for a vector between its references.
//
// Parameters:
//   - v: the vector.
func (p *shown) divideVector(v point) (forward, backward point) {
	pp, pb := p.distance, p.position
	return point{v.x * pb / pp, v.y * pb / pp}, point{v.x * (pb - pp) / pp, v.y * (pb - pp) / pp}
}
