// LAME, psychoacoustic model
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 2001-2002 Naoki Shibata
// Copyright (c) 2000-2003 Takehiro Tominaga
// Copyright (c) 2000-2012 Robert Hegemann
// Copyright (c) 2000-2005 Gabriel Bouvigne
// Copyright (c) 2000-2005 Alexander Leidinger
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

// Ported to Go from libmp3lame/psymodel.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const transformOffset = 272 // The number of samples of the granule before that a long transform includes.

// channelMemory is the memory of the psychoacoustic model for one channel. The channels are left, right, mid and side.
type channelMemory struct {
	masking           // The result for the last granule. The encoder uses it for the current one.
	energy    float32 // The energy of the last granule.
	peaks     [9]float32
	attack    int                    // The attack in the last part of the granule before.
	near, far [maxPartitions]float32 // The masking energies of the last granule, and of the one before it.
	loudness  float32
}

// granuleAnalysis is the result of the psychoacoustic model for a granule.
type granuleAnalysis struct {
	masks     [4]masking
	entropies [4]float32
	energies  [4]float32
	loudness  float32 // The sum of the loudness of the left and right channels.
	blockType int
}

// psychoModel calculates the noise that is not audible. It is the module psymodel in LAME.
type psychoModel struct {
	*settings
	long, short       *partitions
	longMap, shortMap *bandMap
	mixedMap          *bandMap // The map from the long transform to the bands of short blocks.
	equal             *[longTransform / 2]float32
	inputs            int // The number of channels in the model: also mid and side for joint stereo.
	channels          [4]channelMemory
	blockType         int // The type of the next block, if it is not necessary to change it because of the block after it.
}

// newPsychoModel makes a model. It is psymodel_init in LAME.
//
// Parameters:
//   - s: the settings of the encoder.
func newPsychoModel(s *settings) *psychoModel {
	m := &psychoModel{settings: s, equal: newEqualLoudness(s), inputs: s.channels}
	m.long, m.longMap = newPartitions(s, false)
	m.short, m.shortMap = newPartitions(s, true)
	m.mixedMap = new(partitions).divide(s.sampleRate, longTransform, granuleSize/3, s.short[:])
	if s.joint() {
		m.inputs = 4
	}
	const unlimited = 1e20
	for i := range m.channels {
		c := &m.channels[i]
		for _, v := range []*bandValues{&c.energies, &c.thresholds} {
			for j := range v.long {
				v.long[j] = unlimited
			}
			for j := range v.short {
				v.short[j] = [3]float32{unlimited, unlimited, unlimited}
			}
		}
		for j := range c.near {
			c.near[j], c.far[j] = unlimited, unlimited
		}
		for j := range c.peaks {
			c.peaks[j] = 10
		}
	}
	return m
}

// attackFilter contains one half of a symmetric highpass filter, without its center.
var attackFilter = [10]float32{
	-8.65163e-18 * 2, -0.00851586 * 2, -6.74764e-18 * 2, 0.0209036 * 2, -3.36639e-17 * 2,
	-0.0438162 * 2, -1.54175e-17 * 2, 0.0931738 * 2, -5.52212e-17 * 2, -0.313819 * 2,
}

// highpass removes the low frequencies from a signal.
//
// Parameters:
//   - out: the function writes the result here.
//   - samples: the samples. There are 21 samples more than in the result.
var highpass = kernel.New(highpassPlain)

// highpassPlain is the plain version of [highpass].
//
// Parameters: refer to highpass.
func highpassPlain(out *[granuleSize]float32, samples *[granuleSize + 21]float32) {
	for i := range out {
		x := samples[i:][:22]
		even, odd := x[10], float32(0)
		for j := 0; j < len(attackFilter); j += 2 {
			even += float32(attackFilter[j] * (x[j] + x[21-j]))
			odd += float32(attackFilter[j+1] * (x[j+1] + x[20-j]))
		}
		out[i] = even + odd
	}
}

