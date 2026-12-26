// Prediction from other frames for the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9recon.c, vp9_mc_template.c, vp9dsp.c and vp9dsp_template.c in FFmpeg 9.1.

package vp9

// taps has the factors for 8 adjacent samples, in units of 1/128.
type taps [8]int16

// interpolation has the filters for each type and for each distance from a sample, in units of 1/16 sample.
var interpolation = [4][16]taps{
	filterSmooth: {
		{0, 0, 0, 128, 0, 0, 0, 0}, {-3, -1, 32, 64, 38, 1, -3, 0}, {-2, -2, 29, 63, 41, 2, -3, 0}, {-2, -2, 26, 63, 43, 4, -4, 0},
		{-2, -3, 24, 62, 46, 5, -4, 0}, {-2, -3, 21, 60, 49, 7, -4, 0}, {-1, -4, 18, 59, 51, 9, -4, 0}, {-1, -4, 16, 57, 53, 12, -4, -1},
		{-1, -4, 14, 55, 55, 14, -4, -1}, {-1, -4, 12, 53, 57, 16, -4, -1}, {0, -4, 9, 51, 59, 18, -4, -1}, {0, -4, 7, 49, 60, 21, -3, -2},
		{0, -4, 5, 46, 62, 24, -3, -2}, {0, -4, 4, 43, 63, 26, -2, -2}, {0, -3, 2, 41, 63, 29, -2, -2}, {0, -3, 1, 38, 64, 32, -1, -3},
	},
	filterRegular: {
		{0, 0, 0, 128, 0, 0, 0, 0}, {0, 1, -5, 126, 8, -3, 1, 0}, {-1, 3, -10, 122, 18, -6, 2, 0}, {-1, 4, -13, 118, 27, -9, 3, -1},
		{-1, 4, -16, 112, 37, -11, 4, -1}, {-1, 5, -18, 105, 48, -14, 4, -1}, {-1, 5, -19, 97, 58, -16, 5, -1}, {-1, 6, -19, 88, 68, -18, 5, -1},
		{-1, 6, -19, 78, 78, -19, 6, -1}, {-1, 5, -18, 68, 88, -19, 6, -1}, {-1, 5, -16, 58, 97, -19, 5, -1}, {-1, 4, -14, 48, 105, -18, 5, -1},
		{-1, 4, -11, 37, 112, -16, 4, -1}, {-1, 3, -9, 27, 118, -13, 4, -1}, {0, 2, -6, 18, 122, -10, 3, -1}, {0, 1, -3, 8, 126, -5, 1, 0},
	},
	filterSharp: {
		{0, 0, 0, 128, 0, 0, 0, 0}, {-1, 3, -7, 127, 8, -3, 1, 0}, {-2, 5, -13, 125, 17, -6, 3, -1}, {-3, 7, -17, 121, 27, -10, 5, -2},
		{-4, 9, -20, 115, 37, -13, 6, -2}, {-4, 10, -23, 108, 48, -16, 8, -3}, {-4, 10, -24, 100, 59, -19, 9, -3}, {-4, 11, -24, 90, 70, -21, 10, -4},
		{-4, 11, -23, 80, 80, -23, 11, -4}, {-4, 10, -21, 70, 90, -24, 11, -4}, {-3, 9, -19, 59, 100, -24, 10, -4}, {-3, 8, -16, 48, 108, -23, 10, -4},
		{-2, 6, -13, 37, 115, -20, 9, -4}, {-2, 5, -10, 27, 121, -17, 7, -3}, {-1, 3, -6, 17, 125, -13, 5, -2}, {0, 1, -3, 8, 127, -7, 3, -1},
	},
	filterLinear: {
		{0, 0, 0, 128, 0, 0, 0, 0}, {0, 0, 0, 120, 8, 0, 0, 0}, {0, 0, 0, 112, 16, 0, 0, 0}, {0, 0, 0, 104, 24, 0, 0, 0},
		{0, 0, 0, 96, 32, 0, 0, 0}, {0, 0, 0, 88, 40, 0, 0, 0}, {0, 0, 0, 80, 48, 0, 0, 0}, {0, 0, 0, 72, 56, 0, 0, 0},
		{0, 0, 0, 64, 64, 0, 0, 0}, {0, 0, 0, 56, 72, 0, 0, 0}, {0, 0, 0, 48, 80, 0, 0, 0}, {0, 0, 0, 40, 88, 0, 0, 0},
		{0, 0, 0, 32, 96, 0, 0, 0}, {0, 0, 0, 24, 104, 0, 0, 0}, {0, 0, 0, 16, 112, 0, 0, 0}, {0, 0, 0, 8, 120, 0, 0, 0},
	},
}

