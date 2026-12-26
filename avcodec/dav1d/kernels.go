// dav1d, functions that use the most time
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

package dav1d

import "github.com/avsuite-go/ffmpeg/internal/kernel"

// kernels are the functions for one type of samples that use the most time. The plain functions have the description of each one.
type kernels[P sample] struct {
	interpolate   func(dst []P, stride int, s *interpolation[P], rows *middle)
	prepare       func(dst []int16, s *interpolation[P], rows *middle)
	average       func(m *mixture[P], weight int32)
	combine       func(m *mixture[P], mask []uint8)
	findWeights   func(m *mixture[P], weights []uint8)
	blend         func(dst []P, stride int, src []P, weights []uint8, width, height, sourceStride, stepX, stepY int)
	extend        func(dst []int16, src []P)
	filterAlong   func(b *directionalBlock[P])
	findDirection func(src []int16, stride int, extra uint) (direction int, variance uint32)
	wiener        func(r *restorer, b *restorationBlock[P])
	findBoxes     func(r *restorer, b *restorationBlock[P], to *boxes, radius int, strength uint32)
	addBoxes      func(r *restorer, b *restorationBlock[P], first, second int32)
	filterRun     func(r *edgeRun[P])
	findIndexes   func(b *grainBlockOf[P], src, luma []P)
	addNoise      func(b *grainBlockOf[P], dst, src []P, noise *[grainBlock]int16)
	addTransform  func(dst []P, stride int, coefficients []int32, last, size, kind int, most int32, buffer *transformBuffer)
}

// plainKernels returns the functions that operate on each CPU.
func plainKernels[P sample]() kernels[P] {
	return kernels[P]{
		interpolate[P], prepare[P], average[P], combine[P], findWeights[P], blend[P], extend[P], filterAlong[P], findDirection,
		wiener[P], findBoxes[P], addBoxes[P], filterRun[P], findIndexes[P], addNoise[P], addTransform[P],
	}
}

// byteKernels has the functions for samples of 8 bits, and wordKernels has those for the other samples.
var (
	byteKernels = kernel.New(plainKernels[uint8]())
	wordKernels = kernel.New(plainKernels[uint16]())
)

// kernelsFor returns the fastest functions for a type of samples.
func kernelsFor[P sample]() *kernels[P] {
	if k, ok := any(&byteKernels.Best).(*kernels[P]); ok {
		return k
	}
	return any(&wordKernels.Best).(*kernels[P])
}
