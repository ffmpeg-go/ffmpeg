// The functions with versions for some processors
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from common/pixel.c, common/mc.c and common/deblock.c in x264 core 165, commit b35605ac.

package x264

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// kernels has the functions that use most of the time. Some processors have faster versions of them.
type kernels[P sample] struct {
	// The comparisons of two blocks. The index is the size of the block.
	sad  [blockSizes]compareFunc[P] // The sum of the absolute differences.
	ssd  [blockSizes]compareFunc[P] // The sum of the squared differences.
	satd [blockSizes]compareFunc[P] // The sum of the absolute differences after a transform of 4x4 pixels.
	sa8d [blockSizes]compareFunc[P] // The same after a transform of 8x8 pixels.

	texture         [size8x8 + 1]func(pix []P, stride int) texture
	sums            [size8x8 + 1]func(pix []P, stride int) (sum, squares uint32)
	similarityBlock func(a []P, strideA int, b []P, strideB int) similaritySums

	mean         func(dst []P, strideD int, a []P, strideA int, b []P, strideB, width, height int)
	weightedMean func(dst []P, strideD int, a []P, strideA int, b []P, strideB, width, height, weightA int)
	weigh        func(dst []P, strideD int, src []P, strideS int, w *weight, width, height int)
	copy         func(dst []P, strideD int, src []P, strideS, width, height int)
	moveChroma   func(blue, red []P, strideD int, src []P, at, strideS, x, y, width, height int)
	halfPlanes   func(p *planes[P], at, stride, width, height int, buffer []int32)
	shrink       func(dst *planes[P], at, strideD int, src []P, strideS, width, height int)

	filterLuma, filterChroma             edgeFilter[P]
	filterLumaStrong, filterChromaStrong strongFilter[P]
	findStrengths                        func(c *cache, result *strengths, limitY int16, lists int)
}

// plainKernels returns the functions for all processors.
func plainKernels[P sample]() kernels[P] {
	k := kernels[P]{
		similarityBlock: similarityBlock[P],
		mean:            meanBlocks[P], weightedMean: weightedMean[P], weigh: weighBlock[P], copy: copyBlock[P],
		moveChroma: moveChroma[P], halfPlanes: halfPlanes[P], shrink: shrink[P],
		filterLuma: filterLuma[P], filterChroma: filterChroma[P],
		filterLumaStrong: filterLumaStrong[P], filterChromaStrong: filterChromaStrong[P],
		findStrengths: findStrengths,
	}
	for size := range blockSizes {
		width, height := blockWidths[size], blockHeights[size]
		k.sad[size] = newSAD[P](width, height)
		k.ssd[size] = newSSD[P](width, height)
		if width >= 4 && height >= 4 {
			k.satd[size] = newSATD[P](width, height)
		}
	}
	k.sa8d[size16x16], k.sa8d[size8x8] = newSA8D[P](16), newSA8D[P](8)
	for size := range size8x8 + 1 {
		k.texture[size] = newTexture[P](blockWidths[size], blockHeights[size])
		k.sums[size] = newSums[P](blockWidths[size], blockHeights[size])
	}
	return k
}

// byteKernels and wordKernels have the versions of the functions for each size of a sample.
var (
	byteKernels = kernel.New(plainKernels[uint8]())
	wordKernels = kernel.New(plainKernels[uint16]())
)
