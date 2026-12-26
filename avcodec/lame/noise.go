// LAME, noise of the quantization
// Copyright (c) 1999-2002 Takehiro Tominaga
// Copyright (c) 2000-2012 Robert Hegemann
// Copyright (c) 2001 Naoki Shibata
// Copyright (c) 2002-2005 Gabriel Bouvigne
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

// Ported to Go from libmp3lame/quantize_pvt.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	granuleSize = 576            // The number of frequencies in a granule.
	longBands   = 22             // The number of scale factor bands in a long block. The last one has no scale factor.
	shortBands  = 13             // The same for a short block.
	maxBands    = 3 * shortBands // The largest number of bands in a granule.
)

// These are the types of a block.
const (
	blockNormal = iota
	blockStart  // A long block before a short one.
	blockShort  // Three short transforms.
	blockStop   // A long block after a short one.
)

const (
	largestValue    = 8206 // The largest value that a Huffman table can have.
	middleGain      = 210  // The gain for a step of one.
	gainsBelowZero  = 116  // The number of negative gains in stepSizes.
	maxGranuleBits  = 7680
	maxChannelBits  = 4095
	tooManyBits     = 100000 // This number shows that it is not possible to code the values.
	smallestEnergy  = float32(2.2204460492503131e-016)
	audibleDistance = 90.30873362 // The distance between the loudest sample and the threshold in quiet in dB.
)

var (
	// powers43 contains v^(4/3). It is pow43 in LAME.
	powers43 = func() *[largestValue + 2]float32 {
		t := new([largestValue + 2]float32)
		for i := range t {
			t[i] = float32(math.Pow(float64(i), 4.0/3))
		}
		return t
	}()

	// roundings contains the numbers to add to v^(3/4), such that the rounding to an integer gives the nearest step after the
	// decoder calculates v^(4/3). The index is the rounded number. It is adj43asm in LAME.
	roundings = func() *[largestValue + 2]float32 {
		t := new([largestValue + 2]float32)
		for i := 1; i < len(t); i++ {
			t[i] = float32(float64(i) - 0.5 - math.Pow(0.5*float64(powers43[i-1]+powers43[i]), 0.75))
		}
		return t
	}()

	// stepSizes contains the size of the steps for each gain from -gainsBelowZero. It is pow20 in LAME.
	stepSizes = func() *[257 + gainsBelowZero + 1]float32 {
		t := new([257 + gainsBelowZero + 1]float32)
		for i := range t {
			t[i] = float32(math.Pow(2, float64(i-middleGain-gainsBelowZero)*0.25))
		}
		return t
	}()

	// inverseSteps contains the factors for v^(3/4) for each gain. It is ipow20 in LAME.
	inverseSteps = func() *[257]float32 {
		t := new([257]float32)
		for i := range t {
			t[i] = float32(math.Pow(2, float64(i-middleGain)*-0.1875))
		}
		return t
	}()
)

// logarithms contains the base-2 logarithms of the numbers from 1 to 2.
var logarithms = func() *[512 + 1]float32 {
	t := new([512 + 1]float32)
	for i := range t {
		t[i] = float32(math.Log(float64(1+float32(float32(i)/512))) / math.Ln2)
	}
	return t
}()

// decibels converts a base-2 logarithm to one tenth of a decibel value.
const decibels = math.Ln2 / math.Ln10

// fastLog2 calculates an approximation of the base-2 logarithm. The function interpolates between the values of a table.
//
// Parameters:
//   - x: a positive number.
func fastLog2(x float32) float32 {
	bits := math.Float32bits(x)
	fraction := bits & 0x7fffff
	partial := float32(float32(fraction&(1<<14-1)) * (1.0 / (1 << 14)))
	at := fraction >> 14
	return float32(int(bits>>23&0xff)-0x7f) + (float32(logarithms[at]*(1-partial)) + float32(logarithms[at+1]*partial))
}

// bandValues contains a number for each scale factor band.
type bandValues struct {
	long  [longBands]float32
	short [shortBands][3]float32
}

// masking is the result of the psychoacoustic model for one channel of a granule.
type masking struct {
	energies   bandValues
	thresholds bandValues // The largest energy of the noise that is not audible.
}

