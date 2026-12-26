// The calculations of the filter colorspace.
// Copyright (c) 2016 Ronald S. Bultje <rsbultje@gmail.com>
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

// Ported to Go from libavfilter/vf_colorspace.c, libavfilter/colorspace.c and libavfilter/colorspacedsp_template.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// matrix3 is a matrix with three rows and three columns.
type matrix3 [3][3]float64

// inverse returns the inverse matrix.
func (m matrix3) inverse() (out matrix3) {
	out = matrix3{
		{float64(m[1][1]*m[2][2]) - float64(m[2][1]*m[1][2]), -(float64(m[0][1]*m[2][2]) - float64(m[2][1]*m[0][2])), float64(m[0][1]*m[1][2]) - float64(m[1][1]*m[0][2])},
		{-(float64(m[1][0]*m[2][2]) - float64(m[2][0]*m[1][2])), float64(m[0][0]*m[2][2]) - float64(m[2][0]*m[0][2]), -(float64(m[0][0]*m[1][2]) - float64(m[1][0]*m[0][2]))},
		{float64(m[1][0]*m[2][1]) - float64(m[2][0]*m[1][1]), -(float64(m[0][0]*m[2][1]) - float64(m[2][0]*m[0][1])), float64(m[0][0]*m[1][1]) - float64(m[1][0]*m[0][1])},
	}
	scale := 1 / (float64(m[0][0]*out[0][0]) + float64(m[1][0]*out[0][1]) + float64(m[2][0]*out[0][2]))
	for i := range out {
		for j := range out[i] {
			out[i][j] *= scale
		}
	}
	return out
}

// times returns the product of two matrices.
//
// Parameters:
//   - b: the matrix that is the first to change a vector.
func (m matrix3) times(b matrix3) (out matrix3) {
	for i := range out {
		for j := range out[i] {
			out[i][j] = float64(m[i][0]*b[0][j]) + float64(m[i][1]*b[1][j]) + float64(m[i][2]*b[2][j])
		}
	}
	return out
}

// apply multiplies a vector.
//
// Parameters:
//   - v: the vector.
func (m matrix3) apply(v [3]float64) (out [3]float64) {
	for i, row := range m {
		out[i] = float64(row[0]*v[0]) + float64(row[1]*v[1]) + float64(row[2]*v[2])
	}
	return out
}

// coneMatrices convert a color to the response of the eye, for the adaption to a different white point. They are the matrices of Bradford
// and von Kries.
var coneMatrices = []matrix3{
	{{0.8951, 0.2664, -0.1614}, {-0.7502, 1.7135, 0.0367}, {0.0389, -0.0685, 1.0296}},
	{{0.40024, 0.70760, -0.08081}, {-0.22630, 1.16532, 0.04570}, {0, 0, 0.91822}},
}

// parts returns the parts X, Y and Z of a color with the sum 1.
//
// Parameters:
//   - c: the color.
func parts(c avutil.Chromaticity) [3]float64 {
	x, y := c.X.Float(), c.Y.Float()
	return [3]float64{x, y, 1 - x - y}
}

// gamutToXYZ returns the matrix that converts red, green and blue to the CIE XYZ color space.
//
// Parameters:
//   - g: the primaries.
func gamutToXYZ(g avutil.Gamut) (out matrix3) {
	for i, primary := range [3]avutil.Chromaticity{g.Red, g.Green, g.Blue} {
		v := parts(primary)
		out[0][i], out[1][i], out[2][i] = v[0]/v[1], 1, v[2]/v[1]
	}
	scale := out.inverse().apply(parts(g.White))
	for i := range out {
		for j := range out[i] {
			out[i][j] *= scale[j]
		}
	}
	return out
}

// gamutSteps returns the calculation that changes the primaries.
//
// Parameters:
//   - from, to: the primaries.
//   - adaption: an index of coneMatrices. A larger number means no adaption to the white point.
func gamutSteps(from, to avutil.Gamut, adaption int) (steps [3]wordMix) {
	m := gamutToXYZ(from)
	if from.White != to.White && adaption < len(coneMatrices) {
		cone := coneMatrices[adaption]
		source, target := cone.apply(parts(from.White)), cone.apply(parts(to.White))
		var scale matrix3
		for i := range scale {
			scale[i][i] = target[i] / source[i]
		}
		m = cone.inverse().times(scale.times(cone)).times(m)
	}
	m = gamutToXYZ(to).inverse().times(m)
	for i := range steps {
		for j := range m[i] {
			m[i][j] *= 1 << 14
		}
		steps[i] = newWordMix(m[i], 14, [3]int{}, 0, math.MinInt16, math.MaxInt16)
	}
	return steps
}

