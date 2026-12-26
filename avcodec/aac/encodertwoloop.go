// Search for scale factors with two loops in the AAC encoder
// Copyright (C) 2008-2009 Konstantin Shishkov
// Copyright (C) 2015 Rostislav Pehlivanov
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

// Ported to Go from libavcodec/aaccoder_twoloop.h and libavcodec/aacenc_utils.h in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	// maxLoopBits is the largest number of bits for a channel. With more bits, the search possibly does not end.
	maxLoopBits = 5800

	// largestFirstScale is the largest value for the first scale factor of the channel.
	largestFirstScale = 219
)

// loopSearch finds the scale factors with two loops. The inner loop changes all scale factors until the channel has the correct
// size. The outer loop changes the bands that have too much or too little distortion. The method comes from ISO/IEC 13818-7.
type loopSearch struct {
	*encoder
	c *codedChannel

	cutoff     int // The first coefficient that is not in the stream.
	noiseStart int // The first coefficient that noise can replace.

	target, least, most int // The correct number of bits and the limits for it.
	used                int // The number of bits that the channel has now.
	attempt, attempts   int // The number of the current attempt and the largest number of attempts.

	limits, tightLimits bandTable[float32] // The largest distortions. The tight limits show when to stop.
	counts              bandTable[int]     // The number of windows with sounds that a person can hear.
	energies, quantized bandTable[float32] // The energies before and after the quantization.
	distortions         bandTable[float32]
	largest             bandTable[float32] // The largest coefficient of each band to the power of 3/4.
	lowest, highest     bandTable[int]     // The limits of the scale factors.

	// Noise can replace bands that have a small ratio between the energy and the spread threshold.
	ratios                      bandTable[float32]
	smallestRatio, biggestRatio float32
}

// searchTwoLoops selects the scale factors and the codebooks of a channel with two loops.
//
// Parameters:
//   - c: the channel.
//   - channel: the number of the channel.
//   - isPair: true if the channel is one of a pair.
func (e *encoder) searchTwoLoops(c *codedChannel, channel int, isPair bool) {
	length := 1024 / c.windows
	s := loopSearch{
		encoder: e, c: c, attempts: 30,
		cutoff:     e.bandwidth * 2 * length / e.sampleRate,
		noiseStart: lowestNoise * 2 * length / e.sampleRate,
	}
	s.setSize(isPair)
	hasData := s.findLimits(channel)
	s.setFirstScales()
	if !hasData {
		return
	}
	e.prepare(c, &s.largest)
	for index := range c.each {
		s.lowest[index] = 0
		if v := s.largest[index]; v > 0 {
			low := lowestScaleFor(v)
			for i := range int(c.groups[c.window(index)]) {
				s.lowest[index+i*bandStride] = low
			}
		}
	}
	for i := range s.highest {
		s.highest[i] = maxScale
	}
	s.tuneLimits()

	for hasChanged := true; hasChanged && s.attempt < s.attempts; s.attempt++ {
		hasChanged = s.fit()
		if e.usesNoise && s.attempt > s.attempts/2 && s.used > s.least && s.dropBands() {
			s.measure()
			hasChanged = true
		}
		if s.refine() {
			hasChanged = true
		}
		if s.limitSteps() {
			hasChanged = true
		}
	}
	s.finish()
}

// setSize calculates the number of bits for the channel.
//
// Parameters:
//   - isPair: true if the channel is one of a pair.
func (s *loopSearch) setSize(isPair bool) {
	e := s.encoder
	divisor := float64(e.channels)
	if e.hasQuality {
		divisor = 2
	}
	s.target = int(float64(e.bitRate) * 1024 / float64(e.sampleRate) / divisor * float64(e.lambda/neutralLambda))
	if e.model.allocation >= 0 {
		// The model permits the use of the reservoir.
		s.target = truncate(float32(e.model.allocation) * (e.lambda / e.usualQuality()))
	}
	if e.hasQuality {
		if e.midSide != 0 && isPair {
			s.target *= 2
		}
		// With a constant quality, only the distortion is important. These limits prevent very large and small frames.
		s.most, s.least = maxLoopBits, s.target/16
		s.attempts *= 2
	} else {
		// The size must be near the target, but the control of the bit rate needs some freedom to prevent sudden changes.
		s.most, s.least = s.target+s.target/8, s.target-s.target/8
	}
	s.target, s.most, s.least = min(s.target, maxLoopBits), min(s.most, maxLoopBits), min(s.least, maxLoopBits)
}

