// Tools that change the coefficients of AAC
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac/aacdec_dsp_template.c, libavcodec/lpc_functions.h,
// libavcodec/aac/aacdec_float_prediction.h and libavcodec/aac/aacdec_fixed_prediction.h in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/softfloat"
)

// eachBand calls a function for each band of each group.
//
// Parameters:
//   - bands: the number of bands in each group.
//   - call: gets the index of the band in all groups. It also gets the first coefficient and the end of the band in each
//     transform of the group.
func (l *layout) eachBand(bands int, call func(i int, parts [][2]int)) {
	var parts [8][2]int
	start := 0
	for g := range l.groups {
		length := int(l.groupLengths[g])
		for band := range bands {
			for window := range length {
				offset := start + window*shortStride
				parts[window] = [2]int{offset + int(l.starts[band]), offset + int(l.starts[band+1])}
			}
			call(g*bands+band, parts[:length])
		}
		start += length * shortStride
	}
}

// separate converts the sum and the difference of two channels to the channels.
//
// Parameters:
//   - bands: the number of bands in each group.
func (e *element[T]) separate(bands int) {
	first, second := &e.channels[0], &e.channels[1]
	first.eachBand(bands, func(i int, parts [][2]int) {
		if !e.hasSum[i] || first.types[i] >= bandNoise || second.types[i] >= bandNoise {
			return
		}
		for _, part := range parts {
			butterfly(first.spectrum[part[0]:part[1]], second.spectrum[part[0]:part[1]])
		}
	})
}

// butterfly replaces two vectors with their sum and their difference.
//
// Parameters:
//   - a, b: the vectors. They have the same length.
func butterfly[T number](a, b []T) {
	switch a := any(a).(type) {
	case []float32:
		audiodsp.Butterfly.Best(a, any(b).([]float32))
	case []int32:
		b := any(b).([]int32)[:len(a)]
		for i, v := range a {
			a[i], b[i] = v+b[i], v-b[i]
		}
	}
}

// copyIntensity makes the bands of the second channel that are copies of the first channel.
//
// Parameters:
//   - hasSums: true if hasSum of the element is for the present frame. It changes the sign here.
func (e *element[T]) copyIntensity(hasSums bool) {
	first, second := &e.channels[0], &e.channels[1]
	second.eachBand(second.bands, func(i int, parts [][2]int) {
		if second.types[i] < bandIntensity2 {
			return
		}
		gain := second.gains[i]
		if (second.types[i] == bandIntensity2) != (hasSums && e.hasSum[i]) {
			gain = -gain
		}
		for _, part := range parts {
			scaleBand(second.spectrum[part[0]:part[1]], first.spectrum[part[0]:part[1]], gain, 23)
		}
	})
}

// toPredictor calculates the coefficients of a filter from the coefficients in the stream.
//
// Parameters:
//   - filter: gets the coefficients. The first ones contain the coefficients in the stream.
func toPredictor[T number](filter []T) {
	for i, reflection := range filter {
		if isFixed[T]() {
			reflection = T((int32(-reflection) + 1<<4) >> 5)
		} else {
			reflection = -reflection
		}
		filter[i] = reflection
		for j := range (i + 1) / 2 {
			low, high := filter[j], filter[i-1-j]
			filter[j] = low + product(reflection, high, 26)
			filter[i-1-j] = high + product(reflection, low, 26)
		}
	}
}

// apply filters the coefficients of a channel.
//
// Parameters:
//   - spectrum: the coefficients. The function changes them.
//   - l: the layout of the channel.
//   - isInverse: true to remove the effect of the filter in the encoder, or false to do the same as the encoder.
func (s *shaping[T]) apply(spectrum *[1024]T, l *layout, isInverse bool) {
	limit := min(l.shapedBands, l.bands)
	if limit == 0 {
		return
	}
	for window := range l.windows {
		bottom := len(l.starts) - 1
		for i := range s.counts[window] {
			f := &s.filters[window][i]
			top := bottom
			bottom = max(0, top-f.length)
			start, end := int(l.starts[min(bottom, limit)]), int(l.starts[min(top, limit)])
			if f.order == 0 || start >= end {
				continue
			}
			filter := f.coefficients
			toPredictor(filter[:f.order])
			band := spectrum[window*shortStride:][start:end]
			step, position := 1, 0
			if f.isDownward {
				step, position = -1, len(band)-1
			}
			if isInverse {
				synthesize(band, filter[:f.order], position, step)
			} else {
				analyze(band, filter[:f.order], position, step)
			}
		}
	}
}

