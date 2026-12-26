// HEVC functions for the samples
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

// Ported to Go from libavcodec/hevc/hevcdec.c and hevc/dsp_template.c in FFmpeg 9.1.

package hevc

import (
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// painter makes the samples of a picture. There is one implementation for each type of samples.
type painter interface {
	// start prepares the painter for a picture.
	start(t *tree)
	// paintIntra makes the prediction of a block from the adjacent samples.
	paintIntra(t *tree, plane, x, y int, bits uint, mode uint8)
	// paintInter makes the prediction of a block from other pictures.
	paintInter(t *tree, b *predictionBlock, m *motion)
	// paintRaw reads the samples of the current coding block.
	paintRaw(t *tree, r *bitio.Reader, depths *[3]int)
	// addResidual adds the residual of a transform block to the prediction.
	addResidual(t *tree, plane, x, y int, bits uint, residual *[32 * 32]int16)
	// deblockRow applies the deblocking filter to a row of coding tree blocks.
	deblockRow(t *tree, row int)
	// addOffsets applies the last filter to the band of the picture that ends at a row of coding tree blocks.
	addOffsets(t *tree, row int)
}

// vectorPadding is the number of samples after each plane and after each buffer that the vector code can read. It ignores them.
const vectorPadding = 64

// samplePainter is the [painter] for one type of samples.
type samplePainter[P sample] struct {
	kernels *kernels[P]
	planes  *[3][]P // The samples of the current picture.

	// The other fields are temporary memory.
	border, smoothed, line border[P]
	turned                 [32 * 32]P
	parts                  [2]predicted
	rows                   filteredRows
	outside                [mostSource*mostSource + vectorPadding]P
	above, kept            [3][]P // The last row above the current band before the last filter, and that of the subsequent band.
	unfiltered             []P
}

// newPainter makes the painter for a depth.
//
// Parameters:
//   - depth: the number of bits in a sample.
func newPainter(depth int) painter {
	if depth > 8 {
		return &samplePainter[uint16]{kernels: &wordKernels.Best}
	}
	return &samplePainter[uint8]{kernels: &byteKernels.Best}
}

// start implements [painter].
func (p *samplePainter[P]) start(t *tree) { p.planes = samplesOf[P](&t.picture.samples) }

// at returns the block at a position in a plane of the current picture.
//
// Parameters:
//   - t: the state of the picture.
//   - plane: the plane.
//   - x, y: the position in samples of luma.
func (p *samplePainter[P]) at(t *tree, plane, x, y int) area[P] {
	stride := t.picture.strides[plane]
	return area[P]{p.planes[plane][y>>t.shiftY[plane]*stride+x>>t.shiftX[plane]:], stride}
}

// paintRaw implements [painter].
func (p *samplePainter[P]) paintRaw(t *tree, r *bitio.Reader, depths *[3]int) {
	for plane := range t.planes {
		dst := p.at(t, plane, t.x, t.y)
		shift := uint(t.depth - depths[plane])
		for y := range t.size >> t.shiftY[plane] {
			row := dst.pix[y*dst.stride:][:t.size>>t.shiftX[plane]]
			for x := range row {
				row[x] = P(r.Bits(depths[plane]) << shift)
			}
		}
	}
}

// addResidual implements [painter].
func (p *samplePainter[P]) addResidual(t *tree, plane, x, y int, bits uint, residual *[32 * 32]int16) {
	p.kernels.addResidual(p.at(t, plane, x, y), residual, 1<<bits, int32(1)<<uint(t.depth)-1)
}

// addResidual adds a residual to a block.
//
// Parameters:
//   - dst: the block.
//   - residual: the residual. There is no space between the rows.
//   - size: the size of the block.
//   - most: the largest value of a sample.
func addResidual[P sample](dst area[P], residual *[32 * 32]int16, size int, most int32) {
	for y := range size {
		row := dst.pix[y*dst.stride:][:size]
		for x, v := range residual[y*size:][:size] {
			row[x] = limit[P](int32(row[x])+int32(v), most)
		}
	}
}

// kernels are the functions that use the most time.
type kernels[P sample] struct {
	addResidual   func(dst area[P], residual *[32 * 32]int16, size int, most int32)
	mixLine       func(dst, src []P, part uint32)
	interpolate   interpolateFunc[P]
	round         func(dst area[P], src *predicted, width, height int, shift uint, most int32)
	average       func(dst area[P], a, b *predicted, width, height int, shift uint, most int32)
	mixWeighted   func(dst area[P], a, b *predicted, width, height int, w pairWeights, most int32)
	fillPlane     func(dst area[P], b *border[P], bits uint)
	deblockLuma   edgeFunc[P]
	deblockChroma edgeFunc[P]
	offsetBands   func(dst, src area[P], width, height int, bands *[32]int16, depth uint)
	offsetEdges   func(dst, src area[P], width, height, step int, values *[5]int16, most int32)
}

// plainKernels returns the functions that operate on each CPU.
func plainKernels[P sample]() kernels[P] {
	return kernels[P]{
		addResidual[P], mixLine[P], interpolate[P], roundBlock[P], averageBlocks[P], mixWeighted[P], fillPlane[P],
		deblockLuma[P], deblockChroma[P], offsetBands[P], offsetEdges[P],
	}
}

// byteKernels has the functions for samples of 8 bits, and wordKernels has those for the other samples.
var (
	byteKernels = kernel.New(plainKernels[uint8]())
	wordKernels = kernel.New(plainKernels[uint16]())
)