// attacks describes the attacks in a channel of a granule.
type attacks struct {
	// positions contains the third of the part that has the attack, or zero. The first element is for the end of the granule
	// before this one, and the others are for the three parts of a short block.
	positions [4]int
	factors   [3]float32 // The corrections of the thresholds for the parts.
}

// findAttacks looks for attacks in a channel. The result is true if the block must be short.
//
// Parameters:
//   - samples: the samples after the filter.
//   - threshold: the smallest ratio of the peaks for an attack.
func (c *channelMemory) findAttacks(samples *[granuleSize]float32, threshold float32) (a attacks, short bool) {
	var peaks, ratios [12]float32 // For a third of each part.
	var sums [4]float32
	for i := range 3 {
		peaks[i] = c.peaks[i+6]
		ratios[i] = peaks[i] / c.peaks[i+4]
		sums[0] += peaks[i]
	}
	for i := range c.peaks {
		peak := max(1, largestMagnitude.Best(samples[i*granuleSize/9:][:granuleSize/9]))
		c.peaks[i], peaks[i+3] = peak, peak
		sums[1+i/3] += peak
		if before := peaks[i+1]; peak > before {
			ratios[i+3] = peak / before
		} else if before > peak*10 {
			ratios[i+3] = before / (peak * 10)
		}
	}
	for i := range a.factors {
		p := peaks[3*i+3:][:3]
		sum := p[0] + p[1] + p[2]
		a.factors[i] = 1
		if p[2]*6 < sum {
			a.factors[i] = 0.5
			if p[1]*6 < sum {
				a.factors[i] = 0.25
			}
		}
	}
	at := &a.positions
	for i, ratio := range ratios {
		if at[i/3] == 0 && ratio > threshold {
			at[i/3] = i%3 + 1
		}
	}
	for i := 1; i < 4; i++ {
		// Ignore an attack if the level of the two parts is low and almost the same.
		if u, v := sums[i-1], sums[i]; max(u, v) < 40000 && u < 1.7*v && v < 1.7*u {
			if i == 1 && at[0] <= at[i] {
				at[0] = 0
			}
			at[i] = 0
		}
	}
	if at[0] <= c.attack {
		at[0] = 0
	}
	if c.attack != 3 && *at == [4]int{} {
		return a, false
	}
	for i := 1; i < 4; i++ {
		if at[i] != 0 && at[i-1] != 0 {
			at[i] = 0
		}
	}
	return a, true
}

// analyze calculates the masking of a granule. It is L3psycho_anal_vbr in LAME.
//
// Parameters:
//   - samples: the samples of each channel. The first one is the first sample of the long transform.
//   - quietLoudness: the field loudness of quietThreshold.
//   - maskFactor: refer to quantizer.
//   - out: the function writes the results for the granule before this one here.
func (m *psychoModel) analyze(samples *[2][]float32, quietLoudness, maskFactor float32, out *granuleAnalysis) {
	var filtered [2][granuleSize]float32
	for i := range m.settings.channels {
		highpass.Best(&filtered[i], (*[granuleSize + 21]float32)(samples[i][397:]))
	}
	var found [4]attacks
	var before [4][shortBands][3]float32 // The thresholds of the granule before this one.
	short := false
	for i := range m.inputs {
		c := &m.channels[i]
		out.masks[i], out.energies[i] = c.masking, c.energy
		before[i] = c.thresholds.short
		if i == 2 {
			for j, l := range &filtered[0] {
				r := filtered[1][j]
				filtered[0][j], filtered[1][j] = l+r, l-r
			}
		}
		var change bool
		found[i], change = c.findAttacks(&filtered[i&1], m.attack[i])
		short = short || change
	}

	quiet := m.quietFactor * quietLoudness
	m.analyzeLong(samples, quiet, maskFactor, short, out)
	if short {
		m.analyzeShort(samples, quiet, maskFactor)
	}
	for i := range m.inputs {
		c := &m.channels[i]
		for j := range c.thresholds.short {
			c.limitPreEcho(&c.thresholds.short[j], &before[i][j], &found[i])
		}
	}
	for i := range m.inputs {
		m.channels[i].attack = found[i].positions[2]
	}

	// Select the type of the block before this one. A long block next to a short one has a special window.
	next := blockNormal
	if short {
		next = blockShort
		switch m.blockType {
		case blockNormal:
			m.blockType = blockStart
		case blockStop:
			m.blockType = blockShort
		}
	} else if m.blockType == blockShort {
		next = blockStop
	}
	out.blockType, m.blockType = m.blockType, next
	for i := range m.inputs {
		out.entropies[i] = out.masks[i].entropy(out.blockType == blockShort, maskFactor)
	}
}

