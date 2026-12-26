// HEVC prediction from other pictures
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/hevcdec.c and h26x/h2656_inter_template.c in FFmpeg 9.1.

package hevc

// partStride is the distance between two rows of a predicted block before the last calculation.
const partStride = 64

// predicted is a block with more bits for each sample. The values have 14 bits.
type predicted [partStride * 64]int16

// lumaFilters gives the factors for the positions between two samples of luma.
var lumaFilters = [4][8]int8{
	{0, 0, 0, 64, 0, 0, 0, 0},
	{-1, 4, -10, 58, 17, -5, 1, 0},
	{-1, 4, -11, 40, 40, -11, 4, -1},
	{0, 1, -5, 17, 58, -10, 4, -1},
}

// chromaFilters gives the factors for the positions between two samples of chroma. They have the same length as those for luma.
var chromaFilters = [8][8]int8{
	{0, 0, 0, 64, 0, 0, 0, 0},
	{0, 0, -2, 58, 10, -2, 0, 0},
	{0, 0, -4, 54, 16, -2, 0, 0},
	{0, 0, -6, 46, 28, -4, 0, 0},
	{0, 0, -4, 36, 36, -4, 0, 0},
	{0, 0, -4, 28, 46, -6, 0, 0},
	{0, 0, -2, 16, 54, -4, 0, 0},
	{0, 0, -2, 10, 58, -2, 0, 0},
}

const (
	marginBefore = 3 // The number of samples that a filter uses in front of a block.
	marginAfter  = 4 // The number of samples that a filter uses after a block.
	mostSource   = 64 + marginBefore + marginAfter
)

// weights are the parameters of a prediction that changes the brightness.
type weights struct {
	factor, offset int32
}

// paintInter makes the prediction of a block from one or two other pictures.
//
// Parameters:
//   - t: the state of the picture.
//   - b: the block.
//   - m: the motion of the block.
func (p *samplePainter[P]) paintInter(t *tree, b *predictionBlock, m *motion) {
	var references [2]*picture
	for list := range references {
		if m.lists>>uint(list)&1 == 0 {
			continue
		}
		r := t.slice.reference(list, m.references[list]).picture
		if r == nil {
			return
		}
		// Blocks above the picture use its first row.
		r.rows.Wait(min(max(b.y+b.height+int(m.vectors[list].y>>2)+marginAfter<<t.shiftY[1], 1), t.height))
		references[list] = r
	}
	for plane := range t.planes {
		p.predictPlane(t, plane, b, m, &references)
	}
}

// predictPlane makes the prediction of a block in one plane.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - b: the block.
//   - m: the motion of the block.
//   - references: the pictures. An element is nil if the block does not use the list.
func (p *samplePainter[P]) predictPlane(t *tree, plane int, b *predictionBlock, m *motion, references *[2]*picture) {
	dst := p.at(t, plane, b.x, b.y)
	width, height := b.width>>t.shiftX[plane], b.height>>t.shiftY[plane]
	most := int32(1)<<uint(t.depth) - 1
	shift := uint(14 - t.depth)
	s := t.slice
	if references[0] != nil && references[1] != nil {
		for list, r := range references {
			src, filterX, filterY := p.locate(t, plane, b, m.vectors[list], r)
			p.kernels.interpolate(&p.parts[list], src, width, height, filterX, filterY, uint(t.depth), &p.rows)
		}
		if !s.isWeighted {
			p.kernels.average(dst, &p.parts[0], &p.parts[1], width, height, shift+1, most)
			return
		}
		first, second := s.weight(0, m.references[0], plane), s.weight(1, m.references[1], plane)
		both := pairWeights{first: first.factor, second: second.factor, shift: shift + s.weightShift(plane) + 1}
		both.offset = (first.offset + second.offset + 1) << (both.shift - 1)
		mixWeighted(dst, &p.parts[0], &p.parts[1], width, height, both, most)
		return
	}
	list := 0
	if references[0] == nil {
		list = 1
	}
	src, filterX, filterY := p.locate(t, plane, b, m.vectors[list], references[list])
	if !s.isWeighted && filterX == nil && filterY == nil {
		origin := marginBefore*src.stride + marginBefore
		for y := range height {
			copy(dst.pix[y*dst.stride:][:width], src.pix[origin+y*src.stride:])
		}
		return
	}
	p.kernels.interpolate(&p.parts[0], src, width, height, filterX, filterY, uint(t.depth), &p.rows)
	if !s.isWeighted {
		p.kernels.round(dst, &p.parts[0], width, height, shift, most)
		return
	}
	w := s.weight(list, m.references[list], plane)
	applyWeight(dst, &p.parts[0], width, height, w, shift+s.weightShift(plane), most)
}

