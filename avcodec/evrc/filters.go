// Enhanced Variable Rate Codec, Service Option 3 decoder
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavcodec/evrcdec.c in FFmpeg 9.1.

package evrc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// sinc contains the filters that read a signal between two samples, for each position.
var sinc = func() (table [sincSteps][sincTaps]float32) {
	const width = float32(2 / (2*sincHalf + 1.0))
	for i := range table {
		position := float32((float32(i) - sincSteps/2) / sincSteps)
		for n := range table[i] {
			table[i][n] = 0.9
			distance := position - float32(n-sincHalf)
			angle := float64(float32(math.Pi * 0.9 * float64(distance)))
			if angle != 0 {
				window := 0.54 + float64(0.46*libm.Cos(float64(float32(math.Pi*float64(distance))*width)))
				table[i][n] = float32(float64(table[i][n]) * (window * libm.Sin(angle) / angle))
			}
		}
	}
	return table
}()

// excitation contains the last samples of the excitation, and then the space for a subframe.
type excitation [reserve + memoryLength + longestSubframe + overlap + 4]float32

// block returns the samples of the subframe.
//
// Parameters:
//   - size: the number of samples.
func (e *excitation) block(size int) []float32 { return e[reserve+memoryLength:][:size] }

// advance moves the subframe into the memory. The result of block does not change.
//
// Parameters:
//   - size: the number of samples in the subframe.
func (e *excitation) advance(size int) {
	copy(e[reserve:reserve+memoryLength], e[reserve+size:])
}

// addPitch replaces the subframe with samples from the past. The distance changes linearly.
//
// Parameters:
//   - lags: the distances at the start of the subframe, at its end, and at the end of the subframe after it.
//   - gain: the factor for the samples.
//   - size: the number of samples in the subframe.
func (e *excitation) addPitch(lags [3]float32, gain float32, size int) {
	scale := float32(1 / float64(float32(size)))
	from, slope, start := lags[0], (lags[1]-lags[0])*scale, 0
	for i := range size + overlap {
		if i == size {
			from, slope, start = lags[1], (lags[2]-lags[1])*scale, size
		}
		e.interpolate(reserve+memoryLength+i, from+float32(float32(i-start)*slope))
	}
	block := e.block(size)
	for i := range block {
		block[i] *= gain
	}
}

// interpolate calculates one sample from the samples around a position in the past.
//
// Parameters:
//   - at: the index of the result.
//   - lag: the distance to the position. It can be so short that the filter reads the result.
func (e *excitation) interpolate(at int, lag float32) {
	whole := int(math.RoundToEven(float64(lag)))
	step := int(float64((float64(float32(whole)-lag)+0.5)*sincSteps) + 0.5)
	if step == sincSteps {
		step = 0
		whole--
	}
	e[at] = 0
	from := at - whole - sincHalf
	if from+sincTaps > at {
		for i, f := range &sinc[step] {
			e[at] += float32(f * e[from+i])
		}
		return
	}
	sum := float32(0)
	for i, v := range (*[sincTaps]float32)(e[from:]) {
		sum += float32(sinc[step][i] * v)
	}
	e[at] = sum
}

// recursive applies a filter that uses its own last results. It adds the terms with the oldest result first.
//
// Parameters:
//   - out: the last results before the block, and then the space for the results.
//   - in: the input.
//   - lpc: the coefficients.
func recursive(out, in []float32, lpc *[order]float32) {
	out = out[:order+len(in)]
	for n, v := range in {
		for i, p := range (*[order]float32)(out[n:]) {
			v -= float32(lpc[order-1-i] * p)
		}
		out[n+order] = v
	}
}

// postfilter makes the noise between the peaks of the spectrum quieter.
type postfilter struct {
	last     float32
	zeros    [order + longestSubframe]float32 // The last inputs of the first filter.
	poles    [order]float32                   // The last results of the last filter.
	residual [reserve + memoryLength + longestSubframe]float32
}

// strengths contains the parameters of the postfilter for each rate.
var strengths = [rateFull + 1]struct {
	tilt, pitch  float32
	zeros, poles float32 // The factors of the bandwidth for the two filters.
}{
	rateLeast: {0, 0, 0.57, 0.57},
	rateHalf:  {0.35, 0.50, 0.50, 0.75},
	rateFull:  {0.20, 0.50, 0.57, 0.75},
}

// apply filters a subframe.
//
// Parameters:
//   - dst: the result.
//   - speech: the samples.
//   - lpc: the coefficients of the synthesis filter.
//   - lag: the pitch period.
//   - rate: the rate of the frame.
func (p *postfilter) apply(dst, speech []float32, lpc *[order]float32, lag, rate int) {
	strength, size := &strengths[rate], len(speech)
	var zeros, poles [order]float32
	celp.ExpandBandwidth(zeros[:], lpc[:], float64(strength.zeros))
	celp.ExpandBandwidth(poles[:], lpc[:], float64(strength.poles))

	tilt := strength.tilt
	if celp.Dot(speech[:size-1], speech[1:]) < 0 {
		tilt = 0
	}
	flat := p.zeros[order : order+size]
	copy(flat, speech)
	celp.CompensateTilt(flat, tilt, &p.last)
	residual := p.residual[reserve+memoryLength:][:size]
	for n, v := range flat {
		for i, z := range (*[order]float32)(p.zeros[n:]) {
			v += float32(zeros[order-1-i] * z)
		}
		residual[n] = v
	}
	copy(p.zeros[:order], p.zeros[size:])

	var sharp [longestSubframe]float32
	period := sharp[:size]
	copy(period, residual)
	if past := p.findPeriod(residual, lag); rate != rateLeast {
		energy, match := celp.Dot(past, past), celp.Dot(residual, past)
		if match*energy != 0 {
			if gain := match / energy; !(gain < 0.5) {
				gain = min(gain, 1) * strength.pitch
				for i, v := range past {
					period[i] += float32(gain * v)
				}
			}
		}
	}
	copy(p.residual[reserve:reserve+memoryLength], p.residual[reserve+size:])

	// The first run of the last filter gives the factor that keeps the energy the same.
	var out [order + longestSubframe]float32
	copy(out[:], p.poles[:])
	recursive(out[:], period, &poles)
	result := out[order : order+size]
	gain := float32(1)
	if energy := celp.Dot(result, result); energy != 0 {
		gain = float32(math.Sqrt(float64(celp.Dot(speech, speech) / energy)))
	}
	for i := range period {
		period[i] *= gain
	}
	recursive(out[:], period, &poles)
	copy(dst, result)
	copy(p.poles[:], out[size:])
}

// findPeriod returns the part of the last residual that is most similar to the residual of the subframe.
//
// Parameters:
//   - residual: the residual of the subframe.
//   - lag: the distance to use if no part is similar.
func (p *postfilter) findPeriod(residual []float32, lag int) []float32 {
	const zero = reserve + memoryLength
	low, high := min(leastLag, lag-3), max(longestLag, lag+3)
	var matches [zero]float32
	found := matches[:high-low+1]
	celp.Correlate(found, residual, p.residual[zero-high:])
	greatest := float32(0)
	for i, v := range found {
		if v > greatest {
			greatest, lag = v, low+i
		}
	}
	return p.residual[zero-lag:][:len(residual)]
}