// partitionValues contains a number for each partition.
type partitionValues [maxPartitions]float32

// toMidSide changes the numbers of the left and right channels to mid and side.
//
// Parameters:
//   - left, right: the numbers.
func toMidSide(left, right []float32) {
	const factor = float32(math.Sqrt2 * 0.5)
	for i, l := range left {
		r := right[i]
		left[i], right[i] = (l+r)*factor, (l-r)*factor
	}
}

// measure calculates the energy and the loudness.
//
// Parameters:
//   - power: the energy of each frequency.
//   - equal: refer to newEqualLoudness.
func (c *channelMemory) measure(power *[longTransform/2 + 1]float32, equal *[longTransform / 2]float32) {
	const first = 11 // The energy does not include the lowest frequencies.
	energy, loudness := float32(0), float32(0)
	for i, w := range equal {
		loudness += float32(power[i] * w)
		if i >= first {
			energy += power[i]
		}
	}
	c.energy = energy + power[len(equal)]
	c.loudness = float32(float64(loudness) * (1. / (14752 * 14752) / (longTransform / 2)))
}

// analyzeLong calculates the masking with the long transform.
//
// Parameters:
//   - samples, maskFactor, out: refer to analyze.
//   - quiet: the factor for the threshold in quiet.
//   - short: true if the block must be short.
func (m *psychoModel) analyzeLong(samples *[2][]float32, quiet, maskFactor float32, short bool, out *granuleAnalysis) {
	var transforms [2][longTransform]float32
	var energy, threshold [4]partitionValues
	out.loudness = 0
	for i := range m.inputs {
		c, z := &m.channels[i], &transforms[i&1]
		if i < 2 {
			longHartley.transform(z[:], samples[i])
		} else if i == 2 {
			toMidSide(transforms[0][:], transforms[1][:])
		}
		var power [longTransform/2 + 1]float32
		energies(power[:], z[:])
		if i < 2 {
			out.loudness += c.loudness
		}
		c.measure(&power, m.equal)
		// The energies of the granules before this one limit the threshold, because the noise is also before an attack.
		limit := func(b int, masked float32) float32 {
			near, far := 2*c.near[b], 16*c.far[b]
			c.far[b], c.near[b] = c.near[b], masked
			switch {
			case m.blockType == blockShort:
				if near <= 0 {
					near = float32(float64(energy[i][b]) * 0.3)
				}
			case near <= 0:
				near = masked
			}
			if m.blockType == blockNormal && far > 0 {
				near = min(near, far)
			}
			return min(masked, near)
		}
		m.long.mask(power[:], &energy[i], &threshold[i], maskFactor, limit)
	}
	if m.inputs == 4 && !short {
		m.long.maskMidSide(&energy, &threshold, quiet, m.msFactor)
	}
	for i := range m.inputs {
		c := &m.channels[i]
		m.longMap.combine(&energy[i], c.energies.long[:])
		m.longMap.combine(&threshold[i], c.thresholds.long[:])
		var e, t [shortBands]float32
		m.mixedMap.combine(&energy[i], e[:])
		m.mixedMap.combine(&threshold[i], t[:])
		for j := range e {
			v := t[j] * (1. / 64)
			c.energies.short[j], c.thresholds.short[j] = [3]float32{e[j], e[j], e[j]}, [3]float32{v, v, v}
		}
	}
}