// signalLevels contains the range of the values in a picture.
type signalLevels struct {
	depth          int
	shiftX, shiftY int    // The chroma planes are smaller than the luma plane by these powers of two.
	black          int    // The luma for black.
	sizes          [3]int // The distance between the lowest and the highest value of Y, U and V.
}

// newSignalLevels returns the levels for a format.
//
// Parameters:
//   - format: the pixel format.
//   - colorRange: the range. The range is limited if it is not known.
func newSignalLevels(format avutil.PixelFormat, colorRange avutil.ColorRange) signalLevels {
	d := format.Descriptor()
	l := signalLevels{depth: d.Component[0].Depth, shiftX: d.ChromaShiftX, shiftY: d.ChromaShiftY}
	unit := 1 << (l.depth - 8)
	if colorRange == avutil.RangeFull {
		l.sizes = [3]int{256*unit - 1, 256*unit - 1, 256*unit - 1}
	} else {
		l.black, l.sizes = 16*unit, [3]int{219 * unit, 224 * unit, 224 * unit}
	}
	return l
}

// offsets returns the values of Y, U and V for black.
func (l signalLevels) offsets() [3]int {
	middle := 128 << (l.depth - 8)
	return [3]int{l.black, middle, middle}
}

// wordMix is the calculation of one color component from three components.
type wordMix struct {
	factors   [3]int16
	round     int32 // The function adds this number to the sum of the products.
	shift     int   // The number of bits that the function removes from the sum.
	offset    int32 // The function adds this number to the result.
	low, high int16 // The limits of the result.
}

// newWordMix returns a calculation.
//
// Parameters:
//   - factors: the factors. The function rounds them to integers.
//   - shift: the number of bits after the point.
//   - subtract: the numbers to subtract from the three components.
//   - offset: the number to add to the result.
//   - low, high: the limits of the result.
func newWordMix(factors [3]float64, shift int, subtract [3]int, offset, low, high int) wordMix {
	m := wordMix{round: 1 << (shift - 1), shift: shift, offset: int32(offset), low: int16(low), high: int16(high)}
	for i, f := range factors {
		m.factors[i] = int16(int64(math.RoundToEven(f)))
		m.round -= int32(m.factors[i]) * int32(subtract[i])
	}
	return m
}

// decodeSteps returns the calculation of red, green and blue.
//
// Parameters:
//   - m: the matrix.
//   - from: the levels of the picture.
func decodeSteps(m matrix3, from signalLevels) (steps [3]wordMix) {
	// FFmpeg expects that two factors are zero, and that the luma has the same effect on each color.
	m[0][1], m[2][2] = 0, 0
	m[1][0], m[2][0] = m[0][0], m[0][0]
	for i := range steps {
		var factors [3]float64
		for j := range factors {
			factors[j] = float64(int(lightUnit)<<(from.depth-1)) * m[i][j] / float64(from.sizes[j])
		}
		steps[i] = newWordMix(factors, from.depth-1, from.offsets(), 0, math.MinInt16, math.MaxInt16)
	}
	return steps
}

// encodeSteps returns the calculation of Y, U and V.
//
// Parameters:
//   - m: the matrix.
//   - to: the levels of the picture.
func encodeSteps(m matrix3, to signalLevels) (steps [3]wordMix) {
	m[2][0] = m[1][2] // FFmpeg expects that these factors are equal.
	offsets, shift := to.offsets(), 29-to.depth
	for i := range steps {
		var factors [3]float64
		for j := range factors {
			factors[j] = float64(to.sizes[i]<<shift) * m[i][j] / lightUnit
		}
		steps[i] = newWordMix(factors, shift, [3]int{}, offsets[i], 0, 1<<to.depth-1)
	}
	return steps
}

