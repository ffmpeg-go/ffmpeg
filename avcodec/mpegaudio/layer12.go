// MPEG Audio decoder, layers 1 and 2
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudiodec_template.c in FFmpeg 9.1.

package mpegaudio

import "math/bits"

// The numbers of the frequency bands are fixed-point numbers with fractionBits bits after the point.
const (
	fractionBits = 23
	one          = 1 << fractionBits
)

// quantSteps contains the number of steps for each type of quantization in layer 2.
var quantSteps = [17]int{3, 5, 7, 9, 15, 31, 63, 127, 255, 511, 1023, 2047, 4095, 8191, 16383, 32767, 65535}

// quantBits contains the number of bits for each type of quantization. A negative value is for three samples.
var quantBits = [17]int{-5, -7, 3, -10, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}

// roots contains 2^(-i/3).
var roots = [3]float64{1, 0.7937005259, 0.6299605249}

// factors contains the scale factors for samples with 2 to 16 bits. The first index is the number of bits minus 2.
var factors = func() (t [15][3]int64) {
	for i := range t {
		steps := int64(4) << i
		for j, r := range roots {
			t[i][j] = steps * one / (steps - 1) * int64(float64(r*2*one)+0.5) >> fractionBits
		}
	}
	return t
}()

// groupFactors contains the scale factors for groups of three samples with 3, 5 and 9 steps.
var groupFactors = func() (t [3][3]int32) {
	for i, steps := range []float64{3, 5, 9} {
		for j, r := range roots {
			t[i][j] = int32(float64(r*(4/steps)*one) + 0.5)
		}
	}
	return t
}()

// expandFactors has the same value as factors for floating-point numbers.
//
// FFmpeg calculates the table for the floating-point decoder in a different way, and the result is not the same.
var expandFactors = func() (t [15][3]int64) {
	for i := range t {
		steps := int64(4) << i
		norm := float32(steps * one / (steps - 1))
		for j, r := range roots {
			t[i][j] = int64(float32(float32(r*2) * norm))
		}
	}
	return t
}()

// expand returns the value of one sample.
//
// Parameters:
//   - table: the scale factors for the type of the numbers.
//   - bits: the number of bits in the sample, minus 1.
//   - v: the bits.
//   - scale: the number of the scale factor.
func expand(table *[15][3]int64, bits int, v uint32, scale uint8) int32 {
	product := int64(int32(v)-1<<bits+1) * table[bits-1][scale%3]
	shift := uint(scale/3) + uint(bits)
	return int32((product + 1<<(shift-1)) >> shift)
}

// expandGroup returns the value of a sample that is in a group of three.
//
// Parameters:
//   - steps: the number of steps: 3, 5 or 9.
//   - v: the number of the step.
//   - scale: the number of the scale factor.
func expandGroup(steps int, v int, scale uint8) int32 {
	product := int32(v-steps/2) * groupFactors[steps/4][scale%3]
	if shift := uint(scale / 3); shift > 0 {
		product = (product + 1<<(shift-1)) >> shift
	}
	return product
}

// bandLayout contains the bit allocation of layer 1 or layer 2.
type bandLayout struct {
	bound      int                       // From this band, the channels have the same samples with different scale factors.
	allocation [maxChannels][bands]uint8 // Zero if the band is empty.
	scales     [maxChannels][bands][3]uint8
}

// first returns the number of channels that have their own samples in a band.
//
// Parameters:
//   - band: the band.
//   - channels: the number of channels.
func (l *bandLayout) first(band, channels int) int {
	if band >= l.bound {
		return 1
	}
	return channels
}

// readLayout finds the limit for joint stereo and reads the bit allocation.
//
// Parameters:
//   - count: the number of bands.
//   - size: a function that returns the number of bits for a band.
func (d *frameDecoder[T, O]) readLayout(count int, size func(band int) int) (l bandLayout) {
	l.bound = count
	if d.header.Mode == JointStereo {
		l.bound = min((d.header.ModeExtension+1)*4, count)
	}
	for band := range count {
		for c := range l.first(band, d.header.Channels) {
			l.allocation[c][band] = uint8(d.bits.Bits(size(band)))
		}
		if band >= l.bound {
			l.allocation[1][band] = l.allocation[0][band]
		}
	}
	return l
}