// analyzeShort calculates the masking with the short transforms.
//
// Parameters: refer to analyzeLong.
func (m *psychoModel) analyzeShort(samples *[2][]float32, quiet, maskFactor float32) {
	for part := range 3 {
		var transforms [2][shortTransform]float32
		var energy, threshold [4]partitionValues
		for i := range m.inputs {
			z := &transforms[i&1]
			if i < 2 {
				shortHartley.transform(z[:], samples[i][granuleSize/3*(part+1):])
			} else if i == 2 {
				toMidSide(transforms[0][:], transforms[1][:])
			}
			var power [shortTransform/2 + 1]float32
			energies(power[:], z[:])
			m.short.mask(power[:], &energy[i], &threshold[i], maskFactor, nil)
		}
		if m.inputs == 4 {
			m.short.maskMidSide(&energy, &threshold, quiet, m.msFactor)
		}
		for i := range m.inputs {
			c := &m.channels[i]
			var e, t [shortBands]float32
			m.shortMap.combine(&energy[i], e[:])
			m.shortMap.combine(&threshold[i], t[:])
			for j := range e {
				c.energies.short[j][part], c.thresholds.short[j][part] = e[j], t[j]
			}
		}
	}
}

// interpolate returns y * (x/y)^r.
//
// Parameters:
//   - x, y: the numbers.
//   - r: the exponent from 0 to 1.
func interpolate(x, y, r float32) float32 {
	if y > 0 {
		return libm.Pow32(x/y, r) * y
	}
	return 0
}

// limitPreEcho decreases the thresholds of a band before an attack.
//
// Parameters:
//   - thresholds: the thresholds of the three parts. The function changes them.
//   - before: the thresholds of the last granule.
//   - a: the attacks.
func (c *channelMemory) limitPreEcho(thresholds, before *[3]float32, a *attacks) {
	const weak, strong = float32(0.6 * float64(float32(0.6))), float32(0.3 * float64(float32(0.6)))
	history := [5]float32{before[1], before[2]} // The last thresholds, and then the new ones.
	for i, v := range thresholds {
		v = float32(float64(v) * 0.8)
		last := history[i+1]
		limit := v
		if a.positions[i] >= 2 || a.positions[i+1] == 1 {
			limit = min(limit, interpolate(last, v, weak))
		}
		position := c.attack
		if i > 0 {
			position = a.positions[i-1]
		}
		if a.positions[i] == 1 {
			limit = min(limit, interpolate(last, limit, strong))
		} else if position == 3 {
			limit = min(limit, interpolate(history[i], limit, strong))
		}
		history[i+2] = limit * a.factors[i]
		thresholds[i] = history[i+2]
	}
}

// combine adds the numbers of the partitions for each scale factor band. It is convert_partition2scalefac in LAME.
//
// Parameters:
//   - values: the numbers of the partitions.
//   - out: the function writes the numbers of the bands here.
func (m *bandMap) combine(values *partitionValues, out []float32) {
	sum := float32(0)
	b := 0
	for i := range out {
		end := m.ends[i]
		for ; b < min(end, m.partitions); b++ {
			sum += values[b]
		}
		if b >= m.partitions {
			out[i] = sum
			clear(out[i+1:])
			return
		}
		w := m.weights[i]
		out[i] = sum + float32(w*values[b])
		sum = float32((1 - w) * values[b])
		b++
	}
}

// These tables are for the tonality of a partition, from noise to a tone.
var (
	tonalFactors = [9]float32{1.0, 0.79433, 0.63096, 0.63096, 0.63096, 0.63096, 0.63096, 0.25119, 0.11749}
	tonalWidths  = [9]int{2, 2, 2, 1, 1, 1, 0, 0, -1}
)