// synthesize filters coefficients with an all-pole filter.
//
// Parameters:
//   - band: the coefficients. The function changes them.
//   - filter: the filter.
//   - position: the first coefficient to change.
//   - step: 1 or -1, the direction.
func synthesize[T number](band, filter []T, position, step int) {
	for count := range band {
		v := band[position]
		for i, f := range filter[:min(count, len(filter))] {
			v -= product(band[position-(i+1)*step], f, 26)
		}
		band[position] = v
		position += step
	}
}

// analyze filters coefficients with an all-zero filter.
//
// Parameters: refer to synthesize.
func analyze[T number](band, filter []T, position, step int) {
	var last [maxShapingOrder]T // The unchanged coefficients before the present one.
	for count := range band {
		v := band[position]
		sum := v
		for i, f := range filter[:min(count, len(filter))] {
			sum += product(last[i], f, 26)
		}
		copy(last[1:len(filter)], last[:])
		last[0], band[position] = v, sum
		position += step
	}
}

// predictors calculates the prediction of AAC Main. Each coefficient has its own predictor.
type predictors[T number] interface {
	// reset gives predictors their first values.
	//
	// Parameters:
	//   - first: the number of the first predictor.
	//   - step: the distance to the next predictor.
	reset(first, step int)

	// predict adds the prediction to coefficients and changes the predictors.
	//
	// Parameters:
	//   - spectrum: the coefficients.
	//   - start, end: the coefficients to use.
	//   - isUsed: true to add the prediction. The predictors always change.
	predict(spectrum *[1024]T, start, end int, isUsed bool)
}

// predictorCount is the largest number of coefficients that have a prediction.
const predictorCount = 672

// predict does the prediction of AAC Main for a channel.
//
// Parameters:
//   - c: the channel.
func (d *decoder[T]) predict(c *channel[T]) {
	if c.predictors == nil {
		if isFixed[T]() {
			c.predictors = any(new(fixedPredictors)).(predictors[T])
		} else {
			c.predictors = any(new(floatPredictors)).(predictors[T])
		}
	}
	if !c.isPredictorSet {
		c.predictors.reset(0, 1)
		c.isPredictorSet = true
	}
	if c.sequence == eightShort {
		c.predictors.reset(0, 1)
		return
	}
	for band := range int(predictedBands[d.present.config.RateIndex]) {
		c.predictors.predict(&c.spectrum, int(c.starts[band]), int(c.starts[band+1]), c.hasPrediction && c.isPredicted[band])
	}
	if c.resetGroup != 0 {
		c.predictors.reset(c.resetGroup-1, 30)
	}
}

// The factors of the predictors.
const (
	attenuation = 61.0 / 64
	adaption    = 29.0 / 32
)

// floatPredictors is a [predictors] with floating-point numbers. The numbers have 16 bits, which are the high bits of a float32.
type floatPredictors [predictorCount]struct{ correlations, variances, history [2]float32 }

// reset implements [predictors].
func (p *floatPredictors) reset(first, step int) {
	for i := first; i < len(p); i += step {
		p[i].correlations, p[i].history, p[i].variances = [2]float32{}, [2]float32{}, [2]float32{1, 1}
	}
}

// changeBits changes the binary representation of a number.
//
// Parameters:
//   - v: the number.
//   - round: the value to add before the function removes the 16 low bits.
func changeBits(v float32, round uint32) float32 {
	return math.Float32frombits((math.Float32bits(v) + round) &^ 0xFFFF)
}

