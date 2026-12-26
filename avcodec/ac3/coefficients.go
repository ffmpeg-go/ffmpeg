// Transform coefficients of AC-3
// Copyright (c) 2006 Kartikey Mahendra BHATT (bhattkm at gmail dot com)
// Copyright (c) 2007-2008 Bartlomiej Wolowiec <bartek.wolowiec@gmail.com>
// Copyright (c) 2007 Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavcodec/ac3dec.c, libavcodec/ac3dec_fixed.c and libavcodec/ac3dec_data.c in FFmpeg 9.1.

package ac3

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

// largestExponent is the largest exponent of a coefficient. The value of a coefficient is mantissa / 2^exponent.
const largestExponent = 24

// channel contains the information about one channel.
type channel[T coefficient] struct {
	start, end int  // The limits of the frequencies that have mantissas.
	isShort    bool // The block has two short transforms.
	hasDither  bool // Mantissas without bits are noise and not zero.
	isHybrid   bool // The channel uses the adaptive hybrid transform.

	// These fields are for the coupling channel.
	isCoupled, isFirstCoupling bool
	couplingLevels             [maxCouplingBands]int32

	// These fields are for the spectral extension.
	isExtended, isFirstExtension bool
	attenuation                  int // The index of the filter at the limits of the bands, or -1.
	noiseBlend, signalBlend      [maxExtensionBands]T

	exponentGroups int
	exponents      [blockSize]uint8
	ratio          int // The ratio of the signal to the noise.
	fastGain       int
	levels         levels
	deltas         deltas
	mask           [criticalBands]int16
	pointers       [blockSize]uint8

	hybrid   [blockSize][maxBlocks]int32 // The mantissas of all blocks, if the channel uses the hybrid transform.
	raw      [blockSize]T                // The coefficients before the gain.
	spectrum [blockSize]T                // The input of the inverse transform.
}

// readExponents reads the exponents. The stream contains the difference between two exponents, in groups of three.
//
// Parameters:
//   - r: the source.
//   - strategy: 1, 2 or 3 if one difference is for 1, 2 or 4 frequencies.
//   - isCoupling: true for the coupling channel, whose first exponent has only an even part.
func (c *channel[T]) readExponents(r *bitio.Reader, strategy uint8, isCoupling bool) error {
	exponent, at := int(r.Bits(4)), c.start
	if isCoupling {
		exponent <<= 1
	}
	c.exponents[0] = uint8(exponent)
	if !isCoupling {
		at++
	}
	size := 1 << (strategy - 1)
	for range c.exponentGroups {
		group := int(r.Bits(7))
		if group >= 125 {
			return fmt.Errorf("the group of exponents %d is out of range: %w", group, avutil.ErrInvalidData)
		}
		for _, difference := range [3]int{group / 25, group / 5 % 5, group % 5} {
			exponent += difference - 2
			if exponent < 0 || exponent > largestExponent {
				return fmt.Errorf("the exponent %d is out of range: %w", exponent, avutil.ErrInvalidData)
			}
			for i := range c.exponents[at : at+size] {
				c.exponents[at+i] = uint8(exponent)
			}
			at += size
		}
	}
	return nil
}

// allocate calculates the number of bits for each mantissa.
//
// Parameters:
//   - a: the parameters.
//   - stage: the first stage that is necessary.
//   - isLow: true for the low-frequency channel.
func (c *channel[T]) allocate(a *allocation, stage uint8, isLow bool) error {
	if stage >= newLevels {
		c.levels.calculate(&c.exponents, c.start, c.end)
	}
	if stage >= newMask {
		if err := a.mask(&c.mask, &c.levels.bands, c.start, c.end, c.fastGain, isLow, &c.deltas); err != nil {
			return err
		}
	}
	if stage >= newPointers {
		table := &pointers
		if c.isHybrid {
			table = &hybridPointers
		}
		point(&c.pointers, &c.mask, &c.levels.bins, c.start, c.end, c.ratio, a.floor, table)
	}
	return nil
}

// symmetric returns the mantissa for a code of a quantizer that has an odd number of levels.
//
// Parameters:
//   - code: the code.
//   - levels: the number of levels.
func symmetric(code, levels int) int32 { return int32((code - levels>>1) * (1 << 24) / levels) }

// These tables convert codes to mantissas. The number is the pointer. The pointers 1 and 2 have three mantissas in one code,
// and the pointer 4 has two.
var (
	mantissas1 [32][3]int32
	mantissas2 [128][3]int32
	mantissas3 [8]int32
	mantissas4 [128][2]int32
	mantissas5 [16]int32
)

