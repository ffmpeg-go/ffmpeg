// The void-and-cluster algorithm. It makes patterns that hide the steps between colors.
// Copyright (c) 2026 Michael Niedermayer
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

// Ported to Go from libavfilter/vf_latticepal.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

const (
	noiseShift = 6 // The base-2 logarithm of the width.
	noiseSize  = 1 << noiseShift
	noiseArea  = noiseSize * noiseSize

	noiseRadius = 7
	noiseSigma  = 1.5
)

// noiseField is a set of points on a square. The left side of the square touches its right side, and the top touches the
// bottom. The energy of a position is large if many points are near it.
type noiseField struct {
	used   [noiseArea]bool
	energy [noiseArea]float32
}

// noiseKernel has the energy that a point adds to the positions near it.
var noiseKernel = func() (kernel [2*noiseRadius + 1][2*noiseRadius + 1]float32) {
	for y := range kernel {
		for x := range kernel[y] {
			right, down := x-noiseRadius, y-noiseRadius
			exponent := -float32(right*right+down*down) / (2 * noiseSigma * noiseSigma)
			kernel[y][x] = float32(math.Exp(float64(exponent)))
		}
	}
	return kernel
}()

// set adds or removes a point.
//
// Parameters:
//   - at: the position of the point.
//   - used: true to add the point.
func (f *noiseField) set(at int, used bool) {
	f.used[at] = used
	left, top := at&(noiseSize-1)-noiseRadius, at>>noiseShift-noiseRadius
	for y := range noiseKernel {
		row := f.energy[(top+y)&(noiseSize-1)<<noiseShift:][:noiseSize]
		for x, energy := range &noiseKernel[y] {
			if !used {
				energy = -energy
			}
			row[(left+x)&(noiseSize-1)] += energy
		}
	}
}

// tightest returns the point with the largest energy.
func (f *noiseField) tightest() int {
	best, most := -1, float32(0)
	for i, energy := range &f.energy {
		if f.used[i] && (best < 0 || energy > most) {
			best, most = i, energy
		}
	}
	return best
}

// emptiest returns the position without a point that has the smallest energy.
func (f *noiseField) emptiest() int {
	best, least := -1, float32(0)
	for i, energy := range &f.energy {
		if !f.used[i] && (best < 0 || energy < least) {
			best, least = i, energy
		}
	}
	return best
}

// blueNoise returns a pattern that has each number from 0 to 4095 one time. The positions with the numbers below a limit
// have almost equal distances for each limit. The width and the height are 64.
//
// Parameters:
//   - seed: the start value for the random numbers. Different values give different patterns.
func blueNoise(seed uint32) *[noiseArea]uint16 {
	const start = noiseArea / 10
	random, field, ranks := lfg.New(seed), &noiseField{}, &[noiseArea]uint16{}
	for placed := 0; placed < start; {
		if at := int(random.Next() & (noiseArea - 1)); !field.used[at] {
			field.set(at, true)
			placed++
		}
	}
	// Move points from the clusters to the empty areas until nothing changes.
	for range noiseArea * 8 {
		from := field.tightest()
		field.set(from, false)
		to := field.emptiest()
		field.set(to, true)
		if to == from {
			break
		}
	}
	// The first points get their numbers from the last to the first, and the other positions get the next numbers.
	first := *field
	for rank := start - 1; rank >= 0; rank-- {
		at := first.tightest()
		first.set(at, false)
		ranks[at] = uint16(rank)
	}
	for rank := start; rank < noiseArea; rank++ {
		at := field.emptiest()
		field.set(at, true)
		ranks[at] = uint16(rank)
	}
	return ranks
}