// findLimits finds the empty bands and the largest distortions. The result is false if all bands are empty.
//
// Parameters:
//   - channel: the number of the channel.
func (s *loopSearch) findLimits(channel int) (hasData bool) {
	c, heard := s.c, &s.model.channels[channel].result
	// With a low quality, more bands become empty. This factor changes less than the other ones, because a band with little
	// energy is not always inaudible.
	factor := float32(1)
	if s.lambda > neutralLambda {
		factor = clip(libm.Pow32(neutralLambda/s.lambda, 0.25), 0.0625, 1)
	}
	s.smallestRatio, s.biggestRatio = -1, -1
	for index, b := range c.each {
		isBelow, count := false, 0
		var limit, energy, spread float32
		for i := index; i < index+int(c.groups[c.window(index)])*bandStride; i += bandStride {
			a := &heard[i]
			isEmpty := a.energy <= float32(a.threshold*factor) || a.threshold == 0
			if isEmpty || int(c.starts[b]) >= s.cutoff {
				c.isEmpty[i] = true
			} else {
				isBelow = true
			}
			if !isEmpty {
				limit += a.threshold
				energy += a.energy
				spread += a.spread
				count++
			}
		}
		if !isBelow {
			limit, energy, spread, count = 0, 0, 0, 0
		}
		s.limits[index], s.energies[index], s.counts[index] = limit, energy, count
		c.isEmpty[index] = count == 0
		hasData = hasData || count != 0
		if count == 0 || !c.allowsNoise[index] {
			continue
		}
		ratio := float32(energy*float32(count)) / float32(limit*spread)
		s.ratios[index] = ratio
		if s.smallestRatio < 0 {
			s.smallestRatio, s.biggestRatio = ratio, ratio
		} else {
			s.smallestRatio, s.biggestRatio = minimum(s.smallestRatio, ratio), maximum(s.biggestRatio, ratio)
		}
	}
	return hasData
}

// setFirstScales calculates the scale factors that the search starts with.
func (s *loopSearch) setFirstScales() {
	c := s.c
	offset := float64(0)
	if s.hasQuality {
		offset = float64(c.windows - 1)
	}
	lowest := math.MaxInt
	for index, b := range c.each {
		if c.isEmpty[index] {
			c.scales[index] = neutralScale
			continue
		}
		// The correct factor is 2, but the low frequencies are sensitive to distortion. Thus, the factor is smaller.
		ratio := maximum(0.00125, s.limits[index]) / float32(c.width(b))
		c.scales[index] = min(max(int(neutralScale+float64(1.75*float64(libm.Log232(ratio)))+offset), lowestScale), maxScale)
		lowest = min(lowest, c.scales[index])
	}
	lowest = min(max(lowest, unitScale), largestFirstScale)
	for index := range c.each {
		if !c.isEmpty[index] {
			c.scales[index] = min(max(c.scales[index], lowest), lowest+maxScaleStep-1)
		}
	}
}

// tuneLimits changes the limits of the distortion. Bands that are similar to noise get larger limits than bands with tones.
func (s *loopSearch) tuneLimits() {
	c := s.c
	// The search continues until the distortion is not larger than this factor permits. A small factor improves difficult sounds,
	// but it also takes bits from quiet sounds.
	quality := root(clip(2*neutralLambda/s.lambda, 0.0625, 16))
	s.tightLimits = s.limits
	for index, b := range c.each {
		w := c.window(index)
		// FFmpeg reads the counts of the first group, and the width of the band with the number of the window.
		count := s.counts[b]
		if count == 0 {
			continue
		}
		windows := int(c.groups[w])
		start := w*shortStride + int(c.starts[b])
		band, width := c.coefficients[start:], c.width(b)
		part := float32(count * c.width(w))
		weight := float32(1)
		if c.isShort() {
			weight = 8 / float32(windows) // The model already gives more bits to transients.
		}
		factor := func(slope float32) float32 {
			v := formOf(band, windows, width, s.limits[index]/part, slope) * weight
			if !s.hasQuality {
				v = root(v) // The control of the bit rate needs smaller differences between the bands.
			}
			return maximum(0.015625, minimum(1, v))
		}
		high := clip(float32(start)/(float32(s.cutoff)*0.75), 1, 2)
		s.limits[index] *= clip(quality*factor(1.5*float32(high*high)), 0.03125, 1) * float32(windows)
		s.tightLimits[index] *= clip(quality*factor(2)*float32(windows), 0.5, 1)
	}
}

