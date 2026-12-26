// MPEG-4 ALS floating-point samples
// Copyright (c) 2009 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavcodec/alsdec.c in FFmpeg 9.1.

package als

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	fractionBits = 23 // The number of fraction bits in a 32-bit floating-point number.
	hiddenBit    = 1 << fractionBits
	exponentBias = 127
)

// floating is the state for streams with floating-point samples. An integer sample contains the most significant bits, and the
// packet has the difference to the correct sample.
type floating struct {
	factors    []uint32 // The fraction bits of the factor for each channel. Zero means that there is no factor.
	exponents  []uint32 // The change of the exponent for each channel.
	fractions  [][]uint32
	sizes      []int // The number of bits in the difference for each sample.
	bytes      []byte
	dictionary *dictionary
}

// newFloating creates the state.
//
// Parameters:
//   - channels: the number of channels.
//   - size: the number of samples for each channel in a frame.
func newFloating(channels, size int) floating {
	f := floating{
		factors: make([]uint32, channels), exponents: make([]uint32, channels), fractions: make([][]uint32, channels),
		sizes: make([]int, size), bytes: make([]byte, 4*size), dictionary: new(dictionary),
	}
	for i := range f.fractions {
		f.fractions[i] = make([]uint32, size)
	}
	f.dictionary.flush()
	return f
}

// readFloat changes the integer samples to floating-point samples.
//
// Parameters:
//   - r: the packet.
//   - isIndependent: the frame does not use data of the frame before.
func (d *decoder) readFloat(r *bitio.Reader, isIndependent bool) error {
	f := &d.float
	r.Skip(32) // The size of the data.
	hasFactors := r.Flag()
	if isIndependent {
		clear(f.factors)
		clear(f.exponents)
		f.dictionary.flush()
	}
	if r.Left() < 8*d.Channels() {
		return audiodec.ErrPacket
	}
	for c := range d.Channels() {
		if err := f.readChannel(r, c, hasFactors, d.samples[d.start(c):][:d.size]); err != nil {
			return err
		}
		r.Align()
	}
	return nil
}

// readChannel changes the samples of a channel.
//
// Parameters:
//   - r: the packet.
//   - channel: the number of the channel.
//   - hasFactor: the channel can have a factor.
//   - samples: the samples.
func (f *floating) readChannel(r *bitio.Reader, channel int, hasFactor bool, samples []int32) error {
	factor := uint32(0)
	if hasFactor {
		if r.Flag() {
			f.factors[channel] = r.Bits(fractionBits)
		}
		factor = f.factors[channel]
	}
	most := int(r.Bits(2)) * 8
	hasZeros, hasExponent := r.Flag(), r.Flag()
	if hasExponent {
		f.exponents[channel] = r.Bits(8)
	}
	fractions, sizes := f.fractions[channel], f.sizes[:len(samples)]
	if hasZeros {
		// If the integer sample is zero, the packet has the full floating-point number.
		for i, v := range samples {
			if sizes[i] = -1; v == 0 {
				sizes[i] = 32
			}
		}
		if err := f.readFractions(r, fractions, sizes); err != nil {
			return err
		}
	}
	if most > 0 {
		for i, v := range samples {
			if sizes[i] = -1; v == 0 {
				continue
			}
			sizes[i] = min(fractionBits, most)
			if factor == 0 {
				size := bits.Len32(magnitude(v)) - 1
				if size > fractionBits {
					return audiodec.ErrPacket
				}
				sizes[i] = min(fractionBits-size, most)
			}
		}
		if err := f.readFractions(r, fractions, sizes); err != nil {
			return err
		}
	}
	for i, v := range samples {
		if v == 0 {
			samples[i] = int32(fractions[i])
			continue
		}
		samples[i] = int32(join(v, factor, fractions[i], f.exponents[channel]))
	}
	return nil
}

// readFractions reads a number for some of the samples. The numbers can have a compression.
//
// Parameters:
//   - r: the packet.
//   - dst: the function writes the numbers to it.
//   - sizes: the number of bits for each sample. A sample with a negative size has no number.
func (f *floating) readFractions(r *bitio.Reader, dst []uint32, sizes []int) error {
	if !r.Flag() {
		for i, size := range sizes {
			if size >= 0 {
				dst[i] = r.Bits(size)
			}
		}
		return nil
	}
	count := 0
	for _, size := range sizes {
		count += (size + 7) / 8 // A negative size gives zero.
	}
	data := f.bytes[:count]
	if err := f.dictionary.read(r, data); err != nil {
		return err
	}
	for i, size := range sizes {
		if size < 0 {
			continue
		}
		v, used := uint32(0), (size+7)/8
		for _, b := range data[:used] {
			v = v<<8 | uint32(b)
		}
		dst[i] = v >> (8*used - size)
		data = data[used:]
	}
	return nil
}

// magnitude returns the absolute value of a number.
//
// Parameters:
//   - v: the number.
func magnitude(v int32) uint32 {
	if v < 0 {
		return -uint32(v)
	}
	return uint32(v)
}

// join makes the bits of a floating-point number.
//
// Parameters:
//   - v: the integer sample, which is not zero.
//   - factor: refer to floating.
//   - difference: the difference in the fraction bits.
//   - exponent: the change of the exponent.
func join(v int32, factor, difference, exponent uint32) uint32 {
	n := magnitude(v)
	size := bits.Len32(n) - 1
	sign, fraction, e := uint32(v)>>31, uint32(uint64(n)<<fractionBits>>size)&(hiddenBit-1), int32(size)-fractionBits
	if factor != 0 {
		sign, fraction, e = multiply(factor, sign, fraction, e)
	}
	fraction = fraction | hiddenBit
	fraction += difference
	for fraction >= 2*hiddenBit {
		e++
		fraction >>= 1
	}
	if fraction != 0 {
		e += int32(exponent) - exponentBias
	}
	return sign<<31 | uint32(e+exponentBias)<<fractionBits | fraction&(hiddenBit-1)
}

// multiply multiplies a number by the factor of its channel. The fractions have no hidden bit here, as in FFmpeg. The result has
// the opposite sign.
//
// Parameters:
//   - factor: the fraction bits of the factor.
//   - sign, fraction, e: the parts of the number.
func multiply(factor, sign, fraction uint32, e int32) (uint32, uint32, int32) {
	product := uint64(factor) * uint64(fraction)
	if product == 0 {
		return 0, 0, -126
	}
	size := bits.Len64(product)
	if cut := size - fractionBits - 1; cut > 0 {
		// This rounds to the nearest number.
		low := uint32(product)
		last := low >> (cut - 1) & 3
		if last == 3 || last == 1 && low&(1<<(cut-1)-1) != 0 {
			product += 1 << cut
		}
		product >>= cut
	} else {
		product <<= -cut
	}
	fraction = uint32(product)
	if fraction&(2*hiddenBit) != 0 {
		size++
		fraction >>= 1
	}
	e = min(max(e+int32(size)-47, -126), 127)
	number := uint32(e)<<fractionBits&0x7F800000 | fraction
	return sign ^ 1, number & (hiddenBit - 1), int32(int8(number >> fractionBits))
}
