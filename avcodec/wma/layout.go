// WMA compatible decoder
// Copyright (c) 2002 The FFmpeg Project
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

// Ported to Go from libavcodec/wma.c and libavcodec/wmadec.c in FFmpeg 9.1.

package wma

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	smallestBlockBits = 7
	largestBlockBits  = 11
	largestBlock      = 1 << largestBlockBits
	noiseSize         = 8192 // The number of values in the table of noise.
)

// blockSize has the parameters for one size of the blocks.
type blockSize struct {
	bits      int   // The binary logarithm of the number of coefficients.
	bands     []int // The number of coefficients in each band.
	end       int   // The position after the last coefficient in the stream.
	highStart int   // The first coefficient of the high bands. The high bands can contain noise.
	highBands []int // The number of coefficients in each high band.

	window    []float32 // The first half of the window.
	transform *tx.Transform[float32]
}

// layout has the parameters of a stream that do not change.
type layout struct {
	version    int
	frameBits  int
	start      int // The first coefficient in the stream.
	sizes      []blockSize
	offsetBits int // The number of bits for the start of the first frame in a packet, in bytes.
	hasNoise   bool
	noiseLevel float32
	noise      []float32
	books      [2]*coefficientBook // The second one is for the difference of two channels.
}

// coefficientBooks has the tables for coefficients. There are two tables for each of the three ranges of the bit rate.
var coefficientBooks = [6]coefficientBook{
	newCoefficientBook(lengths0[:], codes0[:], runs0[:]), newCoefficientBook(lengths1[:], codes1[:], runs1[:]),
	newCoefficientBook(lengths2[:], codes2[:], runs2[:]), newCoefficientBook(lengths3[:], codes3[:], runs3[:]),
	newCoefficientBook(lengths4[:], codes4[:], runs4[:]), newCoefficientBook(lengths5[:], codes5[:], runs5[:]),
}

// newLayout calculates the parameters.
//
// Parameters:
//   - version: 1 or 2.
//   - rate, channels, bitRate: the format of the stream.
//   - flags: the flags in the header of the stream.
//   - hasCodes: the exponents have variable-length codes.
//   - isVariable: a frame can have more than one block.
func newLayout(version, rate, channels int, bitRate int64, flags uint32, hasCodes, isVariable bool) (*layout, error) {
	l := &layout{version: version, frameBits: frameBits(rate, version, 0)}
	length := 1 << l.frameBits
	count := 1
	if isVariable {
		count = int(flags>>3&3) + 1
		if bitRate/int64(channels) >= 32000 {
			count += 2
		}
		count = min(count, l.frameBits-smallestBlockBits) + 1
	}
	density := float32(bitRate) / float32(int64(channels)*int64(rate)) // The number of bits for each sample.
	l.offsetBits = bits.Len32(uint32(float64(float64(float32(density*float32(length)))/8)+0.5)|1) - 1 + 2
	if l.offsetBits+3 > 25 {
		return nil, fmt.Errorf("the WMA bit rate is too large: %w", avutil.ErrUnsupported)
	}
	adjusted := density
	if channels == 2 {
		adjusted = float32(float64(density) * 1.6)
	}
	var high float32
	high, l.hasNoise = highFrequency(version, rate, density, adjusted)

	if version == 1 {
		l.start = 3
	}
	l.sizes = make([]blockSize, count)
	for i := range l.sizes {
		s := &l.sizes[i]
		s.bits = l.frameBits - i
		block := 1 << s.bits
		s.bands = exponentBands(version, rate, s.bits)
		s.end = (length - length*9/100) >> i
		s.highStart = int(float64(float32(float32(block*2)*high)/float32(rate)) + 0.5)
		position := 0
		for _, size := range s.bands {
			start := max(position, s.highStart)
			position += size
			if end := min(position, s.end); end > start {
				s.highBands = append(s.highBands, end-start)
			}
		}
		s.window = make([]float32, block)
		audiodsp.SineWindow(s.window)
		var err error
		if s.transform, err = tx.New[float32](tx.MDCT, block, true, 1.0/32768, tx.FullInverse); err != nil {
			return nil, err
		}
	}
	if version == 1 {
		// As in FFmpeg, all sizes of version 1 use the bands of the smallest block.
		for i := range l.sizes {
			l.sizes[i].bands = l.sizes[count-1].bands
		}
	}
	if l.hasNoise {
		l.makeNoise(hasCodes)
	}

	book := 2
	if rate >= 32000 {
		if float64(adjusted) < 0.72 {
			book = 0
		} else if float64(adjusted) < 1.16 {
			book = 1
		}
	}
	l.books = [2]*coefficientBook{&coefficientBooks[2*book], &coefficientBooks[2*book+1]}
	return l, nil
}

