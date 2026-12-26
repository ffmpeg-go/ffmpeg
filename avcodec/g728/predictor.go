// G.728 / RealAudio 2.0 (28.8K) decoder
// Copyright (c) 2003 The FFmpeg project; Copyright (c) 2025 Peter Ross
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

// Ported to Go from libavcodec/g728_template.c, libavcodec/g728dec.c and libavcodec/ra288.c in FFmpeg 9.1.

// Package g728 contains the decoders for G.728, a speech codec with a small delay, and for RealAudio 2.0, which is almost the same.
//
// The data has only the excitation, in groups of five samples. The decoder calculates the filter for the voice from the sound that
// it made before, and the volume from the volumes before. The type predictor does this for both.
package g728

import "github.com/avsuite-go/ffmpeg/internal/celp"

const (
	groupSize = 5 // The number of samples in a group.
	gainOrder = 10

	mostOrder  = 50 // The largest number of coefficients in a predictor.
	mostWindow = 111
)

// predictor calculates the coefficients of a filter from the last values of a signal.
type predictor struct {
	window    []float32 // The weights of the last values.
	history   []float32 // The last values, and then the space for the next ones.
	next      int       // The position of the next value in history.
	count     int       // The number of new values for each calculation.
	recursive []float32 // The part of the correlation that comes from older values.
	decay     decay
}

// decay returns the part that stays of an old value.
type decay func(old float32) float64

// newPredictor makes a predictor. Its history contains zeros.
//
// Parameters:
//   - window: the weights of the values.
//   - order: the number of coefficients.
//   - count: the number of new values for each calculation.
//   - first: the number of new values for the first calculation.
//   - decay: the change of the old values in each calculation.
func newPredictor(window []float32, order, count, first int, decay decay) predictor {
	return predictor{
		window: window, history: make([]float32, len(window)), next: len(window) - first, count: count,
		recursive: make([]float32, order+1), decay: decay,
	}
}

// push adds a value to the history.
//
// Parameters:
//   - v: the value.
func (p *predictor) push(v float32) {
	p.history[p.next] = v
	p.next++
}

// predict returns the next value from the values before.
//
// Parameters:
//   - start: the first number of the sum.
//   - lpc: the coefficients.
func (p *predictor) predict(start float32, lpc []float32) float32 {
	for i, f := range lpc {
		start -= float32(f * p.history[p.next-1-i])
	}
	return start
}

// synthesize adds the results of a filter to the history. It returns these results.
//
// Parameters:
//   - excitation: the input of the filter.
//   - lpc: the coefficients.
func (p *predictor) synthesize(excitation, lpc []float32) []float32 {
	start := p.next
	p.next += len(excitation)
	celp.Synthesize(p.history[start-len(lpc):p.next], excitation, lpc)
	return p.history[start:p.next]
}

// correlate calculates the correlation of the signal with itself, for each distance up to the order. The history must be full.
// Then it makes space for new values.
//
// Parameters:
//   - dst: the correlation.
func (p *predictor) correlate(dst []float32) {
	var storage [mostWindow]float32
	order := len(p.recursive) - 1
	work := storage[:len(p.window)]
	for i, w := range p.window {
		work[i] = w * p.history[i]
	}
	var storageOld [mostOrder + 1]float32
	old := storageOld[:order+1]
	celp.Correlate(old, work[order:order+p.count], work)
	celp.Correlate(dst, work[order+p.count:], work[p.count:])
	for i, before := range p.recursive {
		p.recursive[i] = float32(p.decay(before) + float64(old[i]))
		dst[i] += p.recursive[i]
	}
	dst[0] *= 257.0 / 256 // This adds a small noise, which makes the filter stable.
	copy(p.history, p.history[p.count:])
	p.next -= p.count
}

// solve calculates the coefficients of a filter from the correlation of the signal (the method of Levinson and Durbin).
//
// Parameters:
//   - lpc: the coefficients. The first ones, up to start, are already correct.
//   - correlation: the correlation for the distances from 0 to len(lpc).
//   - start: the number of correct coefficients.
//   - err: the remaining error for these coefficients.
//   - strict: the function stops if the filter is not stable.
//
// It returns the remaining error, and false if it stopped.
func solve(lpc, correlation []float32, start int, err float32, strict bool) (float32, bool) {
	correlation = correlation[1:]
	if strict && (correlation[len(lpc)-1] == 0 || err <= 0) {
		return err, false
	}
	for i := start; i < len(lpc); i++ {
		r := -correlation[i]
		for j, v := range lpc[:i] {
			r -= float32(v * correlation[i-j-1])
		}
		if err != 0 {
			r /= err
		}
		err *= 1 - float32(r*r)
		lpc[i] = r
		for j := range (i + 1) / 2 {
			front, back := lpc[j], lpc[i-1-j]
			lpc[j] = front + float32(r*back)
			lpc[i-1-j] = back + float32(r*front)
		}
		if strict && err < 0 {
			return err, false
		}
	}
	return err, true
}

// multiply changes the coefficients of a filter. The filter then has less sharp resonances.
//
// Parameters:
//   - lpc: the coefficients.
//   - factors: the factors.
func multiply(lpc, factors []float32) {
	for i := range lpc {
		lpc[i] *= factors[i]
	}
}