// filterFunc filters a block of samples. The output is the filtered samples, or the mean value of them and of the samples that
// are already there.
//
// Parameters:
//   - dst: the output.
//   - src: the input, from the sample that is three steps before the first sample.
//   - step: the distance between the samples that the filter combines. It is 1 for the horizontal direction.
//   - width, height: the size of the block.
//   - f: the filter.
//   - mix: true for the mean value.
//   - most: the largest value of a sample.
type filterFunc[P sample] func(dst, src area[P], step, width, height int, f *taps, mix bool, most int32)

// apply applies a filter to samples.
//
// Parameters:
//   - pix: the samples, from the first one.
//   - step: the distance between them.
//   - f: the filter.
//   - most: the largest value of a sample.
func apply[P sample](pix []P, step int, f *taps, most int32) int32 {
	pix = pix[:7*step+1]
	total := int32(64)
	for i, factor := range f {
		total += int32(pix[i*step]) * int32(factor)
	}
	return int32(limit[uint16](total>>7, most))
}

// filterBlock is the plain version of [filterFunc].
//
// Parameters: refer to filterFunc.
func filterBlock[P sample](dst, src area[P], step, width, height int, f *taps, mix bool, most int32) {
	for y := range height {
		in, out := src.pix[y*src.stride:], dst.pix[y*dst.stride:][:width]
		for x := range out {
			v := P(apply(in[x:], step, f, most))
			if mix {
				v = mean2(out[x], v)
			}
			out[x] = v
		}
	}
}

// copyBlock copies samples, or calculates the mean values with the samples that are already there.
//
// Parameters: refer to [filterFunc].
func copyBlock[P sample](dst, src area[P], width, height int, mix bool) {
	for y := range height {
		in, out := src.pix[y*src.stride:][:width], dst.pix[y*dst.stride:][:width]
		if !mix {
			copy(out, in)
			continue
		}
		for x, v := range in {
			out[x] = mean2(out[x], v)
		}
	}
}

// reference is a picture that the current frame uses, with the scale for a picture of a different size.
type reference struct {
	*picture
	scaled  bool
	invalid bool // The size is not permitted.
	scale   axes // In units of 1/16384.
	step    axes // The distance between two samples of the prediction, in units of 1/16 sample.
}

// axes has a value for the horizontal direction and a value for the vertical direction.
type axes struct{ x, y int }

// newReference finds the scale of a reference.
//
// Parameters:
//   - p: the picture.
//   - width, height: the size of the current frame.
func newReference(p *picture, width, height int) reference {
	r := reference{picture: p, scaled: p.width != width || p.height != height}
	if r.scaled {
		r.invalid = 2*width < p.width || 2*height < p.height || width > 16*p.width || height > 16*p.height
		r.scale = axes{p.width << 14 / width, p.height << 14 / height}
		r.step = axes{r.scale.x >> 10, r.scale.y >> 10}
	}
	return r
}

// The sizes of the buffers for blocks that are partly outside a reference. A scaled block uses two times the size of the largest
// block, and the samples for the filter.
const (
	outsideStride = 160
	outsideRows   = 2*64 + 8
)