// quietThreshold is the threshold in quiet: the energies that a person cannot hear. It is ATH_t in LAME.
type quietThreshold struct {
	long     [longBands]float32
	short    [shortBands]float32
	floor    float32 // The lowest threshold in dB.
	loudness float32 // The effect of the loudness of the signal on the threshold. It is adjust_factor in LAME.
	limit    float32 // The smallest value for loudness after a frame that is not silent.

	// These values are the thresholds in long and short for one loudness.
	adjusted      float32
	adjustedLong  [longBands]float32
	adjustedShort [shortBands]float32
}

// quietLevel calculates the threshold in quiet for a frequency in dB. It is ATHformula in LAME.
//
// Parameters:
//   - f: the frequency in Hz. A negative number selects the frequency with the lowest threshold.
func (s *settings) quietLevel(f float32) float32 {
	if float64(f) < -.3 {
		f = 3410
	}
	f /= 1000
	if s.quietHigh {
		f = min(max(3.41, f), 16.1)
	} else {
		f = min(max(0.1, f), 24)
	}
	x := float64(f)
	square := func(v float64) float64 { return float64(v * v) }
	return float32(float64(3.640*math.Pow(x, -0.8)) - float64(6.800*math.Exp(-0.6*square(x-3.4))) +
		float64(6.000*math.Exp(-0.15*square(x-8.7))) + float64((0.6+float64(0.04*float64(s.quietCurve)))*0.001*square(square(x))))
}

// quietEnergy calculates the threshold in quiet for a line of the MDCT. It is ATHmdct in LAME.
//
// Parameters:
//   - f: refer to quietLevel.
func (s *settings) quietEnergy(f float32) float32 {
	level := s.quietLevel(f)
	if s.quietFixed > 0 {
		level -= s.quietFixed
	} else {
		level -= 100
	}
	level += s.quietOffset
	return libm.Pow32(10, level*0.1)
}

// newQuietThreshold calculates the threshold in quiet for each band. It is compute_ath in LAME.
//
// Parameters:
//   - s: the settings of the encoder.
func newQuietThreshold(s *settings) *quietThreshold {
	q := &quietThreshold{loudness: 0.01, limit: 1, floor: float32(10 * math.Log10(float64(s.quietEnergy(-1))))}
	lowest := func(start, end, lines int) float32 {
		least := float32(math.MaxFloat32)
		for i := start; i < end; i++ {
			least = min(least, s.quietEnergy(float32(i)*float32(s.sampleRate)/float32(2*lines)))
		}
		return least
	}
	for i := range q.long {
		q.long[i] = lowest(s.long[i], s.long[i+1], granuleSize)
	}
	for i := range q.short {
		q.short[i] = lowest(s.short[i], s.short[i+1], granuleSize/3) * float32(s.short[i+1]-s.short[i])
	}
	return q
}

// adjust calculates the thresholds for the current loudness.
//
// Parameters:
//   - fixed: refer to the field quietFixed of settings.
func (q *quietThreshold) adjust(fixed float32) {
	if q.adjusted == q.loudness {
		return
	}
	q.adjusted = q.loudness
	for i, v := range q.long {
		q.adjustedLong[i] = q.adjustOne(v, fixed)
	}
	for i, v := range q.short {
		q.adjustedShort[i] = q.adjustOne(v, fixed)
	}
}

// adjustOne changes a threshold for the current loudness. It is athAdjust in LAME.
//
// Parameters:
//   - x: the threshold.
//   - fixed: refer to adjust.
func (q *quietThreshold) adjustOne(x, fixed float32) float32 {
	const o = float32(audibleDistance)
	p := fixed
	if p < 1 {
		p = 94.82444863
	}
	level := float32(float64(fastLog2(x)) * (decibels * 10))
	level -= q.floor
	factor := float32(0)
	if v := float32(q.loudness * q.loudness); v > 1e-20 {
		const scale = float32(10) / o
		factor = max(float32(1+float64(float64(fastLog2(v))*(decibels*float64(scale)))), 0)
	}
	level = float32(level * factor)
	level += q.floor + o - p
	return libm.Pow32(10, 0.1*level)
}