// predict implements [predictors].
func (p *floatPredictors) predict(spectrum *[1024]float32, start, end int, isUsed bool) {
	for i := start; i < end; i++ {
		s := &p[i]
		var factors [2]float32
		for j, variance := range s.variances {
			if variance > 1 {
				quotient := attenuation / variance
				factors[j] = s.correlations[j] * changeBits(quotient, 0x7FFF+math.Float32bits(quotient)&1)
			}
		}
		first := float32(factors[0] * s.history[0])
		if isUsed {
			spectrum[i] += changeBits(first+float32(factors[1]*s.history[1]), 0x8000)
		}
		errors := [2]float32{spectrum[i], spectrum[i] - first}
		for j, e := range errors {
			h := s.history[j]
			s.correlations[j] = changeBits(float32(adaption*s.correlations[j])+float32(h*e), 0)
			s.variances[j] = changeBits(float32(adaption*s.variances[j])+float32(0.5*(float32(h*h)+float32(e*e))), 0)
		}
		s.history[1] = changeBits(attenuation*(s.history[0]-float32(factors[0]*errors[0])), 0)
		s.history[0] = changeBits(attenuation*errors[0], 0)
	}
}

// fixedPredictors is a [predictors] for fixed-point coefficients.
type fixedPredictors [predictorCount]struct{ correlations, variances, history [2]softfloat.Number }

// reset implements [predictors].
func (p *fixedPredictors) reset(first, step int) {
	for i := first; i < len(p); i += step {
		p[i].correlations, p[i].history = [2]softfloat.Number{}, [2]softfloat.Number{}
		p[i].variances = [2]softfloat.Number{softfloat.One, softfloat.One}
	}
}

// changeMantissa keeps the high bits of a mantissa.
//
// Parameters:
//   - v: the number.
//   - round: the value to add before the function removes the 22 low bits.
func changeMantissa(v softfloat.Number, round int32) softfloat.Number {
	sign := v.Mantissa >> 31
	v.Mantissa = (((v.Mantissa^sign)-sign+round)&^(1<<22-1) ^ sign) - sign
	return v
}

// predict implements [predictors].
func (p *fixedPredictors) predict(spectrum *[1024]int32, start, end int, isUsed bool) {
	attenuation := softfloat.Number{Mantissa: attenuation * (1 << 30)}
	adaption := softfloat.Number{Mantissa: adaption * (1 << 30)}
	for i := start; i < end; i++ {
		s := &p[i]
		var factors [2]softfloat.Number
		for j, variance := range s.variances {
			if variance.Exponent > 1 || variance.Exponent == 1 && variance.Mantissa > 1<<29 {
				quotient := attenuation.Div(variance)
				factors[j] = s.correlations[j].Mul(changeMantissa(quotient, 0x1FFFFF+quotient.Mantissa&(0x400000>>16)))
			}
		}
		first := factors[0].Mul(s.history[0])
		if prediction := changeMantissa(first.Add(factors[1].Mul(s.history[1])), 0x200000); isUsed {
			switch shift := 28 - prediction.Exponent; {
			case shift >= 31:
			case shift > 0:
				spectrum[i] += (prediction.Mantissa + 1<<(shift-1)) >> shift
			default:
				spectrum[i] += prediction.Mantissa << -shift
			}
		}
		error := softfloat.FromFixed(spectrum[i], 2)
		errors := [2]softfloat.Number{error, error.Sub(first)}
		for j, e := range errors {
			h := s.history[j]
			s.correlations[j] = changeMantissa(adaption.Mul(s.correlations[j]).Add(h.Mul(e)), 0)
			energy := h.Mul(h).Add(e.Mul(e))
			energy.Exponent--
			s.variances[j] = changeMantissa(adaption.Mul(s.variances[j]).Add(energy), 0)
		}
		s.history[1] = changeMantissa(attenuation.Mul(s.history[0].Sub(factors[0].Mul(error))), 0)
		s.history[0] = changeMantissa(attenuation.Mul(error), 0)
	}
}
