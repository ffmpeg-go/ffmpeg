// SIPR / ACELP.NET decoder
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

// Ported to Go from libavcodec/sipr.c in FFmpeg 9.1.

package sipr

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	narrowOrder    = 10
	narrowSubframe = 48
	narrowFrame    = mostSubframes * narrowSubframe
	narrowMemory   = celp.MostLag + narrowOrder + 1

	leastGap = 0.0125 * math.Pi
)

// narrow decodes the modes with 8000 samples in a second. It implements [synthesizer].
type narrow struct {
	mode        *mode
	frequencies [narrowOrder]float32 // The vectors of the last frame.
	last        [narrowOrder]float32 // The immittance spectral pairs of the last frame.
	excitation  [narrowMemory + narrowFrame]float32
	speech      [narrowOrder + narrowFrame]float32
	pitchGain   float32
	noiseGain   float32
	energies    [4]float32
	highPass    [2]float32
	softener    softener
}

// newNarrow makes a decoder for a mode.
//
// Parameters:
//   - m: the mode.
func newNarrow(m *mode) *narrow {
	n := &narrow{mode: m, energies: [4]float32{-14, -14, -14, -14}}
	for i := range n.last {
		n.last[i] = float32(libm.Cos(float64(i+1) * math.Pi / (narrowOrder + 1)))
	}
	return n
}

// frame implements [synthesizer].
func (n *narrow) frame(dst []float32, c *codes) {
	is5k0 := n.mode == &mode5k0
	pairs := n.readFrequencies(&c.vectors)
	step := float32(1 / float64(n.mode.subframes))
	weight, firstLag := step/2, 0
	for i := range n.mode.subframes {
		var mixed [narrowOrder]float64
		for k, v := range pairs {
			mixed[k] = float64(float32(n.last[k]*(1-weight)) + float32(weight*v))
		}
		weight += step
		var lpc [narrowOrder]float32
		celp.CoefficientsWide(lpc[:], mixed[:])

		at, codes := i*narrowSubframe, &c.subframes[i]
		isFull := i == 0 || is5k0 && i == 2
		lag, third := celp.Lag(codes.lag, firstLag, isFull, 6)
		if isFull {
			firstLag = lag
		}
		block := n.excite(at, codes, lag, third, &lpc)
		if is5k0 {
			n.softener.filter(block[:], &lpc)
			celp.Synthesize(n.softener.speech[at:], n.excitation[narrowMemory+at:][:narrowSubframe], lpc[:])
		}
		celp.Synthesize(n.speech[at:], block[:], lpc[:])
	}
	n.last = pairs

	speech := n.speech[narrowOrder : narrowOrder+len(dst)]
	copy(n.speech[:narrowOrder], n.speech[len(dst):])
	if is5k0 {
		n.softener.setVolume(speech)
	}
	copy(n.excitation[:narrowMemory], n.excitation[len(dst):])
	filter := celp.SecondOrder{Zeros: [2]float32{-1.99997, 1}, Poles: [2]float32{-1.93307352, 0.935891986}, Gain: 0.939805806}
	filter.Apply(dst, speech, &n.highPass)
}

// readFrequencies returns the immittance spectral pairs of a frame.
//
// Parameters:
//   - vectors: the indexes of the vectors.
func (n *narrow) readFrequencies(vectors *[5]int) (lsf [narrowOrder]float32) {
	var fresh [narrowOrder]float32
	for i, table := range [5][][2]float32{frequencies1[:], frequencies2[:], frequencies3[:], frequencies4[:], frequencies5[:]} {
		copy(fresh[2*i:], table[vectors[i]][:])
	}
	for i := range lsf {
		lsf[i] = float32(float64(float64(n.frequencies[i])*0.33) + float64(fresh[i]) + float64(meanFrequencies[i]))
	}
	n.frequencies = fresh

	// The order is almost correct, thus an insertion sort is the fastest one.
	ordered, last := lsf[:narrowOrder-1], &lsf[narrowOrder-1]
	for i := range len(ordered) - 1 {
		for k := i; k >= 0 && ordered[k] > ordered[k+1]; k-- {
			ordered[k], ordered[k+1] = ordered[k+1], ordered[k]
		}
	}
	celp.Separate(ordered, leastGap)
	for i, v := range ordered {
		ordered[i] = float32(libm.Cos(float64(v)))
	}
	*last = float32(float64(min(*last, 1.3*math.Pi)) * (6.153848 / math.Pi))
	return lsf
}

// excite calculates the excitation of a subframe. It returns the input of the synthesis filter, in which the pulses are quieter.
//
// Parameters:
//   - at: the number of samples in the frame before the subframe.
//   - codes: the values of the subframe.
//   - lag, third: the pitch.
//   - lpc: the coefficients of the synthesis filter.
func (n *narrow) excite(at int, codes *subframeCodes, lag, third int, lpc *[narrowOrder]float32) (block [narrowSubframe]float32) {
	at += narrowMemory
	from := at - lag
	if third <= 0 {
		from++
	}
	pitch := celp.Interpolation{Table: celp.Sinc60[:], Steps: 6, Taps: narrowOrder}
	pitch.Apply(n.excitation[:], at, from, 2*((2+third)%3+1), narrowSubframe)
	excitation := n.excitation[at : at+narrowSubframe]

	pulses := n.readPulses(codes.pulses[:])
	shape := pulseShape(lpc, lag, n.mode.sharpness)
	for i, x := range pulses.Positions[:pulses.Count] {
		for k := range block[x:] {
			block[x+k] += float32(pulses.Signs[i] * shape[k])
		}
	}

	const mean = 34 - 15.0/(0.05*math.Ln10/math.Ln2)
	energy := float32((0.01 + float64(celp.Dot(block[:], block[:]))) / narrowSubframe)
	gain := gains[codes.gain]
	n.pitchGain = gain[0]
	pulseGain := celp.PredictGain(gain[1], energy, &n.energies, mean, &energyWeights)
	celp.Mix(excitation, excitation, block[:], gain[0], pulseGain)

	level := min(float32(gain[0]*(gain[0]/2)), 0.4)
	n.noiseGain = float32(float64(0.7*float64(n.noiseGain)) + float64(0.3*float64(level)))
	n.noiseGain = min(n.noiseGain, level)
	pulseGain *= n.noiseGain
	for i, v := range excitation {
		block[i] = v - float32(pulseGain*block[i])
	}
	return block
}