func init() {
	for i := range mantissas1 {
		mantissas1[i] = [3]int32{symmetric(i/9, 3), symmetric(i/3%3, 3), symmetric(i%3, 3)}
	}
	for i := range mantissas2 {
		mantissas2[i] = [3]int32{symmetric(i/25, 5), symmetric(i/5%5, 5), symmetric(i%5, 5)}
		mantissas4[i] = [2]int32{symmetric(i/11, 11), symmetric(i%11, 11)}
	}
	for i := range 7 {
		mantissas3[i] = symmetric(i, 7)
	}
	for i := range 15 {
		mantissas5[i] = symmetric(i, 15)
	}
}

// exponentFactors contains 2^-exponent.
var exponentFactors = func() (t [largestExponent + 1]float32) {
	for i := range t {
		t[i] = float32(math.Ldexp(1, -i))
	}
	return t
}()

// mantissaReader reads mantissas. It keeps those that remain from a group of two or three.
type mantissaReader struct {
	r            *bitio.Reader
	left1, left2 []int32
	left4        int32
	hasLeft4     bool
}

// next reads the next mantissa.
//
// Parameters:
//   - pointer: the bit allocation pointer, from 1 to 15.
func (m *mantissaReader) next(pointer uint8) int32 {
	switch pointer {
	case 1:
		if len(m.left1) == 0 {
			m.left1 = mantissas1[m.r.Bits(5)][:]
		}
		v := m.left1[0]
		m.left1 = m.left1[1:]
		return v
	case 2:
		if len(m.left2) == 0 {
			m.left2 = mantissas2[m.r.Bits(7)][:]
		}
		v := m.left2[0]
		m.left2 = m.left2[1:]
		return v
	case 3:
		return mantissas3[m.r.Bits(3)]
	case 4:
		if m.hasLeft4 {
			m.hasLeft4 = false
			return m.left4
		}
		pair := &mantissas4[m.r.Bits(7)]
		m.left4, m.hasLeft4 = pair[1], true
		return pair[0]
	case 5:
		return mantissas5[m.r.Bits(4)]
	}
	size := int(mantissaBits[min(pointer, 15)])
	return m.r.Signed(size) << (24 - size)
}

// extraBits returns the number of bits after the point in the coefficients of the fixed-point decoder. The hybrid transform
// of E-AC-3 has no space for them.
func (d *decoder[T, O]) extraBits() int {
	if d.header.IsEnhanced() {
		return 0
	}
	return 2
}

// dequantize calculates a coefficient.
//
// Parameters:
//   - mantissa, exponent: the two parts of the number.
//   - extra: refer to extraBits.
func dequantize[T coefficient](mantissa int32, exponent uint8, extra int) T {
	if isFixed[T]() {
		return T(mantissa << extra >> exponent)
	}
	return T(float32(mantissa) * exponentFactors[exponent])
}

// ditherNoise returns a mantissa with a random value from -0.707 to 0.707.
//
// Parameters:
//   - noise: the source of the random numbers.
func ditherNoise(noise *lfg.Generator) int32 { return int32(noise.Next()>>8*181>>8) - 5931008 }

// readRaw reads the coefficients of a block.
//
// Parameters:
//   - m: the source.
//   - noise: the source of random numbers.
//   - hasDither: true to use noise for mantissas without bits.
//   - extra: refer to extraBits.
func (c *channel[T]) readRaw(m *mantissaReader, noise *lfg.Generator, hasDither bool, extra int) {
	for i := c.start; i < c.end; i++ {
		pointer, exponent := c.pointers[i], c.exponents[i]
		if pointer != 0 {
			c.raw[i] = dequantize[T](m.next(pointer), exponent, extra)
			continue
		}
		if !hasDither {
			c.raw[i] = 0
			continue
		}
		mantissa := ditherNoise(noise)
		if isFixed[T]() && extra != 0 && exponent == largestExponent {
			// The noise is smaller than one, thus it is necessary to round it. The rounding is symmetrical.
			scaled := mantissa << extra
			c.raw[i] = T((scaled + 1<<(largestExponent-1) + scaled>>31) >> largestExponent)
			continue
		}
		c.raw[i] = dequantize[T](mantissa, exponent, extra)
	}
}

