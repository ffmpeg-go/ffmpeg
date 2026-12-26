// Table of the hot functions for the VP9 decoder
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

package vp9

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// kernels are the functions that use the most time.
type kernels[P sample] struct {
	filter       filterFunc[P]
	copy         func(dst, src area[P], width, height int, mix bool)
	addTransform transformer[P]
	addWalsh     transformer[P]
	addValue     func(dst area[P], length int, value, most int32)
	filterEdge   edgeKernel[P]
	gradient     func(dst area[P], e *edge[P], most int32)
}

// plainKernels returns the functions that operate on each CPU. N is the type for the calculations of the transforms.
func plainKernels[P sample, N number32]() kernels[P] {
	return kernels[P]{filterBlock[P], copyBlock[P], addTransform[P, N], addWalsh[P, N], addValue[P], filterEdge[P], predictGradient[P]}
}

// byteKernels has the functions for samples of 8 bits.
var byteKernels = kernel.New(plainKernels[uint8, int32]())
