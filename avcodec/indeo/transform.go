// Transforms and motion compensation for Indeo Video Interactive 4 and 5
// Copyright (c) 2009-2011 Maxim Poliakovski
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

// Ported to Go from libavcodec/ivi_dsp.c in FFmpeg 9.1.

package indeo

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// line has the coefficients of a row or a column.
type line = [8]int32

// transform changes the coefficients of a block to samples. The columns are first, and then the rows.
type transform struct {
	size      int
	columns   func(v *line) // These are nil if there is no transform in this direction.
	rows      func(v *line)
	isScaled  bool // Two times the first half of the coefficients in the first half of the columns.
	isRounded bool // The result is two times the samples.
	// The next items are for a block that has only the first coefficient.
	shift     int  // The first coefficient has this number of bits more than a sample.
	allRows   bool // All rows get the sample. If not, only the first row gets it.
	allColumn bool // All columns get the sample.
}

// The transforms of the two codecs.
var (
	haar2D8     = &transform{size: 8, columns: haar8, rows: haar8, isScaled: true, shift: 3, allRows: true, allColumn: true}
	haarRow8    = &transform{size: 8, rows: haar8, shift: 3, allRows: true, allColumn: true}
	haarColumn8 = &transform{size: 8, columns: haar8, shift: 3, allRows: true, allColumn: true}
	noTransform = &transform{size: 8}
	slant2D8    = &transform{size: 8, columns: slant8, rows: slant8, isRounded: true, shift: 1, allRows: true, allColumn: true}
	slantRow8   = &transform{size: 8, rows: slant8, isRounded: true, shift: 1, allColumn: true}
	slantCol8   = &transform{size: 8, columns: slant8, isRounded: true, shift: 1, allRows: true}
	haar2D4     = &transform{size: 4, columns: haar4, rows: haar4, isScaled: true, shift: 3, allRows: true, allColumn: true}
	slant2D4    = &transform{size: 4, columns: slant4, rows: slant4, isRounded: true, shift: 1, allRows: true, allColumn: true}
	haarRow4    = &transform{size: 4, rows: haar4, shift: 3, allRows: true, allColumn: true}
	haarColumn4 = &transform{size: 4, columns: haar4, shift: 3, allRows: true, allColumn: true}
	slantRow4   = &transform{size: 4, rows: slant4, isRounded: true, shift: 1, allColumn: true}
	slantCol4   = &transform{size: 4, columns: slant4, isRounded: true, shift: 1, allRows: true}
)

// apply writes the samples of a block.
//
// Parameters:
//   - dst: gets the samples.
//   - stride: the distance between two rows of dst.
//   - block: the coefficients. The function changes them.
//   - columns: bit x is one if column x has a coefficient.
func (t *transform) apply(dst []int16, stride int, block *[64]int32, columns uint) {
	size := t.size
	var v line
	if t.columns != nil {
		for x := range size {
			if columns>>uint(x)&1 == 0 {
				continue
			}
			for y := range size {
				v[y] = block[y*size+x]
			}
			if t.isScaled && x < size/2 {
				for y := range size / 2 {
					v[y] *= 2
				}
			}
			t.columns(&v)
			for y := range size {
				block[y*size+x] = v[y]
			}
		}
	}
	for y := range size {
		row, out := block[y*size:][:size], dst[y*stride:][:size]
		if t.rows != nil {
			copy(v[:], row)
			if v[0]|v[1]|v[2]|v[3]|v[4]|v[5]|v[6]|v[7] != 0 {
				t.rows(&v)
			}
			row = v[:size]
		}
		if t.isRounded {
			for x, sample := range row {
				out[x] = int16((sample + 1) >> 1)
			}
		} else {
			for x, sample := range row {
				out[x] = int16(sample)
			}
		}
	}
}

// fill writes the samples of a block that has only the first coefficient.
//
// Parameters:
//   - dst: gets the samples.
//   - stride: the distance between two rows of dst.
//   - first: the coefficient.
func (t *transform) fill(dst []int16, stride int, first int32) {
	if t.isRounded {
		first++
	}
	sample := int16(first >> uint(t.shift))
	for y := range t.size {
		row := dst[y*stride:][:t.size]
		clear(row)
		if y > 0 && !t.allRows {
			continue
		}
		row[0] = sample
		if t.allColumn {
			for x := range row {
				row[x] = sample
			}
		}
	}
}

// half2 returns half of the sum and half of the difference of two numbers.
//
// Parameters:
//   - a, b: the numbers.
func half2(a, b int32) (sum, difference int32) { return (a + b) >> 1, (a - b) >> 1 }

