// Loop filter of RealVideo 4
// Copyright (c) 2007 Konstantin Shishkov
// Copyright (c) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/rv40.c and libavcodec/rv40dsp.c in FFmpeg 9.1.

package rv34

import "github.com/avsuite-go/ffmpeg/internal/pixels"

// These are the parameters of the loop filter for each quantizer.
var (
	filterAlphas = [32]int{
		128, 128, 128, 128, 128, 128, 128, 128, 128, 128, 122, 96, 75, 59, 47, 37, 29, 23, 18, 15, 13, 11, 10, 9, 8, 7, 6, 5, 4, 3, 2, 1,
	}
	filterBetas = [32]int{
		0, 0, 0, 0, 0, 0, 0, 0, 3, 3, 3, 4, 4, 4, 6, 6, 6, 7, 8, 8, 9, 9, 10, 10, 11, 11, 12, 13, 14, 15, 16, 17,
	}

	// filterLimits has the largest change of a pixel. The second list is for macroblocks without motion and for kindMixed.
	filterLimits = [2][32]int{
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 5, 5},
		{0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 4, 4, 5, 5, 5, 7, 8, 9},
	}
)

// place has the data that the filter needs from a macroblock.
type place struct {
	edges    uint32 // The luma blocks for the filter.
	pattern  uint32 // The luma blocks with coefficients.
	chroma   uint8  // The chroma blocks with coefficients.
	limit    int
	isStrong bool // The filter for the edges of the macroblock is stronger.
}

// placeOf returns the data of a macroblock.
//
// Parameters:
//   - index: the number of the macroblock.
//   - quantizer: the quantizer of the macroblock that the filter changes.
func (d *decoder) placeOf(index int, quantizer uint8) place {
	isStrong := kindTraits[d.current.kinds[index]]&hasStrongFilter != 0
	p := place{edges: uint32(d.edges[index]), pattern: uint32(d.patterns[index]), chroma: d.chromaPatterns[index], isStrong: isStrong}
	if p.limit = filterLimits[0][quantizer]; isStrong {
		p.limit = filterLimits[1][quantizer]
	}
	return p
}

// filterRow implements [variant].
func (current) filterRow(d *decoder, y int) {
	first := y * d.mbWidth
	for i := first; i < first+d.mbWidth; i++ {
		t := kindTraits[d.current.kinds[i]]
		if t&hasStrongFilter != 0 {
			d.patterns[i], d.edges[i] = 0xffff, 0xffff
		}
		if t&isIntra != 0 {
			d.chromaPatterns[i] = 0xff
		}
	}
	for x := range d.mbWidth {
		at := first + x
		q := d.current.quantizers[at]
		here := d.placeOf(at, q)
		// A neighbor outside of the picture has no patterns. The other properties have no effect then.
		above, left, below := place{isStrong: here.isStrong}, place{isStrong: here.isStrong}, place{isStrong: here.isStrong}
		if y > 0 {
			above = d.placeOf(at-d.mbWidth, q)
		}
		if x > 0 {
			left = d.placeOf(at-1, q)
		}
		if y+1 < d.mbHeight {
			below = d.placeOf(at+d.mbWidth, q)
		}

		f := smoother{
			alpha: filterAlphas[q], beta: filterBetas[q], width: 4, limit: here.limit, limitAbove: above.limit, limitLeft: left.limit,
			isStrongAbove: here.isStrong || above.isStrong, isStrongLeft: here.isStrong || left.isStrong,
			isFirstColumn: x == 0, isFirstRow: y == 0, isLastRow: y+1 == d.mbHeight || here.isStrong || below.isStrong,
		}
		f.wideBeta = 3 * f.beta
		if d.Stream.Width*d.Stream.Height <= 176*144 {
			f.wideBeta += f.beta
		}
		luma := &d.current.planes[0]
		f.pix, f.at, f.stride = luma.Pix, macroblockSize*(y*luma.Stride+x), luma.Stride
		f.filter([4]uint32{here.edges, above.edges, left.edges, below.edges}, here.pattern, above.pattern, left.pattern)

		f.wideBeta, f.width, f.isChroma = 3*f.beta, 2, true
		for plane := 1; plane < 3; plane++ {
			chroma, shift := &d.current.planes[plane], 4*(plane-1)
			f.pix, f.at, f.stride = chroma.Pix, macroblockSize/2*(y*chroma.Stride+x), chroma.Stride
			of := func(p *place) uint32 { return uint32(p.chroma >> shift & 15) }
			f.filter([4]uint32{of(&here), of(&above), of(&left), of(&below)}, of(&here), of(&above), of(&left))
		}
	}
}