// directSteps returns the calculation of Y, U and V from different values of Y, U and V.
//
// Parameters:
//   - m: the matrix.
//   - from, to: the levels of the pictures.
func directSteps(m matrix3, from, to signalLevels) (steps [3]wordMix) {
	m[1][0], m[2][0] = 0, 0 // FFmpeg expects that these factors are zero.
	offsets := to.offsets()
	for i := range steps {
		var factors [3]float64
		for j := range factors {
			factors[j] = float64(float64(16384*m[i][j])*float64(to.sizes[i])) * float64(int(1)<<from.depth) / float64(from.sizes[j]<<to.depth)
		}
		steps[i] = newWordMix(factors, 14+from.depth-to.depth, from.offsets(), offsets[i], 0, 1<<to.depth-1)
	}
	return steps
}

// standardPlan is a conversion between two color standards.
type standardPlan struct {
	from, to signalLevels
	copies   bool       // The conversion does not change the values.
	direct   bool       // The conversion does not calculate red, green and blue.
	planes   [3]wordMix // The calculation for a direct conversion.

	decode         [3]wordMix      // The calculation of red, green and blue.
	linear, signal *[1 << 16]int16 // The tables between the signal and the light. They are nil if the light does not change.
	gamut          *[3]wordMix     // The change of the primaries, or nil.
	encode         [3]wordMix      // The calculation of Y, U and V.
	dither         *[3]errorSpreader
	memory         *standardRows
}

// standardRows contains the memory for some rows.
type standardRows struct {
	input, wide      [3][]int16    // Y, U and V.
	chroma, repeated [3][]int16    // The current rows for U and V, with the length of the plane and with the length of the picture.
	colors           [2][3][]int16 // Red, green and blue for two rows.
	spare            [3][]int16
	means            [3][]int16 // The colors for the chroma planes.
	output           []int16
}

// newStandardRows returns the memory.
//
// Parameters:
//   - width: the width of the picture.
func newStandardRows(width int) *standardRows {
	m := &standardRows{output: make([]int16, width)}
	for _, rows := range []*[3][]int16{&m.input, &m.wide, &m.colors[0], &m.colors[1], &m.spare, &m.means} {
		for i := range rows {
			rows[i] = make([]int16, width)
		}
	}
	return m
}

// readWords returns a row of values with 16 bits.
//
// Parameters:
//   - row: the row in the picture.
//   - depth: the number of bits in a value.
//   - memory: memory for the result.
func readWords(row []byte, depth int, memory []int16) []int16 {
	if depth > 8 {
		return avutil.View[int16](row)
	}
	memory = memory[:len(row)]
	widen.Best(avutil.View[uint16](avutil.Bytes(memory)), row)
	return memory
}

// writeRow calculates a row of the output.
//
// Parameters:
//   - dst: receives the row.
//   - step: the calculation.
//   - depth: the number of bits in a value.
//   - src: the three components.
//   - memory: memory for the row.
func writeRow(dst []byte, step *wordMix, depth int, src *[3][]int16, memory []int16) {
	if depth > 8 {
		mixWords.Best(avutil.View[int16](dst), src[0], src[1], src[2], step)
		return
	}
	memory = memory[:len(dst)]
	mixWords.Best(memory, src[0], src[1], src[2], step)
	narrow.Best(dst, avutil.View[uint16](avutil.Bytes(memory)))
}

// convert converts a frame.
//
// Parameters:
//   - out: receives the picture.
//   - in: the frame.
func (p *standardPlan) convert(out, in *avutil.Frame) {
	dst, src := pixels.PlaneRows(out), pixels.PlaneRows(in)
	for y := 0; y < in.Height; y += 2 {
		if p.direct {
			p.convertDirect(dst, src, y)
		} else {
			p.convertPair(dst, src, y)
		}
	}
	if p.dither != nil {
		for i := range p.dither {
			p.dither[i].reset()
		}
	}
}

// readChroma reads U and V for a row of the picture. It repeats the values if the rows are shorter than the picture. The result is in
// the memory of the plan, but only if this is necessary.
//
// Parameters:
//   - src: the planes.
//   - y: the row of the picture.
func (p *standardPlan) readChroma(src []pixels.RowSet, y int) {
	m := p.memory
	for i := 1; i < 3; i++ {
		m.chroma[i] = readWords(src[i].Row(y>>p.from.shiftY), p.from.depth, m.input[i])
		m.repeated[i] = m.chroma[i]
		if p.from.shiftX > 0 {
			m.repeated[i] = m.wide[i]
			repeatWords.Best(m.wide[i], m.chroma[i])
		}
	}
}

