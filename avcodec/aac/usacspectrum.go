// Arithmetic decoder of USAC
// Copyright (c) 2024 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/aac/aacdec_ac.c and aacdec_usac.c in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// arithmeticDecoder reads symbols with fractional numbers of bits.
type arithmeticDecoder struct{ value, low, high int }

// newArithmeticDecoder starts to read symbols.
//
// Parameters:
//   - r: the stream.
func newArithmeticDecoder(r *bitio.Reader) arithmeticDecoder {
	return arithmeticDecoder{value: int(r.Bits(16)), high: math.MaxUint16}
}

// next reads a symbol.
//
// Parameters:
//   - r: the stream.
//   - model: the probabilities. Each number is the probability, with 14 bits after the point, that a symbol is larger than
//     the index of the number. There are 4 or 17 numbers.
func (a *arithmeticDecoder) next(r *bitio.Reader, model []uint16) int {
	size := a.high - a.low + 1
	limit := (a.value-a.low+1)<<14 - 1
	symbol, step := 0, 2
	if len(model) == 17 {
		if int(model[0])*size > limit {
			symbol, step = 1, 8
		} else {
			step = 0
		}
	}
	for ; step > 0; step >>= 1 {
		if int(model[symbol+step-1])*size > limit {
			symbol += step
		}
	}
	if symbol > 0 {
		a.high = a.low + (size*int(model[symbol-1]))>>14 - 1
	}
	a.low += (size * int(model[symbol])) >> 14

	// Remove the bits that are the same in both limits.
	for {
		offset := 0
		switch {
		case a.high < 1<<15:
		case a.low >= 1<<15:
			offset = 1 << 15
		case a.low >= 1<<14 && a.high < 3<<14:
			offset = 1 << 14
		default:
			return symbol
		}
		a.low = 2 * (a.low - offset)
		a.high = 2*(a.high-offset) + 1
		a.value = 2*(a.value-offset) | int(r.Bit())
	}
}

// spectrumReader reads the coefficients of one channel. The probabilities depend on the coefficients near the present ones.
type spectrumReader struct {
	last   [512 + 1]uint8 // The levels of the pairs of the last transform. The first ones become those of the present transform.
	length int            // The number of coefficients of the last transform.
}

const (
	largestLevelSum = 15 // The limit of the level of a pair.
	escapeSymbol    = 16 // The symbol that shows that a pair has one more low bit.
	mostLowBits     = 23
)

// adapt changes the levels of the last transform for a transform with a different length.
//
// Parameters:
//   - length: the number of coefficients of the present transform.
//   - isReset: true to forget the last transform.
func (s *spectrumReader) adapt(length int, isReset bool) {
	if isReset {
		clear(s.last[:])
	} else if s.length != length {
		old, ratio := s.last, float32(s.length)/float32(length)
		clear(s.last[:])
		for i := range length / 2 {
			s.last[i] = old[int(float32(i)*ratio)]
		}
	}
	s.length = length
}

// findModel returns the model for a context.
//
// Parameters:
//   - context: the levels near the present pair.
func findModel(context uint32) *[17]uint16 {
	low, high := -1, len(commonContexts)-1
	for high-low > 1 {
		i := (low + high) / 2
		switch entry := commonContexts[i]; {
		case context < entry>>8:
			high = i
		case context > entry>>8:
			low = i
		default:
			return &spectrumModels[entry&0xFF]
		}
	}
	return &spectrumModels[contextRanges[high]]
}

// errSpectrum shows that a coefficient is too large.
var errSpectrum = fmt.Errorf("a coefficient has too many bits: %w", avutil.ErrInvalidData)

// read reads the coefficients of one transform.
//
// Parameters:
//   - r: the stream.
//   - coefficients: gets the coefficients. They are zero before the call.
//   - count: the number of coefficients in the stream.
//   - length: the number of coefficients of the transform.
//   - isReset: refer to adapt.
func (s *spectrumReader) read(r *bitio.Reader, coefficients []float32, count, length int, isReset bool) error {
	s.adapt(length, isReset)
	done := 0
	if count > 0 {
		var err error
		if done, err = s.readPairs(r, coefficients[:count]); err != nil {
			return err
		}
	}
	for i := done; i < length/2; i++ {
		s.last[i] = 1
	}
	clear(s.last[length/2:])
	for i, v := range coefficients[:count] {
		if v != 0 && !r.Flag() {
			coefficients[i] = -v
		}
	}
	return nil
}

// readPairs reads the sizes of the coefficients.
//
// Parameters:
//   - r: the stream.
//   - coefficients: gets the coefficients without a sign.
//
// The result is the number of pairs before the end mark, or all pairs.
func (s *spectrumReader) readPairs(r *bitio.Reader, coefficients []float32) (int, error) {
	decoder := newArithmeticDecoder(r)
	// These are the levels of the last three pairs, and the context of the last pair.
	near, near2, near3, context := uint32(0), uint32(0), uint32(0), uint32(s.last[0])<<12
	powers, i := floatPowers(), 0
	for ; i < len(coefficients)/2; i++ {
		context = (context>>8+uint32(s.last[i+1])<<8)<<4 + near
		state := context
		if i > 3 && near+near2+near3 < 5 {
			state += 0x10000
		}
		symbol, lowBits := 0, 0
		for {
			symbol = decoder.next(r, findModel(state + uint32(min(lowBits, 7))<<17)[:])
			if symbol < escapeSymbol {
				break
			}
			if lowBits++; lowBits > mostLowBits {
				return 0, errSpectrum
			}
		}
		if symbol == 0 && lowBits > 0 {
			break // This is the end mark.
		}
		first, second := symbol&3, symbol>>2
		for range lowBits {
			model := &lowBitModels[2]
			if first == 0 {
				model = &lowBitModels[1]
			} else if second == 0 {
				model = &lowBitModels[0]
			}
			bits := decoder.next(r, model[:])
			first, second = first<<1|bits&1, second<<1|bits>>1
		}
		if max(first, second) < powerCount {
			coefficients[2*i], coefficients[2*i+1] = powers[first], powers[second]
		} else {
			coefficients[2*i], coefficients[2*i+1] = largePower(first), largePower(second)
		}
		// As in FFmpeg, the levels use only the low 16 bits of the coefficients.
		level := min(int(uint16(first))+int(uint16(second))+1, largestLevelSum)
		near, near2, near3 = uint32(level), near, near2
		s.last[i] = uint8(near)
	}
	// The decoder read 16 bits at the start, and it needs only two of them after the last symbol.
	r.SetPosition(limitedPosition(r) - 14)
	return i, nil
}

// largePower returns v^(4/3).
//
// Parameters:
//   - v: the number.
func largePower(v int) float32 { return float32(float64(v) * math.Cbrt(float64(v))) }
