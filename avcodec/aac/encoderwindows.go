// Selection of the windows in the AAC encoder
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

// Ported to Go from libavcodec/aacpsy.c and libavcodec/psymodel.h in FFmpeg 9.1.

package aac

import (
	"math/bits"
	"slices"
)

const (
	// shortWindows is the number of short windows in a frame.
	shortWindows = 8

	// partsPerWindow is the number of parts of a short window for which the detector finds the peaks.
	partsPerWindow = 2

	// partCount and partSize describe the parts of a frame.
	partCount = shortWindows * partsPerWindow
	partSize  = 1024 / partCount

	// historyParts is the number of parts that the detector keeps.
	historyParts = 32

	// filterLength is the length of the filter that removes the low frequencies.
	filterLength = 21

	// steadyFrames is the number of frames with long windows after which the detector is more sensitive.
	steadyFrames = 12

	// sampleScale converts samples to the range that the thresholds use.
	sampleScale = 32768
)

// attacks contains, for the last window of the previous frame and for each window, the part in which an attack starts. It is 0
// if there is no attack.
type attacks [shortWindows + 1]int

// peaks contains the peaks of the parts from earlier frames and from the current frame.
type peaks [historyParts + partCount]float32

// roll moves the peaks of a frame to the history.
func (p *peaks) roll() { copy(p[:historyParts], p[partCount:]) }

// most returns the largest peak in a range of parts before a part. It is not less than 1.
//
// Parameters:
//   - part: the part.
//   - near, far: the distances to the first and the last part of the range.
func (p *peaks) most(part, near, far int) float32 {
	return maximum(1, slices.Max(p[part-far:part-near+1]))
}

// attackDetector finds sudden changes in the sound of a channel and selects the windows. It is similar to the method of LAME.
type attackDetector struct {
	threshold    float32
	nextSequence windowSequence
	nextGroups   uint8              // One bit for each window. The bit is 1 if the window continues a group.
	lastPeaks    [partCount]float32 // The peaks of the last frame without the low frequencies.
	levels       [shortWindows]float32
	high         peaks // The peaks without the low frequencies.
	full         peaks // The peaks with all frequencies.
	changes      peaks // The largest differences between two samples.
	fullLevel    float32
	highLevel    float32
	lastAttack   int
	hasNoAttack  bool // True if the last window of the previous frame had no attack.
	longFrames   int  // The number of frames with long windows since the last short windows.
}

// attackThreshold returns the threshold for the detector. The values come from LAME.
func (e *encoder) attackThreshold() float32 {
	if e.hasQuality || e.isQualityTarget() {
		return 4.2
	}
	rates := [...]int{8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160}
	thresholds := [...]float32{7.6, 7.6, 7.6, 7.6, 7.6, 7.6, 7.6, 7.4, 7, 6.6, 6.2, 6.2, 6.2}
	rate := e.bitRate / e.channels / 1000
	for i := 1; i < len(rates); i++ {
		if rates[i] > rate {
			if rates[i]-rate > rate-rates[i-1] {
				return thresholds[i-1]
			}
			return thresholds[i]
		}
	}
	return thresholds[len(thresholds)-1]
}

// reset prepares the detector for the first frame.
//
// Parameters:
//   - threshold: the smallest ratio between two peaks for an attack.
func (d *attackDetector) reset(threshold float32) {
	d.threshold = threshold
	for i := range d.lastPeaks {
		d.lastPeaks[i] = 10
	}
	for i := range historyParts {
		d.high[i], d.full[i], d.changes[i] = 10, 10, 10
	}
}

// removeLow removes the low frequencies from samples.
//
// Parameters:
//   - dst: the output.
//   - src: the samples. They start 10 samples before the first output sample.
func removeLow(dst *[1024]float32, src []float32) {
	const middle = (filterLength - 1) / 2
	filter := [middle]float32{
		-8.65163e-18 * 2, -0.00851586 * 2, -6.74764e-18 * 2, 0.0209036 * 2, -3.36639e-17 * 2, -0.0438162 * 2,
		-1.54175e-17 * 2, 0.0931738 * 2, -5.52212e-17 * 2, -0.313819 * 2,
	}
	for i := range dst {
		window := (*[filterLength + 1]float32)(src[i:])
		even, odd := window[middle], float32(0)
		for j := 0; j < middle; j += 2 {
			even += float32(filter[j] * (window[j] + window[filterLength-j]))
			odd += float32(filter[j+1] * (window[j+1] + window[filterLength-j-1]))
		}
		dst[i] = (even + odd) * sampleScale
	}
}

