// common functions for the ATRAC family of decoders
//
// Copyright (c) 2006-2013 Maxim Poliakovski
// Copyright (c) 2006-2008 Benjamin Larsson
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

// Ported to Go from libavcodec/atrac.c in FFmpeg 9.1.

// Package atrac contains the decoders for the audio codecs of the MiniDisc and of its successors: ATRAC1, ATRAC3 and ATRAC3+.
//
// All of the codecs divide the signal into frequency bands. Then they apply a transform to each band. ATRAC1 and ATRAC3 make the
// bands with quadrature mirror filters, and ATRAC3+ with a filter bank for 16 bands.
package atrac

import (
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// scaleFactors contains the size of the coefficients for each scale factor.
var scaleFactors = makeScaleFactors()

// makeScaleFactors calculates the table.
func makeScaleFactors() (table [64]float32) {
	for i := range table {
		table[i] = libm.Pow64To32(2, float64(i-15)/3)
	}
	return table
}

const (
	filterSize   = 24 // The number of coefficients for the samples with even numbers. The other samples have the same number.
	filterMemory = filterSize - 1
	largestBand  = 512
)

// filterWindow contains the coefficients of the mirror filter for the samples with even numbers. For the samples with odd numbers,
// the order is opposite.
var filterWindow = makeFilterWindow()

// makeFilterWindow calculates the table.
func makeFilterWindow() (table [filterSize]float32) {
	half := [filterSize]float32{
		-0.00001461907, -0.00009205479, -0.000056157569, 0.00030117269, 0.0002422519, -0.00085293897,
		-0.0005205574, 0.0020340169, 0.00078333891, -0.0042153862, -0.00075614988, 0.0078402944,
		-0.000061169922, -0.01344162, 0.0024626821, 0.021736089, -0.007801671, -0.034090221,
		0.01880949, 0.054326009, -0.043596379, -0.099384367, 0.13207909, 0.46424159,
	}
	for i := range filterSize / 2 {
		table[i], table[filterSize-1-i] = 2*half[2*i], 2*half[2*i+1]
	}
	return table
}

// mirrorFilter joins two frequency bands. It contains the last sums and differences of the bands.
type mirrorFilter struct {
	sums, differences [filterMemory]float32
}

// joiner is the temporary memory for [mirrorFilter.join].
type joiner struct {
	sums, differences [filterMemory + largestBand]float32
	even, odd         [largestBand]float32
}

// join makes the samples for two frequency bands.
//
// Parameters:
//   - memory: temporary memory.
//   - dst: the samples. Their number is the sum of the numbers in the two bands. It can be the same memory as a band.
//   - low, high: the samples of the bands. The number is a maximum of [largestBand].
func (f *mirrorFilter) join(memory *joiner, dst, low, high []float32) {
	n := len(low)
	sums, differences := memory.sums[:filterMemory+n], memory.differences[:filterMemory+n]
	copy(sums, f.sums[:])
	copy(differences, f.differences[:])
	high = high[:n]
	for i, v := range low {
		sums[filterMemory+i], differences[filterMemory+i] = v+high[i], v-high[i]
	}
	even, odd := memory.even[:n], memory.odd[:n]
	clear(even)
	clear(odd)
	mulAdd := audiodsp.MulAdd.Best
	for i := range filterSize {
		mulAdd(even, differences[i:][:n], filterWindow[filterSize-1-i])
		mulAdd(odd, sums[i:][:n], filterWindow[i])
	}
	dst = dst[:2*n]
	for i, v := range even {
		dst[2*i], dst[2*i+1] = v, odd[i]
	}
	copy(f.sums[:], sums[n:])
	copy(f.differences[:], differences[n:])
}

// envelope contains the changes of the volume in a frame of one band.
type envelope struct {
	count  int
	points [7]struct {
		level    int // The number of the volume. A larger number has a smaller volume.
		position int // The number of the block in which the volume starts to change.
	}
}

// gainControl changes the volume of the samples.
type gainControl struct {
	levels    [16]float32
	slopes    [31]float32 // The change for each sample, for a difference from -15 to 15.
	neutral   int         // The level that does not change the samples.
	blockSize int
}

// newGainControl makes the tables.
//
// Parameters:
//   - neutral: the level that does not change the samples.
//   - blockSize: the number of samples during which the volume changes.
func newGainControl(neutral, blockSize int) (g gainControl) {
	g.neutral, g.blockSize = neutral, blockSize
	for i := range g.levels {
		g.levels[i] = libm.Pow32(2, float32(neutral-i))
	}
	for i := range g.slopes {
		g.slopes[i] = libm.Pow32(2, -1/float32(blockSize)*float32(i-15))
	}
	return g
}

// join adds the end of the last block to the start of the present block, and corrects the volume.
//
// Parameters:
//   - dst: the samples.
//   - src: the present block. It has two times the size of dst. Its second half is for the next call.
//   - last: the second half of the last block. The function writes the second half of the present block to it.
//   - now, next: the changes of the volume in this frame and in the next one.
func (g *gainControl) join(dst, src, last []float32, now, next *envelope) {
	n, factor := len(dst), float32(1)
	if next.count > 0 {
		factor = g.levels[next.points[0].level]
	}
	copy(dst, last)
	audiodsp.MulAdd.Best(dst, src[:n], factor)
	copy(last, src[n:])

	position := 0
	for i := range now.count {
		point, following := now.points[i], g.neutral
		if i+1 < now.count {
			following = now.points[i+1].level
		}
		level, slope := g.levels[point.level], g.slopes[following-point.level+len(g.slopes)/2]
		start := point.position * g.blockSize
		for ; position < start; position++ {
			dst[position] *= level
		}
		for ; position < start+g.blockSize; position++ {
			dst[position] *= level
			level *= slope
		}
	}
}