// formOf returns a small number if the energy of a band is in a few coefficients, and a larger number for noise.
//
// Parameters:
//   - band: the coefficients. They start at the band in the first window.
//   - windows: the number of windows.
//   - width: the number of coefficients in the band.
//   - threshold: the square of a coefficient that is not almost zero.
//   - slope: the exponent for the weight of the smaller coefficients.
func formOf(band []float32, windows, width int, threshold, slope float32) float32 {
	perCoefficient, perOther := 1/float32(width), 1/float32(width-1)
	form, weight := float32(0), float32(0)
	for w := range windows {
		window := band[w*shortStride:][:width]
		var sum, squares, variance, largest, lines float32
		for _, v := range window {
			size := absolute(v)
			largest = maximum(largest, size)
			sum += size
			size = float32(size * size)
			squares += size
			// A small coefficient still adds to the energy of the band. Thus, it is a part of a line.
			switch ratio := size / threshold; {
			case size >= threshold:
				lines++
			case slope == 2:
				lines += float32(ratio * ratio)
			default:
				lines += libm.Exp32(libm.Log32(ratio) * slope)
			}
		}
		if !(squares > threshold) {
			continue
		}
		mean := float32(sum * perCoefficient)
		for _, v := range window {
			difference := absolute(v) - mean
			variance += float32(difference * difference)
		}
		variance = root(variance * perOther)
		squares = float32(squares * perCoefficient)
		peak := mean / minimum(mean+float32(4*variance), largest)
		form += squares * root(peak) / maximum(0.5, lines)
		weight += squares
	}
	if weight > 0 {
		return form / weight
	}
	return 1
}

// measure calculates the distortion of all bands and the number of bits.
func (s *loopSearch) measure() {
	c, previous := s.c, -1
	s.used = 0
	for index, b := range c.each {
		scale := c.scales[index]
		if c.isEmpty[index] || scale >= highestScale {
			if c.allowsNoise[index] {
				// These are the approximate bits for the noise.
				if b == 0 || !c.isEmpty[index-1] || !c.allowsNoise[index-1] {
					s.used += 9
				} else {
					s.used += 5
				}
			}
			continue
		}
		s.used += s.test(index, b, scale, bookFor(s.largest[index], scale))
		if previous != -1 {
			s.used += int(scaleLengths[min(max(scale-previous+maxScaleStep, 0), 2*maxScaleStep)])
		}
		previous = scale
	}
}

// test calculates the distortion of a band and returns the number of bits.
//
// Parameters:
//   - index, b: the index of the band in the tables, and the band.
//   - scale: the scale factor.
//   - kind: the codebook.
func (s *loopSearch) test(index, b, scale int, kind bandType) int {
	cost := s.groupCost(s.c, index, b, scale, kind)
	s.distortions[index], s.quantized[index] = cost.total-float32(cost.bits), cost.energy
	return cost.bits
}

// fit is the inner loop. It changes all scale factors by the same value until the channel has the correct size. The result is
// true if the channel has too few bits.
func (s *loopSearch) fit() (isSmall bool) {
	c := s.c
	step := 32
	if s.attempt > 0 {
		step = 1
	}
	isOld := false // True if the scale factors are different from the ones of the last measurement.
	for step != 0 {
		s.measure()
		hasChanged := false
		isOld = s.used > s.most || s.used < s.least
		// FFmpeg also changes the scale factors of the bands that are not in use. The search for noise reads some of them.
		for i, scale := range c.scales {
			if s.used > s.most && scale < largestFirstScale {
				highest := s.highest[i]
				if s.used > maxLoopBits {
					highest = maxScale
				}
				c.scales[i] = min(highest, scale+step)
			} else if s.used <= s.most && s.used < s.least && scale > neutralScale {
				c.scales[i] = max(s.lowest[i], neutralScale, scale-step)
			}
			hasChanged = hasChanged || c.scales[i] != scale
		}
		step >>= 1
		if step == 0 && s.used > s.most && c.scales[0] < highestScale-1 && hasChanged {
			step = 1
		}
	}
	isSmall = s.used < s.least
	if isOld {
		s.measure()
	}
	return isSmall
}

