// Quantization of the AAC encoder
// Copyright (C) 2008-2009 Konstantin Shishkov
// Copyright (C) 2015 Rostislav Pehlivanov
// Copyright (C) 2015 Claudio Freire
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

// Ported to Go from libavcodec/aaccoder.c, libavcodec/aacencdsp.c, libavcodec/aacenc_utils.h and
// libavcodec/aacenc_quantization_misc.h in FFmpeg 9.1.

package aac

import (
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the hot functions of the encoder.
var (
	// toPowers calculates |v|^(3/4) for each number. Refer to [toPowersPlain].
	toPowers = kernel.New(toPowersPlain)

	// quantize converts coefficients to integers. Refer to [quantizePlain].
	quantize = kernel.New(quantizePlain)
)

const (
	// usualRounding is the value that the encoder adds before it removes the fraction of a coefficient.
	usualRounding = 0.4054

	// lowRounding is the value for large coefficients in windows that are near the maximum.
	lowRounding = 0.1054

	// maxBandWidth is the largest number of coefficients in a band.
	maxBandWidth = 96

	// maxCoefficient is the largest coefficient in the stream.
	maxCoefficient = powerCount - 1
)

// lowestSpecialScale is the lowest scale factor of the encoder. Only intensity stereo and noise use such low numbers, but the
// search for noise also reads them for a band that was noise in the last frame.
const lowestSpecialScale = -155

// scaleStep contains the gains for a scale factor.
type scaleStep struct {
	gain    float32 // The gain before the quantization.
	power   float32 // The same gain for coefficients to the power of 3/4.
	inverse float32 // The gain of the decoder.
}

// scaleSteps contains the gains of each scale factor from lowestSpecialScale.
var scaleSteps = func() (steps [maxScale - lowestSpecialScale + 1]scaleStep) {
	// These are the values of 2^(i/16).
	fractions := [16]float64{
		1.00000000000000000000, 1.04427378242741384032, 1.09050773266525765921, 1.13878863475669165370,
		1.18920711500272106672, 1.24185781207348404859, 1.29683955465100966593, 1.35425554693689272830,
		1.41421356237309504880, 1.47682614593949931139, 1.54221082540794082361, 1.61049033194925430818,
		1.68179283050742908606, 1.75625216037329948311, 1.83400808640934246349, 1.91520656139714729387,
	}
	power := func(exponent int) float32 { return float32(math.Ldexp(fractions[exponent&15], exponent>>4)) }
	for i := range steps {
		exponent := unitScale - (i + lowestSpecialScale)
		steps[i] = scaleStep{power(4 * exponent), power(3 * exponent), power(-4 * exponent)}
	}
	return steps
}()

// stepOf returns the gains for a scale factor.
//
// Parameters:
//   - scale: the scale factor.
func stepOf(scale int) *scaleStep { return &scaleSteps[scale-lowestSpecialScale] }

// largePowers contains v^(4/3) for each value v. The rounding is different from the table of the decoder.
var largePowers = sync.OnceValue(func() *[powerCount]float32 {
	var table [powerCount]float32
	for v := range table {
		table[v] = float32(v) * libm.Cbrt32(float32(v))
	}
	return &table
})

// bookShape describes how a codebook combines coefficients.
type bookShape struct {
	size     int     // The number of coefficients in a group.
	limit    int     // The largest value without its sign.
	span     int     // The number of values for one coefficient in the index.
	isSigned bool    // True if the index contains the signs.
	lengths  []uint8 // The length of each code, with the bits for the signs.
}

// bookShapes contains the shape of each codebook. The first one is not used.
var bookShapes = func() (shapes [bandEscape + 1]bookShape) {
	limits := [bandEscape + 1]int{0, 1, 1, 2, 2, 4, 4, 7, 7, 12, 12, escapeValue}
	for i := 1; i < len(shapes); i++ {
		s := bookShape{size: 4, limit: limits[i], span: limits[i] + 1, isSigned: i <= 2 || i == 5 || i == 6}
		if i >= 5 {
			s.size = 2
		}
		if s.isSigned {
			s.span += s.limit
		}
		for index, length := range spectralLengths[i-1] {
			for rest := index; rest != 0 && !s.isSigned; rest /= s.span {
				if rest%s.span != 0 {
					length++
				}
			}
			s.lengths = append(s.lengths, length)
		}
		shapes[i] = s
	}
	return shapes
}()

// toPowersPlain calculates |v|^(3/4) for each number.
//
// Parameters:
//   - dst: the output.
//   - src: the numbers.
func toPowersPlain(dst, src []float32) {
	dst = dst[:len(src)]
	for i, v := range src {
		dst[i] = powerOf34(absolute(v))
	}
}

// powerOf34 returns v^(3/4).
//
// Parameters:
//   - v: a positive number.
func powerOf34(v float32) float32 { return root(v * root(v)) }

// quantizePlain converts coefficients to integers without a sign.
//
// Parameters:
//   - dst: the output.
//   - powers: the coefficients to the power of 3/4.
//   - gain: the gain for the powers.
//   - rounding: the value to add before the conversion.
//   - limit: the largest result.
func quantizePlain(dst []int32, powers []float32, gain, rounding float32, limit int) {
	dst = dst[:len(powers)]
	for i, v := range powers {
		dst[i] = int32(minimum(float32(v*gain)+rounding, float32(limit)))
	}
}

// quantizeLarge converts one coefficient to an integer that is not limited.
//
// Parameters:
//   - v: the coefficient without its sign.
//   - gain: the gain that is the inverse of the scale factor.
//   - rounding: the value to add before the conversion.
func quantizeLarge(v, gain, rounding float32) int { return int(powerOf34(v*gain) + rounding) }

// bookFor returns the first codebook that can contain the largest coefficient of a band.
//
// Parameters:
//   - largest: the largest coefficient to the power of 3/4.
//   - scale: the scale factor.
func bookFor(largest float32, scale int) bandType {
	books := [...]bandType{0, 1, 3, 5, 5, 7, 7, 7, 9, 9, 9, 9, 9, bandEscape}
	v := int(float32(largest*stepOf(scale).power) + usualRounding)
	if v < 0 || v >= len(books) {
		return bandEscape
	}
	return books[v]
}

// lowestScaleFor returns the lowest scale factor with which the largest coefficient of a band is not too large.
//
// Parameters:
//   - largest: the largest coefficient to the power of 3/4.
func lowestScaleFor(largest float32) int {
	return min(max(truncate(float32(libm.Log232(largest)*4)-69+neutralScale-36), 0), maxScale)
}

// largestOf returns the largest number in a band of a group of windows.
//
// Parameters:
//   - powers: the coefficients to the power of 3/4. They start at the band in the first window.
//   - count: the number of windows.
//   - width: the number of coefficients in the band.
func largestOf(powers []float32, count, width int) float32 {
	largest := float32(0)
	for w := range count {
		for _, v := range powers[w*shortStride:][:width] {
			largest = maximum(largest, v)
		}
	}
	return largest
}

// bandCost is the result of a test with a codebook.
type bandCost struct {
	total  float32 // The weighted distortion plus the number of bits.
	energy float32 // The energy of the coefficients after the quantization.
	bits   int
}

// quantizer converts bands to codes and calculates how many bits they need.
type quantizer struct {
	values     [maxBandWidth]int32
	powers     [1024]float32 // The coefficients of the current channel to the power of 3/4.
	generation uint32        // The number of the current set of coefficients.
	cache      [maxScale + 1]bandTable[cachedCost]
}

// cachedCost is a result that the quantizer keeps.
type cachedCost struct {
	bandCost
	generation uint32
	kind       bandType
}

// reset prepares the quantizer for other coefficients.
func (q *quantizer) reset() { q.generation++ }

// cached calculates the cost of a band, or returns the result of the last call with the same parameters. The weight of the
// distortion is 1.
//
// Parameters:
//   - index: the index of the band.
//   - band, powers, scale, kind: refer to [quantizer.cost].
func (q *quantizer) cached(index int, band, powers []float32, scale int, kind bandType) *bandCost {
	entry := &q.cache[scale][index]
	if entry.generation != q.generation || entry.kind != kind {
		*entry = cachedCost{q.cost(band, powers, scale, kind, 1), q.generation, kind}
	}
	return &entry.bandCost
}

// cost calculates the distortion and the number of bits of a band.
//
// Parameters:
//   - band: the coefficients.
//   - powers: the coefficients to the power of 3/4.
//   - scale: the scale factor.
//   - kind: the codebook.
//   - weight: the weight of the distortion.
func (q *quantizer) cost(band, powers []float32, scale int, kind bandType, weight float32) bandCost {
	if kind == bandZero || kind > bandReserved {
		return bandCost{total: energy(band) * weight}
	}
	shape := &bookShapes[kind]
	values := q.values[:len(band)]
	step := stepOf(scale)
	quantize.Best(values, powers[:len(band)], step.power, usualRounding, shape.limit)
	levels := floatPowers()
	var c bandCost
	for start := 0; start < len(band); start += shape.size {
		index, distortion, length := 0, float32(0), 0
		for i := start; i < start+shape.size; i++ {
			v := int(values[i])
			level := levels[v&(powerCount-1)] * step.inverse
			size := absolute(band[i])
			switch {
			case shape.isSigned:
				index = index*shape.span + shape.limit
				if band[i] < 0 {
					index -= v
				} else {
					index += v
				}
			case v == escapeValue && kind == bandEscape:
				index = index*shape.span + v
				var bits int
				level, bits = escapeCost(size, step)
				length += bits
			default:
				index = index*shape.span + v
			}
			difference := size - level
			c.energy += float32(level * level)
			distortion += float32(difference * difference)
		}
		length += int(shape.lengths[index])
		c.total += float32(distortion*weight) + float32(length)
		c.bits += length
		if math.IsInf(float64(c.total), 1) {
			return bandCost{total: c.total}
		}
	}
	return c
}

// addLengths adds the number of bits of a band for each codebook.
//
// Parameters:
//   - lengths: the sums for each codebook.
//   - band: the coefficients.
//   - powers: the coefficients to the power of 3/4.
//   - scale: the scale factor.
//   - first: the first codebook. The function does not change the sums of the books before it.
func (q *quantizer) addLengths(lengths *[bandEscape + 1]float32, band, powers []float32, scale int, first bandType) {
	values := q.values[:len(band)]
	step := stepOf(scale)
	quantize.Best(values, powers[:len(band)], step.power, usualRounding, escapeValue)
	for kind := max(first, 1); kind <= bandEscape; kind++ {
		shape := &bookShapes[kind]
		sum := 0
		for start := 0; start < len(band); start += shape.size {
			index := 0
			for i := start; i < start+shape.size; i++ {
				v := min(int(values[i]), shape.limit)
				if shape.isSigned {
					if band[i] < 0 {
						v = -v
					}
					v += shape.limit
				} else if v == escapeValue {
					_, bits := escapeCost(absolute(band[i]), step)
					sum += bits
				}
				index = index*shape.span + v
			}
			sum += int(shape.lengths[index])
		}
		lengths[kind] += float32(sum)
	}
}

// escapeCost returns the level after the quantization of a large coefficient, and the number of bits that follow the code.
//
// Parameters:
//   - size: the coefficient without its sign.
//   - step: the gains of the scale factor.
func escapeCost(size float32, step *scaleStep) (level float32, length int) {
	if limit := 165140 * step.inverse; size >= limit {
		return limit, 21
	}
	v := min(max(quantizeLarge(size, step.gain, usualRounding), 0), maxCoefficient)
	return largePowers()[v] * step.inverse, max(bits.Len(uint(v))-1, 0)*2 - 3
}

// write writes the coefficients of a band.
//
// Parameters:
//   - w: the output.
//   - band: the coefficients.
//   - powers: the coefficients to the power of 3/4.
//   - scale: the scale factor.
//   - kind: the codebook.
//   - isNearLimit: true if the samples are near the maximum. Then large coefficients become smaller.
func (q *quantizer) write(w *bitio.Writer, band, powers []float32, scale int, kind bandType, isNearLimit bool) {
	if kind == bandZero || kind > bandReserved {
		return
	}
	shape := &bookShapes[kind]
	rounding := float32(usualRounding)
	if isNearLimit && kind == bandEscape {
		rounding = lowRounding
	}
	step := stepOf(scale)
	values := q.values[:len(band)]
	quantize.Best(values, powers[:len(band)], step.power, rounding, shape.limit)
	for ; len(values) > 0; values, band = values[shape.size:], band[shape.size:] {
		index := 0
		for i, v := range values[:shape.size] {
			index *= shape.span
			switch {
			case shape.isSigned && band[i] < 0:
				index += shape.limit - int(v)
			case shape.isSigned:
				index += shape.limit + int(v)
			default:
				index += int(v)
			}
		}
		w.Bits(int(spectralLengths[kind-1][index]), uint32(spectralCodes[kind-1][index]))
		if shape.isSigned {
			continue
		}
		for i, v := range values[:shape.size] {
			if v != 0 {
				w.Flag(band[i] < 0)
			}
		}
		for i, v := range values[:shape.size] {
			if v == escapeValue && kind == bandEscape {
				// The number of ones is the number of bits minus 4. The highest bit of the number is not in the stream.
				number := min(max(quantizeLarge(absolute(band[i]), step.gain, rounding), escapeValue), maxCoefficient)
				length := bits.Len(uint(number)) - 1
				w.Bits(length-3, 1<<(length-3)-2)
				w.Bits(length, uint32(number)&(1<<length-1))
			}
		}
	}
}
