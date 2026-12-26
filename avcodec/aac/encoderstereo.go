// Joint stereo of the AAC encoder
// Copyright (C) 2015 Rostislav Pehlivanov
// Copyright (C) 2008-2009 Konstantin Shishkov
// Copyright (C) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/aacenc_is.c, libavcodec/aaccoder.c and libavcodec/aacenc.c in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	// lowestIntensity is the lowest frequency in Hz for intensity stereo.
	lowestIntensity = 6100

	// smallestNumber prevents a division by zero.
	smallestNumber = 0x1p-126
)

// intensityTest is the result of a test of a band with intensity stereo.
type intensityTest struct {
	isBetter bool
	loss     float32 // The cost of intensity stereo minus the cost of the usual stereo.
	energy   float32 // The energy of the sum of the two channels.
	sign     float32 // 1, or -1 if the second channel has the opposite sign.
}

// testIntensity calculates the cost of a band with intensity stereo.
//
// Parameters:
//   - el: the element.
//   - channel: the number of the first channel.
//   - w, b: the first window of the group, and the band.
//   - energies: the energies of the two channels and of the sum.
//   - sign: 1 to add the second channel to the first one, or -1 to subtract it.
func (e *encoder) testIntensity(el *codedElement, channel, w, b int, energies [3]float32, sign float32) (t intensityTest) {
	if energies[2] <= 0 || energies[0] <= 0 {
		return t
	}
	left, right := &el.channels[0], &el.channels[1]
	index, width := w*bandStride+b, left.width(b)
	ratio := sign * powerOf34(energies[1]/energies[0])
	scale := max(1, left.scales[index]-4)
	carrierGain := math.Sqrt(float64(energies[0] / energies[2]))
	var usual, joint float32
	leftPowers, rightPowers, sumPowers := e.buffers[0][:width], e.buffers[1][:width], e.buffers[2][:width]
	for i := range int(left.groups[w]) {
		start := (w+i)*shortStride + int(left.starts[b])
		l, r, carrier := left.coefficients[start:][:width], right.coefficients[start:][:width], e.buffers[3][:width]
		for j := range carrier {
			carrier[j] = float32(float64(l[j]+float32(sign*r[j])) * carrierGain)
		}
		toPowers.Best(leftPowers, l)
		toPowers.Best(rightPowers, r)
		toPowers.Best(sumPowers, carrier)
		kind := bookFor(largestOf(sumPowers, 1, width), scale)
		thresholds := e.thresholds(channel, index+i*bandStride)
		lowest := minimum(thresholds[0], thresholds[1])
		usual += e.quantizer.cost(l, leftPowers, left.scales[index], left.kinds[index], e.lambda/thresholds[0]).total
		usual += e.quantizer.cost(r, rightPowers, right.scales[index], right.kinds[index], e.lambda/thresholds[1]).total
		joint += e.quantizer.cost(carrier, sumPowers, scale, kind, e.lambda/lowest).total
		distortion := float32(0)
		for j, v := range sumPowers {
			first, second := leftPowers[j]-v, rightPowers[j]-float32(v*ratio)
			distortion += float32(first * first)
			distortion += float32(second * second)
		}
		joint += float32(distortion * (e.lambda / lowest))
	}
	return intensityTest{joint <= usual, joint - usual, energies[2], sign}
}

// thresholds returns the thresholds of a band in the two channels of an element.
//
// Parameters:
//   - channel: the number of the first channel.
//   - index: the index of the band.
func (e *encoder) thresholds(channel, index int) [2]float32 {
	return [2]float32{
		e.model.channels[channel].result[index].threshold, e.model.channels[channel+1].result[index].threshold,
	}
}

// findIntensity selects the bands with intensity stereo.
//
// Parameters:
//   - el: the element.
//   - channel: the number of the first channel.
func (e *encoder) findIntensity(el *codedElement, channel int) {
	left, right := &el.channels[0], &el.channels[1]
	frequency := float32(e.sampleRate) / float32(1024/left.windows) / 2
	var next nextBands
	next.find(right)
	el.hasIntensity = false
	previousScale, previousKind, wasIntensity := -1, bandZero, false
	for index, b := range left.each {
		isCoded := func(c *codedChannel) bool { return c.kinds[index] != bandNoise && !c.isEmpty[index] }
		if float32(float32(left.starts[b])*frequency) > float32(lowestIntensity*float32(e.lambda/170)) &&
			isCoded(left) && isCoded(right) && next.canRemove(right, previousScale, index) {
			energies, difference := e.jointEnergies(el, left.window(index), b)
			negative := e.testIntensity(el, channel, left.window(index), b, [3]float32{energies[0], energies[1], difference}, -1)
			best := e.testIntensity(el, channel, left.window(index), b, energies, 1)
			if negative.isBetter && negative.loss < best.loss {
				best = negative
			}
			if best.isBetter {
				kinds := [2]bandType{bandIntensity, bandIntensity2}
				if best.sign < 0 {
					kinds[0], kinds[1] = kinds[1], kinds[0]
				}
				el.intensity[index] = true
				left.stereoGain[index] = float32(math.Sqrt(float64(energies[0] / best.energy)))
				right.stereoGain[index] = energies[0] / energies[1]
				// The flag for mid/side stereo changes the sign. The same codebook in all bands needs fewer bits.
				el.midSide[index] = wasIntensity && previousKind != kinds[0]
				right.kinds[index] = kinds[0]
				if el.midSide[index] {
					right.kinds[index] = kinds[1]
				}
				previousKind = right.kinds[index]
				el.hasIntensity = true
			}
		}
		if !right.isEmpty[index] && right.kinds[index] < bandReserved {
			previousScale = right.scales[index]
		}
		wasIntensity = el.intensity[index]
	}
}

