// Repair of damaged H.264 pictures
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264dec.c in FFmpeg 9.1.

package h264

import (
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avcodec/intra"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// repairer gives the data of a picture to the package conceal. It implements [conceal.Codec]. The repair uses the
// references and the weights of the last slice.
type repairer struct {
	*slice
	previous *motion // It is nil if there is no previous picture.
}

// tableIndex returns the position of a macroblock in the tables.
//
// Parameters:
//   - mb: the number of the macroblock from the top left.
func (r *repairer) tableIndex(mb int) int { return r.at(mb%r.width, mb/r.width) }

// IsIntra implements [conceal.Codec].
func (r *repairer) IsIntra(mb int) bool { return r.motion.types[r.tableIndex(mb)].has(typeIntra) }

// SetType implements [conceal.Codec].
func (r *repairer) SetType(mb int, intra bool) {
	t := type16x16 | typePart0List0
	if intra {
		t = typeIntra4x4
	}
	r.motion.types[r.tableIndex(mb)] = t
}

// Motion implements [conceal.Codec].
func (r *repairer) Motion(mb, quarter int) (conceal.Vector, int) {
	at := r.tableIndex(mb)
	v := r.motion.vectors[0][at][2*(quarter&1)+8*(quarter>>1)]
	return conceal.Vector{X: int(v.x), Y: int(v.y)}, int(r.motion.references[0][at][quarter])
}

// CopyMotion implements [conceal.Codec].
func (r *repairer) CopyMotion(mb int) {
	at := r.tableIndex(mb)
	r.motion.vectors[0][at][0] = r.previous.vectors[0][at][0]
	r.motion.references[0][at][0] = r.previous.references[0][at][0]
}

// knownReference returns the first reference if the slice does not have a reference.
//
// Parameters:
//   - number: the number of the reference.
func (r *repairer) knownReference(number int) int {
	if number >= r.referenceCounts[0] || number >= 0 && r.references[0][number].picture == nil {
		return 0
	}
	return number
}

// SetMotion implements [conceal.Codec].
func (r *repairer) SetMotion(mb int, v conceal.Vector, reference int) {
	at, stored := r.tableIndex(mb), vector{int16(v.X), int16(v.Y)}
	for i := range r.motion.vectors[0][at] {
		r.motion.vectors[0][at][i] = stored
	}
	number := int8(r.knownReference(reference))
	r.motion.references[0][at] = [4]int8{number, number, number, number}
}

// Predict implements [conceal.Codec].
func (r *repairer) Predict(mb int, v conceal.Vector, reference int) {
	reference = r.knownReference(reference)
	if !r.references[0][reference].exists(fullFrame) {
		return
	}
	r.x, r.y, r.mb = mb%r.width, mb/r.width, r.tableIndex(mb)
	// The first macroblock can still get coefficients of the damaged one, as in FFmpeg.
	r.field, r.raw = false, nil
	clear(r.cache.counts[:])
	fillCache(r.cache.references[0][cacheFirst:], 4, 4, int8(reference))
	fillCache(r.cache.vectors[0][cacheFirst:], 4, 4, vector{int16(v.X), int16(v.Y)})
	r.painter.paint(r.slice)
}

// repair makes the macroblocks that are damaged or absent in the current picture. It does nothing for fields.
func (d *decoder) repair() {
	s, p := d.slice, d.current
	if d.structure != fullFrame || d.sliceCount == 0 || d.settings.skipPixels || !d.settings.repair || !d.status.Damaged() {
		return
	}
	first := &s.references[0][0]
	if s.kind == intraSlice {
		// If this picture starts a new sequence, the last picture of the previous sequence is possibly similar.
		*first = reference{}
		if d.beforeKey != nil {
			*first = reference{picture: d.beforeKey, structure: fullFrame}
		}
	}
	r := &repairer{slice: s}
	previous := first.picture
	if previous != nil && previous.pictureFormat != p.pictureFormat {
		previous = nil
	}
	if previous != nil {
		r.previous = previous.motion
	}
	hasNext := s.kind == bidirectionalSlice && s.references[1][0].picture != nil
	if p.depth > 8 {
		repairSamples[uint16](d, r, previous, hasNext)
	} else {
		repairSamples[uint8](d, r, previous, hasNext)
	}
}

// repairSamples is [decoder.repair] for a type of the samples.
//
// Parameters:
//   - d: the decoder.
//   - r: the data of the picture.
//   - previous: the previous picture, or nil.
//   - hasNext: the slice uses a subsequent picture.
func repairSamples[P intra.Sample](d *decoder, r *repairer, previous *picture, hasNext bool) {
	p := d.current
	damaged := conceal.Picture[P]{
		Most: 1<<p.depth - 1, HasNext: hasNext,
		Intra: p.frame.Picture == avutil.PictureI, Bidirectional: p.frame.Picture == avutil.PictureB,
	}
	place := p.locate(0, 0, false)
	for plane, pix := range samplesOf[P](p)[:p.planeCount()] {
		columns, rows := 2, 2
		if plane > 0 {
			columns, rows = place.width/8, place.height/8
		}
		damaged.Planes = append(damaged.Planes, conceal.Plane[P]{Pix: pix, Stride: p.strides[plane], Columns: columns, Rows: rows})
	}
	if previous != nil {
		damaged.Previous = samplesOf[P](previous)[0]
	}
	conceal.Repair(&d.status, r, &damaged)
}