// inside returns a block of a reference. Outside the picture, the samples at its edges continue.
//
// Parameters:
//   - r: the reference.
//   - plane: the plane.
//   - x, y: the position of the first sample.
//   - width, height: the size of the block.
func (p *samplePainter[P]) inside(r *picture, plane, x, y, width, height int) area[P] {
	pix, stride := samplesOf[P](&r.samples)[plane], r.strides[plane]
	totalWidth, totalHeight := r.planeSize(plane)
	if x >= 0 && y >= 0 && x+width <= totalWidth && y+height <= totalHeight {
		return area[P]{pix[y*stride+x:], stride}
	}
	before := min(max(-x, 0), width)
	after := min(max(x+width-totalWidth, 0), width)
	for i := range height {
		row := pix[min(max(y+i, 0), totalHeight-1)*stride:][:totalWidth]
		out := p.outside[i*outsideStride:][:width]
		fill(out[:before], row[0])
		if before+after < width {
			copy(out[before:width-after], row[x+before:])
		}
		fill(out[width-after:], row[totalWidth-1])
	}
	return area[P]{p.outside[:], outsideStride}
}

// part is a rectangle of the current block that has one vector.
type part struct {
	plane         int
	x, y          int // The position in the block, in samples.
	width, height int
	total         axes // The size of the block in the plane.
}

// move makes the prediction of a part from one reference.
//
// Parameters:
//   - t: the tile. Its fields show the current block.
//   - r: the reference.
//   - a: the part.
//   - v: the vector.
//   - mix: true for the second reference. The result is then the mean value of both.
func (p *samplePainter[P]) move(t *tile, r *reference, a part, v vector, mix bool) {
	across, down := t.units(a.plane)
	x, y := 4*across*t.column+a.x, 4*down*t.row+a.y
	stride := t.picture.strides[a.plane]
	dst := area[P]{samplesOf[P](&t.picture.samples)[a.plane][y*stride+x:], stride}
	if r.scaled {
		p.moveScaled(t, r, a, v, dst, axes{x, y}, mix)
		return
	}

	// The unit of the vector is 1/16 sample for a plane with fewer samples than luma.
	dx, dy := int(v.x)*across, int(v.y)*down
	x, y = x+dx>>4, y+dy>>4
	filters := &interpolation[t.filter]
	horizontal, vertical := &filters[dx&15], &filters[dy&15]
	hasX, hasY := dx&15 != 0, dy&15 != 0
	switch {
	case hasX && hasY:
		src := p.inside(r.picture, a.plane, x-3, y-3, a.width+7, a.height+7)
		middle := area[P]{p.middle[:], 64}
		p.filter(middle, src, 1, a.width, a.height+7, horizontal, false, p.most)
		p.filter(dst, middle, 64, a.width, a.height, vertical, mix, p.most)
	case hasX:
		p.filter(dst, p.inside(r.picture, a.plane, x-3, y, a.width+7, a.height), 1, a.width, a.height, horizontal, mix, p.most)
	case hasY:
		src := p.inside(r.picture, a.plane, x, y-3, a.width, a.height+7)
		p.filter(dst, src, src.stride, a.width, a.height, vertical, mix, p.most)
	default:
		p.copy(dst, p.inside(r.picture, a.plane, x, y, a.width, a.height), a.width, a.height, mix)
	}
}

// moveScaled is move for a reference with a different size.
//
// Parameters:
//   - t, r, a, v, mix: refer to [samplePainter.move].
//   - dst: the samples of the part.
//   - at: the position of the part in the plane.
func (p *samplePainter[P]) moveScaled(t *tile, r *reference, a part, v vector, dst area[P], at axes, mix bool) {
	across, down := t.units(a.plane)
	x := scalePosition(int(v.x), at.x, a.x, a.total.x, 4*across*t.columns, r.scale.x, across == 1)
	y := scalePosition(int(v.y), at.y, a.y, a.total.y, 4*down*t.rows, r.scale.y, down == 1)
	width, height := ((a.width-1)*r.step.x+x&15)>>4+8, ((a.height-1)*r.step.y+y&15)>>4+8
	src := p.inside(r.picture, a.plane, x>>4-3, y>>4-3, width, height)

	filters := &interpolation[t.filter]
	for i := range height {
		in, out := src.pix[i*src.stride:], p.middle[64*i:][:a.width]
		position := x & 15
		for j := range out {
			out[j] = P(apply(in[position>>4:], 1, &filters[position&15], p.most))
			position += r.step.x
		}
	}
	position := y & 15
	for i := range a.height {
		row := area[P]{dst.pix[i*dst.stride:], dst.stride}
		filterBlock(row, area[P]{p.middle[position>>4*64:], 64}, 64, a.width, 1, &filters[position&15], mix, p.most)
		position += r.step.y
	}
}