// jointEnergies returns the energies of the two channels and of their sum, and the energy of their difference.
//
// Parameters:
//   - el: the element.
//   - w, b: the first window of the group, and the band.
func (e *encoder) jointEnergies(el *codedElement, w, b int) (energies [3]float32, difference float32) {
	left, right := &el.channels[0], &el.channels[1]
	for i := range int(left.groups[w]) {
		start, width := (w+i)*shortStride+int(left.starts[b]), left.width(b)
		r := right.coefficients[start:][:width]
		for j, l := range left.coefficients[start:][:width] {
			energies[0] += float32(l * l)
			energies[1] += float32(r[j] * r[j])
			sum, minus := l+r[j], l-r[j]
			energies[2] += float32(sum * sum)
			difference += float32(minus * minus)
		}
	}
	return energies, difference
}

// applyIntensity replaces the channels in the bands with intensity stereo.
//
// Parameters:
//   - el: the element.
func (el *codedElement) applyIntensity() {
	left, right := &el.channels[0], &el.channels[1]
	for index, b := range left.each {
		if !el.intensity[index] {
			continue
		}
		sign := float32(1)
		if (right.kinds[index] == bandIntensity2) != el.midSide[index] {
			sign = -1
		}
		gain, start, width := left.stereoGain[index], int(left.starts[b]), left.width(b)
		w := left.window(index)
		for i := range int(left.groups[w]) {
			l, r := left.coefficients[(w+i)*shortStride+start:][:width], right.coefficients[(w+i)*shortStride+start:][:width]
			for j := range l {
				l[j] = (l[j] + float32(sign*r[j])) * gain
				r[j] = 0
			}
		}
	}
}

// toMidSide converts the coefficients of two channels to their average and half of their difference.
//
// Parameters:
//   - middle, side: the output.
//   - left, right: the input. It can be the same memory as the output.
func toMidSide(middle, side, left, right []float32) {
	for i, l := range left {
		r := right[i]
		m := float32((l + r) * 0.5)
		middle[i], side[i] = m, m-r
	}
}

// findMidSide selects the bands with mid/side stereo.
//
// Parameters:
//   - el: the element.
//   - channel: the number of the first channel.
func (e *encoder) findMidSide(el *codedElement, channel int) {
	left, right := &el.channels[0], &el.channels[1]
	var next [2]nextBands
	next[0].find(left)
	next[1].find(right)
	previous := [2]int{left.scales[0], right.scales[0]}
	for index, b := range left.each {
		if !el.intensity[index] {
			el.midSide[index] = false
			if !left.isEmpty[index] && !right.isEmpty[index] {
				e.testMidSide(el, channel, index, b, &next, previous)
			}
		}
		if !left.isEmpty[index] && left.kinds[index] < bandReserved {
			previous[0] = left.scales[index]
		}
		if !right.isEmpty[index] && !el.intensity[index] && right.kinds[index] < bandReserved {
			previous[1] = right.scales[index]
		}
	}
}

