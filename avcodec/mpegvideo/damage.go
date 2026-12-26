// Decoding of slices at the same time, and repair of pictures
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg12dec.c and libavcodec/mpeg_er.c in FFmpeg 9.1.

package mpegvideo

import (
	"math"
	"sync"
	"sync/atomic"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/conceal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// worker returns one of the decoders for slices.
//
// Parameters:
//   - i: the number of the decoder.
func (d *decoder) worker(i int) *slice {
	for len(d.workers) <= i {
		d.workers = append(d.workers, &slice{})
	}
	s := d.workers[i]
	s.prepare(scene{
		sequence: &d.sequence, coding: &d.coding, layout: &d.layout, picture: d.current, references: [2]*picture{d.last, d.next},
		isSecondField:  d.coding.structure != avcodec.StructureFrame && !d.isFirstField,
		skipsTransform: skips(d.settings.skipTransform, d.coding.kind),
		swapsChroma:    d.parameters.Tag == tagVCR2, startsAtZero: d.parameters.Tag == tagSLIF,
		types: d.types, skipped: d.skipped,
	})
	return s
}

// decodeSlice decodes a slice. It returns the number of bytes that the slice uses, or zero if the slice is damaged.
//
// Parameters:
//   - data: the slice and the rest of the packet.
//   - y: the row of the first macroblock.
func (d *decoder) decodeSlice(data []byte, y int) int {
	s := d.worker(0)
	err := s.start(data, y)
	if err == nil {
		err = s.decode()
	}
	switch {
	case err == nil:
		d.addSlice(s.first, s.number()-1, false)
		return (s.Position() - 1) / 8
	case s.first >= 0:
		d.addSlice(s.first, s.number(), true)
	}
	return 0
}

// addSlice stores the result of a slice for the repair. The repair is only for frames.
//
// Parameters: refer to [conceal.Status.AddSlice].
func (d *decoder) addSlice(first, last int, failed bool) {
	if d.coding.structure == avcodec.StructureFrame {
		d.status.AddSlice(first, last, failed)
	}
}

// part is a slice that a thread decodes.
type part struct {
	start, y    int // The position of the data in the packet, and the row of the first macroblock.
	used        int // The number of bytes.
	first, last int // The numbers of the first and of the last macroblock.
}

// findParts finds the slices of a picture. The result is nil if they are not in the usual order.
//
// Parameters:
//   - data: the packet.
//   - at: the position after the first start code.
//   - y: the row of the first slice.
func (d *decoder) findParts(data []byte, at, y int) (parts []part) {
	parts = []part{{start: at, y: y}}
	for {
		used, code := avcodec.NextCode(data[at:], 0xFFFFFFFF)
		if code < codeFirstSlice || code > codeLastSlice {
			return parts
		}
		at += used
		row, err := d.findRow(code, data[at:])
		if err != nil || row < y {
			return nil
		}
		y = row
		parts = append(parts, part{start: at, y: y})
	}
}

// decodeParallel decodes all slices of a picture at the same time. It returns the number of bytes up to the end of the last
// slice. If the result is zero, the caller must decode the slices one after the other. This is necessary if a slice is damaged,
// because the result of the repair depends on the order.
//
// Parameters: refer to [decoder.findParts].
func (d *decoder) decodeParallel(data []byte, at, y int) int {
	const mostGroups = 4 // This is the number for each thread. With more groups, the threads complete at almost the same time.
	if d.settings.threads < 2 {
		return 0
	}
	parts := d.findParts(data, at, y)
	if len(parts) < 2 {
		return 0
	}
	// A group has complete rows, thus no two groups write the same pixels.
	size := (len(parts) + mostGroups*d.settings.threads - 1) / (mostGroups * d.settings.threads)
	var groups [][]part
	for len(parts) > 0 {
		end := min(size, len(parts))
		for end < len(parts) && parts[end].y == parts[end-1].y {
			end++
		}
		groups = append(groups, parts[:end])
		parts = parts[end:]
	}
	if len(groups) < 2 {
		return 0
	}

	var next atomic.Int64
	var failed atomic.Bool
	var threads sync.WaitGroup
	for i := range min(d.settings.threads, len(groups)) {
		s := d.worker(i)
		threads.Go(func() {
			for number := int(next.Add(1)) - 1; number < len(groups) && !failed.Load(); number = int(next.Add(1)) - 1 {
				s.limit = d.layout.rows
				if number+1 < len(groups) {
					s.limit = groups[number+1][0].y
				}
				if !s.decodeGroup(data, groups[number]) {
					failed.Store(true)
				}
			}
		})
	}
	threads.Wait()
	if failed.Load() {
		return 0
	}
	var final part
	for _, group := range groups {
		for _, final = range group {
			d.addSlice(final.first, final.last, false)
		}
	}
	return final.start + final.used - at
}

// decodeGroup decodes slices that follow each other. The result is false if one of them is not correct.
//
// Parameters:
//   - data: the packet.
//   - group: the slices. The function stores their results.
func (s *slice) decodeGroup(data []byte, group []part) bool {
	for i := range group {
		p := &group[i]
		if s.start(data[p.start:], p.y) != nil || s.decode() != nil {
			return false
		}
		p.used, p.first, p.last = (s.Position()-1)/8, s.first, s.number()-1
		if used, _ := avcodec.NextCode(data[p.start:], 0xFFFFFFFF); p.used > used-4 && p.start+used < len(data) {
			return false // The slice continues after the start code of the next one.
		}
	}
	return true
}

// repairer gives the data of a picture to the package conceal. It implements [conceal.Codec].
type repairer struct{ *slice }

// IsIntra implements [conceal.Codec].
func (r repairer) IsIntra(mb int) bool { return r.types[mb]&typeIntra != 0 }

// SetType implements [conceal.Codec].
func (r repairer) SetType(mb int, intra bool) {
	if r.types[mb] = typeForward; intra {
		r.types[mb] = typeIntra
	}
}

// Motion implements [conceal.Codec]. FFmpeg does not use the vectors of the other macroblocks for these codecs.
func (r repairer) Motion(int, int) (conceal.Vector, int) { return conceal.Vector{}, 0 }

// CopyMotion implements [conceal.Codec].
func (r repairer) CopyMotion(int) {}

// SetMotion implements [conceal.Codec].
func (r repairer) SetMotion(int, conceal.Vector, int) {}

// Predict implements [conceal.Codec].
func (r repairer) Predict(mb int, v conceal.Vector, _ int) {
	r.x, r.y = mb%r.layout.columns, mb/r.layout.columns
	r.kind = motionWhole
	r.vectors[0][0], r.vectors[1][0] = [2]int{v.X, v.Y}, [2]int{v.X, v.Y}
	r.directions = typeForward
	if r.coding.kind == avutil.PictureB {
		r.directions |= typeBackward
	}
	r.predict()
}

// repair makes the macroblocks that are damaged or absent in the current picture. It does nothing for fields.
func (d *decoder) repair() {
	if d.coding.structure != avcodec.StructureFrame || d.isRepaired || !d.status.Damaged() {
		return
	}
	rows := (d.layout.height + blockSize - 1) / blockSize
	if d.coding.isMPEG2 && rows%2 != 0 && d.status.OnlyLastRowMissing() {
		return // The row is not visible.
	}
	d.isRepaired = true
	kind := d.coding.kind
	p := &conceal.Picture[uint8]{
		Most: math.MaxUint8, Intra: kind == avutil.PictureI, Bidirectional: kind == avutil.PictureB, HasNext: d.next != nil,
	}
	for plane, pix := range d.current.planes {
		size := 1 // FFmpeg uses this size for all types of chroma.
		if plane == 0 {
			size = 2
		}
		p.Planes = append(p.Planes, conceal.Plane[uint8]{Pix: pix, Stride: d.current.strides[plane], Columns: size, Rows: size})
	}
	if d.last != nil {
		p.Previous = d.last.planes[0]
	}
	conceal.Repair(&d.status, repairer{d.worker(0)}, p)
}