// tonality returns the tonality of each partition. It is calc_mask_index_l in LAME.
//
// Parameters:
//   - largest: the largest energy in each partition.
//   - mean: the mean energy in each partition.
func (p *partitions) tonality(largest, mean *partitionValues) (t [maxPartitions]uint8) {
	for i := range p.count {
		first, last := max(i-1, 0), min(i+1, p.count-1)
		sum, peak, lines := mean[first], largest[first], p.lines[first]
		for j := first + 1; j <= last; j++ {
			sum += mean[j]
			peak = max(peak, largest[j])
			lines += p.lines[j]
		}
		if sum > 0 {
			x := 20 * (float32(peak*float32(last-first+1)) - sum) / (sum * float32(lines-1))
			t[i] = uint8(min(int(x), len(tonalFactors)-1))
		}
	}
	return t
}

// mask calculates the energies and the thresholds of the partitions. It is vbrpsy_compute_masking_l in LAME.
//
// Parameters:
//   - power: the energy of each frequency.
//   - energy, threshold: the function writes the results here.
//   - maskFactor: refer to quantizer.
//   - limit: this function limits the masked energy of a partition, or nil. Its parameters are the partition and the energy.
func (p *partitions) mask(power []float32, energy, threshold *partitionValues, maskFactor float32, limit func(int, float32) float32) {
	var largest, mean partitionValues
	at := 0
	for i := range p.count {
		sum, peak := float32(0), float32(0)
		for _, v := range power[at:][:p.lines[i]] {
			sum += v
			peak = max(peak, v)
		}
		at += p.lines[i]
		energy[i], largest[i], mean[i] = sum, peak, sum*p.inverse[i]
	}
	tones := p.tonality(&largest, &mean)
	var weighted partitionValues
	for i := range p.count {
		weighted[i] = tonalFactors[tones[i]]
	}

	spread := p.spread
	for i := range p.count {
		first, last := p.first[i], p.last[i]
		width := tonalWidths[tones[i]]
		masked, tone := float32(float32(spread[0]*energy[first])*weighted[first]), int(tones[first])
		for j := first + 1; j <= last; j++ {
			v := float32(float32(spread[j-first]*energy[j]) * weighted[j])
			masked = addMasking(masked, v, max(j-i, i-j) <= width)
			tone += int(tones[j])
		}
		count := last - first + 1
		spread = spread[count:]
		tone = (1 + 2*tone) / (2 * count)
		factor := tonalFactors[tone] * 0.5
		masked *= factor
		result := masked
		if limit != nil {
			result = limit(i, masked)
		}
		result = min(result, float32(largest[i]*p.tonal[i])*factor)
		if slope := p.slope[i] * maskFactor; slope > 1 {
			result = min(result*slope, energy[i])
		} else {
			result = min(result, energy[i]) * slope
		}
		threshold[i] = result
	}
}

// addFactors contains the factors for the sum of the masking of two tones that are near each other.
var addFactors = [10]float32{
	1.33352 * 1.33352, 1.35879 * 1.35879, 1.38454 * 1.38454, 1.39497 * 1.39497, 1.40548 * 1.40548,
	1.3537 * 1.3537, 1.30382 * 1.30382, 1.22321 * 1.22321, 1.14758 * 1.14758, 1,
}

// addMasking returns the masking of two energies. It is vbrpsy_mask_add in LAME.
//
// Parameters:
//   - a, b: the energies.
//   - near: true if the partitions are near each other.
func addMasking(a, b float32, near bool) float32 {
	high, low := a, b
	if b > a {
		high, low = b, a
	}
	if low <= 0 {
		return high
	}
	ratio := high / low
	switch {
	case near && ratio < 3.6517412725483771:
		return (a + b) * addFactors[int(float64(fastLog2(ratio))*(decibels*16))]
	case near || ratio < 31.622776601683793:
		return a + b
	}
	return high
}