// locate finds the samples for the prediction of a block. It copies them if some of them are not in the picture. The output starts
// at the first sample that a filter uses. A filter is nil if the position is on a sample.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - b: the block.
//   - v: the vector.
//   - r: the other picture.
func (p *samplePainter[P]) locate(t *tree, plane int, b *predictionBlock, v vector, r *picture) (src area[P], filterX, filterY *[8]int8) {
	shiftX, shiftY := t.shiftX[plane], t.shiftY[plane]
	partX, partY := int(v.x)&(4<<shiftX-1), int(v.y)&(4<<shiftY-1)
	filters := lumaFilters[:]
	if plane > 0 {
		filters = chromaFilters[:]
		partX, partY = partX<<(1-shiftX), partY<<(1-shiftY)
	}
	if partX != 0 {
		filterX = &filters[partX]
	}
	if partY != 0 {
		filterY = &filters[partY]
	}
	x := b.x>>shiftX + int(v.x)>>(2+shiftX) - marginBefore
	y := b.y>>shiftY + int(v.y)>>(2+shiftY) - marginBefore
	columns, rows := b.width>>shiftX+marginBefore+marginAfter, b.height>>shiftY+marginBefore+marginAfter
	width, height := t.planeSize(plane)
	pix, stride := samplesOf[P](&r.samples)[plane], r.strides[plane]
	if x >= 0 && y >= 0 && x+columns <= width && y+rows <= height {
		return area[P]{pix[y*stride+x:], stride}, filterX, filterY
	}
	src = area[P]{p.outside[:], mostSource}
	copyOutside(src, area[P]{pix, stride}, x, y, columns, rows, width, height)
	return src, filterX, filterY
}

// copyOutside copies a block that is not fully in a picture. The samples outside the picture have the value of the nearest sample.
//
// Parameters:
//   - dst: the output.
//   - src: the picture.
//   - x, y: the position of the block in the picture.
//   - columns, rows: the size of the block.
//   - width, height: the size of the picture.
func copyOutside[P sample](dst, src area[P], x, y, columns, rows, width, height int) {
	left := min(max(-x, 0), columns)                  // The number of columns to the left of the picture.
	inside := max(min(x+columns, width)-max(x, 0), 0) // The number of columns in the picture.
	if inside == 0 {
		left = 0
		if x < 0 {
			left = columns
		}
	}
	last := -1
	for i := range rows {
		out := dst.pix[i*dst.stride:][:columns]
		from := min(max(y+i, 0), height-1)
		if from == last {
			copy(out, dst.pix[(i-1)*dst.stride:])
			continue
		}
		last = from
		row := src.pix[from*src.stride:][:width]
		fillSamples(out[:left], row[0])
		if inside > 0 {
			copy(out[left:left+inside], row[max(x, 0):])
		}
		fillSamples(out[left+inside:], row[width-1])
	}
}

// interpolateFunc calculates the samples of a block at a position between the samples of a picture.
//
// Parameters:
//   - dst: the output.
//   - src: the samples of the picture, from the first one that a filter can use.
//   - width, height: the size of the block.
//   - filterX, filterY: the factors of the filters. A filter is nil if it is not necessary.
//   - depth: the number of bits in a sample.
//   - rows: temporary memory.
//
// The function can also change the values to the right of the block in dst.
type interpolateFunc[P sample] func(dst *predicted, src area[P], width, height int, filterX, filterY *[8]int8, depth uint, rows *filteredRows)

// filteredRows has the rows of a block after the horizontal filter.
type filteredRows [mostSource * partStride]int16

