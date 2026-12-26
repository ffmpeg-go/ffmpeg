// Repair of damaged pictures of RealVideo 3 and 4
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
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

// Ported to Go from libavcodec/mpeg_er.c and libavcodec/rv34.c in FFmpeg 9.1.

package rv34

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// repairer gives the data of a picture to the package conceal. It implements [conceal.TryCodec].
type repairer struct{ *decoder }

// blockOf returns the index of a block with 8x8 pixels in the lists of the motion vectors.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - n: the number of the block in the macroblock.
func (r repairer) blockOf(mb, n int) int {
	return r.vectorIndex(mb%r.mbWidth, mb/r.mbWidth) + n&1 + n>>1*r.vectorStride
}

// IsIntra implements [conceal.Codec].
func (r repairer) IsIntra(mb int) bool { return kindTraits[r.current.kinds[mb]]&isIntra != 0 }

// SetType implements [conceal.Codec].
func (r repairer) SetType(mb int, intra bool) {
	r.current.kinds[mb] = kindWhole
	if intra {
		r.current.kinds[mb] = kindIntra4
	}
}

// Motion implements [conceal.Codec].
func (r repairer) Motion(mb, quarter int) (conceal.Vector, int) {
	v := r.current.vectors[0][r.blockOf(mb, quarter)]
	return conceal.Vector{X: int(v.x), Y: int(v.y)}, 0
}

// CopyMotion implements [conceal.Codec].
func (r repairer) CopyMotion(mb int) {
	at := r.blockOf(mb, 0)
	r.current.vectors[0][at] = r.last.vectors[0][at]
}

// SetMotion implements [conceal.Codec].
func (r repairer) SetMotion(mb int, v conceal.Vector, _ int) {
	for n := range 4 {
		r.current.vectors[0][r.blockOf(mb, n)] = vector{int16(v.X), int16(v.Y)}
	}
}

// TryMotion implements [conceal.TryCodec].
func (r repairer) TryMotion(mb int, v conceal.Vector) {
	r.current.vectors[0][r.blockOf(mb, 0)] = vector{int16(v.X), int16(v.Y)}
}

// Predict implements [conceal.Codec]. As in FFmpeg, the unit of the vectors is half a pixel, and not the unit of the codec.
func (r repairer) Predict(mb int, v conceal.Vector, _ int) {
	x, y := macroblockSize*(mb%r.mbWidth), macroblockSize*(mb/r.mbWidth)
	// The macroblock keeps this quantizer. The loop filter of a subsequent damaged picture in the same memory can use it.
	r.current.quantizers[mb] = uint8(r.slice.quantizer)
	isBoth := r.picture == avutil.PictureB
	r.status.Skipped[mb] = isBoth // As in FFmpeg. This has an effect only on the next repair.
	if isBoth {
		blocks.MoveMacroblock(&r.current.planes, &r.last.planes, x, y, 0, 0, blocks.Put, r.spare)
		blocks.MoveMacroblock(&r.current.planes, &r.next.planes, x, y, 0, 0, blocks.Average, r.spare)
	} else if r.last.Frame != nil {
		blocks.MoveMacroblock(&r.current.planes, &r.last.planes, x, y, v.X, v.Y, blocks.Put, r.spare)
	}
}

// repair makes the macroblocks that are damaged or absent in the current picture.
func (d *decoder) repair() {
	if !d.status.Damaged() {
		return
	}
	damaged := conceal.Picture[uint8]{
		Most: 255, HasNext: d.next.Frame != nil, Intra: d.picture == avutil.PictureI, Bidirectional: d.picture == avutil.PictureB,
	}
	for i := range d.current.planes {
		p, size := &d.current.planes[i], 1
		if i == 0 {
			size = 2
		}
		damaged.Planes = append(damaged.Planes, conceal.Plane[uint8]{Pix: p.Pix, Stride: p.Stride, Columns: size, Rows: size})
	}
	if d.last.Frame != nil {
		damaged.Previous = d.last.planes[0].Pix
	}
	conceal.Repair(&d.status, repairer{d}, &damaged)
}