// highFrequency finds the frequency above which the stream can contain noise. The result hasNoise is false if the bit rate is
// sufficient for all coefficients.
//
// Parameters:
//   - version: the version of the codec.
//   - rate: the sample rate.
//   - density: the number of bits for each sample.
//   - adjusted: the density after the correction for two channels.
func highFrequency(version, rate int, density, adjusted float32) (frequency float32, hasNoise bool) {
	if version == 2 {
		for _, usual := range []int{44100, 22050, 16000, 11025, 8000} {
			if rate >= usual {
				rate, frequency = usual, float32(float64(rate)*0.5)
				break
			}
		}
	}
	if frequency == 0 {
		frequency = float32(float64(rate) * 0.5)
	}
	d, a := float64(density), float64(adjusted)
	factor := 0.0
	switch rate {
	case 44100:
		if a >= 0.61 {
			return frequency, false
		}
		factor = 0.4
	case 22050:
		switch {
		case a >= 1.16:
			return frequency, false
		case a >= 0.72:
			factor = 0.7
		default:
			factor = 0.6
		}
	case 16000:
		factor = 0.3
		if d > 0.5 {
			factor = 0.5
		}
	case 11025:
		factor = 0.7
	case 8000:
		switch {
		case d <= 0.625:
			factor = 0.5
		case d > 0.75:
			return frequency, false
		default:
			factor = 0.65
		}
	default:
		switch {
		case d >= 0.8:
			factor = 0.75
		case d >= 0.6:
			factor = 0.6
		default:
			factor = 0.5
		}
	}
	return float32(float64(frequency) * factor), true
}

// exponentBands returns the number of coefficients in each band.
//
// Parameters:
//   - version: the version of the codec.
//   - rate: the sample rate.
//   - blockBits: the binary logarithm of the number of coefficients in a block.
func exponentBands(version, rate, blockBits int) (bands []int) {
	if index := blockBits - smallestBlockBits; version == 2 && index < 3 && rate >= 22050 {
		table := &bands22050
		if rate >= 44100 {
			table = &bands44100
		} else if rate >= 32000 {
			table = &bands32000
		}
		for _, size := range table[index][1:] {
			bands = append(bands, int(size))
		}
		return bands
	}
	block, last := 1<<blockBits, 0
	for _, frequency := range audiodsp.CriticalFrequencies {
		var position int
		if version == 1 {
			position = min((block*2*frequency+rate>>1)/rate, block)
		} else {
			position = min((block*2*frequency+rate<<1)/(4*rate)<<2, block)
		}
		if version == 1 || position > last {
			bands = append(bands, position-last)
		}
		if position >= block {
			break
		}
		last = position
	}
	return bands
}

// makeNoise calculates the table of noise.
//
// Parameters:
//   - hasCodes: refer to newLayout.
func (l *layout) makeNoise(hasCodes bool) {
	const root = 1.7320508075688772 // The square root of 3.
	l.noiseLevel = 0.04
	if hasCodes {
		l.noiseLevel = 0.02
	}
	factor := float32(1.0 / float64(float32(1<<31)) * root * float64(l.noiseLevel))
	l.noise = make([]float32, noiseSize)
	seed := uint32(1)
	for i := range l.noise {
		seed = seed*314159 + 1
		l.noise[i] = float32(int32(seed)) * factor
	}
}

// curveBits is the number of bits of the mantissa that select a value in the tables of a curve.
const curveBits = 7

// curve calculates the exponents of a block from line spectral pairs.
type curve struct {
	cosines []float32
}

// These tables are for the function inverseRoot.
var (
	rootExponents = func() (table [256]float32) {
		for i := range table {
			table[i] = libm.Exp232(float32(float64(i-126) * -0.25))
		}
		return table
	}()
	rootOffsets, rootSlopes = func() (offsets, slopes [1 << curveBits]float32) {
		b := float32(1)
		for i := len(offsets) - 1; i >= 0; i-- {
			a := float32(float64(float32(1<<curveBits+i)) * (0.5 / (1 << curveBits)))
			a = float32(1 / math.Sqrt(math.Sqrt(float64(a))))
			offsets[i], slopes[i] = float32(2*a)-b, b-a
			b = a
		}
		return offsets, slopes
	}()
)

// newCurve makes the table of cosines.
//
// Parameters:
//   - length: the number of samples in a frame.
func newCurve(length int) curve {
	c := curve{make([]float32, length)}
	step := float32(math.Pi / float64(length))
	for i := range c.cosines {
		c.cosines[i] = float32(2 * libm.Cos(float64(step*float32(i))))
	}
	return c
}

// exponents calculates the exponents of a block and returns the largest one.
//
// Parameters:
//   - dst: the function writes the exponents here.
//   - pairs: the line spectral pairs.
func (c curve) exponents(dst []float32, pairs *[10]float32) (largest float32) {
	for i := range dst {
		p, q, w := float32(0.5), float32(0.5), c.cosines[i]
		for j := 0; j < len(pairs); j += 2 {
			q *= w - pairs[j]
			p *= w - pairs[j+1]
		}
		p *= p * (2 - w)
		q *= q * (2 + w)
		v := inverseRoot(float32(p) + float32(q))
		if v > largest {
			largest = v
		}
		dst[i] = v
	}
	return largest
}

// inverseRoot calculates an approximate value of the power -1/4, with a linear function for each group of mantissas.
//
// Parameters:
//   - v: the number.
func inverseRoot(v float32) float32 {
	const mantissaBits, one = 23, 127 << 23
	word := math.Float32bits(v)
	index := word >> (mantissaBits - curveBits) & (1<<curveBits - 1)
	rest := math.Float32frombits(word<<curveBits&(1<<mantissaBits-1) | one)
	return rootExponents[word>>mantissaBits&0xFF] * (rootOffsets[index] + float32(rootSlopes[index]*rest))
}
