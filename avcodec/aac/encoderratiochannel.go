// Channels in the search with the noise ratio of the AAC encoder
// Copyright (c) 2026 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/aaccoder_nmr.h in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// candidates is the number of scale factors that the search can test for a band.
const candidates = 96

// bandLevels contains the values of a band from the psychoacoustic model.
type bandLevels struct {
	energy    float32
	spread    float32 // Refer to [audibility].
	mask      float32 // The largest energy of noise that a person cannot hear.
	isTapered bool    // True if the threshold is much larger than the mask, because the frequency is high.
}

// ratioBand contains the parameters of a band during the search.
type ratioBand struct {
	bandLevels
	index, band int     // The index in a [bandTable], and the band.
	window      int     // The first window of the group.
	threshold   float32 // The energy of noise that the search tries to get.
	gain        float32 // The decoder increases the noise by this factor.
	largest     float32 // The largest coefficient to the power of 3/4.
	lowest      int     // The lowest scale factor for the largest coefficient.

	first, count int                 // The first scale factor and the number of candidates.
	chosen       int                 // The number of the best candidate.
	isNoise      bool                // True if noise replaces the band.
	ratios       [candidates]float32 // The ratio of the distortion to the threshold for each candidate.
	bits         [candidates]float32 // The number of bits for each candidate.
}

// ratioChannel contains the state of a channel during the search.
type ratioChannel struct {
	c          *codedChannel
	heard      *bandTable[audibility]
	memory     *ratioMemory
	channel    int
	thresholds bandTable[float32] // The values of ratioBand.threshold for all bands.
	bands      []ratioBand        // The bands with data. The capacity is maxBands.
	active     []int              // The numbers of the bands that the search uses.
}

// distortion returns the energy of the noise in a band.
func (b *ratioBand) distortion() float32 { return b.ratios[b.chosen] * b.threshold }

// scale returns the scale factor of a band.
//
// Parameters:
//   - step: the difference between two candidates.
func (b *ratioBand) scale(step int) int { return b.first + b.chosen*step }

// bits returns the number of bits of a channel, with the scale factors.
//
// Parameters:
//   - step: the difference between two candidates.
func (p *ratioChannel) bits(step int) int {
	total, previous := 0, 0
	for i, n := range p.active {
		b := &p.bands[n]
		scale := b.scale(step)
		total += int(b.bits[b.chosen])
		if i > 0 {
			total += int(scaleLengths[min(max(scale-previous+maxScaleStep, 0), 2*maxScaleStep)])
		}
		previous = scale
	}
	return total
}

// prepareChannel calculates the thresholds of a channel and tests some scale factors for each band. The result is false if all
// bands are empty.
//
// Parameters:
//   - p: the state for the search.
//   - c: the channel.
//   - channel: the number of the channel.
//   - isPair: true if the channel is one of a pair.
func (r *ratioCoder) prepareChannel(p *ratioChannel, c *codedChannel, channel int, isPair bool) bool {
	e := r.e
	p.c, p.heard, p.memory, p.channel = c, &e.model.channels[channel].result, &r.channels[channel], channel
	p.bands, p.active = p.bands[:0], p.active[:0]
	m := p.memory
	if m.windows != c.windows {
		m.windows = c.windows
		for i := range m.wasEmpty {
			m.wasEmpty[i] = true
		}
	}
	if c.isShort() {
		p.shapeThresholds()
	}
	hasData := false
	var found bandTable[bandLevels]
	for index, b := range c.each {
		if c.kinds[index] == bandIntensity || c.kinds[index] == bandIntensity2 {
			for i := range int(c.groups[c.window(index)]) {
				c.isEmpty[index+i*bandStride] = false
			}
			continue
		}
		if r.examineBand(p, &found[index], index, b, isPair) {
			hasData = true
		}
	}
	if !hasData {
		return false
	}
	p.limitTransition()

	var largest bandTable[float32]
	e.prepare(c, &largest)
	gains := p.shapingGains()
	for index, b := range c.each {
		if c.isEmpty[index] || !(largest[index] > 0) {
			continue
		}
		n := len(p.bands)
		p.bands = p.bands[:n+1]
		band := &p.bands[n]
		band.bandLevels, band.index, band.band, band.window = found[index], index, b, c.window(index)
		band.threshold, band.largest, band.gain = p.thresholds[index], largest[index], gains[index]
		band.lowest = lowestScaleFor(largest[index])
		band.first, band.isNoise = band.lowest, false
		if r.test(p, band, coarseStep, candidates); band.count == 0 {
			p.removeBand(band)
			p.bands = p.bands[:n]
			continue
		}
		p.active = append(p.active, n)
	}
	return len(p.bands) > 0
}

