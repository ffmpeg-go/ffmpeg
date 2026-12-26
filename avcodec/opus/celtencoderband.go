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

	"github.com/avsuite-go/ffmpeg/internal/kernel"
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
	gain /= sqrt32(f.search.find(x, y, pulses))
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

// pulseGroup is the number of values that the vector code compares at the same time.
const pulseGroup = 4

// noPulse is a very large change of the length. The search does not select a position with this value.
const noPulse = 1e20

// pulseSearch has the values that the search for the best position of a pulse needs. The memory after the band contains
// the value [noPulse], so that the vector code can read full groups.
type pulseSearch struct {
	sizes     [maxBandSize + pulseGroup]float32 // The absolute values of the spectrum. They are negative to remove pulses.
	changes   [maxBandSize + pulseGroup]float32 // The change of the square of the length, minus 1, for a pulse at each position.
	temporary [maxBandSize + pulseGroup]float32 // The products of [roundPulses], or the quotients of [bestPulse].
}

// start prepares the search.
//
// Parameters:
//   - y: the number of pulses at each position.
//   - step: 1 to add pulses, or -1 to remove them.
func (s *pulseSearch) start(y []int32, step int32) {
	for i, n := range y {
		s.sizes[i] *= float32(step)
		s.change(i, n, step)
	}
	for i := range pulseGroup {
		s.changes[len(y)+i] = noPulse
	}
}

// change sets the values for a new number of pulses.
//
// Parameters:
//   - at: the position.
//   - n: the number of pulses at the position.
//   - step: refer to start.
func (s *pulseSearch) change(at int, n, step int32) {
	s.changes[at] = float32(2 * step * n)
	if step < 0 && n == 0 {
		s.changes[at] = noPulse
	}
}

// These functions have versions with vectors.
var (
	bestPulse   = kernel.New(bestPulsePlain)
	roundPulses = kernel.New(roundPulsesPlain)
)

// roundPulsesPlain calculates the first number of pulses at each position. It also writes the products of these numbers and
// the spectrum to the field temporary.
//
// Parameters:
//   - s: the absolute values of the spectrum.
//   - y: receives the numbers.
//   - scale: the factor for the spectrum.
//
// It returns the sum of the squares of the numbers and the sum of the numbers.
func roundPulsesPlain(s *pulseSearch, y []int32, scale float32) (square, count int32) {
	products := s.temporary[:len(y)]
	for i, v := range s.sizes[:len(y)] {
		n := int32(math.RoundToEven(float64(float32(scale * v))))
		y[i] = n
		square += n * n
		count += n
		products[i] = float32(n) * v
	}
	return square, count
}

// bestPulsePlain finds the position where a pulse makes the angle to the spectrum as small as possible.
//
// Parameters:
//   - s: the values for each position.
//   - size: the number of positions.
//   - product: the scalar product of the pulses and the spectrum.
//   - square: the square of the length of the pulses, plus 1.
func bestPulsePlain(s *pulseSearch, size int, product, square float32) int {
	best, numerator, denominator := 0, float32(0), float32(1)
	changes := s.changes[:size]
	for i, v := range s.sizes[:size] {
		newProduct := product + v
		newProduct = float32(newProduct * newProduct)
		newSquare := square + changes[i]
		if float32(denominator*newProduct) > float32(newSquare*numerator) {
			denominator, numerator, best = newSquare, newProduct, i
		}
	}
	return best
}

// find finds the vector of pulses that has almost the same direction as the spectrum.
//
// Parameters:
//   - x: the spectrum.
//   - y: the function fills it with the vector.
//   - pulses: the number of pulses.
//
// The result is the square of the length of the vector.
func (s *pulseSearch) find(x []float32, y []int32, pulses int) float32 {
	// The signs do not have an effect on the search. Thus y contains the absolute values until the end.
	sizes := s.sizes[:len(x)]
	y = y[:len(x)]
	sum := float32(0)
	for i, v := range x {
		sizes[i] = float32(math.Abs(float64(v)))
		sum += sizes[i]
	}
	scale := float32(pulses) / (sum + epsilon)
	square, count := roundPulses.Best(s, y, scale)
	pulses -= int(count)
	product := float32(0)
	for _, v := range s.temporary[:len(x)] {
		product += v
	}

	// Because of the rounding, some pulses can be missing or too many. Add or remove them one at a time.
	step := int32(1)
	if pulses < 0 {
		step, pulses = -1, -pulses
	}
	if pulses > 0 {
		s.start(y, step)
	}
	for range pulses {
		best := bestPulse.Best(s, len(x), product, float32(square+1))
		product += sizes[best]
		square += 2*step*y[best] + 1
		y[best] += step
		s.change(best, y[best], step)
	}
	for i, v := range x {
		if !(v > 0) {
			y[i] = -y[i]
		}
	}
	return float32(square)
}
