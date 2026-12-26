// Selection of stereo modes for the search with the noise ratio in the AAC encoder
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

// Ported to Go from libavcodec/aacenc.c in FFmpeg 9.1.

package aac

import (
	"math"
)

// These are the stereo modes of a band.
const (
	leftRightStereo uint8 = iota
	midSideStereo
	intensityStereo
)

// stereoMemory contains the values of a pair of channels that go from one frame to the next one.
type stereoMemory struct {
	modes bandTable[uint8] // The modes of the last frame.
	grids [2]stereoGrid    // The values for long and for short windows.
}

// stereoGrid contains the averages for the selection of the stereo modes.
type stereoGrid struct {
	isReady   bool
	modes     bandTable[uint8]
	middle    bandTable[float32] // The energy of the middle channel.
	side      bandTable[float32] // The energy of the side channel.
	imageLoss bandTable[float32] // The error of intensity stereo, or a negative number.
}

// average mixes a value into an average.
//
// Parameters:
//   - old: the average.
//   - value: the new value.
func average(old, value float32) float32 { return float32(0.75*old) + float32(0.25*value) }

// bandPair is a band of a group of windows in two channels.
type bandPair struct {
	el                  *codedElement
	heard               [2]*bandTable[audibility]
	index, start, width int     // The index in a [bandTable], the first coefficient, and the number of coefficients of a window.
	count               int     // The number of windows in the group.
	left, right         float32 // The energies.
	middle, side        float32
	product             float32    // The sum of the products of the two channels.
	thresholds          [2]float32 // The smallest thresholds of the windows.
}

// windows calls a function for each window of the group.
//
// Parameters:
//   - yield: gets the index of the band, and the coefficients of the two channels. It returns false to stop.
func (p *bandPair) windows(yield func(index int, channels [2][]float32) bool) {
	for i := range p.count {
		at := p.start + i*shortStride
		channels := [2][]float32{
			p.el.channels[0].coefficients[at:][:p.width], p.el.channels[1].coefficients[at:][:p.width],
		}
		if !yield(p.index+i*bandStride, channels) {
			return
		}
	}
}

// measure calculates the energies.
func (p *bandPair) measure() {
	p.thresholds = [2]float32{math.MaxFloat32, math.MaxFloat32}
	for index, channels := range p.windows {
		var left, right, middle, side, product float32
		r := channels[1]
		for i, l := range channels[0] {
			m := float32((l + r[i]) * 0.5)
			s := m - r[i]
			left += float32(l * l)
			right += float32(r[i] * r[i])
			middle += float32(m * m)
			side += float32(s * s)
			product += float32(l * r[i])
		}
		p.left += left
		p.right += right
		p.middle += middle
		p.side += side
		p.product += product
		for i := range p.thresholds {
			p.thresholds[i] = minimum(p.thresholds[i], p.heard[i][index].threshold)
		}
	}
}

// intensityMix contains the factors for intensity stereo.
type intensityMix struct {
	sign  float32 // It is -1 if the two channels have opposite signs.
	gain  float32 // The gain for the sum of the channels.
	right float32 // The ratio between the right channel and the left channel in the decoder.
}

// findMix calculates the factors for intensity stereo.
//
// The results are the factors, the largest ratio between the error and the threshold, and false if intensity stereo is not
// possible.
func (p *bandPair) findMix() (mix intensityMix, loss float32, isPossible bool) {
	mix.sign = 1
	if !(p.product >= 0) {
		mix.sign = -1
	}
	sum := p.left + p.right + float32(2*mix.sign*p.product)
	if sum <= smallestNumber {
		return mix, 0, false
	}
	mix.gain, mix.right = root(p.left/sum), root(p.right/p.left)
	var errors [2]float32
	for _, channels := range p.windows {
		r := channels[1]
		for i, l := range channels[0] {
			mixed := float32((l + float32(mix.sign*r[i])) * mix.gain)
			left, right := l-mixed, r[i]-float32(mix.sign*mix.right*mixed)
			errors[0] += float32(left * left)
			errors[1] += float32(right * right)
		}
	}
	for i := range errors {
		errors[i] /= maximum(p.thresholds[i]*float32(p.count), smallestNumber)
	}
	return mix, maximum(errors[0], errors[1]), true
}