// testMidSide uses mid/side stereo for a band if this has a lower cost.
//
// Parameters:
//   - el: the element.
//   - channel: the number of the first channel.
//   - index, b: the index of the band in the tables, and the band.
//   - next: the bands that follow each band in the two channels.
//   - previous: the scale factors of the previous band in the two channels.
func (e *encoder) testMidSide(el *codedElement, channel, index, b int, next *[2]nextBands, previous [2]int) {
	left, right := &el.channels[0], &el.channels[1]
	w, width := left.window(index), left.width(b)
	count := int(left.groups[w])
	start := w*shortStride + int(left.starts[b])
	buffers := e.buffers[:]
	mid, side, midPowers, sidePowers := buffers[:8], buffers[8:16], buffers[16:24], buffers[24:32]
	leftPowers, rightPowers := &buffers[32], &buffers[33]
	var largest [2]float32
	for i := range count {
		at := start + i*shortStride
		toMidSide(mid[i][:], side[i][:], left.coefficients[at:][:width], right.coefficients[at:][:width])
		toPowers.Best(midPowers[i][:width], mid[i][:width])
		toPowers.Best(sidePowers[i][:width], side[i][:width])
		for j := range width {
			largest[0] = maximum(largest[0], midPowers[i][j])
			largest[1] = maximum(largest[1], sidePowers[i][j])
		}
	}
	sideWeight := minimum(1, e.lambda/neutralLambda)
	mask := sideMask(float32(float32(b)*17)/float32(left.bands)) / 0.0045
	hasNoise := [2]bool{left.kinds[index] == bandNoise, right.kinds[index] == bandNoise}
	for boost := range 4 {
		lowest := min(left.scales[index], right.scales[index])
		scales := [2]int{
			min(max(lowest, 0), maxScale-(neutralScale-unitScale)), min(max(lowest-3*boost, 0), maxScale-(neutralScale-unitScale)),
		}
		if !hasNoise[0] && !hasNoise[1] && (!next[0].canReplace(left, previous[0], scales[0], index) ||
			!next[1].canReplace(right, previous[1], scales[1], index)) {
			continue
		}
		kinds := [2]bandType{max(1, bookFor(largest[0], scales[0])), max(1, bookFor(largest[1], scales[1]))}
		var usual, joint float32
		usualBits, jointBits := 0, 0
		for i := range count {
			at := start + i*shortStride
			l, r := left.coefficients[at:][:width], right.coefficients[at:][:width]
			toPowers.Best(leftPowers[:width], l)
			toPowers.Best(rightPowers[:width], r)
			thresholds := e.thresholds(channel, index+i*bandStride)
			lowest := minimum(thresholds[0], thresholds[1])
			q := &e.quantizer
			first := q.cost(l, leftPowers[:], left.scales[index], left.kinds[index], e.lambda/(thresholds[0]+smallestNumber))
			second := q.cost(r, rightPowers[:], right.scales[index], right.kinds[index], e.lambda/(thresholds[1]+smallestNumber))
			usual = usual + first.total + second.total
			usualBits += first.bits + second.bits
			usual -= float32(first.bits + second.bits)
			first = q.cost(mid[i][:width], midPowers[i][:], scales[0], kinds[0], e.lambda/(lowest+smallestNumber))
			second = q.cost(side[i][:width], sidePowers[i][:], scales[1], kinds[1],
				sideWeight/(float32(lowest*mask)+smallestNumber))
			joint = joint + first.total + second.total
			jointBits += first.bits + second.bits
			joint -= float32(first.bits + second.bits)
		}
		if joint <= usual && jointBits < usualBits {
			// A band with noise in one channel does not need the flag.
			el.midSide[index] = hasNoise[0] == hasNoise[1]
			if !hasNoise[0] && !hasNoise[1] {
				left.scales[index], right.scales[index] = scales[0], scales[1]
				left.kinds[index], right.kinds[index] = kinds[0], kinds[1]
			}
			return
		}
		if jointBits > usualBits {
			return
		}
	}
}

// sideMask returns the ratio of the noise that a person cannot hear in the side channel.
//
// Parameters:
//   - bark: the position of the band on the Bark scale.
func sideMask(bark float32) float32 {
	return 0.001 + 0.0035*(bark*bark*bark)/(15.5*15.5*15.5)
}

// applyMidSide converts the bands with mid/side stereo.
//
// Parameters:
//   - el: the element.
func (el *codedElement) applyMidSide() {
	left, right := &el.channels[0], &el.channels[1]
	for index, b := range left.each {
		if !el.midSide[index] || el.intensity[index] || left.kinds[index] >= bandNoise || right.kinds[index] >= bandNoise {
			continue
		}
		w := left.window(index)
		for i := range int(left.groups[w]) {
			at := (w+i)*shortStride + int(left.starts[b])
			l, r := left.coefficients[at:][:left.width(b)], right.coefficients[at:][:left.width(b)]
			toMidSide(l, r, l, r)
		}
	}
}

// setSpecialScales calculates the scale factors of the bands with noise and with intensity stereo.
func (c *codedChannel) setSpecialScales() {
	previousNoise, previousIntensity, hasNoise := 0, 0, false
	limit := func(v, previous int) int { return min(max(v, previous-maxScaleStep), previous+maxScaleStep) }
	for index := range c.each {
		if c.isEmpty[index] {
			continue
		}
		switch c.kinds[index] {
		case bandIntensity, bandIntensity2:
			scale := roundAway(float32(libm.Log232(c.stereoGain[index]) * 2))
			previousIntensity = limit(min(max(scale, -155), 100), previousIntensity)
			c.scales[index] = previousIntensity
		case bandNoise:
			scale := 3 + truncate(float32(math.Ceil(float64(libm.Log232(c.noiseEnergy[index])*2))))
			scale = min(max(scale, -100), 155)
			if !hasNoise {
				previousNoise, hasNoise = scale, true
			}
			previousNoise = limit(scale, previousNoise)
			c.scales[index] = previousNoise
		}
	}
}