// peakOf returns the largest number without its sign.
//
// Parameters:
//   - v: the numbers.
//   - lowest: the smallest result.
func peakOf(v []float32, lowest float32) float32 {
	for _, x := range v {
		lowest = maximum(lowest, absolute(x))
	}
	return lowest
}

// detect finds the attacks in the next frame. The first result is true if short windows are necessary.
//
// Parameters:
//   - next: the samples of the next frame, or nil if there is no next frame.
//   - previous: the sequence of the previous frame.
func (d *attackDetector) detect(next []float32, previous windowSequence) (needsShort bool, found attacks) {
	if next == nil {
		return previous == eightShort, found
	}
	var filtered [1024]float32
	removeLow(&filtered, next[128/4-filterLength:])

	// The first parts are the last ones of the previous frame.
	var energies, ratios [partCount + partsPerWindow]float32
	var windows [shortWindows + 1]float32
	last := d.lastPeaks[partCount-2*partsPerWindow:]
	for i := range partsPerWindow {
		energies[i] = last[partsPerWindow+i]
		ratios[i] = energies[i] / last[i]
		windows[0] += energies[i]
	}
	frameLevel := float32(1)
	for i := range partCount {
		peak := peakOf(filtered[i*partSize:][:partSize], 1)
		d.lastPeaks[i] = peak
		energies[i+partsPerWindow] = peak
		windows[1+i/partsPerWindow] += peak
		frameLevel = maximum(frameLevel, peak)
		switch before := energies[i]; {
		case peak > before:
			ratios[i+partsPerWindow] = peak / before
		case before > float32(peak*10):
			ratios[i+partsPerWindow] = before / float32(peak*10)
		}
		change, full := float32(0), next[i*partSize:][:partSize]
		for j := 1; j < partSize; j++ {
			change = maximum(change, absolute(full[j]-full[j-1]))
		}
		d.changes[historyParts+i] = maximum(change*sampleScale, 1)
		d.full[historyParts+i] = maximum(peakOf(full, 0)*sampleScale, 1)
		d.high[historyParts+i] = peak
	}
	copy(d.levels[:], windows[1:])

	for i, ratio := range ratios {
		if at := &found[i/partsPerWindow]; *at == 0 && d.isAttack(i, ratio, energies[:], frameLevel) {
			*at = i%partsPerWindow + 1
		}
	}
	// Remove attacks between windows with almost the same level, because periodic signals cause them.
	sum := 0
	for i := 1; i < len(found); i++ {
		before, after := windows[i-1], windows[i]
		if maximum(before, after) < 40000 && before < float32(2.3*after) && after < float32(2.3*before) {
			if i == 1 && found[0] < found[1] {
				found[0] = 0
			}
			found[i] = 0
		}
		sum += found[i]
	}
	sum += found.addAfterGaps(&d.full, &d.fullLevel, false)
	sum += found.addAfterGaps(&d.high, &d.highLevel, true)
	d.changes.roll()
	d.full.roll()
	d.high.roll()

	if d.hasNoAttack || found[0] <= d.lastAttack {
		found[0] = 0
	}
	d.hasNoAttack = found[shortWindows] == 0
	sum += found[0]
	needsShort = d.lastAttack == partsPerWindow || sum != 0
	for i := 1; needsShort && i < len(found); i++ {
		if found[i] != 0 && found[i-1] != 0 {
			found[i] = 0
		}
	}
	return needsShort, found
}

// isAttack reports whether an attack starts in a part.
//
// Parameters:
//   - part: the part. The first parts are from the previous frame.
//   - ratio: the ratio between the peak of the part and an earlier peak.
//   - energies: the peaks of the parts without the low frequencies.
//   - frameLevel: the largest peak of the frame.
func (d *attackDetector) isAttack(part int, ratio float32, energies []float32, frameLevel float32) bool {
	threshold := d.threshold
	if part < partsPerWindow {
		return ratio > threshold
	}
	isSteady := d.longFrames >= steadyFrames
	if isSteady && energies[part-partsPerWindow] < float32(0.4*frameLevel) {
		// The pre-echo of a long window is easy to hear here.
		threshold *= 0.45
	}
	if !(ratio > threshold) {
		return false
	}
	// The peak must be larger than the recent peaks. If not, the signal is periodic.
	at, peak := historyParts+part-partsPerWindow, energies[part]
	if peak < float32(1.25*d.high.most(at, 3, 8)) || isSteady && peak < float32(1.25*d.high.most(at, 3, 30)) {
		return false
	}
	// A small change at the high frequencies hides its own pre-echo, unless the parts before it are quiet.
	quietest := minimum(1e30, slices.Min(d.high[at-4:at]))
	change := d.changes[at]
	return !(change < float32(4*d.changes.most(at, 1, 30)) && change < 2000 && float32(quietest*8) > peak)
}