// dropBands removes some bands that noise can replace if other bands have too much distortion. The result is true if it removed
// a band.
func (s *loopSearch) dropBands() bool {
	c := s.c
	factor := 1 + float32(s.attempts-s.attempt)*16/float32(s.attempts)
	isBad := false
	count := 0
	smallest, biggest := s.biggestRatio, s.smallestRatio
	for index, b := range c.each {
		if c.isEmpty[index] {
			continue
		}
		isBad = isBad || c.scales[index] > neutralScale && s.distortions[index] > float32(s.limits[index]*factor)
		if int(c.starts[b]) >= s.noiseStart && c.allowsNoise[index] {
			smallest, biggest = minimum(smallest, s.ratios[index]), maximum(biggest, s.ratios[index])
			count++
		}
	}
	if !isBad {
		return false
	}
	// Only a small part of the bands can become noise. Too much noise hides the need for more bits from the control of the bit
	// rate. The search for noise can replace more bands later.
	limit := float32((biggest-smallest)*0.0125) + smallest
	limit = minimum(minimum(s.smallestRatio*8, limit),
		(float32(float32(s.most-s.used)*s.smallestRatio)+float32(float32(s.used-s.least)*s.biggestRatio))/
			float32(s.most-s.least+1))
	most := min(count, max(1, (count*s.attempt+s.attempts-1)/(2*s.attempts)))
	dropped := 0
	// First remove the bands with the most distortion, then all possible bands.
	lowest := neutralScale
	for range 2 {
		for b := c.bands - 1; b > 0 && dropped < most && int(c.starts[b]) >= s.noiseStart; b-- {
			for w := range c.spans {
				index := w*bandStride + b
				if c.isEmpty[index] || !c.allowsNoise[index] || !(s.ratios[index] <= limit) || c.scales[index] <= lowest {
					continue
				}
				kind, distortion := bookFor(s.largest[index], c.scales[index]), s.distortions[index]
				if distortion > float32(factor*s.limits[index]) || kind == bandZero ||
					kind == 1 && distortion > minimum(s.limits[index], s.tightLimits[index]) {
					c.isEmpty[index], c.kinds[index] = true, bandZero
					dropped++
				}
			}
		}
		factor, lowest = 1, unitScale
	}
	return dropped > 0
}

// refine is the main part of the outer loop. It changes the scale factors of the bands that have too much or too little
// distortion. The result is true if a scale factor changed.
func (s *loopSearch) refine() (hasChanged bool) {
	c := s.c
	// The search starts with large steps.
	depth := 10
	if s.attempt > s.attempts*2/3 {
		depth = 1
	} else if s.attempt > s.attempts/2 {
		depth = 3
	}
	tolerance := float32(s.attempt)/(float32(s.attempts)*0.25) + 1
	if s.used > s.target {
		tolerance *= minimum(2, float32(s.used)/float32(max(1, s.target)))
	}
	previous := -1
	for index, b := range c.each {
		if c.isEmpty[index] {
			continue
		}
		if previous < 0 {
			previous = c.scales[0]
		}
		old := c.scales[index]
		low, high := max(0, previous-maxScaleStep), min(largestFirstScale, previous+maxScaleStep)
		isHole := bookFor(s.largest[index], old) == bandZero
		if (isHole || s.distortions[index] > s.limits[index]) && old > max(low, s.lowest[index]) {
			s.lower(index, b, depth, low, tolerance)
		} else if s.used > s.least && old < min(high, s.highest[index]) &&
			s.distortions[index] < minimum(s.tightLimits[index], s.limits[index]) && s.keepsEnergy(index) {
			s.raise(index, b, depth, high)
		}
		c.scales[index] = min(max(c.scales[index], low), high)
		previous = c.scales[index]
		hasChanged = hasChanged || previous != old
		c.kinds[index] = bookFor(s.largest[index], previous)
	}
	return hasChanged
}

