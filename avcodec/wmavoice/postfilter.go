// Windows Media Audio Voice decoder
//
// Copyright (c) 2009 Ronald S. Bultje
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

// Ported to Go from libavcodec/wmavoice.c in FFmpeg 9.1.

package wmavoice

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	filterSize   = frameSize / 2                 // The number of samples in a block.
	filterLength = 128                           // The length of the transforms.
	spectrumSize = filterLength + 2              // The size of the result of a transform.
	tailSize     = filterLength - 1 - filterSize // The length of the noise filter, and of its effect after the block.
	mostTurn     = 255
)

// postfilter makes the pitch clearer and removes noise.
type postfilter struct {
	order      int
	lags       *lagCode
	strength   int  // The strength of the noise filter, from 0 to 11.
	hasTilt    bool // The noise filter does not change the balance between low and high frequencies.
	removesLow bool // There is a filter for the frequencies near 0.

	forward, inverse *tx.Transform[float32]
	cosine, sine     *tx.Transform[float32]
	sinTable         [2*mostTurn + 1]float32 // The sine for the angles from -pi/2 to pi/2.
	cosTable         [2*mostTurn + 1]float32

	volume     float32
	lowState   [2]float32
	excitation [mostHistory + superframeSize]float32
	synthesis  [mostOrder + filterLength]float32
	tail       [tailSize]float32 // The effect of the noise filter after the last block.
}

// newPostfilter makes a filter.
//
// Parameters:
//   - order: the number of coefficients of the synthesis filter.
//   - lags: the limits for the lag.
func newPostfilter(order int, lags *lagCode) (*postfilter, error) {
	f := &postfilter{order: order, lags: lags}
	for _, t := range []struct {
		transform **tx.Transform[float32]
		kind      tx.Kind
		length    int
		isInverse bool
		scale     float64
	}{
		{&f.forward, tx.RDFT, filterLength, false, 1},
		{&f.inverse, tx.RDFT, filterLength, true, 1},
		{&f.cosine, tx.DCTI, filterLength / 2, false, 1.0 / 64},
		{&f.sine, tx.DSTI, filterLength / 2, false, 1.0 / 64},
	} {
		var err error
		if *t.transform, err = tx.New[float32](t.kind, t.length, t.isInverse, t.scale, 0); err != nil {
			return nil, err
		}
	}
	for i := range mostTurn + 1 {
		v := libm.Sin32(float32((float64(i) + 0.5) * (math.Pi / 512)))
		f.cosTable[i], f.cosTable[2*mostTurn-i] = v, v
		f.sinTable[mostTurn+i] = v
	}
	for i := range mostTurn {
		f.sinTable[i] = -f.sinTable[2*mostTurn-i]
	}
	return f, nil
}

// reset removes the past signal.
func (f *postfilter) reset() {
	f.volume, f.lowState = 0, [2]float32{}
	clear(f.excitation[:])
	clear(f.synthesis[:])
	clear(f.tail[:])
}

// keepHistory moves the end of the excitation of a superframe to the start.
func (f *postfilter) keepHistory() { copy(f.excitation[:], f.excitation[superframeSize:]) }