// scalePosition calculates a coordinate in a reference with a different size, in units of 1/16 sample. The errors of the
// divisions are the same as those of the reference decoder.
//
// Parameters:
//   - v: the component of the vector.
//   - at: the coordinate in the current frame.
//   - offset: the coordinate in the block.
//   - total: the size of the block.
//   - most: the size of the frame. It is a multiple of 8 samples of luma.
//   - scale: refer to [reference].
//   - small: the plane has fewer samples than luma.
func scalePosition(v, at, offset, total, most, scale int, small bool) int {
	apply := func(v int) int { return v * scale >> 14 }
	unit := 8
	if small {
		unit = 16
	}
	v = min(max(v, -(at+total-offset+4)*unit), (most-at+offset+3)*unit)
	if small {
		return apply(v) + apply(16*at)&^15 + apply(32*at)&15
	}
	return apply(2*v) + apply(16*at)
}

// predictMotion makes the prediction of the current block.
//
// Parameters:
//   - t: the tile.
func (p *samplePainter[P]) predictMotion(t *tile) {
	b := &t.block
	for i := range 1 + number(b.compound) {
		r := &t.sources[b.references[i]]
		for plane := range 3 {
			across, down := t.units(plane)
			total := axes{4 * across * b.width, 4 * down * b.height}
			if !b.isSmall() {
				p.move(t, r, part{plane, 0, 0, total.x, total.y, total}, b.vectors[0][i], i > 0)
				continue
			}
			// The parts have the size 8x4 if that gives the same samples. This is faster than two smaller parts.
			width := 4
			if b.size == size8x4 && !r.scaled {
				width = total.x
			}
			for y := 0; y < total.y; y += 4 {
				for x := 0; x < total.x; x += width {
					v := t.smallVector(i, plane, x>>2, y>>2)
					p.move(t, r, part{plane, x, y, width, 4, total}, v, i > 0)
				}
			}
		}
	}
}

// smallVector returns the vector for 4x4 samples of a block that has several vectors.
//
// Parameters:
//   - list: 0 for the first reference and 1 for the second one.
//   - plane: the plane.
//   - x, y: the position in units of 4 samples.
func (t *tile) smallVector(list, plane, x, y int) vector {
	across, down := t.units(plane)
	at := func(i int) vector { return t.vectors[i][list] }
	switch {
	case across == 2 && down == 2:
		return at(2*y + x)
	case across == 2:
		return meanVector(at(x), at(2+x))
	case down == 2:
		// The reference decoder uses the incorrect vectors for the second row.
		return meanVector(at(y), at(y+1))
	}
	total := [2]int{}
	for i := range 4 {
		total[0], total[1] = total[0]+int(at(i).x), total[1]+int(at(i).y)
	}
	return vector{divideRound(total[0], 4), divideRound(total[1], 4)}
}

// meanVector returns the mean value of two vectors.
//
// Parameters:
//   - a, b: the vectors.
func meanVector(a, b vector) vector {
	return vector{divideRound(int(a.x)+int(b.x), 2), divideRound(int(a.y)+int(b.y), 2)}
}

// divideRound divides a number and selects the nearest result. If there are two, the result is the one with the larger
// distance from zero.
//
// Parameters:
//   - v: the number.
//   - by: the divisor. It must be an even number.
func divideRound(v, by int) int16 {
	if v < 0 {
		return int16((v - by/2) / by)
	}
	return int16((v + by/2) / by)
}