// haar8 is the inverse Haar transform with eight numbers.
//
// Parameters:
//   - v: the numbers.
func haar8(v *line) {
	a, e := v[0]+v[1], v[0]-v[1]
	a, c := half2(a, v[2])
	e, g := half2(e, v[3])
	s4, s5, s6, s7 := v[4], v[5], v[6], v[7]
	v[0], v[1] = half2(a, s4)
	v[2], v[3] = half2(c, s5)
	v[4], v[5] = half2(e, s6)
	v[6], v[7] = half2(g, s7)
}

// haar4 is the inverse Haar transform with four numbers.
//
// Parameters:
//   - v: the numbers.
func haar4(v *line) {
	a, c := half2(v[0], v[1])
	s2, s3 := v[2], v[3]
	v[0], v[1] = half2(a, s2)
	v[2], v[3] = half2(c, s3)
}

// reflect is a reflection of the slant transform with the factors 1/2 and 5/4.
//
// Parameters:
//   - a, b: the numbers.
func reflect(a, b int32) (int32, int32) { return (a+b*2+2)>>2 + a, (a*2-b+2)>>2 - b }

// slant8 is the inverse slant transform with eight numbers.
//
// Parameters:
//   - v: the numbers.
func slant8(v *line) {
	// A reflection with the factors 1/2 and 7/8.
	d := v[3] + (v[1]*4-v[3]+4)>>3
	e := v[1] + (-v[1]-v[3]*4+4)>>3

	a, e := v[0]+e, v[0]-e
	b, f := v[4]+v[5], v[4]-v[5]
	g, c := v[7]+v[6], v[7]-v[6]
	d, h := d+v[2], d-v[2]

	a, b = a+b, a-b
	d, c = reflect(d, c)
	e, f = e+f, e-f
	h, g = reflect(h, g)

	v[0], v[3] = a+d, a-d
	v[1], v[2] = b+c, b-c
	v[4], v[7] = e+h, e-h
	v[5], v[6] = f+g, f-g
}

// slant4 is the inverse slant transform with four numbers.
//
// Parameters:
//   - v: the numbers.
func slant4(v *line) {
	a, b := v[0]+v[2], v[0]-v[2]
	d, c := reflect(v[1], v[3])
	v[0], v[3] = a+d, a-d
	v[1], v[2] = b+c, b-c
}

// The bits of the type of a motion vector. Other types have no effect.
const (
	halfX      = 1 << iota // Between two columns.
	halfY                  // Between two rows.
	fullPixel  = 0
	noMovement = -1 // There is no reference.
)

// predict writes or adds a prediction to a block.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows of dst.
//   - src: the reference.
//   - srcStride: the distance between two rows of src.
//   - size: the number of rows and columns.
//   - kind: the type of the motion vector.
//   - isAdded: true if the function must add the prediction to dst.
func predict(dst []int16, stride int, src []int16, srcStride, size, kind int, isAdded bool) {
	var keep int16
	if isAdded {
		keep = -1
	}
	for y := range size {
		out, in := dst[y*stride:][:size], src[y*srcStride:]
		switch kind {
		case fullPixel:
			in = in[:size]
			for x := range out {
				out[x] = out[x]&keep + in[x]
			}
		case halfX:
			in = in[:size+1]
			for x := range out {
				out[x] = out[x]&keep + int16((int32(in[x])+int32(in[x+1]))>>1)
			}
		case halfY:
			below := in[srcStride:][:size]
			in = in[:size]
			for x := range out {
				out[x] = out[x]&keep + int16((int32(in[x])+int32(below[x]))>>1)
			}
		case halfX | halfY:
			below := in[srcStride:][:size+1]
			in = in[:size+1]
			for x := range out {
				sum := int32(in[x]) + int32(in[x+1]) + int32(below[x]) + int32(below[x+1])
				out[x] = out[x]&keep + int16(sum>>2)
			}
		}
	}
}

// predictAverage writes or adds the average of two predictions to a block. The parameters are the same as for [predict].
func predictAverage(dst []int16, stride int, first, second []int16, srcStride, size, firstKind, secondKind int, isAdded bool) {
	var sum [64]int16
	predict(sum[:], size, first, srcStride, size, firstKind, false)
	predict(sum[:], size, second, srcStride, size, secondKind, true)
	for i := range sum {
		sum[i] >>= 1
	}
	predict(dst, stride, sum[:], size, size, fullPixel, isAdded)
}