// removeBand makes a band empty in all windows of its group.
//
// Parameters:
//   - b: the band.
func (p *ratioChannel) removeBand(b *ratioBand) {
	for i := range int(p.c.groups[b.window]) {
		p.c.isEmpty[b.index+i*bandStride] = true
	}
}

// shapeThresholds changes the thresholds of short windows. A loud window hides noise only in the windows that follow it.
func (p *ratioChannel) shapeThresholds() {
	bands := p.c.bands
	for b := range bands {
		last, beforeLast := float32(math.MaxFloat32), float32(math.MaxFloat32)
		for w := range shortWindows {
			t := &p.heard[w*bandStride+b].threshold
			usual := *t
			*t = maximum(minimum(usual, minimum(last*2, beforeLast*4)), usual*0.1)
			beforeLast, last = last, usual
		}
	}
	for w := range shortWindows {
		window := p.heard[w*bandStride:][:bands]
		var thresholds, energies, count float32
		for i := range window {
			if a := &window[i]; a.energy > a.threshold && a.threshold > 0 {
				thresholds += a.threshold
				energies += a.energy
				count++
			}
		}
		if count == 0 {
			continue
		}
		// All bands get the same threshold. It is not more than -12 dB of the mean energy.
		const naturalLogOf10 = float32(math.Ln10)
		mean := minimum(thresholds/count, energies/count*libm.Exp32(-12*naturalLogOf10/10))
		for i := range window {
			if a := &window[i]; a.energy > a.threshold && a.threshold > 0 {
				a.threshold = minimum(mean, a.threshold*1e9)
			}
		}
	}
}

// examineBand calculates the threshold of a band and finds out if it is empty. The result is true if the band has data.
//
// Parameters:
//   - p: the channel.
//   - found: gets the parameters of the band.
//   - index, b: the index of the band in the tables, and the band.
//   - isPair: true if the channel is one of a pair.
func (r *ratioCoder) examineBand(p *ratioChannel, found *bandLevels, index, b int, isPair bool) bool {
	const (
		stickyFactor = 0.5  // A band with data needs less energy to stay in the stream. This prevents fast changes.
		groupFactor  = 0.25 // The same for a window in a group that has data in other windows.
		taper        = 0.08 // The increase of the threshold in dB for each square of 1 kHz.
		taperStart   = 8000 // The frequency in Hz where the increase starts.
	)
	e, c := r.e, p.c
	w := c.window(index)
	start, count := int(c.starts[b]), int(c.groups[w])
	isOutside := start >= e.bandwidth*2*(1024/c.windows)/e.sampleRate
	factor := float32(1)
	if !p.memory.wasEmpty[index] {
		factor = stickyFactor
	}
	if p.channel&1 != 0 && isPair && r.pairs[p.channel>>1&(maxPairs-1)].modes[index] == midSideStereo {
		// This is usually the side channel. A small side channel is important for the stereo image. If the first channel of the
		// pair has an odd number, FFmpeg uses the middle channel here.
		side := float32(0)
		for i := range count {
			side += p.heard[index+i*bandStride].energy
		}
		middle := e.model.channels[p.channel-1].result[index].energy * float32(count)
		factor *= 0.25 + float32(0.75*clip(side/maximum(middle, 1e-9)/0.3, 0, 1))
	}
	var threshold, energy float32
	spread, hasData := float32(2), false
	isCoded := func(i int, factor float32) bool {
		a := &p.heard[i]
		return !isOutside && a.energy > float32(a.threshold*factor) && a.threshold != 0
	}
	for i := index; i < index+count*bandStride; i += bandStride {
		a := &p.heard[i]
		energy += a.energy
		spread = minimum(spread, a.spread)
		if isCoded(i, factor) {
			threshold += a.threshold
			hasData = true
		} else {
			c.isEmpty[i] = true
		}
	}
	if hasData && count > 1 {
		// All windows of a group have the same scale factor. If a window with little energy is empty, a person can hear the gap.
		for i := index; i < index+count*bandStride; i += bandStride {
			if c.isEmpty[i] && isCoded(i, float32(factor*groupFactor)) {
				c.isEmpty[i] = false
				threshold += p.heard[i].threshold
			}
		}
	}
	p.memory.wasEmpty[index], c.isEmpty[index] = !hasData, !hasData
	found.mask, found.energy, found.spread = threshold, energy, spread
	if hasData && energy > 0 && threshold > 0 {
		energyPower, thresholdPower := float32(0.5), float32(0.18)
		scale := float32(0.5)
		if c.isShort() {
			scale = 4
			energyPower += float32((0.35 - energyPower) * r.pressure)
			thresholdPower += float32((0.3 - thresholdPower) * r.pressure)
		}
		threshold = libm.Exp32(float32(energyPower*libm.Log32(energy)) + float32(thresholdPower*libm.Log32(threshold)))
		frequency := float32(float32(start) * float32(float32(e.sampleRate)*scale) / 1024)
		distance := maximum(0, frequency-taperStart) / 1000
		if increase := taper * distance * distance; increase != 0 {
			threshold *= libm.Pow32(10, increase*0.1)
			found.isTapered = increase > 2
		}
	}
	p.thresholds[index] = threshold
	return hasData
}