// maskMidSide changes the thresholds of the mid and side channels. It is vbrpsy_compute_MS_thresholds in LAME.
//
// Parameters:
//   - energy, threshold: the energies and the thresholds of the four channels.
//   - quiet: the factor for the threshold in quiet.
//   - factor: the limit for the sum of the two thresholds.
func (p *partitions) maskMidSide(energy, threshold *[4]partitionValues, quiet, factor float32) {
	factor *= 2
	for i := range p.count {
		left, right := threshold[0][i], threshold[1][i]
		midEnergy, sideEnergy := energy[2][i], energy[3][i]
		mid, side := threshold[2][i], threshold[3][i]
		if left <= 1.58*right && right <= 1.58*left {
			mid, side = max(mid, min(side, p.demask[i]*sideEnergy)), max(side, min(mid, p.demask[i]*midEnergy))
		}
		least := p.quiet[i] * quiet
		limit := float32(min(max(left, least), max(right, least)) * factor)
		m, s := max(mid, least), max(side, least)
		if sum := m + s; sum > 0 && limit < sum {
			f := limit / sum
			m *= f
			s *= f
		}
		threshold[2][i], threshold[3][i] = min(m, mid, midEnergy), min(s, side, sideEnergy)
	}
}

// These factors give the number of bits for the ratio of the energy and the threshold of a band.
var (
	longEntropies = [longBands - 1]float32{
		6.8, 5.8, 5.8, 6.4, 6.5, 9.9, 12.1, 14.4, 15, 18.9, 21.6, 26.9, 34.2, 40.2, 46.8, 56.5, 60.7, 73.9, 85.7, 93.4, 126.1,
	}
	shortEntropies = [shortBands - 1]float32{11.8, 13.6, 17.2, 32, 46.5, 51.3, 57.5, 67.1, 71.5, 84.6, 97.6, 130}
)

// entropy calculates the perceptual entropy: an estimate of the number of bits. It is pecalc_l and pecalc_s in LAME.
//
// Parameters:
//   - short: true for a short block.
//   - maskFactor: refer to quantizer.
func (m *masking) entropy(short bool, maskFactor float32) float32 {
	sum := float32(1124.23) / 4
	add := func(energy, threshold, factor float32) {
		if threshold <= 0 {
			return
		}
		if x := float32(threshold * maskFactor); energy > x*1e10 {
			sum = float32(float64(sum) + float64(float64(factor)*(10*math.Ln10)))
		} else if energy > x {
			sum = float32(float64(sum) + float64(float64(factor)*float64(float64(fastLog2(energy/x))*decibels)))
		}
	}
	if !short {
		for i, factor := range longEntropies {
			add(m.energies.long[i], m.thresholds.long[i], factor)
		}
		return sum
	}
	sum = float32(1236.28) / 4
	for i, factor := range shortEntropies {
		for j := range 3 {
			add(m.energies.short[i][j], m.thresholds.short[i][j], factor)
		}
	}
	return sum
}

// adapt changes the threshold in quiet for the loudness of a frame. It is adjust_ATH in LAME.
//
// Parameters:
//   - loudness: the loudness of the frame.
func (q *quietThreshold) adapt(loudness float32) {
	if loudness > 0.03125 {
		if q.loudness >= 1 {
			q.loudness = 1
		} else {
			q.loudness = max(q.loudness, q.limit)
		}
		q.limit = 1
		return
	}
	limit := float32(float64(31.98*float64(loudness)) + 0.000625)
	switch {
	case q.loudness >= limit:
		q.loudness = max(float32(float64(q.loudness)*(float64(float64(limit)*0.075)+0.925)), limit)
	case q.limit >= limit:
		q.loudness = limit
	default:
		q.loudness = max(q.loudness, q.limit)
	}
	q.limit = limit
}