// noiseLimits contains the largest permitted energy of the noise in each band.
type noiseLimits [maxBands]float32

// limitNoise calculates the permitted noise for a granule, and finds the last frequency that is not zero. It is calc_xmin in
// LAME. The result is true if the granule is audible.
//
// Parameters:
//   - g: the granule.
//   - m: the result of the psychoacoustic model for the granule.
//   - limits: the function writes the permitted noise here.
func (q *quantizer) limitNoise(g *granule, m *masking, limits *noiseLimits) bool {
	q.quiet.adjust(q.quietFixed)
	audible := false
	lines := g.spectrum[:]
	// limit calculates one value. The parameters are the band, the threshold in quiet, the factor for the band, and the energy
	// and the threshold of the psychoacoustic model.
	limit := func(band int, quiet, factor, energy, threshold float32) {
		width := g.widths[band]
		each := quiet / float32(width) // The part of the threshold for each line.
		sum, clipped := float32(0), smallestEnergy
		for _, x := range lines[:width] {
			x = float32(x * x)
			sum += x
			clipped += min(x, each)
		}
		lines = lines[width:]
		audible = audible || sum > quiet
		least := clipped
		if sum < quiet {
			least = sum
		} else if clipped < quiet {
			least = quiet
		}
		if energy > 1e-12 {
			least = max(least, float32(float32(sum*threshold)/energy)*factor)
		}
		least = max(least, smallestEnergy)
		g.audible[band] = sum > least+1e-14
		limits[band] = least
	}

	last := granuleSize - 1
	for last > 0 && float32(math.Abs(float64(g.spectrum[last]))) <= 1e-12 {
		last--
	}
	end := granuleSize - 1 // At low sample rates, the last band has no values.
	if g.blockType != blockShort {
		last |= 1
		for i := range g.masks {
			limit(i, float32(q.quiet.adjustedLong[i]*q.longFactors[i]), q.longFactors[i], m.energies.long[i], m.thresholds.long[i])
		}
		end = q.long[longScales(q.sampleRate)] - 1
	} else {
		last = last/6*6 + 5
		for i := range g.masks / 3 {
			quiet := float32(q.quiet.adjustedShort[i] * q.shortFactors[i])
			for j := range 3 {
				limit(3*i+j, quiet, q.shortFactors[i], m.energies.short[i][j], m.thresholds.short[i][j])
			}
			if v := limits[3*i:][:3]; q.temporal {
				if v[0] > v[1] {
					v[1] += float32((v[0] - v[1]) * q.decay)
				}
				if v[1] > v[2] {
					v[2] += float32((v[1] - v[2]) * q.decay)
				}
			}
		}
		end = 3*q.short[shortScales(q.sampleRate)] - 1
	}
	if q.sampleRate < 44000 {
		last = min(last, end)
	}
	g.last = last
	return audible
}

// noiseResult describes the noise of a granule.
type noiseResult struct {
	audible int     // The number of bands with too much noise.
	squares int     // The sum of the squares of the levels of the noise in these bands.
	largest float32 // The level in the band with the most noise, in 10 dB relative to the permitted noise.
	bits    int     // The number of bits of the granule.
}

// noiseHistory contains the noise of the last quantization of a granule. If the step of a band does not change, the noise is
// also the same.
type noiseHistory struct {
	gain   int
	pairs  int // The number of bands in the regions with pairs of large values.
	steps  [maxBands + 1]int
	noise  [maxBands]float32
	levels [maxBands]float32
}

