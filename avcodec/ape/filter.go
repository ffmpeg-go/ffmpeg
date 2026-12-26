// Monkey's Audio lossless audio decoder
// Copyright (c) 2007 Benjamin Zores <ben@geexbox.org>
//  based upon libdemac from Dave Chapman.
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

// Ported to Go from libavcodec/apedec.c in FFmpeg 9.1.

package ape

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// blockSamples is the number of samples after which a filter moves its history to the start of the memory.
const blockSamples = 512

// filterFormat is the size of a filter.
type filterFormat struct {
	order int // The number of weights.
	shift int // The number of fractional bits of the weights.
}

// filterFormats gives the filters for each compression level.
var filterFormats = [levelInsane / 1000][]filterFormat{
	nil,
	{{16, 11}},
	{{64, 11}},
	{{32, 10}, {256, 13}},
	{{16, 11}, {256, 13}, {1280, 15}},
}

// filterPair contains the filters for the two channels.
type filterPair [2]filter

// filter is a long adaptive filter.
type filter struct {
	filterFormat
	hasAverage bool // The size of the steps depends on the average of the samples.
	average    uint32
	weights    []int16
	samples    []int16 // The last samples, and memory for the next ones.
	steps      []int16 // The change of the weights for each sample.
	position   int     // The index of the oldest sample that the filter uses.
}

// newFilters returns the filters at the start of a packet.
//
// Parameters:
//   - old: the filters of the previous packet. The function uses their memory.
//   - level: the compression level.
//   - hasAverage: refer to the type filter.
func newFilters(old []filterPair, level int, hasAverage bool) []filterPair {
	formats := filterFormats[level/1000-1]
	if old == nil {
		old = make([]filterPair, len(formats))
	}
	for i, format := range formats {
		for ch := range old[i] {
			f := &old[i][ch]
			if f.weights == nil {
				size := format.order + blockSamples
				f.weights, f.samples, f.steps = make([]int16, format.order), make([]int16, size), make([]int16, size)
			}
			clear(f.weights)
			clear(f.samples)
			clear(f.steps)
			f.filterFormat, f.hasAverage, f.average, f.position = format, hasAverage, 0, 0
		}
	}
	return old
}

// sign returns 1 for a negative number, -1 for a positive number, and 0 for zero.
//
// Parameters:
//   - v: the number.
func sign[T int32 | int64](v T) T {
	switch {
	case v < 0:
		return 1
	case v > 0:
		return -1
	}
	return 0
}

// apply adds the prediction to the samples.
//
// Parameters:
//   - data: the samples.
func (f *filter) apply(data []int32) {
	half := int64(1) << (f.shift - 1)
	for i, v := range data {
		end := f.position + f.order
		sum := audiodsp.Adapt.Best(f.weights, f.samples[f.position:end], f.steps[f.position:end], int16(sign(v)))
		v += int32((int64(sum) + half) >> f.shift)
		data[i] = v
		f.samples[end] = int16(min(max(v, math.MinInt16), math.MaxInt16))
		f.adjust(v, f.steps[end-8:end+1])
		if f.position++; f.position == blockSamples {
			copy(f.samples, f.samples[blockSamples:])
			copy(f.steps, f.steps[blockSamples:])
			f.position = 0
		}
	}
}

// adjust calculates the step for a sample and makes some of the old steps smaller.
//
// Parameters:
//   - v: the sample.
//   - steps: the last 8 steps, and the new one.
func (f *filter) adjust(v int32, steps []int16) {
	const last = 8
	if !f.hasAverage {
		steps[last] = int16(4 * sign(v))
		steps[last-4] >>= 1
		steps[last-8] >>= 1
		return
	}
	size, level := uint32(max(v, -v)), 0
	if int64(size) > int64(f.average)*3 {
		level++
	}
	if size > f.average+f.average/3 {
		level++
	}
	steps[last] = int16(sign(v) * 8 << level)
	f.average += uint32(int32(size-f.average) / 16)
	steps[last-1] >>= 1
	steps[last-2] >>= 1
	steps[last-8] >>= 1
}