// toSample changes a number of a band to a sample.
//
// Parameters:
//   - v: the number.
func toSample(v int) uint8 { return pixels.ClipUint8(v + gray) }

// copyBand writes a plane that has only one band.
//
// Parameters:
//   - f: gets the plane.
//   - number: the number of the plane.
//   - p: the plane.
func copyBand(f *avutil.Frame, number int, p *plane) {
	b := &p.bands[0]
	for y := range p.height {
		row := picture.Row(f, number, y)[:p.width]
		src := b.current[y*b.stride:][:p.width]
		for x, v := range src {
			row[x] = toSample(int(v))
		}
	}
}

// joinHaar writes a plane that has four bands from the Haar transform.
//
// Parameters:
//   - f: gets the plane with the number zero.
//   - p: the plane.
func joinHaar(f *avutil.Frame, p *plane) {
	for y := 0; y < p.height; y += 2 {
		upper, lower := picture.Row(f, 0, y), picture.Row(f, 0, y+1)
		var in [4][]int16
		for i := range in {
			in[i] = p.bands[i].current[y/2*p.bands[i].stride:]
		}
		for x := 0; x < p.width; x += 2 {
			b0, b1, b2, b3 := int(in[0][x/2]), int(in[1][x/2]), int(in[2][x/2]), int(in[3][x/2])
			upper[x] = toSample((b0 + b1 + b2 + b3 + 2) >> 2)
			upper[x+1] = toSample((b0 + b1 - b2 - b3 + 2) >> 2)
			lower[x] = toSample((b0 - b1 + b2 - b3 + 2) >> 2)
			lower[x+1] = toSample((b0 - b1 - b2 + b3 + 2) >> 2)
		}
	}
}

// joiner joins the four bands of the wavelet transform with the filters 5/3. It first filters the columns. This gives the low
// and the high frequencies of an even row and of an odd row. Then it filters these rows.
type joiner struct {
	low, high [2][]int // The rows, with one more number before and after them.
	// extra has the numbers that the original decoder adds to the low frequencies of the left pixel in the filter of a row. They
	// are zero for an even row.
	extra [2][]int
}

// join53 writes a plane that has four bands from the wavelet transform.
//
// Parameters:
//   - f: gets the plane with the number zero.
//   - p: the plane.
func (j *joiner) join53(f *avutil.Frame, p *plane) {
	width := (p.width + 1) / 2
	if len(j.low[0]) != width+2 {
		for i := range j.low {
			j.low[i], j.high[i], j.extra[i] = make([]int, width+2), make([]int, width+2), make([]int, width)
		}
	}
	for y := 0; y < p.height; y += 2 {
		filterColumns(j.low, j.extra[1], &p.bands[0], &p.bands[1], y/2, width, (p.height+1)/2)
		filterColumns(j.high, nil, &p.bands[2], &p.bands[3], y/2, width, (p.height+1)/2)
		for i := range j.low {
			low, high, extra, row := j.low[i], j.high[i], j.extra[i], picture.Row(f, 0, y+i)
			for x := range width {
				left, right := low[x+1]+extra[x], low[x+2]
				before, middle, after := high[x], high[x+1], high[x+2]
				row[2*x] = toSample((4*left + 2*(before+middle)) >> 6)
				row[2*x+1] = toSample((2*(left+right) + before - 6*middle + after) >> 6)
			}
		}
	}
}

// filterColumns calculates an even and an odd row from a band with low frequencies and a band with high frequencies.
//
// Parameters:
//   - rows: gets the two rows. The results are four times the samples.
//   - extra: gets the part of the filter for the high frequencies of the odd row without the row below. It can be nil.
//   - low, high: the bands.
//   - y: the number of the row in the bands.
//   - width, height: the size of the bands.
func filterColumns(rows [2][]int, extra []int, low, high *band, y, width, height int) {
	row := func(b *band, y int) []int16 { return b.current[min(max(y, 0), height-1)*b.stride:][:width] }
	l, lowBelow := row(low, y), row(low, y+1)
	above, h, below := row(high, y-1), row(high, y), row(high, y+1)
	even, odd := rows[0], rows[1]
	for x := range width {
		a, b, c := int(above[x]), int(h[x]), int(below[x])
		even[x+1] = 2 * (2*int(l[x]) + a + b)
		odd[x+1] = 2*(int(l[x])+int(lowBelow[x])) + a - 6*b + c
		if extra != nil {
			extra[x] = a - 6*b
		}
	}
	for _, r := range rows {
		r[0], r[width+1] = r[1], r[width]
	}
}
