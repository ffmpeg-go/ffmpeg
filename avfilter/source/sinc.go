// source of the coefficients of a sinc filter with a Kaiser window
// Copyright (c) 2008-2009 Rob Sykes <robs@users.sourceforge.net>
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/asrc_sinc.c in FFmpeg 9.1.

package source

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name:        "sinc",
		Description: "Generate a sinc kaiser-windowed low-pass, high-pass, band-pass, or band-reject FIR coefficients.",
		Options:     []string{"sample_rate", "nb_samples", "hp", "lp", "phase", "beta", "att", "round", "hptaps", "lptaps"},
		Aliases:     map[string]string{"r": "sample_rate", "n": "nb_samples"},
		Outputs:     avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			values, err := bandFilter(o)
			if err != nil {
				return nil, err
			}
			return newCoefficients(c, o, avutil.SampleFloat, avutil.DefaultLayout(1), values), nil
		},
	})
}

// bandFilter calculates the coefficients that the options of the filter sinc describe. The number of coefficients is a
// power of two that is larger than the number of taps.
//
// Parameters:
//   - o: the options.
func bandFilter(o *avutil.Options) ([]float32, error) {
	number := func(name string, value, low, high float64) float32 { return float32(o.Float(name, value, low, high)) }
	rate := o.Int("sample_rate", 44100, 1, math.MaxInt32)
	limit := float32(rate) * .5
	high, low := number("hp", 0, 0, math.MaxInt32), number("lp", 0, 0, math.MaxInt32)
	if high >= limit || low >= limit {
		return nil, fmt.Errorf("the filter frequency must be less than %d/2", rate)
	}
	k := kaiserFilter{beta: number("beta", -1, -1, 256), attenuation: number("att", 120, 40, 180), round: o.Bool("round", false)}
	highPass := k.lowPass(high/limit, o.Int("hptaps", 0, 0, 32768))
	lowPass := k.lowPass(low/limit, o.Int("lptaps", 0, 0, 32768))
	if highPass != nil {
		invertFilter(highPass)
	}
	filter, shorter := highPass, lowPass
	if len(lowPass) > len(highPass) {
		filter, shorter = lowPass, highPass
	}
	if len(shorter) > 0 {
		start := (len(filter) - len(shorter)) / 2
		for i, v := range shorter {
			filter[start+i] += v
		}
		if high < low {
			invertFilter(filter)
		}
	}
	if phase := number("phase", 50, 0, 100); phase != 50 && len(filter) > 0 {
		var err error
		if filter, err = changePhase(filter, phase); err != nil {
			return nil, err
		}
	}
	values := make([]float32, 1<<bits.Len(uint(max(len(filter), 1))))
	copy(values, filter)
	return values, nil
}

// kaiserFilter has the parameters of a sinc filter with a Kaiser window.
type kaiserFilter struct {
	beta        float32 // The parameter of the window. If it is negative, the first filter sets it.
	attenuation float32 // The attenuation of the stop band in decibels.
	round       bool    // Select the number of taps for the frequency.
}

// lowPass returns the coefficients of a low-pass filter. The result is nil if the frequency is 0.
//
// Parameters:
//   - frequency: the frequency from 0 to 1. The value 1 is half of the sample rate.
//   - taps: the number of coefficients. The value 0 selects the number for the attenuation.
func (k *kaiserFilter) lowPass(frequency float32, taps int) []float32 {
	const transition = .05 * .5 // The width of the band between the pass band and the stop band.
	if frequency <= 0 {
		return nil
	}
	if k.beta < 0 {
		k.beta = kaiserBeta(k.attenuation, transition*.5/frequency)
	}
	if taps == 0 {
		var a float32
		if k.attenuation < 60 {
			a = float32(float64(k.attenuation-7.95) / (float64(float32(2.285)) * math.Pi * 2))
		} else {
			beta := float64(k.beta)
			a = float32(float64((float64((float64(float32(.0007528358))-float64(1.577737e-05*beta))*beta)+float64(float32(0.6248022)))*beta) + float64(float32(.06186902)))
		}
		taps = min(max(int(math.Ceil(float64(a/transition+1))), 11), 32767)
		if k.round {
			half := int(float32(float32(taps/2)*frequency) + .5)
			taps = 1 + 2*int(float32(half)/frequency+.5)
		}
	}
	return sincWindow(taps|1, frequency, k.beta)
}