// convertDirect converts two rows without the calculation of red, green and blue.
//
// Parameters:
//   - dst, src: the planes.
//   - y: the first row.
func (p *standardPlan) convertDirect(dst, src []pixels.RowSet, y int) {
	m := p.memory
	for row := y; row < y+2; row++ {
		if row == y || p.from.shiftY == 0 {
			p.readChroma(src, row)
			m.chroma[0] = m.chroma[1] // The luma has no effect on the chroma. Thus the function can read any row.
			for i := 1; i < 3; i++ {
				writeRow(dst[i].Row(row>>p.from.shiftY), &p.planes[i], p.to.depth, &m.chroma, m.output)
			}
		}
		m.repeated[0] = readWords(src[0].Row(row), p.from.depth, m.input[0])
		writeRow(dst[0].Row(row), &p.planes[0], p.to.depth, &m.repeated, m.output)
	}
}

// convertPair converts two rows.
//
// Parameters:
//   - dst, src: the planes.
//   - y: the first row.
func (p *standardPlan) convertPair(dst, src []pixels.RowSet, y int) {
	m := p.memory
	for i := range m.colors {
		if i == 0 || p.from.shiftY == 0 {
			p.readChroma(src, y+i)
		}
		luma := readWords(src[0].Row(y+i), p.from.depth, m.input[0])
		colors := &m.colors[i]
		for k := range colors {
			mixWords.Best(colors[k], luma, m.repeated[1], m.repeated[2], &p.decode[k])
		}
		if p.linear == nil {
			continue
		}
		applyLight(colors, p.linear)
		if p.gamut != nil {
			for k := range colors {
				mixWords.Best(m.spare[k], colors[0], colors[1], colors[2], &p.gamut[k])
			}
			*colors, m.spare = m.spare, *colors
		}
		applyLight(colors, p.signal)
	}
	if p.dither != nil {
		p.writeDithered(dst, y)
		return
	}
	for i := range m.colors {
		writeRow(dst[0].Row(y+i), &p.encode[0], p.to.depth, &m.colors[i], m.output)
	}
	for i := range 2 >> p.to.shiftY {
		colors := p.meanColors(i)
		for plane := 1; plane < 3; plane++ {
			writeRow(dst[plane].Row(y>>p.to.shiftY+i), &p.encode[plane], p.to.depth, &colors, m.output)
		}
	}
}

// meanColors returns the colors for a row of the chroma planes.
//
// Parameters:
//   - i: the index of the chroma row for the current two rows.
func (p *standardPlan) meanColors(i int) [3][]int16 {
	m := p.memory
	if p.to.shiftX == 0 {
		return m.colors[i]
	}
	last := i // The last row for the mean value.
	if p.to.shiftY > 0 {
		last = 1
	}
	means := m.means
	for k := range means {
		a, b := m.colors[i][k], m.colors[last][k]
		mean := means[k][:len(a)/2]
		meanWords.Best(mean, a, b) // If the two rows are equal, the result is the same as the mean value of two pixels.
		means[k] = mean
	}
	return means
}

// applyLight changes the colors with a table.
//
// Parameters:
//   - colors: the rows for red, green and blue.
//   - table: a result of lightTable.
func applyLight(colors *[3][]int16, table *[1 << 16]int16) {
	for _, row := range colors {
		for x, v := range row {
			row[x] = table[uint16(v)]
		}
	}
}

// writeDithered calculates two rows of the output. It gives the rounding errors to the adjacent pixels.
//
// Parameters:
//   - dst: the planes.
//   - y: the first row.
func (p *standardPlan) writeDithered(dst []pixels.RowSet, y int) {
	colors, width := &p.memory.colors, len(p.memory.output)
	luma := &p.dither[0]
	if p.to.shiftY == 0 {
		for i := range colors {
			for x := range width {
				luma.put(dst[0].Row(y+i), i, x, &p.encode[0], &colors[i])
			}
		}
	} else {
		// As in FFmpeg, the order of the pixels is the order of the chroma. This has an effect on the errors.
		for x := 0; x < width; x += 2 {
			for i := range colors {
				luma.put(dst[0].Row(y+i), i, x, &p.encode[0], &colors[i])
				luma.put(dst[0].Row(y+i), i, x+1, &p.encode[0], &colors[i])
			}
		}
	}
	for i := range 2 >> p.to.shiftY {
		means, row := p.meanColors(i), y>>p.to.shiftY+i
		for plane := 1; plane < 3; plane++ {
			for x := range means[0] {
				p.dither[plane].put(dst[plane].Row(row), row&1, x, &p.encode[plane], &means)
			}
		}
	}
}