// apply changes a block.
//
// Parameters:
//   - dst: the result.
//   - src: the samples of the synthesis filter from before the block, and then the block.
//   - lpc: the coefficients of the synthesis filter.
//   - position: the position of the block in the superframe.
//   - kind: the type of the frame.
//   - lag: the lag of the frame.
func (f *postfilter) apply(dst, src, lpc []float32, position int, kind innovationKind, lag int) {
	at := f.lags.most + 8 + position
	excitation := f.excitation[at : at+filterSize]
	celp.Whiten(excitation, src, lpc)

	var smooth [filterSize]float32
	if kind >= windowPulses && f.smooth(&smooth, at, lag) {
		excitation = smooth[:]
	}
	history := f.synthesis[mostOrder-f.order:]
	celp.Synthesize(history, excitation, lpc)
	copy(history[:f.order], history[filterSize:])

	samples := f.synthesis[mostOrder:]
	if kind != silence {
		f.removeNoise(samples, lpc, kind)
	}
	for i, v := range f.tail {
		samples[i] += v
	}
	clear(f.tail[:])
	if kind != silence {
		copy(f.tail[:], samples[filterSize:])
	}

	f.followVolume(dst, samples, src[f.order:])
	if f.removesLow {
		low := celp.SecondOrder{
			Zeros: [2]float32{-1.99997, 1}, Poles: [2]float32{-1.9330735188, 0.93589198496}, Gain: 0.93980580475,
		}
		low.Apply(dst, dst, &f.lowState)
	}
}

// smooth mixes the excitation with the excitation of one period before. The result is false if the period before is different.
//
// Parameters:
//   - dst: the result.
//   - at: the position of the block in the excitation.
//   - lag: the length of the period. The function finds the best value near it.
func (f *postfilter) smooth(dst *[filterSize]float32, at, lag int) bool {
	src := f.excitation[at : at+filterSize]
	least := max(f.lags.least, lag-3)
	most := min(f.lags.most, lag+3)
	var memory [7]float32
	matches := memory[:most-least+1]
	celp.Correlate(matches, src, f.excitation[at-most:])
	best, match := 0, float32(0)
	for i, v := range matches {
		if v > match {
			best, match = least+i, v
		}
	}
	if match <= 0 {
		return false
	}
	past := f.excitation[at-best:][:filterSize]
	energy := celp.Dot(past, past)
	if energy <= 0 {
		return false
	}
	weight := float32(0.625)
	if match <= energy {
		weight = float32(float64(energy) / (float64(energy) + float64(0.6*float64(match))))
	}
	for i, v := range past {
		dst[i] = v + float32(weight*(src[i]-v))
	}
	return true
}

// followVolume changes the volume of the filtered samples slowly to that of the synthesis filter.
//
// Parameters:
//   - dst: the result.
//   - src: the filtered samples.
//   - original: the samples of the synthesis filter.
func (f *postfilter) followVolume(dst, src, original []float32) {
	const alpha float32 = 0.99
	var before, after float32
	for i := range dst {
		before += abs(original[i])
		after += abs(src[i])
	}
	target := float32(0)
	if after != 0 {
		target = float32(float64((1-float64(alpha))*float64(before)) / float64(after))
	}
	v := f.volume
	for i := range dst {
		v = float32(alpha*v) + target
		dst[i] = src[i] * v
	}
	f.volume = v
}

// abs returns the size of a number.
//
// Parameters:
//   - v: the number.
func abs(v float32) float32 { return float32(math.Abs(float64(v))) }

// tilt returns the correlation between the coefficients of a filter and the next ones.
//
// Parameters:
//   - filter: the coefficients after the first one, which is 1.
func tilt(filter []float32) float32 {
	energy := 1 + celp.Dot(filter, filter)
	next := filter[0] + celp.Dot(filter[:len(filter)-1], filter[1:])
	return next / energy
}

// removeNoise applies a Wiener filter. It makes the weak frequencies weaker.
//
// Parameters:
//   - samples: the block, and then space for the effect after the block.
//   - lpc: the coefficients of the synthesis filter.
//   - kind: the type of the frame.
func (f *postfilter) removeNoise(samples, lpc []float32, kind innovationKind) {
	var filter [filterLength]float32
	filter[0] = 1
	copy(filter[1:], lpc)
	last := float32(0)
	celp.CompensateTilt(filter[:len(lpc)+2], float32(0.7*float64(tilt(lpc))), &last)
	f.noiseFilter(&filter, kind)

	var a, b [spectrumSize]float32
	clear(samples[filterSize:])
	f.forward.Real(a[:], samples, 1)
	f.forward.Real(b[:], filter[:], 1)
	a[0] *= b[0]
	a[1] *= b[1]
	for i := 2; i < len(a); i += 2 {
		re, im := a[i], a[i+1]
		a[i] = float32(re*b[i]) - float32(im*b[i+1])
		a[i+1] = float32(im*b[i]) + float32(re*b[i+1])
	}
	f.inverse.Real(samples, a[:], 1)
}