// keepsEnergy reports whether the energy of a band after the quantization is near the correct one.
//
// Parameters:
//   - index: the index of the band.
func (s *loopSearch) keepsEnergy(index int) bool {
	return absolute(s.quantized[index]-s.energies[index]) < s.tightLimits[index]
}

// lower makes the scale factor of a band smaller until the distortion is not too large. It makes more steps than
// [loopSearch.raise]. If not, the next attempt could remove all improvements.
//
// Parameters:
//   - index, b: the index of the band in the tables, and the band.
//   - depth: the number of steps.
//   - low: the smallest scale factor.
//   - tolerance: the factor for the limit of the distortion.
func (s *loopSearch) lower(index, b, depth, low int, tolerance float32) {
	c := s.c
	scale := &c.scales[index]
	for i := 0; i < depth+2 && *scale > low; i++ {
		isNextUsed := bookFor(s.largest[index], *scale-1) != bandZero
		kind := bookFor(s.largest[index], *scale)
		if kind == bandZero {
			s.highest[index] = min(*scale-1, s.highest[index])
		} else if i >= depth && s.distortions[index] < s.tightLimits[index] {
			break
		}
		if b == 0 && c.isShort() && s.distortions[index] >= s.tightLimits[index] {
			// The lowest band must agree with the model. If not, it causes distortion that is easy to hear.
			s.highest[index] = min(*scale, s.highest[index])
		}
		*scale--
		s.test(index, b, *scale, kind)
		if isNextUsed && (*scale < low ||
			s.distortions[index] < minimum(tolerance*s.limits[index], s.tightLimits[index]) && s.keepsEnergy(index)) {
			break
		}
	}
}

// raise makes the scale factor of a band larger while the distortion is not too large. Other bands can use the bits.
//
// Parameters:
//   - index, b: the index of the band in the tables, and the band.
//   - depth: the number of steps.
//   - high: the largest scale factor.
func (s *loopSearch) raise(index, b, depth, high int) {
	scale := &s.c.scales[index]
	for i := 0; i < depth && *scale < high; i++ {
		kind := bookFor(s.largest[index], *scale+1)
		if kind == bandZero {
			s.highest[index] = min(*scale, s.highest[index])
			break
		}
		cost := s.groupCost(s.c, index, b, *scale+1, kind)
		distortion := cost.total - float32(cost.bits)
		if !(distortion < minimum(s.tightLimits[index], s.limits[index])) {
			break
		}
		*scale++
		s.distortions[index], s.quantized[index] = distortion, cost.energy
	}
}

// limitSteps limits the differences between the scale factors. The result is true if a scale factor changed.
func (s *loopSearch) limitSteps() (hasChanged bool) {
	c, previous := s.c, -1
	for index := range c.each {
		if c.isEmpty[index] {
			continue
		}
		old := c.scales[index]
		if previous < 0 {
			previous = old
		}
		c.scales[index] = min(max(old, previous-maxScaleStep), previous+maxScaleStep)
		previous = c.scales[index]
		c.kinds[index] = bookFor(s.largest[index], previous)
		hasChanged = hasChanged || previous != old
	}
	return hasChanged
}

// finish selects the codebooks and removes the bands that have only zeros.
func (s *loopSearch) finish() {
	c, previous := s.c, -1
	var next nextBands
	next.find(c)
	for index := range c.each {
		if !c.isEmpty[index] {
			c.kinds[index] = bookFor(s.largest[index], c.scales[index])
			if c.kinds[index] == bandZero {
				if next.canRemove(c, previous, index) {
					c.isEmpty[index] = true
				} else {
					c.kinds[index] = 1
				}
			}
		} else {
			c.kinds[index] = bandZero
		}
		if c.isEmpty[index] {
			continue
		}
		if previous == -1 && c.isEmpty[0] {
			c.scales[0] = c.scales[index] // The first scale factor becomes the global gain.
		}
		previous = c.scales[index]
	}
}