// interpolate is an [interpolateFunc].
//
// Parameters:
//   - dst, src, width, height, filterX, filterY, depth, rows: refer to [interpolateFunc].
func interpolate[P sample](dst *predicted, src area[P], width, height int, filterX, filterY *[8]int8, depth uint, rows *filteredRows) {
	shift := depth - 8
	switch {
	case filterX == nil && filterY == nil:
		for y := range height {
			in := src.pix[(y+marginBefore)*src.stride+marginBefore:][:width]
			out := dst[y*partStride:][:width]
			for x, v := range in {
				out[x] = int16(v) << (14 - depth)
			}
		}
	case filterY == nil:
		for y := range height {
			filterLine(dst[y*partStride:][:width], src.pix[(y+marginBefore)*src.stride:], 1, filterX, shift)
		}
	case filterX == nil:
		for y := range height {
			filterLine(dst[y*partStride:][:width], src.pix[y*src.stride+marginBefore:], src.stride, filterY, shift)
		}
	default:
		for y := range height + marginBefore + marginAfter {
			filterLine(rows[y*partStride:][:width], src.pix[y*src.stride:], 1, filterX, shift)
		}
		for y := range height {
			filterLine(dst[y*partStride:][:width], rows[y*partStride:], partStride, filterY, 6)
		}
	}
}

// filterLine applies a filter to a row of samples.
//
// Parameters:
//   - dst: the output.
//   - src: the input, from the first element that the filter uses.
//   - step: the distance between two elements for the filter.
//   - factors: the filter.
//   - shift: the number of low bits that are not necessary.
func filterLine[T sample | int16](dst []int16, src []T, step int, factors *[8]int8, shift uint) {
	for x := range dst {
		sum := int32(0)
		for i, f := range factors {
			sum += int32(f) * int32(src[x+i*step])
		}
		dst[x] = int16(sum >> shift)
	}
}

// roundBlock changes a predicted block to samples.
//
// Parameters:
//   - dst: the output.
//   - src: the predicted block.
//   - width, height: the size of the block.
//   - shift: the number of low bits that are not necessary.
//   - most: the largest value of a sample.
func roundBlock[P sample](dst area[P], src *predicted, width, height int, shift uint, most int32) {
	half := int32(1) << shift >> 1
	for y := range height {
		out := dst.pix[y*dst.stride:][:width]
		for x, v := range src[y*partStride:][:width] {
			out[x] = limit[P]((int32(v)+half)>>shift, most)
		}
	}
}

// averageBlocks calculates the mean value of two predicted blocks.
//
// Parameters:
//   - dst: the output.
//   - a, b: the predicted blocks.
//   - width, height: the size of the blocks.
//   - shift: the number of low bits that are not necessary in the sum.
//   - most: the largest value of a sample.
func averageBlocks[P sample](dst area[P], a, b *predicted, width, height int, shift uint, most int32) {
	half := int32(1) << (shift - 1)
	for y := range height {
		out, other := dst.pix[y*dst.stride:][:width], b[y*partStride:][:width]
		for x, v := range a[y*partStride:][:width] {
			out[x] = limit[P]((int32(v)+int32(other[x])+half)>>shift, most)
		}
	}
}

// applyWeight changes a predicted block to samples with a different brightness.
//
// Parameters:
//   - dst, src, width, height, shift, most: refer to [roundBlock].
//   - w: the parameters.
func applyWeight[P sample](dst area[P], src *predicted, width, height int, w weights, shift uint, most int32) {
	half := int32(1) << shift >> 1
	for y := range height {
		out := dst.pix[y*dst.stride:][:width]
		for x, v := range src[y*partStride:][:width] {
			out[x] = limit[P]((int32(v)*w.factor+half)>>shift+w.offset, most)
		}
	}
}

// pairWeights are the parameters for the sum of two predicted blocks.
type pairWeights struct {
	first, second int32 // The factors.
	offset        int32 // The number that the function adds before it removes the low bits.
	shift         uint  // The number of low bits that are not necessary.
}

// mixWeighted calculates the sum of two predicted blocks.
//
// Parameters:
//   - dst, a, b, width, height, most: refer to [averageBlocks].
//   - w: the parameters.
func mixWeighted[P sample](dst area[P], a, b *predicted, width, height int, w pairWeights, most int32) {
	for y := range height {
		out, other := dst.pix[y*dst.stride:][:width], b[y*partStride:][:width]
		for x, v := range a[y*partStride:][:width] {
			out[x] = limit[P]((int32(v)*w.first+int32(other[x])*w.second+w.offset)>>w.shift, most)
		}
	}
}