// readPulses reads the pulses of a subframe.
//
// Parameters:
//   - codes: the values.
func (n *narrow) readPulses(codes []uint16) (p celp.Pulses) {
	add := func(position int, isNegative bool) {
		p.Positions[p.Count], p.Signs[p.Count] = position, 1
		if isNegative {
			p.Signs[p.Count] = -1
		}
		p.Count++
	}
	code := int(codes[0])
	switch {
	case n.mode == &mode6k5:
		for i, code := range codes[:3] {
			add(3*int(code&15)+i, code&0x10 != 0)
		}
	case n.mode == &mode8k5:
		for i, code := range codes[:3] {
			first, second, isNegative := 3*int(code>>4&15)+i, 3*int(code&15)+i, code&0x100 != 0
			add(first, isNegative)
			add(second, isNegative != (second < first))
		}
	case float64(n.pitchGain) < 0.8:
		for i := range 3 {
			position := code>>(3*i)&7*6 + 4 - 2*i
			add(position, (position+code>>8&2)&3 != 0)
		}
	default:
		subset, isNegative := code>>8&1, code&0x200 != 0
		add(code>>4&15*3+subset, isNegative)
		add(code&15*3+subset+1, !isNegative)
	}
	return p
}

// These are the powers of 0.5, 0.55, 0.7 and 0.75.
var (
	powers50 = func() (p [wideOrder]float32) {
		for i := range p {
			p[i] = 1 / float32(int(2)<<i)
		}
		return p
	}()
	powers55 = [narrowOrder]float32{
		0.550000, 0.302500, 0.166375, 0.091506, 0.050328, 0.027681, 0.015224, 0.008373, 0.004605, 0.002533,
	}
	powers70 = [narrowOrder]float32{
		0.700000, 0.490000, 0.343000, 0.240100, 0.168070, 0.117649, 0.082354, 0.057648, 0.040354, 0.028248,
	}
	powers75 = [narrowOrder]float32{
		0.750000, 0.562500, 0.421875, 0.316406, 0.237305, 0.177979, 0.133484, 0.100113, 0.075085, 0.056314,
	}
)

// weighted multiplies each coefficient with a weight.
//
// Parameters:
//   - lpc: the coefficients.
//   - weights: the weights.
func weighted(lpc *[narrowOrder]float32, weights []float32) (result [narrowOrder]float32) {
	for i, v := range lpc {
		result[i] = v * weights[i]
	}
	return result
}

// pulseShape returns the shape that a pulse has in the excitation. It is similar to the spectrum of the speech.
//
// Parameters:
//   - lpc: the coefficients of the synthesis filter.
//   - lag: the distance between two repetitions.
//   - sharpness: the factor for the repetitions.
func pulseShape(lpc *[narrowOrder]float32, lag int, sharpness float32) [narrowSubframe]float32 {
	in := [narrowSubframe]float32{1}
	zeros, poles := weighted(lpc, powers55[:]), weighted(lpc, powers70[:])
	copy(in[1:], zeros[:])
	var out [narrowOrder + narrowSubframe]float32
	celp.Synthesize(out[:], in[:], poles[:])
	shape := [narrowSubframe]float32(out[narrowOrder:])
	for i := lag; i < narrowSubframe; i++ {
		shape[i] += float32(sharpness * shape[i-lag])
	}
	return shape
}

// softener is the postfilter of the lowest rate.
type softener struct {
	poles, zeros [narrowOrder + narrowSubframe]float32
	speech       [narrowOrder + narrowFrame]float32 // The speech without the filter.
	tilt, volume float32
}

// filter filters the input of the synthesis filter.
//
// Parameters:
//   - block: the samples of a subframe. The function changes them.
//   - lpc: the coefficients of the synthesis filter.
func (s *softener) filter(block []float32, lpc *[narrowOrder]float32) {
	poles, zeros := weighted(lpc, powers75[:]), weighted(lpc, powers50[:])
	celp.Synthesize(s.poles[:], block, poles[:])
	copy(s.zeros[narrowOrder:], s.poles[narrowOrder:])
	copy(s.poles[:narrowOrder], s.poles[narrowSubframe:])

	celp.CompensateTilt(s.zeros[narrowOrder:], 0.4, &s.tilt)
	celp.Whiten(block, s.zeros[:], zeros[:])
	copy(s.zeros[:narrowOrder], s.zeros[narrowSubframe:])
}

// setVolume gives a frame the volume of the speech without the filter.
//
// Parameters:
//   - samples: the samples.
func (s *softener) setVolume(samples []float32) {
	for at := 0; at < len(samples); at += narrowSubframe {
		original := s.speech[narrowOrder+at:][:narrowSubframe]
		celp.FollowEnergy(samples[at:at+narrowSubframe], celp.Dot(original, original), 0.9, &s.volume)
	}
	copy(s.speech[:narrowOrder], s.speech[len(samples):])
}
