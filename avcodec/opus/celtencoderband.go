// Pulses of a CELT band for the encoder
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2009 Xiph.Org Foundation
// Copyright (c) 2008-2009 Gregory Maxwell
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
// Copyright (c) 2017 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/pvq.c in FFmpeg 9.1.

package opus

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const epsilon = 0x1p-23 // The difference between 1 and the next number with 32 bits.

// prepareAngle finds the angle between two parts. For stereo sound, it also converts the channels to the middle and the side.
//
// Parameters:
//   - band: the band.
//   - x, y: the parts.
//   - steps: the number of steps for the angle.
//   - isStereo: true if the parts are two channels.
//
// The results are the number of the step, and true if the second channel is the opposite of the first one.
func (f *celtFrame) prepareAngle(band int, x, y []float32, steps int, isStereo bool) (angle int, isOpposite bool) {
	angle = angleBetween(x, y, isStereo)
	if steps != 1 {
		angle = (angle*steps + 8192) >> 14
		if isStereo && angle != 0 {
			for i, v := range x {
				x[i] = float32(float64(v+y[i]) * (1 / math.Sqrt2))
				y[i] = float32(float64(y[i]-v) * (1 / math.Sqrt2))
			}
		}
	}
	if !isStereo || steps != 1 && angle != 0 {
		return angle, false
	}
	if isOpposite = steps == 1 && angle > 8192 && !f.keepPhase; isOpposite {
		for i := range y {
			y[i] = -y[i]
		}
	}
	f.joinChannels(band, x, y)
	return 0, isOpposite
}

// angleBetween returns the angle between two parts. A right angle is 16384.
//
// Parameters:
//   - x, y: the parts.
//   - isStereo: true if the parts are two channels.
func angleBetween(x, y []float32, isStereo bool) int {
	first, second := float32(0), float32(0)
	for i, a := range x {
		b := y[i]
		if isStereo {
			a, b = a+b, a-b
		}
		first += float32(a * a)
		second += float32(b * b)
	}
	angle := float32(32768 * libm.Atan232(sqrt32(second), sqrt32(first)))
	return int(math.RoundToEven(float64(float32(float64(angle) / math.Pi))))
}

// joinChannels replaces the first channel by the sum of both channels with their energies.
//
// Parameters:
//   - band: the band.
//   - x, y: the channels.
func (f *celtFrame) joinChannels(band int, x, y []float32) {
	left, right := f.channelData[0].linearEnergy[band], f.channelData[1].linearEnergy[band]
	scale := 1 / (sqrt32(float32(left*left)+float32(right*right)) + epsilon)
	left *= scale
	right *= scale
	for i, v := range x {
		x[i] = float32(left*v) + float32(right*y[i])
	}
}

// encodePulses writes a vector of pulses that is similar to the spectrum, and replaces the spectrum by the vector.
//
// Parameters: refer to decodePulses.
func (f *celtFrame) encodePulses(x []float32, pulses, blocks int, gain float32) uint32 {
	y := f.pulseMemory[:len(x)]
	rotate(x, blocks, pulses, f.spread, true)
	gain /= sqrt32(searchPulses(x, y, pulses))
	count := countOf(&vectorCounts, len(x), pulses) + countOf(&vectorCounts, len(x), pulses+1)
	f.uniform(indexOf(y), count)
	for i, v := range y {
		x[i] = gain * float32(v)
	}
	rotate(x, blocks, pulses, f.spread, false)
	return blocksWithPulses(y, blocks)
}

// indexOf returns the index of a vector. It is the opposite of [vectorAt].
//
// Parameters:
//   - y: the vector.
func indexOf(y []int32) uint32 {
	index, sum := uint32(0), 0
	for i := len(y) - 1; i >= 0; i-- {
		n, v := len(y)-i, int(y[i])
		index += countOf(&vectorCounts, n, sum)
		sum += max(v, -v)
		if v < 0 {
			index += countOf(&vectorCounts, n, sum+1)
		}
	}
	return index
}

// searchPulses finds the vector of pulses that has almost the same direction as the spectrum.
//
// Parameters:
//   - x: the spectrum.
//   - y: the function fills it with the vector.
//   - pulses: the number of pulses.
//
// The result is the square of the length of the vector.
func searchPulses(x []float32, y []int32, pulses int) float32 {
	// The signs do not have an effect on the search. Thus y contains the absolute values until the end.
	var memory [maxBandSize]float32
	sizes := memory[:len(x)]
	y = y[:len(x)]
	sum := float32(0)
	for i, v := range x {
		sizes[i] = float32(math.Abs(float64(v)))
		sum += sizes[i]
	}
	scale := float32(pulses) / (sum + epsilon)
	square, product := int32(0), float32(0)
	for i, v := range sizes {
		n := int32(math.RoundToEven(float64(float32(scale * v))))
		y[i] = n
		square += n * n
		product += float32(float32(n) * v)
		pulses -= int(n)
	}

	// Because of the rounding, some pulses can be missing or too many. Add or remove them one at a time.
	step, sign := int32(1), float32(1)
	if pulses < 0 {
		step, sign, pulses = -1, -1, -pulses
	}
	for range pulses {
		best := 0
		numerator, denominator := float32(0), float32(1)
		square++
		for i, v := range sizes {
			n := y[i]
			newProduct := product + float32(sign*v)
			newProduct = float32(newProduct * newProduct)
			newSquare := float32(square + 2*step*n)
			if float32(denominator*newProduct) > float32(newSquare*numerator) && (step > 0 || n != 0) {
				denominator, numerator, best = newSquare, newProduct, i
			}
		}
		product += float32(sign * sizes[best])
		square += 2 * step * y[best]
		y[best] += step
	}
	for i, v := range x {
		if !(v > 0) {
			y[i] = -y[i]
		}
	}
	return float32(square)
}