// smoother applies the loop filter to one plane of a macroblock.
type smoother struct {
	pix        []byte
	at, stride int  // The first pixel of the macroblock, and the distance between two rows.
	width      int  // The macroblock has width*width blocks with 4x4 pixels.
	isChroma   bool // The strong filter changes less pixels.

	alpha, beta, wideBeta        int
	limit, limitAbove, limitLeft int // The largest changes in the macroblock and in its neighbors.

	isStrongAbove, isStrongLeft bool // The edge of the macroblock can have the strong filter.
	isFirstColumn, isFirstRow   bool // There is no edge at the left side or at the top.
	isLastRow                   bool // The filter of the next row of macroblocks changes the edge at the bottom, or there is no such edge.
}

// filter filters the edges of the macroblock. The patterns have one bit for each block, from the top left.
//
// Parameters:
//   - edges: the blocks for which the filter can make a change: in the macroblock, and in those above, to the left and below.
//   - pattern, above, left: the blocks with coefficients in the macroblock, and in those above and to the left.
func (f *smoother) filter(edges [4]uint32, pattern, above, left uint32) {
	n := f.width
	count := n * n
	firstRow := uint32(1)<<n - 1
	firstColumn := uint32(0x1111)
	if n == 2 {
		firstColumn = 0x5
	}
	// The filter changes an edge if one of the two blocks at its sides has coefficients or a different motion.
	coded := edges[0] | edges[3]<<count
	rows := coded | pattern<<n | above>>(count-n)
	columns := coded | pattern<<1&^firstColumn | left>>(n-1)&firstColumn
	if f.isFirstColumn {
		columns &^= firstColumn
	}
	if f.isFirstRow {
		rows &^= firstRow
	}
	if f.isLastRow {
		rows &^= firstRow << count
	}
	limitIf := func(bits uint32, bit, limit int) int {
		if bits>>bit&1 != 0 {
			return limit
		}
		return 0
	}
	for i := range count {
		x, y := i%n, i/n
		at := f.at + 4*(y*f.stride+x)
		limit := limitIf(coded, i, f.limit)
		ditherRow, ditherColumn := 8*x, 8*y
		if !f.isChroma {
			ditherRow = 4 * x
			if y > 0 {
				ditherRow = 4*y + x
			}
			ditherColumn = ditherRow
		}
		if rows>>(i+n)&1 != 0 {
			f.smooth(at+4*f.stride, f.stride, 1, ditherRow, limitIf(coded, i+n, f.limit), limit, false)
		}
		hasColumn := columns>>i&1 != 0
		limitLeft := 0
		if hasColumn {
			if x > 0 {
				limitLeft = limitIf(coded, i-1, f.limit)
			} else {
				limitLeft = limitIf(edges[2], i+n-1, f.limitLeft)
			}
		}
		// The strong filter for the left edge comes after the filter for the edge at the top.
		isStrong := x == 0 && f.isStrongLeft
		if hasColumn && !isStrong {
			f.smooth(at, 1, f.stride, ditherColumn, limit, limitLeft, false)
		}
		if y == 0 && rows>>i&1 != 0 && f.isStrongAbove {
			f.smooth(at, f.stride, 1, ditherRow, limit, limitIf(edges[1], i+count-n, f.limitAbove), true)
		}
		if hasColumn && isStrong {
			f.smooth(at, 1, f.stride, ditherColumn, limit, limitLeft, true)
		}
	}
}

// smooth filters 4 positions at an edge.
//
// Parameters:
//   - at: the first pixel after the edge.
//   - step: the distance between two pixels across the edge.
//   - stride: the distance between two positions.
//   - dither: the index of the first value in the tables for the strong filter.
//   - limitAfter, limitBefore: the largest changes of the second pixels at the two sides of the edge.
//   - isStrong: the edge can have the strong filter.
func (f *smoother) smooth(at, step, stride, dither, limitAfter, limitBefore int, isStrong bool) {
	pix := f.pix
	before, after := 0, 0
	for i := range 4 {
		p := at + i*stride
		before += int(pix[p-2*step]) - int(pix[p-step])
		after += int(pix[p+step]) - int(pix[p])
	}
	isFlatBefore, isFlatAfter := absolute(before) < 4*f.beta, absolute(after) < 4*f.beta
	limit := (limitAfter + limitBefore) >> 1
	switch {
	case isFlatBefore && isFlatAfter:
		limit += 3
		if isStrong && f.isVeryFlat(at, step, stride) {
			f.smoothStrong(at, step, stride, dither, limit)
			return
		}
	case isFlatBefore || isFlatAfter:
		limit, limitAfter, limitBefore = (limit+2)>>1, limitAfter>>1, limitBefore>>1
	default:
		return
	}
	f.smoothWeak(at, step, stride, limit, limitAfter, limitBefore, isFlatBefore, isFlatAfter)
}