// sincWindow returns a sinc function with a Kaiser window.
//
// Parameters:
//   - taps: the number of values. It must be odd.
//   - frequency: the frequency from 0 to 1.
//   - beta: the parameter of the window.
func sincWindow(taps int, frequency, beta float32) []float32 {
	values := make([]float32, taps)
	last := taps - 1
	center := float32(.5 * float32(last))
	scale, step := float32(1/libm.BesselI0(float64(beta))), 1/center
	for i := range last/2 + 1 {
		z := float32(i) - center
		x, y := float32(float64(z)*math.Pi), float32(z*step)
		v := frequency
		if x != 0 {
			v = libm.Sin32(frequency*x) / x
		}
		window := libm.BesselI0(float64(beta*float32(math.Sqrt(float64(1-float32(y*y)))))) * float64(scale)
		values[i] = float32(float64(v) * window)
		values[last-i] = values[i]
	}
	return values
}

// kaiserBeta returns the parameter of a Kaiser window for an attenuation.
//
// Parameters:
//   - attenuation: the attenuation of the stop band in decibels.
//   - transition: the width of the transition band.
func kaiserBeta(attenuation, transition float32) float32 {
	switch {
	case attenuation >= 60:
		// Each row is a polynomial for one width. The next row is for the double width.
		polynomials := [...][4]float32{
			{-6.784957e-10, 1.02856e-05, 0.1087556, -0.8988365 + .001},
			{-6.897885e-10, 1.027433e-05, 0.10876, -0.8994658 + .002},
			{-1.000683e-09, 1.030092e-05, 0.1087677, -0.9007898 + .003},
			{-3.654474e-10, 1.040631e-05, 0.1087085, -0.8977766 + .006},
			{8.106988e-09, 6.983091e-06, 0.1091387, -0.9172048 + .015},
			{9.519571e-09, 7.272678e-06, 0.1090068, -0.9140768 + .025},
			{-5.626821e-09, 1.342186e-05, 0.1083999, -0.9065452 + .05},
			{-9.965946e-08, 5.073548e-05, 0.1040967, -0.7672778 + .085},
			{1.604808e-07, -5.856462e-05, 0.1185998, -1.34824 + .1},
			{-1.511964e-07, 6.363034e-05, 0.1064627, -0.9876665 + .18},
		}
		position := libm.Log32(transition/.0005) / libm.Log32(2)
		value := func(index int) float32 {
			c := polynomials[min(max(index, 0), len(polynomials)-1)]
			v := float32(c[0]*attenuation) + c[1]
			v = float32(v*attenuation) + c[2]
			return float32(v*attenuation) + c[3]
		}
		whole := int(position)
		first, second := value(whole), value(whole+1)
		return first + float32((second-first)*(position-float32(whole)))
	case attenuation > 50:
		return .1102 * (attenuation - 8.7)
	case attenuation > 20.96:
		return float32(.58417*libm.Pow32(attenuation-20.96, .4)) + float32(.07886*(attenuation-20.96))
	}
	return 0
}

// invertFilter changes a low-pass filter to a high-pass filter, or the opposite.
//
// Parameters:
//   - filter: the coefficients.
func invertFilter(filter []float32) {
	for i := range filter {
		filter[i] = -filter[i]
	}
	filter[(len(filter)-1)/2]++
}