// measureNoise compares the noise of the quantization with the permitted noise. It is calc_noise in LAME.
//
// Parameters:
//   - g: the granule.
//   - limits: the permitted noise.
//   - distortion: the function writes the noise divided by the permitted noise here.
//   - history: the noise of the last quantization of this granule. The function changes it.
func (g *granule) measureNoise(limits, distortion *noiseLimits, history *noiseHistory) noiseResult {
	r := noiseResult{largest: -20}
	at := 0
	for i := range g.masks {
		width, step := g.widths[i], g.step(i)
		if history.steps[i] == step {
			at += width
		} else {
			history.steps[i] = step
			count := min(width, max(g.last-at+1, 0)) &^ 1
			history.noise[i] = g.bandNoise(at, count, stepSizes[step+gainsBelowZero])
			at += count
			ratio := float32(float32(1/limits[i]) * history.noise[i])
			history.levels[i] = float32(float64(fastLog2(max(ratio, 1e-20))) * decibels)
		}
		distortion[i] = float32(float32(1/limits[i]) * history.noise[i])
		level := history.levels[i]
		if level > 0 {
			v := max(int(float64(level*10)+.5), 1)
			r.squares += v * v
			r.audible++
		}
		r.largest = max(r.largest, level)
	}
	history.gain = g.gain
	return r
}

// bandNoise returns the energy of the difference between the original and the quantized values. It is calc_noise_core_c in LAME.
//
// Parameters:
//   - at: the first line.
//   - count: the number of lines.
//   - step: the size of a step.
func (g *granule) bandNoise(at, count int, step float32) float32 {
	noise := float32(0)
	lines, values := g.spectrum[at:][:count], g.values[at:][:count]
	if at > g.ones {
		for _, x := range lines {
			noise += float32(x * x)
		}
		return noise
	}
	for i, x := range lines {
		d := float32(math.Abs(float64(x))) - float32(powers43[values[i]]*step)
		noise += float32(d * d)
	}
	return noise
}

// divideBits divides the available bits between the channels. It is on_pe in LAME. The result is the largest number of bits for
// the granule.
//
// Parameters:
//   - entropy: the perceptual entropy of each channel.
//   - bits: the function writes the number of bits for each channel here.
//   - mean: the mean number of bits of a granule.
//   - second: refer to availableBits.
func (q *quantizer) divideBits(entropy *[2]float32, bits *[2]int, mean int, second bool) int {
	target, extra := q.availableBits(mean, second)
	limit := min(target+extra, maxGranuleBits)
	var more [2]int
	sum := 0
	for i := range q.channels {
		bits[i] = min(maxChannelBits, target/q.channels)
		v := int(float64(float32(bits[i])*entropy[i])/700 - float64(bits[i]))
		v = max(min(v, mean*3/4), 0)
		if v+bits[i] > maxChannelBits {
			v = max(0, maxChannelBits-bits[i])
		}
		more[i] = v
		sum += v
	}
	total := 0
	for i := range q.channels {
		if sum > extra && sum > 0 {
			more[i] = extra * more[i] / sum
		}
		bits[i] += more[i]
		total += bits[i]
	}
	if total > maxGranuleBits {
		for i := range q.channels {
			bits[i] = bits[i] * maxGranuleBits / total
		}
	}
	return limit
}

// favorMid moves bits from the side channel to the mid channel. It is reduce_side in LAME.
//
// Parameters:
//   - bits: the number of bits of each channel.
//   - side: the energy of the side channel divided by the energy of both.
//   - mean: the mean number of bits of a granule.
//   - limit: the largest number of bits for the granule.
func favorMid(bits *[2]int, side float32, mean, limit int) {
	factor := min(max(float32(float64(.33*(.5-float64(side)))/.5), 0), .5)
	move := int(float64(factor) * .5 * float64(bits[0]+bits[1]))
	move = max(min(move, maxChannelBits-bits[0]), 0)
	if bits[1] >= 125 {
		if bits[1]-move > 125 {
			if bits[0] < mean {
				bits[0] += move
			}
			bits[1] -= move
		} else {
			bits[0] += bits[1] - 125
			bits[1] = 125
		}
	}
	if sum := bits[0] + bits[1]; sum > limit {
		bits[0] = limit * bits[0] / sum
		bits[1] = limit * bits[1] / sum
	}
}

// longScales returns the number of scale factors for a long block.
//
// Parameters:
//   - rate: the sample rate.
func longScales(rate int) int {
	if rate <= 8000 {
		return 17
	}
	return longBands - 1
}

// shortScales returns the number of scale factors for each part of a short block.
//
// Parameters:
//   - rate: the sample rate.
func shortScales(rate int) int {
	if rate <= 8000 {
		return 9
	}
	return shortBands - 1
}