// errorSpreader calculates a plane and gives the rounding errors to the adjacent pixels. This is the method of Floyd and Steinberg.
type errorSpreader struct {
	rows  [2][]int32 // The errors for two rows. They have one more element at each end.
	depth int
	round int32
}

// newErrorSpreaders returns the memory for the three planes.
//
// Parameters:
//   - to: the levels of the output.
//   - width: the width of the picture.
func newErrorSpreaders(to signalLevels, width int) *[3]errorSpreader {
	var planes [3]errorSpreader
	for i := range planes {
		size := width
		if i > 0 {
			size >>= to.shiftX
		}
		planes[i] = errorSpreader{[2][]int32{make([]int32, size+2), make([]int32, size+2)}, to.depth, 1 << (28 - to.depth)}
		planes[i].reset()
	}
	return &planes
}

// reset removes the errors.
func (e *errorSpreader) reset() {
	for _, row := range e.rows {
		for x := range row {
			row[x] = e.round
		}
	}
}

// put calculates one value.
//
// Parameters:
//   - dst: the row that receives the value.
//   - line: the index of the row in the errors.
//   - x: the position in the row.
//   - step: the calculation.
//   - colors: the rows for red, green and blue.
func (e *errorSpreader) put(dst []byte, line, x int, step *wordMix, colors *[3][]int16) {
	now, next := e.rows[line][x:][:3], e.rows[1-line][x:][:3]
	sum := now[1] + int32(colors[0][x])*int32(step.factors[0]) + int32(colors[1][x])*int32(step.factors[1]) + int32(colors[2][x])*int32(step.factors[2])
	difference := sum&(2*e.round-1) - e.round
	now[1] = e.round
	now[2] += (difference*7 + 8) >> 4
	next[0] += (difference*3 + 8) >> 4
	next[1] += (difference*5 + 8) >> 4
	next[2] += (difference + 8) >> 4
	value := min(max(step.offset+sum>>step.shift, int32(step.low)), int32(step.high))
	if e.depth > 8 {
		avutil.View[uint16](dst)[x] = uint16(value)
	} else {
		dst[x] = uint8(value)
	}
}

// These functions have versions with vectors.
var (
	mixWords    = kernel.New(mixWordsPlain)
	meanWords   = kernel.New(meanWordsPlain)
	repeatWords = kernel.New(repeatWordsPlain)
)

// meanWordsPlain calculates the mean value of each square of four pixels.
//
// Parameters:
//   - dst: receives the values.
//   - a, b: two rows. They have two times the length of dst.
func meanWordsPlain(dst, a, b []int16) {
	a, b = a[:2*len(dst)], b[:2*len(dst)]
	for x := range dst {
		a, b := a[2*x:][:2], b[2*x:][:2]
		dst[x] = int16((int32(a[0]) + int32(a[1]) + int32(b[0]) + int32(b[1]) + 2) >> 2)
	}
}

// repeatWordsPlain writes each value two times.
//
// Parameters:
//   - dst: receives the values. It has two times the length of src.
//   - src: the values.
func repeatWordsPlain(dst, src []int16) {
	dst = dst[:2*len(src)]
	for x, v := range src {
		dst[2*x], dst[2*x+1] = v, v
	}
}

// mixWordsPlain calculates a row of one component from three components.
//
// Parameters:
//   - dst: receives the row.
//   - a, b, c: the rows of the three components.
//   - m: the calculation.
func mixWordsPlain(dst, a, b, c []int16, m *wordMix) {
	a, b, c = a[:len(dst)], b[:len(dst)], c[:len(dst)]
	for x := range dst {
		sum := int32(a[x])*int32(m.factors[0]) + int32(b[x])*int32(m.factors[1]) + int32(c[x])*int32(m.factors[2]) + m.round
		dst[x] = int16(min(max(m.offset+sum>>m.shift, int32(m.low)), int32(m.high)))
	}
}
