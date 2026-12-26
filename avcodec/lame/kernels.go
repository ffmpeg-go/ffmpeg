// LAME, functions that need much time
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 1999-2003 Takehiro Tominaga
// Copyright (c) 2000-2011 Robert Hegemann
// Copyright (c) 2001-2005 Gabriel Bouvigne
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

// Ported to Go from libmp3lame/quantize.c, libmp3lame/takehiro.c and libmp3lame/vbrquantize.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// largestOf returns the largest number, or zero if there are no positive numbers.
//
// Parameters:
//   - values: the numbers. They must not be negative.
var largestOf = kernel.New(largestOfPlain)

// largestOfPlain is the plain version of [largestOf].
//
// Parameters: refer to largestOf.
func largestOfPlain(values []int32) int32 {
	largest := int32(0)
	for _, v := range values {
		largest = max(largest, v)
	}
	return largest
}

// largestMagnitude returns the largest absolute value.
//
// Parameters:
//   - values: the numbers.
var largestMagnitude = kernel.New(largestMagnitudePlain)

// largestMagnitudePlain is the plain version of [largestMagnitude].
//
// Parameters: refer to largestMagnitude.
func largestMagnitudePlain(values []float32) float32 {
	largest := float32(0)
	for _, v := range values {
		if v = float32(math.Abs(float64(v))); v > largest {
			largest = v
		}
	}
	return largest
}

// firstWhole is the smallest number for which the last bit of a float32 is 1. After its addition, the bits of a small number
// contain its rounded value.
const firstWhole = 1 << 23

// quantizeRoot rounds a root. The limit between two values is a little below the middle, because the quantization is not linear.
//
// Parameters:
//   - x: the root divided by the step. It is not larger than largestValue.
func quantizeRoot(x float32) int32 {
	const bits = 0x4b000000 // The representation of firstWhole.
	v := float64(x) + firstWhole
	first := math.Float32bits(float32(v)) - bits
	return int32(math.Float32bits(float32(v+float64(roundings[first]))) - bits)
}

// quantizeRoots quantizes roots. It is quantize_lines_xrpow in LAME.
//
// Parameters:
//   - values: the function writes the results here.
//   - roots: the roots. There is one root for each value.
//   - factor: the inverse of the step.
var quantizeRoots = kernel.New(quantizeRootsPlain)

// quantizeRootsPlain is the plain version of [quantizeRoots].
//
// Parameters: refer to quantizeRoots.
func quantizeRootsPlain(values []int32, roots []float32, factor float32) {
	for i, x := range roots[:len(values)] {
		values[i] = quantizeRoot(factor * x)
	}
}

// smallRootLimit is the smallest root that gives a value of 1.
const smallRootLimit = 1 - float32(0.4054)

// quantizeSmallRoots quantizes roots when all results are 0 or 1. It is quantize_lines_xrpow_01 in LAME.
//
// Parameters: refer to quantizeRoots.
var quantizeSmallRoots = kernel.New(quantizeSmallRootsPlain)

// quantizeSmallRootsPlain is the plain version of [quantizeSmallRoots].
//
// Parameters: refer to quantizeRoots.
func quantizeSmallRootsPlain(values []int32, roots []float32, factor float32) {
	least := smallRootLimit / factor
	for i, x := range roots[:len(values)] {
		values[i] = int32(btoi(x >= least))
	}
}

// clearSmall sets values to zero if their roots are small.
//
// Parameters:
//   - values: the values.
//   - roots: the roots. There is one root for each value.
//   - least: the smallest root that keeps its value.
var clearSmall = kernel.New(clearSmallPlain)

// clearSmallPlain is the plain version of [clearSmall].
//
// Parameters: refer to clearSmall.
func clearSmallPlain(values []int32, roots []float32, least float32) {
	for i, x := range roots[:len(values)] {
		if x < least {
			values[i] = 0
		}
	}
}

// calculatePowers calculates |x|^(3/4) of each number, and returns the largest power. It is a part of init_xrpow_core in LAME.
//
// Parameters:
//   - powers: the function writes the powers here.
//   - values: the numbers. There is one number for each power.
var calculatePowers = kernel.New(calculatePowersPlain)

// calculatePowersPlain is the plain version of [calculatePowers].
//
// Parameters: refer to calculatePowers.
func calculatePowersPlain(powers, values []float32) (largest float32) {
	for i, x := range values[:len(powers)] {
		x := math.Abs(float64(x))
		p := float32(math.Sqrt(float64(x * math.Sqrt(x))))
		powers[i] = p
		if p > largest {
			largest = p
		}
	}
	return largest
}

// amplifyRoots multiplies roots with a factor, and returns the largest result.
//
// Parameters:
//   - roots: the roots.
//   - factor: the factor.
var amplifyRoots = kernel.New(amplifyRootsPlain)

// amplifyRootsPlain is the plain version of [amplifyRoots].
//
// Parameters: refer to amplifyRoots.
func amplifyRootsPlain(roots []float32, factor float32) (largest float32) {
	for i, x := range roots {
		x *= factor
		roots[i] = x
		if x > largest {
			largest = x
		}
	}
	return largest
}

// quantizationNoise returns the energy of the noise after the quantization of a band. It is calc_sfb_noise_x34 in LAME.
//
// Parameters:
//   - lines: the lines of the band.
//   - roots: the values |x|^(3/4) of the lines.
//   - factor: the inverse of the step for the roots.
//   - step: the size of the step for the lines.
var quantizationNoise = kernel.New(quantizationNoisePlain)

// quantizationNoisePlain is the plain version of [quantizationNoise].
//
// Parameters: refer to quantizationNoise.
func quantizationNoisePlain(lines, roots []float32, factor, step float32) float32 {
	return addQuantizationNoise(0, lines, roots, factor, step)
}

// addQuantizationNoise adds the energy of the noise to a number. LAME calculates the sum of four lines with a higher accuracy.
//
// Parameters:
//   - noise: the number.
//   - lines, roots, factor, step: refer to quantizationNoise.
func addQuantizationNoise(noise float32, lines, roots []float32, factor, step float32) float32 {
	roots = roots[:len(lines)]
	for i := 0; i < len(lines); i += 4 {
		var squares [4]float64
		for j := range min(len(lines)-i, 4) {
			x := float32(math.Abs(float64(lines[i+j]))) - float32(step*powers43[quantizeRoot(factor*roots[i+j])])
			squares[j] = float64(x) * float64(x)
		}
		noise = float32(float64(noise) + ((squares[0] + squares[1]) + (squares[2] + squares[3])))
	}
	return noise
}