// useIntensity changes a band to intensity stereo.
//
// Parameters:
//   - mix: the factors.
func (p *bandPair) useIntensity(mix intensityMix) {
	left, right := &p.el.channels[0], &p.el.channels[1]
	p.el.intensity[p.index] = true
	left.stereoGain[p.index], right.stereoGain[p.index] = mix.gain, p.left/p.right
	right.kinds[p.index] = bandIntensity
	if mix.sign < 0 {
		right.kinds[p.index] = bandIntensity2
	}
	for index, channels := range p.windows {
		energy, r := float32(0), channels[1]
		for i, l := range channels[0] {
			mixed := float32((l + float32(mix.sign*r[i])) * mix.gain)
			channels[0][i], r[i] = mixed, 0
			energy += float32(mixed * mixed)
		}
		// The mixed channel must also be correct for the right channel.
		a, b := &p.heard[0][index], &p.heard[1][index]
		a.threshold = minimum(a.threshold, b.threshold/maximum(mix.right*mix.right, 1e-9))
		a.energy, b.energy = energy, 0
	}
}

// useMidSide changes a band to mid/side stereo.
func (p *bandPair) useMidSide() {
	p.el.midSide[p.index] = true
	for index, channels := range p.windows {
		var middle, side float32
		r := channels[1]
		for i, l := range channels[0] {
			m := float32((l + r[i]) * 0.5)
			s := m - r[i]
			channels[0][i], r[i] = m, s
			middle += float32(m * m)
			side += float32(s * s)
		}
		a, b := &p.heard[0][index], &p.heard[1][index]
		a.threshold = minimum(a.threshold, b.threshold) * 0.5
		b.threshold = a.threshold
		a.energy, b.energy = middle, side
	}
}

// selectStereo selects the stereo mode of each band and changes the coefficients. It uses only the psychoacoustic model. Then, the
// search for the scale factors examines the coefficients that are in the stream.
//
// Parameters:
//   - el: the element.
//   - first: the number of its first channel.
func (r *ratioCoder) selectStereo(el *codedElement, first int) {
	const (
		lowestJoint = 0.2 // Below this fraction of bands, the two channels are independent.
	)
	e, c := r.e, &el.channels[0]
	number := first >> 1 & (maxPairs - 1)
	memory := &r.pairs[number]
	grid := &memory.grids[0]
	if c.isShort() {
		grid = &memory.grids[1]
	}
	if !grid.isReady {
		for i := range grid.imageLoss {
			grid.imageLoss[i] = -1
		}
		grid.isReady = true
	}
	// Use much intensity stereo only if the bit rate is too low for a long time.
	strain := r.pressure * clip((r.lowestLambda-40)/80, 0, 1)
	isIndependent := e.model.isIndependent[number]
	joint, count := 0, 0
	el.hasIntensity = false
	for index, b := range c.each {
		w := c.window(index)
		p := bandPair{
			el: el, heard: [2]*bandTable[audibility]{&e.model.channels[first].result, &e.model.channels[first+1].result},
			index: index, start: w*shortStride + int(c.starts[b]), width: c.width(b), count: int(c.groups[w]),
		}
		p.measure()
		middle, side := p.middle, p.side
		if grid.middle[index] > 0 {
			middle, side = average(grid.middle[index], middle), average(grid.side[index], side)
		}
		allowsNoise := &el.channels[1].allowsNoise[index]
		if c.allowsNoise[index] && *allowsNoise && side > float32(0.6*middle) {
			continue // Keep the two channels, because independent noise can replace the band.
		}
		c.allowsNoise[index], *allowsNoise = false, false
		grid.middle[index], grid.side[index] = middle, side

		frequency := float32(int(c.starts[b])) * e.lineWidth(c)
		mode, isJoint := r.selectMode(&p, grid, frequency, strain, isIndependent)
		if isJoint {
			joint++
		}
		count++
		grid.modes[index], memory.modes[index] = mode, mode
		el.hasIntensity = el.hasIntensity || mode == intensityStereo
	}
	if count == 0 {
		return
	}
	// The next frame uses this result. It includes the bands that could use a joint mode. If not, two independent channels would
	// stay independent.
	fraction, limit := &e.model.jointFraction[number], float32(lowestJoint)
	if part := float32(joint) / float32(count); *fraction > 0 {
		*fraction = float32(0.95**fraction) + float32(0.05*part)
	} else {
		*fraction = part
	}
	if isIndependent {
		limit *= 1.3
	}
	e.model.isIndependent[number] = *fraction < limit
}

