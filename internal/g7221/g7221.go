// Bit allocation of the codecs that are similar to G.722.1
//
// Copyright (c) 2003 Sascha Sommer
// Copyright (c) 2005 Benjamin Larsson
// Copyright (c) 2012 Youness Alaoui <kakaroto@kakaroto.homelinux.net>
// Copyright (c) 2018 Paul B Mahol
// Copyright (c) 2019 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/siren.c and libavcodec/cook.c in FFmpeg 9.1.

// Package g7221 contains the parts that Siren and Cook have in common with G.722.1.
//
// These codecs divide the spectrum into regions with 20 coefficients. The power of a region selects one of eight categories. A higher
// category has fewer bits. The category 7 has no coefficients.
package g7221

// NoiseOnly is the category of a region without coefficients.
const NoiseOnly = 7

// Levels contains the size of a coefficient for each category and each code.
var Levels = [NoiseOnly][14]float32{
	{0, 0.392, 0.761, 1.120, 1.477, 1.832, 2.183, 2.541, 2.893, 3.245, 3.598, 3.942, 4.288, 4.724},
	{0, 0.544, 1.060, 1.563, 2.068, 2.571, 3.072, 3.562, 4.070, 4.620},
	{0, 0.746, 1.464, 2.180, 2.882, 3.584, 4.316},
	{0, 1.006, 2.000, 2.993, 3.985},
	{0, 1.321, 2.703, 3.983},
	{0, 1.657, 3.491},
	{0, 1.964},
}

// expectedBits contains the usual number of bits of a region for each category.
var expectedBits = [NoiseOnly + 1]int{52, 47, 43, 37, 29, 22, 16, 0}

const mostRegions = 64

// allocation contains a category for each region.
type allocation struct {
	categories [mostRegions]int
	bits       int // The usual number of bits for all regions.
}

// change adds a number to the category of a region.
//
// Parameters:
//   - region: the region.
//   - difference: the number.
func (a *allocation) change(region, difference int) {
	c := &a.categories[region]
	a.bits += expectedBits[*c+difference] - expectedBits[*c]
	*c += difference
}

// Categorize selects the categories for the largest frame. It also finds the regions for smaller frames: a frame tells for how many
// regions from the start of the list the category increases by 1. The result is false if the number of bits is not possible. Then
// the end of the list contains zeros.
//
// Parameters:
//   - categories: the category of each region.
//   - changes: the list of regions. It has not more than 127 values.
//   - power: the power of each region. There are not more than 53 regions.
//   - size: the number of bits for the coefficients.
func Categorize(categories, changes, power []int, size int) bool {
	var large allocation
	offset := -32
	choose := func(offset int) {
		large.bits = 0
		for i, v := range power {
			c := min(max((offset-v)>>1, 0), NoiseOnly)
			large.categories[i] = c
			large.bits += expectedBits[c]
		}
	}
	for step := 32; step > 0; step /= 2 {
		if choose(offset + step); large.bits >= size-32 {
			offset += step
		}
	}
	choose(offset)
	small, ok := large, true

	const middle = 128
	var list [2 * middle]int // The regions for the small frame come after the middle.
	first, last := middle, middle
	for range changes {
		best := -1
		if small.bits+large.bits > 2*size {
			most := 0
			for i, v := range power {
				c := small.categories[i]
				if v := offset - v - 2*c; c < NoiseOnly && (best < 0 || v >= most) {
					best, most = i, v
				}
			}
			if ok = best >= 0; !ok {
				break
			}
			small.change(best, 1)
			list[last] = best
			last++
		} else {
			least := 0
			for i, v := range power {
				c := large.categories[i]
				if v := offset - v - 2*c; c > 0 && (best < 0 || v < least) {
					best, least = i, v
				}
			}
			if ok = best >= 0; !ok {
				break
			}
			large.change(best, -1)
			first--
			list[first] = best
		}
	}
	copy(categories, large.categories[:len(power)])
	copy(changes, list[first:])
	return ok
}