// changePhase changes the phase of a filter and keeps the spectrum. The result can have a different length.
//
// Parameters:
//   - filter: the coefficients of a filter with a linear phase.
//   - phase: 0 for the minimum phase, 50 for a linear phase and 100 for the maximum phase.
func changePhase(filter []float32, phase float32) ([]float32, error) {
	linear := phase // 0 for the minimum or the maximum phase, and 1 for a linear phase.
	if phase > 50 {
		linear = 100 - phase
	}
	linear /= 50
	size := 32 << (bits.Len(uint(len(filter))) - 1)
	forward, err := tx.New[float32](tx.RDFT, size, false, 1, tx.InPlace)
	if err != nil {
		return nil, err
	}
	inverse, err := tx.New[float32](tx.RDFT, size, true, 1, tx.InPlace)
	if err != nil {
		return nil, err
	}
	back := func(work []float32) {
		inverse.Real(work, work, 1)
		for i := range work[:size] {
			work[i] *= 2 / float32(size)
		}
	}

	// The spectrum becomes the logarithm of the magnitude. The turns keep the difference to a continuous phase.
	work := make([]float32, size+2)
	copy(work, filter)
	forward.Real(work, work, 1)
	turns := unwrapPhase(work)
	for i := 0; i <= size; i += 2 {
		magnitude := float32(math.Sqrt(float64(float32(work[i]*work[i]) + float32(work[i+1]*work[i+1]))))
		work[i], work[i+1] = -26, 0
		if magnitude != 0 {
			work[i] = libm.Log32(magnitude)
		}
	}
	back(work)
	// This window removes the part before the time 0.
	for i := 1; i < size/2; i++ {
		work[i] *= 2
		work[i+size/2] = 0
	}
	forward.Real(work, work, 1)
	total := turns[size/2]
	for i := 2; i < size; i += 2 {
		turn := turns[i/2]
		work[i+1] = float32(linear*float32(i)/float32(size)*total) + float32((1-linear)*(work[i+1]+turn)) - turn
	}
	work[0], work[1] = float32(libm.Exp(float64(work[0]))), float32(libm.Exp(float64(work[1])))
	for i := 2; i < size; i += 2 {
		magnitude, angle := libm.Exp32(work[i]), work[i+1]
		work[i], work[i+1] = magnitude*libm.Cos32(angle), magnitude*libm.Sin32(angle)
	}
	back(work)
	return cutResponse(work[:size], len(filter), linear, int(float64(total)/math.Pi+.5), phase > 50), nil
}

// unwrapPhase returns the sum of the jumps in the phase of a spectrum.
//
// Parameters:
//   - spectrum: the complex numbers.
func unwrapPhase(spectrum []float32) []float32 {
	turns := make([]float32, len(spectrum)/2)
	// jump returns the correction for a difference that is almost as large as the period.
	jump := func(delta, period float32) float32 {
		switch {
		case delta < -period*.7:
			return period
		case delta > period*.7:
			return -period
		}
		return 0
	}
	var previousFull, previousHalf, full, half float32
	for i := range turns {
		angle := libm.Atan232(spectrum[2*i+1], spectrum[2*i])
		correction := jump(angle-previousFull, 2*math.Pi)
		previousFull = angle
		full += correction
		angle += full
		correction = jump(angle-previousHalf, math.Pi)
		previousHalf = angle
		half += max(correction, -correction)
		turns[i] = half
	}
	return turns
}

// cutResponse returns the part of a response around its peak.
//
// Parameters:
//   - response: the response. The function uses it as a ring.
//   - taps: the length of the filter with a linear phase.
//   - linear: the part of the linear phase from 0 to 1.
//   - limit: the last position for the peak.
//   - reverse: change the order of the result.
func cutResponse(response []float32, taps int, linear float32, limit int, reverse bool) []float32 {
	peak, sum, largest := 0, float32(0), float32(0)
	for i := 0; i <= limit; i++ {
		sum += response[i]
		if math.Abs(float64(sum)) > math.Abs(float64(largest)) {
			largest, peak = sum, i
		}
	}
	for peak > 0 && math.Abs(float64(response[peak-1])) > math.Abs(float64(response[peak])) && response[peak-1]*response[peak] > 0 {
		peak--
	}
	begin := 0
	if linear != 0 {
		length := float32(taps)
		before := int(float32((.997-float32((2-linear)*.22))*length) + .5)
		after := int(float32((.997+float32((0-linear)*.22))*length) + .5)
		begin = peak - before&^3
		taps = peak + 1 + (after+3)&^3 - begin
	}
	result := make([]float32, taps)
	for i := range result {
		position := i
		if reverse {
			position = taps - 1 - i
		}
		result[i] = response[(begin+position)&(len(response)-1)]
	}
	return result
}