// limitTransition limits the thresholds before a transient. The transient cannot hide the noise before it.
func (p *ratioChannel) limitTransition() {
	m, c := p.memory, p.c
	m.hasThresholds = m.hasThresholds && !c.isShort()
	if c.isShort() {
		return
	}
	for b := range min(c.bands, len(m.thresholds)) {
		t := &p.thresholds[b]
		if c.sequence == longStart && m.hasThresholds && *t > 0 && m.thresholds[b] > 0 {
			*t = minimum(*t, m.thresholds[b]*2)
		}
		m.thresholds[b] = *t
	}
	m.hasThresholds = true
}

// shapingGains returns the factor by which the filters of the decoder increase the noise in each band. It is not 1 only for
// short windows.
func (p *ratioChannel) shapingGains() (gains bandTable[float32]) {
	for i := range gains {
		gains[i] = 1
	}
	c := p.c
	if !c.isShort() || !c.shaper.isUsed {
		return gains
	}
	limit := c.bands
	if c.coded != 0 {
		limit = c.coded
	}
	limit = min(limit, c.shaped)
	for w := range shortWindows {
		bottom := c.bands
		for _, f := range c.shaper.filters[w][:c.shaper.counts[w]] {
			top := bottom
			bottom = max(0, top-f.bands)
			if f.order == 0 {
				continue
			}
			for b := min(bottom, limit); b < min(top, limit); b++ {
				rest := energy(c.coefficients[w*shortStride+int(c.starts[b]) : w*shortStride+int(c.starts[b+1])])
				gains[w*bandStride+b] = clip(p.heard[w*bandStride+b].energy/maximum(rest, 1e-12), 1, 64)
			}
		}
	}
	return gains
}

// test calculates the distortion and the number of bits of a band for some scale factors. It stops when all coefficients are
// zero.
//
// Parameters:
//   - p: the channel. The quantizer must have its coefficients.
//   - b: the band. Its first scale factor must have a value.
//   - step: the difference between two scale factors.
//   - limit: the largest number of scale factors.
func (r *ratioCoder) test(p *ratioChannel, b *ratioBand, step, limit int) {
	inverse := 1 / maximum(b.threshold, 1e-9)
	b.count = 0
	for scale := b.first; b.count < limit && scale <= maxScale; scale += step {
		kind := bookFor(b.largest, scale)
		if kind == bandZero {
			break
		}
		cost := r.e.groupCost(p.c, b.index, b.band, scale, kind)
		b.ratios[b.count] = (cost.total - float32(cost.bits)) * inverse
		if b.gain > 1 {
			b.ratios[b.count] *= b.gain
		}
		b.bits[b.count] = float32(cost.bits)
		b.count++
	}
}

// finish writes the result of the search to the channel.
//
// Parameters:
//   - p: the channel.
func (r *ratioCoder) finish(p *ratioChannel) {
	c := p.c
	var largest bandTable[float32]
	for i := range p.bands {
		b := &p.bands[i]
		largest[b.index] = b.largest
		if b.isNoise {
			c.kinds[b.index], c.isEmpty[b.index] = bandNoise, false
			c.noiseEnergy[b.index] = b.energy * minimum(1, b.spread*b.spread)
		} else {
			c.scales[b.index] = min(b.scale(1), maxScale)
		}
	}
	p.memory.counted = p.bits(1)

	var next nextBands
	next.find(c)
	previous := -1
	for index := range c.each {
		if c.kinds[index] >= bandNoise {
			continue // These bands have their own order of scale factors.
		}
		if c.isEmpty[index] {
			c.kinds[index] = bandZero
			continue
		}
		scale := &c.scales[index]
		if previous != -1 {
			*scale = min(max(*scale, previous-maxScaleStep), previous+maxScaleStep)
		}
		c.kinds[index] = bookFor(largest[index], *scale)
		if c.kinds[index] == bandZero {
			if next.canRemove(c, previous, index) {
				for i := range int(c.groups[c.window(index)]) {
					c.isEmpty[index+i*bandStride] = true
				}
				continue
			}
			c.kinds[index] = 1
		}
		if previous == -1 {
			c.scales[0] = *scale // This is the global gain.
		}
		previous = *scale
	}
	if previous == -1 {
		return
	}
	// Bands without data get the scale factor of the band before them.
	last := c.scales[0]
	for index := range c.each {
		switch {
		case c.kinds[index] >= bandNoise:
		case !c.isEmpty[index]:
			last = c.scales[index]
		case index > 0:
			c.scales[index] = last
		}
	}
}