// isVeryFlat tells if the third pixels at the two sides of an edge are almost the same as the second pixels.
//
// Parameters:
//   - at, step, stride: refer to [smoother.smooth].
func (f *smoother) isVeryFlat(at, step, stride int) bool {
	before, after := 0, 0
	for i := range 4 {
		p := at + i*stride
		before += int(f.pix[p-2*step]) - int(f.pix[p-3*step])
		after += int(f.pix[p+step]) - int(f.pix[p+2*step])
	}
	return absolute(before) < f.wideBeta && absolute(after) < f.wideBeta
}

// absolute returns the number without its sign.
//
// Parameters:
//   - v: the number.
func absolute(v int) int { return max(v, -v) }

// smoothWeak changes a maximum of two pixels at each side of an edge.
//
// Parameters:
//   - at, step, stride, limitAfter, limitBefore: refer to [smoother.smooth].
//   - limit: the largest change of the first pixels.
//   - isFlatBefore, isFlatAfter: the filter can change the second pixel at this side.
func (f *smoother) smoothWeak(at, step, stride, limit, limitAfter, limitBefore int, isFlatBefore, isFlatAfter bool) {
	pix, isFlat := f.pix, isFlatBefore && isFlatAfter
	largest := 3
	if isFlat {
		largest = 2
	}
	for i := range 4 {
		p := at + i*stride
		p1, p0, q0, q1 := int(pix[p-2*step]), int(pix[p-step]), int(pix[p]), int(pix[p+step])
		difference := q0 - p0
		if difference == 0 || f.alpha*absolute(difference)>>7 > largest {
			continue
		}
		difference *= 4
		if isFlat {
			difference += p1 - q1
		}
		change := min(max((difference+4)>>3, -limit), limit)
		pix[p-step], pix[p] = pixels.ClipUint8(p0+change), pixels.ClipUint8(q0-change)
		if isFlatBefore {
			if p2 := int(pix[p-3*step]); absolute(p1-p2) <= f.beta {
				pix[p-2*step] = pixels.ClipUint8(p1 - min(max((2*p1-p0-p2-change)>>1, -limitBefore), limitBefore))
			}
		}
		if isFlatAfter {
			if q2 := int(pix[p+2*step]); absolute(q1-q2) <= f.beta {
				pix[p+step] = pixels.ClipUint8(q1 - min(max((2*q1-q0-q2+change)>>1, -limitAfter), limitAfter))
			}
		}
	}
}

// These are the numbers that the strong filter adds before the shift, before and after the edge.
var (
	dithersBefore = [16]int{0x40, 0x50, 0x20, 0x60, 0x30, 0x50, 0x40, 0x30, 0x50, 0x40, 0x50, 0x30, 0x60, 0x20, 0x50, 0x40}
	dithersAfter  = [16]int{0x40, 0x30, 0x60, 0x20, 0x50, 0x30, 0x30, 0x40, 0x40, 0x40, 0x50, 0x30, 0x20, 0x60, 0x30, 0x40}
)

// smoothStrong changes 3 pixels at each side of an edge, or 2 for the chroma.
//
// Parameters:
//   - at, step, stride, dither: refer to [smoother.smooth].
//   - limit: the largest change of a pixel if the difference at the edge is not small.
func (f *smoother) smoothStrong(at, step, stride, dither, limit int) {
	for i := range 4 {
		p := at + i*stride
		// The edge is between v[3] and v[4].
		var v [8]int
		for j := range v {
			v[j] = int(f.pix[p+(j-4)*step])
		}
		strength := f.alpha * absolute(v[4]-v[3]) >> 7
		if v[4] == v[3] || strength > 1 {
			continue
		}
		most := 255
		if strength == 1 {
			most = limit
		}
		near := func(value, old int) int { return min(max(value, old-most), old+most) }
		addBefore, addAfter := dithersBefore[dither+i], dithersAfter[dither+i]
		p0 := near((25*(v[1]+v[5])+26*(v[2]+v[3]+v[4])+addBefore)>>7, v[3])
		q0 := near((25*(v[2]+v[6])+26*(v[3]+v[4]+v[5])+addAfter)>>7, v[4])
		p1 := near((25*(v[0]+v[4])+26*(v[1]+v[2]+p0)+addBefore)>>7, v[2])
		q1 := near((25*(v[3]+v[7])+26*(q0+v[5]+v[6])+addAfter)>>7, v[5])
		f.pix[p-2*step], f.pix[p-step], f.pix[p], f.pix[p+step] = byte(p1), byte(p0), byte(q0), byte(q1)
		if !f.isChroma {
			f.pix[p-3*step] = byte((25*p0 + 26*p1 + 51*v[1] + 26*v[0] + 64) >> 7)
			f.pix[p+2*step] = byte((25*q0 + 26*q1 + 51*v[6] + 26*v[7] + 64) >> 7)
		}
	}
}