// decodeLayer1 decodes a frame of layer 1.
func (d *frameDecoder[T, O]) decodeLayer1() {
	channels := d.header.Channels
	l := d.readLayout(bands, func(int) int { return 4 })
	for band := range bands {
		for c := range channels {
			if l.allocation[c][band] != 0 {
				l.scales[c][band][0] = uint8(d.bits.Bits(6))
			}
		}
	}
	for i := range 12 {
		for band := range bands {
			first := l.first(band, channels)
			for c := range first {
				if n := int(l.allocation[c][band]); n == 0 {
					d.setSamples(&l, c, band, i, 0, func(uint8) int32 { return 0 })
				} else {
					v := d.bits.Bits(n + 1)
					d.setSamples(&l, c, band, i, 0, func(scale uint8) int32 { return expand(d.factors, n, v, scale) })
				}
			}
		}
	}
}

// setSamples writes a sample to its channel. If the channels have the same samples, it writes to both of them.
//
// Parameters:
//   - l: the bit allocation.
//   - channel, band: the position.
//   - i: the number of the sample.
//   - part: the number of the scale factor for this part of the frame.
//   - value: a function that calculates the sample for a scale factor.
func (d *frameDecoder[T, O]) setSamples(l *bandLayout, channel, band, i, part int, value func(scale uint8) int32) {
	last := channel
	if band >= l.bound {
		last = d.header.Channels - 1
	}
	for c := channel; c <= last; c++ {
		d.bandSamples[c][i][band] = T(value(l.scales[c][band][part]))
	}
}

// decodeLayer2 decodes a frame of layer 2.
func (d *frameDecoder[T, O]) decodeLayer2() {
	h := &d.header
	table := allocations(h.BitRate/1000, h.Channels, h.SampleRate, h.LowRate)
	l := d.readLayout(len(table), func(band int) int { return bits.Len(uint(len(table[band]))) })
	d.readScales(&l, len(table))
	for i := 0; i < 36; i += 3 {
		for band := range table {
			for c := range l.first(band, h.Channels) {
				d.readTriple(&l, table[band], c, band, i)
			}
		}
		for band := len(table); band < bands; band++ {
			for c := range h.Channels {
				for j := range 3 {
					d.bandSamples[c][i+j][band] = 0
				}
			}
		}
	}
}

// readTriple reads three samples of layer 2.
//
// Parameters:
//   - l: the bit allocation.
//   - types: the types of quantization for the band.
//   - c, band: the position.
//   - i: the number of the first sample.
func (d *frameDecoder[T, O]) readTriple(l *bandLayout, types []uint8, c, band, i int) {
	part := i / 12
	if l.allocation[c][band] == 0 {
		for j := range 3 {
			d.setSamples(l, c, band, i+j, part, func(uint8) int32 { return 0 })
		}
		return
	}
	kind := types[l.allocation[c][band]-1]
	size, steps := quantBits[kind], quantSteps[kind]
	if size > 0 {
		for j := range 3 {
			v := d.bits.Bits(size)
			d.setSamples(l, c, band, i+j, part, func(scale uint8) int32 { return expand(d.factors, size-1, v, scale) })
		}
		return
	}
	group := int(d.bits.Bits(-size))
	for j := range 3 {
		v := group
		if j < 2 {
			v = group % steps
			group /= steps
		}
		d.setSamples(l, c, band, i+j, part, func(scale uint8) int32 { return expandGroup(steps, v, scale) })
	}
}

// readScales reads the scale factors of layer 2. Each of the three parts of a frame can have different factors.
//
// Parameters:
//   - l: the bit allocation. The function writes the scale factors to it.
//   - count: the number of bands.
func (d *frameDecoder[T, O]) readScales(l *bandLayout, count int) {
	var codes [maxChannels][bands]uint8
	// each calls a function for each band that is not empty.
	each := func(do func(c, band int)) {
		for band := range count {
			for c := range d.header.Channels {
				if l.allocation[c][band] != 0 {
					do(c, band)
				}
			}
		}
	}
	each(func(c, band int) { codes[c][band] = uint8(d.bits.Bits(2)) })
	each(func(c, band int) {
		next := func() uint8 { return uint8(d.bits.Bits(6)) }
		first := next()
		s := [3]uint8{first, first, first}
		switch codes[c][band] {
		case 0:
			s[1] = next()
			s[2] = next()
		case 1:
			s[2] = next()
		case 3:
			s[1] = next()
			s[2] = s[1]
		}
		l.scales[c][band] = s
	})
}
