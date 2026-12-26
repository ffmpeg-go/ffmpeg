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

package h264

import (
	"github.com/avsuite-go/ffmpeg/avcodec/intra"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// blockFilter is the type of the filters for samples between two samples.
type blockFilter[P intra.Sample] func(dst, src block[P], width, height int, most int32)

// kernels are the functions that use the most time. They have the same parameters as the plain functions.
type kernels[P intra.Sample] struct {
	halfHorizontal, halfVertical, halfBoth blockFilter[P]
	copy, mean                             func(dst, src block[P], width, height int)
	moveChroma                             func(dst, src block[P], width, height, x, y int)
	deblockLuma, deblockChroma             func(pix []P, e edge, l *limits, most int32)
	addTransform4                          func(pix []P, stride int, block *[16]int32, most int32)
	addTransform8                          func(pix []P, stride int, block *[64]int32, most int32)
	addMean                                func(pix []P, stride, n int, first *int32, most int32)
	weigh                                  func(dst, src block[P], width, height int, w weighting, most int32)
}

// plainKernels returns the functions that operate on each CPU.
func plainKernels[P intra.Sample]() kernels[P] {
	return kernels[P]{
		halfHorizontal[P], halfVertical[P], halfBoth[P], copyBlock[P], meanBlock[P], moveChroma[P], deblockLuma[P], deblockChroma[P],
		addTransform4x4[P], addTransform8x8[P], addMean[P], weighBlock[P],
	}
}

// byteKernels has the functions for samples of 8 bits.
var byteKernels = kernel.New(plainKernels[uint8]())