// lineWidth returns the distance between two coefficients in Hz.
//
// Parameters:
//   - c: the channel.
func (e *encoder) lineWidth(c *codedChannel) float32 {
	return float32(e.sampleRate) / float32(1024/c.windows) / 2
}

// selectMode selects the stereo mode of a band and changes its coefficients.
//
// Parameters:
//   - p: the band.
//   - grid: the averages.
//   - frequency: the lowest frequency of the band in Hz.
//   - strain: 0 if the bit rate is sufficient, or 1 if it is much too low.
//   - isIndependent: true if the channels do not have much in common.
//
// The results are the mode, and true if a joint mode is possible.
func (r *ratioCoder) selectMode(p *bandPair, grid *stereoGrid, frequency, strain float32, isIndependent bool) (mode uint8, isJoint bool) {
	const (
		intensityStart = 6100 // The lowest frequency in Hz for intensity stereo.
		panningStart   = 8000 // Above this frequency, a person does not hear the small differences between two similar channels.
		largestLoss    = 8000 // The largest error of intensity stereo if the bit rate is much too low.
		panningLoss    = 50   // The largest error for similar channels.
	)
	e, last := r.e, grid.modes[p.index]
	// A band keeps its mode if the difference is small.
	sideLimit, stay, correlation := float32(0.5), float32(1), float32(0.85)
	switch last {
	case midSideStereo:
		sideLimit = 0.75
	case intensityStereo:
		stay = 2
		correlation *= 0.9
	}
	hasSound := p.left > smallestNumber && p.right > smallestNumber
	limit := largestLoss * strain * stay
	if !p.el.channels[0].isShort() && hasSound && frequency > panningStart &&
		absolute(p.product/root(p.left*p.right)) > correlation {
		limit = maximum(limit, panningLoss*stay)
	}

	// Mid/side stereo does not help if most of the sound is in one channel.
	isBalanced := minimum(p.left, p.right) > float32(0.25*maximum(p.left, p.right))
	allowsMidSide := e.midSide == 1 ||
		e.midSide != 0 && grid.side[p.index] < float32(sideLimit*grid.middle[p.index]) && isBalanced
	usesMidSide := allowsMidSide && !isIndependent

	usesIntensity := false
	var mix intensityMix
	if frequency > intensityStart && hasSound {
		var loss float32
		if mix, loss, usesIntensity = p.findMix(); usesIntensity {
			old := &grid.imageLoss[p.index]
			if *old < 0 {
				*old = loss
			} else {
				*old = average(*old, minimum(loss, 100*largestLoss))
			}
			usesIntensity = *old >= 0 && *old < limit
		}
	}
	isJoint = allowsMidSide || usesIntensity
	switch {
	case usesIntensity && e.usesIntensity:
		p.useIntensity(mix)
		return intensityStereo, isJoint
	case usesMidSide || usesIntensity && e.midSide != 0:
		p.useMidSide()
		return midSideStereo, isJoint
	}
	return leftRightStereo, isJoint
}