// addAfterGaps finds attacks after a quiet part of the sound. The result is the sum of the new values.
//
// Parameters:
//   - p: the peaks.
//   - level: the largest recent peak. The function updates it.
//   - isHigh: true for the peaks without the low frequencies.
func (a *attacks) addAfterGaps(p *peaks, level *float32, isHigh bool) (sum int) {
	const farthest = 24
	for i := range partCount {
		at, window := historyParts+i, i/partsPerWindow+1
		peak, quiet := p[at], *level/6
		// The quiet part must end near the peak and must have at least four parts.
		run := 0
		for k := 3; k <= 8; k++ {
			if p[at-k] < quiet {
				for ; k <= farthest && p[at-k] < quiet; k++ {
					run++
				}
				break
			}
		}
		isAfterGap := run >= 4 || isHigh && peak > float32(4*p.most(at, 3, farthest))
		if a[window] == 0 && isAfterGap && peak > float32(0.4**level) && peak > 4000 {
			a[window] = i%partsPerWindow + 1
			sum += a[window]
		}
		*level = maximum(float32(*level*0.996), peak)
	}
	return sum
}

// choose sets the windows of the current frame and prepares the windows of the next frame.
//
// Parameters:
//   - g: gets the windows. The function first moves the current values to the previous values.
//   - needsShort: true if the next frame needs short windows.
//   - found: the attacks in the next frame.
//   - hasNext: true if there is a next frame.
func (d *attackDetector) choose(g *bandGrid, needsShort bool, found *attacks, hasNext bool) {
	if hasNext {
		d.longFrames++
		if needsShort {
			d.longFrames = 0
		}
	}
	next := onlyLong
	switch {
	case needsShort:
		next = eightShort
		switch d.nextSequence {
		case onlyLong:
			d.nextSequence = longStart
		case longStop:
			d.nextSequence = eightShort
		}
	case d.nextSequence == eightShort:
		next = longStop
	}
	g.setWindows(d.nextSequence, d.nextSequence == onlyLong || d.nextSequence == longStop, d.nextGroups)
	d.nextSequence = next

	// Windows with almost the same level use the same scale factors.
	d.nextGroups = 0
	size := 1
	for i := 1; i < shortWindows; i++ {
		a, b := d.levels[i], d.levels[i-1]
		if maximum(a, b) <= float32(maximum(minimum(a, b), 1)*2.5) && size < 4 {
			d.nextGroups |= 1 << i
			size++
		} else {
			size = 1
		}
	}
	d.lastAttack = found[shortWindows-1]
}

// setWindows changes the windows of a channel.
//
// Parameters:
//   - sequence: the new sequence.
//   - kaiser: true for the Kaiser-Bessel-derived window.
//   - continues: one bit for each short window. The bit is 1 if the window continues a group.
func (g *bandGrid) setWindows(sequence windowSequence, kaiser bool, continues uint8) {
	g.previous, g.previousKaiser = g.sequence, g.kaiser
	g.sequence, g.kaiser = sequence, kaiser
	g.windows, g.groups = 1, [8]uint8{1}
	if sequence != eightShort {
		return
	}
	g.windows, g.groups = shortWindows, [8]uint8{}
	for w := 0; w < shortWindows; {
		size := 1 + bits.TrailingZeros8(^(continues >> (w + 1)))
		g.groups[w] = uint8(size)
		w += size
	}
}

// chooseWindows sets the windows of the channels of an element for the current frame.
//
// Parameters:
//   - first: the first channel.
//   - channels: the channels.
//   - next: returns the samples of the next frame for a channel, or nil if there is no next frame.
func (m *psychoacousticModel) chooseWindows(first int, channels []codedChannel, next func(channel int) []float32) {
	var needsShort [2]bool
	var found [2]attacks
	for i := range channels {
		needsShort[i], found[i] = m.channels[first+i].detect(next(first+i), channels[i].sequence)
	}
	hasNext := next(first) != nil
	if len(channels) == 2 && hasNext && !m.isIndependent[first>>1&7] {
		// The channels must have the same windows for joint stereo.
		needsShort[0] = needsShort[0] || needsShort[1]
		needsShort[1] = needsShort[0]
		for i, v := range found[1] {
			if found[0][i] == 0 {
				found[0][i] = v
			}
		}
		found[1] = found[0]
		a, b := &m.channels[first].levels, &m.channels[first+1].levels
		for i := range a {
			a[i] = maximum(a[i], b[i])
			b[i] = a[i]
		}
	}
	for i := range channels {
		m.channels[first+i].choose(&channels[i].bandGrid, needsShort[i], &found[i], hasNext)
	}
}