// noiseFilter calculates the coefficients of the noise filter.
//
// Parameters:
//   - filter: the inverse of the synthesis filter. The function replaces it with the result.
//   - kind: the type of the frame.
func (f *postfilter) noiseFilter(filter *[filterLength]float32, kind innovationKind) {
	const half = filterLength / 2
	var memory [spectrumSize]float32
	f.forward.Real(memory[:], filter[:], 1)

	// Calculate the logarithm of the power of each frequency.
	low, high := float32(15), float32(-15)
	level := func(power float32) float32 {
		v := libm.Log1032(power)
		low, high = min(low, v), max(high, v)
		return v
	}
	levels := memory[:]
	last := level(levels[half] * levels[half]) // FFmpeg uses the wrong index for the highest frequency.
	for i := 1; i < half; i++ {
		levels[i] = level(float32(levels[2*i]*levels[2*i]) + float32(levels[2*i+1]*levels[2*i+1]))
	}
	levels[0] = level(levels[0] * levels[0])
	levels[half] = last

	// Find the gain of each frequency.
	size := high - low
	scale := float32(64 / float64(size))
	ratio := 5.0 / 14.7
	if kind == blockNoise {
		ratio = 5.0 / 13.0
	}
	gainScale := float32(float64(size) * ratio)
	turnScale := float32(float64(gainScale) * (8.0 * math.Ln10 / math.Pi))
	powers := &denoisePowers[f.strength]
	var gains [spectrumSize]float32
	for i, v := range levels[:half+1] {
		at := int(math.RoundToEven(float64(float32((high-v)*scale) - 1)))
		power := powers[min(max(at, 0), len(powers)-1)]
		levels[i] = turnScale * power
		index := int(min(max((float64(power*gainScale)-0.0295)*70.570526123, 0), 1<<30)) // The factor is 1/log10(1.0331663).
		if index < len(energies) {
			gains[i] = energies[index]
		} else {
			gains[i] = energies[len(energies)-1] * libm.Pow32(1.0331663, float32(index-len(energies)+1))
		}
	}

	// The Hilbert transform of the gains gives the phases.
	var cosines [spectrumSize]float32
	f.cosine.Real(cosines[:], levels[:half], 1)
	f.sine.Real(levels, cosines[:half], 1)
	turn := func(v float32) int { return mostTurn + int(celp.Clip(v, -mostTurn, mostTurn)) }
	middle := levels[half]
	gains[0] *= f.cosTable[turn(middle)]
	last = gains[half] * f.cosTable[turn(middle-float32(2*levels[half-1]))]
	for i := half - 1; i > 0; i-- {
		at := turn(-middle - float32(2*levels[i-1]))
		if i%2 == 0 {
			at = turn(middle - float32(2*levels[i-1]))
		}
		gains[2*i], gains[2*i+1] = gains[i]*f.cosTable[at], gains[i]*f.sinTable[at]
	}
	gains[half] = last // FFmpeg also uses the wrong index here.
	f.inverse.Real(filter[:], gains[:], 1)

	clear(filter[tailSize:])
	used := filter[:tailSize]
	if f.hasTilt {
		used[tailSize-1] = 0
		last := float32(0)
		celp.CompensateTilt(used, float32(-1.8*float64(tilt(used[:tailSize-1]))), &last)
	}
	unit := float32(1.0/64) * float32(math.Sqrt(float64(1/celp.Dot(used, used))))
	for i := range used {
		used[i] *= unit
	}
}
