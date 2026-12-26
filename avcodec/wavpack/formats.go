// WavPack lossless audio decoder
// Copyright (c) 2006,2011 Konstantin Shishkov
// Copyright (c) 2020 David Bryant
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

// Ported to Go from libavcodec/wavpack.c in FFmpeg 9.1.

package wavpack

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// integerFormat describes how to make integer samples from the samples of the prediction.
type integerFormat struct {
	extraBits int   // The number of low bits that are in a different part of the block.
	repeat    int32 // This bit of a sample also gives the bits below it.
	ones      int32 // The bits below a sample if they are always one.
	shift     int
	lastShift int // The shift after the limits.

	isHybrid      bool
	lowest, limit int32
}

// start sets the values from the header of the block. The result is false if they are not correct.
//
// Parameters:
//   - b: the block.
func (f *integerFormat) start(b *block) bool {
	size := b.sampleBits()
	*f = integerFormat{
		isHybrid: b.residual.isHybrid, lowest: math.MinInt32 >> (32 - size), limit: math.MaxInt32 >> (32 - size),
		lastShift: b.format.Size()*8 - size + int(b.flags>>13&0x1F),
	}
	return f.lastShift >= 0 && f.lastShift < 32
}

// read reads the format from a part of the block.
//
// Parameters:
//   - data: the contents of the part, which has 4 bytes.
//   - b: the block.
func (f *integerFormat) read(data []byte, b *block) {
	if data[0] > 30 {
		return
	}
	f.extraBits = int(data[0])
	if data[1] != 0 {
		f.shift = int(data[1])
	}
	if data[2] != 0 {
		f.repeat, f.ones, f.shift = 1, 1, int(data[2])
	}
	if data[3] != 0 {
		f.repeat, f.shift = 1, int(data[3])
	}
	if f.shift > 31 {
		f.repeat, f.ones, f.shift = 0, 0, 0
		return
	}
	// The original decoder operates with 24 bits for lossy samples with 32 bits.
	if f.isHybrid && b.format.Size() == 4 && f.lastShift < 8 && f.shift > 8 {
		f.lastShift += 8
		f.shift -= 8
		f.lowest >>= 8
		f.limit >>= 8
	}
}

// convert changes the samples.
//
// Parameters:
//   - channels: the samples of each channel.
//   - extraBits: the low bits, or nil.
func (f *integerFormat) convert(channels [][]int32, extraBits *bitio.LittleReader) {
	for i := range channels[0] {
		for ch := range channels {
			v := channels[ch][i]
			if f.extraBits > 0 {
				v <<= f.extraBits
				if extraBits != nil && extraBits.Left() >= f.extraBits {
					v |= int32(extraBits.Bits(f.extraBits))
				}
			}
			bit := v&f.repeat | f.ones
			v = (v+bit)<<f.shift - bit
			if f.isHybrid {
				v = min(max(v, f.lowest), f.limit)
			}
			channels[ch][i] = v << f.lastShift
		}
	}
}

// These are the flags of a floatFormat.
const (
	floatShiftOnes = 0x01 // The low bits are ones.
	floatShiftSame = 0x02 // The low bits are all the same.
	floatShiftSent = 0x04 // The low bits are in the extra bits.
	floatZeroSent  = 0x08 // The extra bits contain very small numbers.
	floatZeroSign  = 0x10 // The extra bits contain the sign of a zero.
)

// floatFormat describes how to make floating-point samples from the samples of the prediction.
type floatFormat struct {
	flags           uint8
	shift           uint8
	largestExponent int32
}

// convert makes one sample.
//
// Parameters:
//   - v: the sample from the prediction.
//   - extraBits: more bits of the sample, or nil.
func (f *floatFormat) convert(v int32, extraBits *bitio.LittleReader) float32 {
	const (
		fractionBits = 23
		infinity     = 255 // This exponent is for numbers that are not finite.
	)
	flag := func() bool { return extraBits != nil && extraBits.Flag() }
	fraction, exponent, sign := uint32(0), int32(0), uint32(0)
	if v == 0 {
		switch {
		case f.flags&floatZeroSent == 0 || extraBits == nil:
		case extraBits.Flag():
			fraction = extraBits.Bits(fractionBits)
			if f.largestExponent >= 25 {
				exponent = int32(extraBits.Bits(8))
			}
			sign = extraBits.Bits(1)
		case f.flags&floatZeroSign != 0:
			sign = extraBits.Bits(1)
		}
		return math.Float32frombits(sign<<31 | uint32(exponent)<<fractionBits | fraction)
	}
	v <<= f.shift
	if v < 0 {
		v, sign = -v, 1
	}
	fraction, exponent = uint32(v), f.largestExponent
	switch {
	case fraction >= 1<<(fractionBits+1):
		fraction, exponent = 0, infinity
		if flag() {
			fraction = extraBits.Bits(fractionBits)
		}
	case exponent != 0:
		shift := int32(fractionBits + 1 - max(bits.Len32(fraction), 1))
		if exponent <= shift {
			exponent--
			shift = exponent
		}
		exponent -= shift
		if shift > 0 {
			fraction <<= shift
			ones := uint32(1)<<shift - 1
			switch {
			case f.flags&floatShiftOnes != 0, f.flags&floatShiftSame != 0 && flag():
				fraction |= ones
			case f.flags&floatShiftSent != 0 && extraBits != nil:
				fraction |= extraBits.Bits(int(shift))
			}
		}
	}
	return math.Float32frombits(sign<<31 | uint32(exponent)<<fractionBits | fraction&(1<<fractionBits-1))
}
