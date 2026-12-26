// SIPR decoder for the 16k mode
//
// Copyright (c) 2008 Vladimir Voroshilov
// Copyright (c) 2009 Vitor Sessak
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

// Ported to Go from libavcodec/sipr16k.c in FFmpeg 9.1.

package sipr

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	wideOrder    = 16
	wideSubframe = 80
	wideFrame    = 2 * wideSubframe
	wideTaps     = 10
	wideLeastLag = 30
	wideMostLag  = 281
	wideMemory   = wideMostLag + wideTaps + 1
	changeLength = 30 // The number of samples in which the postfilter changes to its new coefficients.
)

// pulsePositions contains the positions of the pulses in the first track.
var pulsePositions = [16]uint8{0, 5, 10, 15, 20, 25, 30, 35, 40, 45, 50, 55, 60, 65, 70, 75}

// wide decodes the mode with 16000 samples in a second. It implements [synthesizer].
type wide struct {
	frequencies [wideOrder]float32 // The vectors of the last frame.
	last        [wideOrder]float64 // The line spectral pairs of the last frame.
	excitation  [wideMemory + wideFrame]float32
	speech      [wideOrder + wideFrame]float32
	energies    [2]float32
	lag         int

	lpc     [wideOrder]float32 // The coefficients at the end of the last frame.
	filters [2][wideOrder]float32
	results [wideOrder]float32 // The last results of the postfilter.
}

// newWide makes a decoder.
func newWide() *wide {
	w := &wide{energies: [2]float32{-14, -14}, lag: 180}
	for i := range w.last {
		w.last[i] = libm.Cos(float64(i+1) * math.Pi / (wideOrder + 1))
	}
	return w
}

// frame implements [synthesizer].
func (w *wide) frame(dst []float32, c *codes) {
	pairs := w.readFrequencies(c)
	middle := pairs
	for i, v := range w.last {
		middle[i] = float64((v + pairs[i]) * 0.5)
	}
	w.last = pairs
	var lpc [2][wideOrder]float32
	celp.Coefficients(lpc[0][:], middle[:])
	celp.Coefficients(lpc[1][:], pairs[:])

	for i := range lpc {
		excitation := w.excite(i*wideSubframe, &c.subframes[i])
		celp.Synthesize(w.speech[i*wideSubframe:], excitation, lpc[i][:])
	}
	copy(w.excitation[:wideMemory], w.excitation[wideFrame:])
	speech := *(*[wideFrame]float32)(w.speech[wideOrder:])
	copy(w.speech[:wideOrder], w.speech[wideFrame:])
	w.postfilter(dst, &speech)
	w.lpc = lpc[1]
}

// readFrequencies returns the line spectral pairs of a frame.
//
// Parameters:
//   - c: the values of the frame.
func (w *wide) readFrequencies(c *codes) (pairs [wideOrder]float64) {
	var fresh, lsf [wideOrder]float32
	for i, table := range [4][][3]float32{wideFrequencies1[:], wideFrequencies2[:], wideFrequencies3[:], wideFrequencies4[:]} {
		copy(fresh[3*i:], table[c.vectors[i]][:])
	}
	copy(fresh[12:], wideFrequencies5[c.vectors[4]][:])

	weight := wideWeights[c.predictor]
	for i, v := range fresh {
		lsf[i] = float32((1-weight)*v) + float32(weight*w.frequencies[i]) + wideMeanFrequencies[i]
	}
	w.frequencies = fresh
	celp.Separate(lsf[:], leastGap/2)
	for i, v := range lsf {
		pairs[i] = float64(libm.Cos32(v))
	}
	return pairs
}

// readLag returns the pitch of a subframe in thirds of a sample.
//
// Parameters:
//   - code: the code of the pitch.
//   - isFirst: true for the first subframe. The pitch of the second one depends on it.
func (w *wide) readLag(code int, isFirst bool) int {
	switch {
	case isFirst && code < 390:
		return code + 88
	case isFirst:
		return 3*code - 690
	case code < 62:
		return 3*min(max(w.lag-10, wideLeastLag), wideMostLag-19) + code - 2
	}
	return 3 * w.lag
}

// excite calculates the excitation of a subframe.
//
// Parameters:
//   - at: the number of samples in the frame before the subframe.
//   - codes: the values of the subframe.
func (w *wide) excite(at int, codes *subframeCodes) []float32 {
	thirds := w.readLag(codes.lag, at == 0)
	w.lag = (thirds + 1) / 3
	whole := (thirds + 2) / 3

	at += wideMemory
	pitch := celp.Interpolation{Table: wideSinc[:], Steps: 3, Taps: wideTaps}
	pitch.Apply(w.excitation[:], at, at-whole+1, thirds+3-3*whole, wideSubframe)
	excitation := w.excitation[at : at+wideSubframe]

	pitchGain := widePitchGains[codes.pitchGain]
	pulses := celp.Pulses{Lag: w.lag, Factor: min(pitchGain, 1)}
	pulses.SetPairs(codes.pulses[:], pulsePositions[:], 5, 4)
	var block [wideSubframe]float32
	pulses.Add(block[:], 1)

	const mean = 19 - 15.0/(0.05*math.Ln10/math.Ln2)
	gain := wideGains[codes.gain]
	level := mean + celp.Dot(wideEnergyWeights[:], w.energies[:])
	scale := float64(float32(math.Sqrt(wideSubframe))) * libm.Exp(math.Ln10/20*float64(level))
	scale /= math.Sqrt(0.01 + float64(celp.Dot(block[:], block[:])))
	w.energies = [2]float32{float32(20 * float64(libm.Log1032(gain))), w.energies[0]}
	celp.Mix(excitation, excitation, block[:], pitchGain, gain*float32(scale))
	return excitation
}

// postfilter makes the peaks of the spectrum stronger. At the start of a frame, it changes slowly to the new coefficients.
//
// Parameters:
//   - dst: the result.
//   - speech: the samples of the frame.
func (w *wide) postfilter(dst []float32, speech *[wideFrame]float32) {
	w.filters[0] = w.filters[1]
	for i, v := range w.lpc {
		w.filters[1][i] = v * powers50[i]
	}
	var out [wideOrder + wideFrame]float32
	var old [wideOrder + changeLength]float32
	copy(out[:], w.results[:])
	copy(old[:], w.results[:])
	celp.Synthesize(old[:], speech[:changeLength], w.filters[0][:])
	// The rounding depends on the start of a block, thus there are two blocks as in FFmpeg.
	celp.Synthesize(out[:], speech[:changeLength], w.filters[1][:])
	celp.Synthesize(out[changeLength:], speech[changeLength:], w.filters[1][:])
	copy(w.results[:], out[wideFrame:])

	copy(dst, out[wideOrder:])
	part := float32(0)
	for i, v := range old[wideOrder:] {
		dst[i] = v + float32(part*(dst[i]-v))
		part = float32(float64(part) + 1.0/30)
	}
}
