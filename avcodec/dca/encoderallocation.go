// Copyright (C) 2008-2012 Alexander E. Patrakov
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

// Ported to Go from libavcodec/dcaenc.c in FFmpeg 9.1.

package dca

import (
	"sync"

	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// encoderBooks contains the codebooks for the encoder. The index of a code is its symbol.
type encoderBooks struct {
	samples    [len(selectorBooks)][][]bitio.Code // The first index is the quantizer less 1. Zero is in the middle of a book.
	allocation [len(allocationCodes)][]bitio.Code
}

// writeBooks returns the codebooks for the encoder.
var writeBooks = sync.OnceValue(func() *encoderBooks {
	// bySymbol makes one book.
	bySymbol := func(list []code) []bitio.Code {
		codes, _ := expand(list, 0)
		book := make([]bitio.Code, len(codes))
		for _, c := range codes {
			book[c.Symbol] = c
		}
		return book
	}
	b := new(encoderBooks)
	lists := quantizerCodes[:]
	for i, count := range selectorBooks {
		for range count {
			b.samples[i] = append(b.samples[i], bySymbol(lists[0]))
			lists = lists[1:]
		}
	}
	for i, list := range allocationCodes {
		b.allocation[i] = bySymbol(list)
	}
	return b
})

// encoderQuantizers is the number of quantizers. The quantizer 0 is for a subband without samples.
const encoderQuantizers = len(inverseSteps)

// plainCost returns the number of bits for the samples of a subband without a codebook.
//
// Parameters:
//   - quantizer: the quantizer.
func plainCost(quantizer int) int {
	switch {
	case quantizer == 0:
		return -8 // There is also no scale factor and no transition mode. Refer to fixedBits.
	case quantizer < len(blockCodeBits):
		return int(blockCodeBits[quantizer]) * encoderBlocks / 4
	}
	return plainBits(quantizer) * encoderBlocks
}

// plainBits returns the number of bits for one sample without a codebook.
//
// Parameters:
//   - quantizer: the quantizer. It is not less than 8.
func plainBits(quantizer int) int { return quantizer - 3 }

// encoderSubband is one subband of a channel.
type encoderSubband struct {
	samples   [historySize + encoderBlocks]int32 // The first samples are the last ones of the frame before, as in the decoder.
	predictor int                                // The index in predictors, or a negative number.
	history   [historySize]int32                 // The first samples, with the point of the predictors.
	level     int32                              // The level of the largest sample.
	coded     int32                              // The level of the largest number to quantize. It is lower if there is a predictor.

	quantizer  int
	candidates [encoderQuantizers]candidate // The results for each quantizer.
	known      uint32                       // The candidates that are complete, with one bit for each quantizer.
}

// candidate is the result of a quantizer. The search for the best quantizers uses the same results many times.
type candidate struct {
	scale   uint8 // The code of the scale factor.
	codes   [encoderBlocks]int32
	costs   [7]uint16          // The number of bits with each codebook.
	history [historySize]int32 // The last samples in the decoder.
}

// chosen returns the result of the present quantizer.
func (s *encoderSubband) chosen() *candidate { return &s.candidates[s.quantizer] }

// start examines the samples of a new frame.
//
// Parameters:
//   - predicts: use a predictor if it helps.
func (s *encoderSubband) start(predicts bool) {
	s.known = 0
	s.level = encoderTable().peak(s.samples[historySize:])
	s.predictor, s.coded = -1, s.level
	if predicts {
		s.findPredictor()
	}
}

// try calculates the result of a quantizer, if it is not known.
//
// Parameters:
//   - quantizer: the quantizer.
//   - steps: the step sizes of the quantizers.
func (s *encoderSubband) try(quantizer int, steps *[32]int32) *candidate {
	c := &s.candidates[quantizer]
	if s.known>>quantizer&1 != 0 {
		return c
	}
	s.known |= 1 << quantizer
	scale, inverse := findScale(s.coded, quantizer)
	c.scale = uint8(scale)
	decoder := newDequantizer(steps[quantizer], scaleFactors7[scale])
	if s.predictor >= 0 {
		s.quantizeDifferences(c, inverse, decoder)
	} else {
		for i, v := range s.samples[historySize:] {
			c.codes[i] = inverse.quantize(v)
		}
		for i := range c.history {
			c.history[i] = decoder.sample(c.codes[encoderBlocks-historySize+i])
		}
	}
	if quantizer > 0 && quantizer <= len(selectorBooks) {
		for i, book := range writeBooks().samples[quantizer-1] {
			cost, zero := 0, int32(len(book)/2)
			for _, code := range c.codes {
				cost += book[zero+code].Length
			}
			c.costs[i] = uint16(cost)
		}
	}
	return c
}

// findScale finds the smallest scale factor that is possible for a quantizer.
//
// Parameters:
//   - level: the level of the largest value.
//   - quantizer: the quantizer.
//
// The other result converts a value to a code.
func findScale(level int32, quantizer int) (int, inverse) {
	const largest = 124
	step := inverseSteps[quantizer]
	// combine returns the inverse of the product of the scale factor and the step size.
	combine := func(scale int) inverse {
		s := inverseScales[scale]
		return inverse{multiply(s.mantissa, step.mantissa, 32), s.exponent + step.exponent - 17}
	}
	peak, limit := encoderTable().levels[-level], (quantizerLevels[quantizer]-1)/2
	scale := len(inverseScales) - 1
	for less := 64; less > 0; less >>= 1 {
		if inverseScales[scale-less].exponent+step.exponent > 17 && combine(scale-less).quantize(peak) <= limit {
			scale -= less
		}
	}
	scale = min(scale, largest)
	return scale, combine(scale)
}

// fixedBits returns the size of the parts of a frame that are always present. It includes the scale factors.
func (e *encoder) fixedBits() int {
	const header, channel, low = 132, 333, 72
	bits := header + channel*len(e.arrangement.channels)
	if e.hasLow() {
		bits += low
	}
	return bits
}

// extremes tells if all subbands have the same quantizer at an end of the range.
type extremes uint8

// These are the values of extremes.
const (
	allSmallest extremes = 1 << iota
	allLargest
)

// tryNoise selects the quantizers and the codebooks for a level of the noise.
//
// Parameters:
//   - noise: the level relative to the masking.
//   - needsAll: do not use subbands without samples.
//
// The result is the size of the frame in bits.
func (e *encoder) tryNoise(noise int32, needsAll bool) (int, extremes) {
	bits, ends := e.fixedBits(), allSmallest|allLargest
	for i := range e.channels {
		ch := &e.channels[i]
		var costs [len(selectorBooks)][7]int // The bits for each quantizer with each codebook.
		var plain [len(selectorBooks)]int    // The bits for each quantizer without a codebook.
		for b := range ch.subbands {
			s := &ch.subbands[b]
			q, end := selectQuantizer(s.level-e.masking[b]-noise, needsAll)
			s.quantizer = q
			ends &= end
			if s.predictor >= 0 {
				bits += predictorBits
			}
			c := s.try(q, e.steps)
			if q == 0 || q > len(plain) {
				bits += plainCost(q)
				continue
			}
			plain[q-1] += plainCost(q)
			for j, cost := range c.costs {
				costs[q-1][j] += int(cost)
			}
		}
		bits += ch.selectAllocationBook()
		for q := range plain {
			bits += ch.selectBook(q, plain[q], costs[q][:selectorBooks[q]])
		}
	}
	return bits, ends
}

// selectQuantizer selects the quantizer of a subband.
//
// Parameters:
//   - ratio: the necessary ratio of the signal to the noise in centibels.
//   - needsAll: do not use the quantizer 0.
func selectQuantizer(ratio int32, needsAll bool) (int, extremes) {
	switch {
	case ratio >= 1312:
		return encoderQuantizers - 1, allLargest
	case ratio >= 222:
		return int(8 + multiply(ratio-222, 69000000, 32)), 0
	case ratio >= 0:
		return int(2 + multiply(ratio, 106000000, 32)), 0
	case needsAll || ratio >= -140:
		return 1, allSmallest
	}
	return 0, 0
}

// selectAllocationBook selects the codebook for the quantizers of a channel. The result is the size in bits.
func (c *encoderChannel) selectAllocationBook() int {
	const plainBits, noBook = 5 * coreSubbands, len(allocationCodes) + 1
	c.allocationBook = noBook
	best := plainBits
	for i, book := range writeBooks().allocation {
		bits := 0
		for b := range c.subbands {
			q := c.subbands[b].quantizer
			if q == 0 || q > len(book) {
				return plainBits // The codebooks do not contain all quantizers.
			}
			bits += book[q-1].Length
		}
		if bits < best {
			best, c.allocationBook = bits, i
		}
	}
	return best
}

// selectBook selects the codebook for all samples of a channel with the same quantizer. The result is the size in bits.
//
// Parameters:
//   - index: the quantizer less 1.
//   - plain: the size without a codebook, or zero if there are no samples.
//   - costs: the size with each codebook.
func (c *encoderChannel) selectBook(index, plain int, costs []int) int {
	const adjustment = 2 // A codebook needs an adjustment of the scale factor.
	c.selectors[index] = len(costs)
	if plain == 0 {
		return 0
	}
	best := 0
	for i, cost := range costs {
		if cost < costs[best] {
			best = i
		}
	}
	if bits := costs[best] + adjustment; bits < plain {
		c.selectors[index] = best
		return bits
	}
	return plain
}

// allocate finds the lowest noise for which the frame is not too large. It starts at the noise of the frame before.
//
// Parameters:
//   - needsAll: do not use subbands without samples. If this is not possible, the function ignores it.
func (e *encoder) allocate(needsAll bool) {
	const largestStep = 128
	available := 8 * e.size
	noise := e.noise // The largest noise that is known to be sufficient, after the loops.
	bits, ends := e.tryNoise(noise, needsAll)
	if bits > available {
		for bits > available {
			noise += largestStep
			if bits, ends = e.tryNoise(noise, needsAll); bits > available && ends == allSmallest && needsAll {
				e.allocate(false) // The smallest quantizer in all subbands is not sufficient.
				return
			}
		}
	} else {
		ends = 0
		for low := noise; bits <= available; {
			noise = low
			if ends == allLargest {
				e.noise = noise // The bit rate is larger than necessary.
				return
			}
			low -= largestStep
			bits, ends = e.tryNoise(low, needsAll)
		}
	}
	for step := int32(largestStep / 2); step > 0; step /= 2 {
		if bits, _ := e.tryNoise(noise-step, needsAll); bits <= available {
			noise -= step
		}
	}
	e.tryNoise(noise, needsAll)
	e.noise = noise
}