// readCoefficients reads the coefficients of all channels.
//
// Parameters:
//   - block: the index of the block.
func (d *decoder[T, O]) readCoefficients(block int) {
	m := mantissaReader{r: &d.bits}
	read := func(i int) {
		c := &d.channels[i]
		if !c.isHybrid {
			c.readRaw(&m, &d.noise, i == coupling || c.hasDither, d.extraBits())
			return
		}
		if block == 0 {
			c.readHybrid(&d.bits, &d.noise) // The first block contains the mantissas of all blocks.
		}
		for j := c.start; j < c.end; j++ {
			c.raw[j] = dequantize[T](c.hybrid[j][block], c.exponents[j], 0)
		}
	}
	shared, hasShared := &d.channels[coupling], false
	for i := 1; i <= d.header.Channels; i++ {
		c := &d.channels[i]
		read(i)
		end := c.end
		if c.isCoupled {
			if !hasShared {
				// The coupling channel comes after the first channel that uses it. A damaged stream can also have own
				// coefficients for the next channels at these frequencies. FFmpeg uses them, thus the order is important.
				read(coupling)
				for j := i; j < d.lowChannel(); j++ {
					if d.channels[j].isCoupled {
						d.uncouple(j)
					}
				}
				hasShared = true
			}
			end = shared.end
		}
		clear(c.raw[end:])
	}
	for i := 1; i < d.lowChannel(); i++ {
		if c := &d.channels[i]; c.isCoupled && !c.hasDither {
			// This channel must not have the noise of the coupling channel.
			for j := shared.start; j < shared.end; j++ {
				if shared.pointers[j] == 0 {
					c.raw[j] = 0
				}
			}
		}
	}
}

// uncouple calculates the high frequencies of a channel from the coupling channel.
//
// Parameters:
//   - index: the index of the channel.
func (d *decoder[T, O]) uncouple(index int) {
	c, shared := &d.channels[index], &d.channels[coupling]
	i := shared.start
	for band, size := range d.couplingBands.sizes[:d.couplingBands.count] {
		src := shared.raw[i:][:size]
		dst := c.raw[i:][:size]
		i += int(size)
		if isFixed[T]() {
			level := int64(c.couplingLevels[band] << 5)
			for j, v := range src {
				dst[j] = T(int64(int32(v)<<4) * level >> 32)
			}
		} else {
			level := T(float32(c.couplingLevels[band]) * (1.0 / (1 << 23)))
			for j, v := range src {
				dst[j] = v * level
			}
		}
		if index == 2 && d.phaseFlags[band] {
			for j := range dst {
				dst[j] = -dst[j]
			}
		}
	}
}

// rematrix calculates two channels from their sum and their difference.
func (d *decoder[T, O]) rematrix() {
	left, right := &d.channels[1], &d.channels[2]
	end := min(left.end, right.end)
	for band, isSum := range d.rematrixFlags[:d.rematrixCount] {
		if !isSum {
			continue
		}
		for i := int(rematrixBands[band]); i < min(end, int(rematrixBands[band+1])); i++ {
			l, r := left.raw[i], right.raw[i]
			left.raw[i], right.raw[i] = l+r, l-r
		}
	}
}

// scale applies the gain of the block to the coefficients.
func (d *decoder[T, O]) scale() {
	for i := 1; i <= d.header.Channels; i++ {
		p := &d.programs[0]
		if d.header.Mode == ModeDualMono && i == 1 {
			p = &d.programs[1]
		}
		gain := p.blockRange
		if d.heavyRange && p.hasHeavyRange {
			gain = p.heavyRange
		}
		c := &d.channels[i]
		switch raw := any(&c.raw).(type) {
		case *[blockSize]float32:
			factor := float32(gain)
			if d.targetLevel != 0 {
				factor *= p.level
			}
			scaleFloat(any(&c.spectrum).(*[blockSize]float32), raw, factor*(1.0/4194304))
		case *[blockSize]int32:
			scaleFixed(any(&c.spectrum).(*[blockSize]int32), raw, int32(gain), d.extraBits() != 0)
		}
	}
}

// scaleFloat multiplies coefficients by a gain.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - gain: the gain.
func scaleFloat(dst, src *[blockSize]float32, gain float32) {
	audiodsp.Scale.Best(dst[:], src[:], gain)
}

// scaleFixed multiplies coefficients by a gain.
//
// Parameters:
//   - dst: the output.
//   - src: the input.
//   - code: the gain. The 5 low bits are the mantissa and the 4 bits above them are the exponent.
//   - hasExtraBits: refer to extraBits. The function then limits the output.
func scaleFixed(dst, src *[blockSize]int32, code int32, hasExtraBits bool) {
	factor := code&0x1F + 0x20
	shift := 4 - code<<23>>28
	switch {
	case !hasExtraBits && shift > 0:
		round := int32(1) << (shift - 1)
		for i, v := range src {
			dst[i] = (v*factor + round) >> shift
		}
	case !hasExtraBits:
		factor <<= -shift
		for i, v := range src {
			dst[i] = v * factor
		}
	case shift > 0:
		round := int64(1) << (shift - 1)
		for i, v := range src {
			dst[i] = clipInt32((int64(v)*int64(factor) + round) >> shift)
		}
	default:
		for i, v := range src {
			dst[i] = clipInt32(int64(v) * int64(factor<<-shift))
		}
	}
}

// clipInt32 limits a number to the range of int32.
func clipInt32(v int64) int32 { return int32(min(max(v, math.MinInt32), math.MaxInt32)) }
