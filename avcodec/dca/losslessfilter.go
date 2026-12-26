// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dca_xll.c and libavcodec/dcadsp.c in FFmpeg 9.1.

package dca

// coreSource contains the output of the core for the channels that contain the difference to it.
type coreSource struct {
	mask    speakerMask
	rate    int
	count   int // The number of samples in each channel.
	samples *[speakerCount][]int32
}

// find returns the samples for a speaker, or nil.
//
// Parameters:
//   - s: the speaker.
func (c *coreSource) find(s speaker) []int32 {
	if c == nil {
		return nil
	}
	switch {
	case c.mask.has(s):
	case s == sideLeft && c.mask.has(surroundLeft):
		s = surroundLeft
	case s == sideRight && c.mask.has(surroundRight):
		s = surroundRight
	default:
		return nil
	}
	return c.samples[s]
}

// filter calculates the samples of all active groups.
//
// Parameters:
//   - core: the output of the core, or nil.
//   - ignore: true to use only the core, because the lossless data is not correct after an error.
//   - output: the function stores the samples of each speaker here.
//
// The result is the set of the speakers.
func (l *lossless) filter(core *coreSource, ignore bool, output *[speakerCount][]int32) (mask speakerMask, err error) {
	if ignore {
		for i := range l.groups {
			g := &l.groups[i]
			if i < l.active {
				l.useCore(g, core)
			}
			if !g.isPrimary {
				g.hasMix = false
			}
		}
		l.hasLowBits, l.lowBits = false, 0
	}
	for i := range l.active {
		g := &l.groups[i]
		g.bands[0].filter(g.channels, l.samples)
		if g.hasResidue() {
			if err := l.addCore(i, core); err != nil {
				return 0, err
			}
		}
		if l.hasLowBits {
			l.joinBits(g, 0)
		}
		if len(g.bands) > 1 {
			g.bands[1].filter(g.channels, l.samples)
			l.joinBits(g, 1)
		}
		mask |= g.mask
	}

	for i := 1; i < len(l.groups); i++ {
		g := &l.groups[i]
		if !g.isMixed() {
			continue
		}
		for j := range g.bands {
			if g.bands[j].hasMix {
				l.removeMix(g, j, i >= l.active)
			}
		}
		if i >= l.active {
			break
		}
	}

	for i := range l.active {
		g := &l.groups[i]
		if len(g.bands) > 1 {
			g.joinBands(l.samples)
		}
		for j := range g.channels {
			output[g.speakers[j]] = g.output[j]
			if len(g.bands) == 1 {
				output[g.speakers[j]] = g.bands[0].high[j][splitHistory:]
			}
		}
	}
	return mask, nil
}

// useCore removes the lossless samples, and uses the core for all channels that it has.
//
// Parameters:
//   - g: the group.
//   - core: the output of the core.
func (l *lossless) useCore(g *group, core *coreSource) {
	for i := range g.bands {
		g.clear(i, 0, l.samples)
		b := &g.bands[i]
		b.lowWidth, b.removed = [groupChannels]int{}, [groupChannels]int{}
	}
	g.history = [groupChannels][splitHistory]int32{}
	for i, s := range g.speakers[:g.channels] {
		if core.find(s) != nil {
			g.isComplete &^= 1 << i
		}
	}
}

// filter calculates the samples from the errors of the predictor, and then from the differences between the channels.
//
// Parameters:
//   - channels, count: the number of channels and the number of samples.
func (b *band) filter(channels, count int) {
	for i := range channels {
		samples := b.high[i][splitHistory:]
		if order := b.predictorOrder[i]; order > 0 {
			predictLossless(samples, b.reflections[i][:order])
			continue
		}
		for range b.fixedOrder[i] {
			last := int32(0)
			for j, v := range samples {
				last += v
				samples[j] = last
			}
		}
	}
	if !b.hasPairs {
		return
	}
	for i, level := range b.pairLevels[:channels/2] {
		if level != 0 {
			addPair(b.high[2*i+1][splitHistory:], b.high[2*i][splitHistory:], level)
		}
	}
	unordered := b.high
	for i := range channels {
		b.high[b.order[i]] = unordered[i]
	}
}

// addPair adds a part of one channel to a different one.
//
// Parameters:
//   - dst, src: the channels.
//   - level: the level, with 3 bits after the point.
func addPair(dst, src []int32, level int32) {
	for i, v := range src[:len(dst)] {
		dst[i] += (v*level + 1<<2) >> 3
	}
}

// predictLossless adds the prediction to the samples.
//
// Parameters:
//   - samples: the errors of the predictor. The first samples have no prediction.
//   - reflections: the reflection coefficients.
func predictLossless(samples []int32, reflections []int32) {
	var coefficients [maxPredictor]int32 // The first one is for the last sample.
	for i, r := range reflections {
		for j := range (i + 1) / 2 {
			a, b := coefficients[j], coefficients[i-j-1]
			coefficients[j] = a + multiply(r, b, 16)
			coefficients[i-j-1] = b + multiply(r, a, 16)
		}
		coefficients[i] = r
	}
	order := len(reflections)
	for ; len(samples) > order; samples = samples[1:] {
		sum := int64(0)
		for j, v := range samples[:order] {
			sum += int64(v) * int64(coefficients[order-1-j])
		}
		samples[order] -= limit(round(sum, 16))
	}
}

// lowShift returns the number of bits after the high bits of a channel.
//
// Parameters:
//   - b: the frequency band.
//   - i: the channel.
func (l *lossless) lowShift(b *band, i int) int {
	width, removed := b.lowWidth[i], b.removed[i]
	switch {
	case l.lowBits > 0:
		return l.lowBits
	case width > 0 && removed > 0:
		return width + removed - 1
	}
	return width + removed
}

// joinBits adds the low bits to the samples.
//
// Parameters:
//   - g: the group.
//   - index: the frequency band.
func (l *lossless) joinBits(g *group, index int) {
	b := &g.bands[index]
	for i := range g.channels {
		shift := l.lowShift(b, i)
		if shift == 0 {
			continue
		}
		samples := b.high[i][splitHistory:]
		if b.lowWidth[i] == 0 {
			for j := range samples {
				samples[j] <<= shift
			}
			continue
		}
		for j, low := range b.low[i][:len(samples)] {
			samples[j] = samples[j]<<shift + low<<b.removed[i]
		}
	}
}

// addCore adds the output of the core to the channels that contain the difference to it.
//
// Parameters:
//   - index: the group.
//   - core: the output of the core.
func (l *lossless) addCore(index int, core *coreSource) error {
	g := &l.groups[index]
	if core == nil || g.rate != core.rate || l.samples != core.count {
		return invalid("combination of lossless samples and the DTS core")
	}
	next := l.nextMixed(index)
	for i := range g.channels {
		if !g.residue(i) {
			continue
		}
		src := core.find(g.speakers[i])
		if src == nil {
			return invalid("speaker for the difference to the DTS core")
		}
		shift := 24 - g.sourceBits + l.lowShift(&g.bands[0], i)
		if shift > 24 {
			return invalid("resolution of the lossless samples")
		}
		half := int32(1) << shift >> 1
		dst := b0(g, i)[:len(src)]
		if next == nil {
			for j, v := range src {
				dst[j] += (v + half) >> shift
			}
			continue
		}
		inverse := next.inverses[g.before+i] // The encoder changed the level of the core for the mix.
		for j, v := range src {
			dst[j] += limit((multiply(v, inverse, 16) + half) >> shift)
		}
	}
	return nil
}

// b0 returns the samples of a channel in the first frequency band.
//
// Parameters:
//   - g: the group.
//   - i: the channel.
func b0(g *group, i int) []int32 { return g.bands[0].high[i][splitHistory:] }

// removeMix removes the channels of a group from the channels of the groups before it. If the group is not active, the
// channels keep the mix and the function applies the scale.
//
// Parameters:
//   - mixed: the group.
//   - index: the frequency band.
//   - keep: true if the group is not active.
func (l *lossless) removeMix(mixed *group, index int, keep bool) {
	row := 0
	for i := range l.active {
		g := &l.groups[i]
		if !g.isDependent {
			continue
		}
		for j := range g.channels {
			dst := g.bands[index].high[j][splitHistory:]
			if keep {
				if scale := mixed.scales[row]; scale != 1<<15 {
					scaleSamples(dst, scale, 15)
					if index > 0 {
						scaleSamples(g.history[j][:], scale, 15)
					}
				}
			} else {
				for k, level := range mixed.levels[row][:mixed.channels] {
					if level != 0 {
						subtractSamples(dst, mixed.bands[index].high[k][splitHistory:], level, 15)
						if index > 0 {
							subtractSamples(g.history[j][:], mixed.history[k][:], level, 15)
						}
					}
				}
			}
			row++
		}
		if row >= mixed.before {
			break
		}
	}
}

// joinBands makes samples with the full sample rate from the two frequency bands.
//
// Parameters:
//   - count: the number of samples in a frequency band.
func (g *group) joinBands(count int) {
	g.joined = grow(g.joined, 2*count*g.channels)
	for i := range g.channels {
		low, high := g.bands[0].high[i], g.bands[1].high[i][splitHistory:]
		copy(low, g.history[i][:])
		present := low[splitHistory:]
		subtractSamples(present, high, bandFilter[0], 22)
		subtractSamples(high, present, bandFilter[1], 22)
		subtractSamples(present, high, bandFilter[2], 22)
		subtractSamples(high, present, bandFilter[3], 22)
		for j := range splitHistory {
			delayed := low[splitHistory-j:][:count]
			subtractSamples(delayed, high, bandFilter[4+j], 23)
			subtractSamples(high, delayed, bandFilter[12+j], 23)
			subtractSamples(delayed, high, bandFilter[4+j], 23)
		}
		g.output[i] = g.joined[2*count*i:][:2*count]
		interleavePair(g.output[i], high, low[1:])
	}
}

// interleavePair writes the samples of two channels one after the other.
//
// Parameters:
//   - dst: the output.
//   - a, b: the channels.
func interleavePair(dst, a, b []int32) {
	n := len(dst) / 2
	a, b = a[:n], b[:n]
	for i, v := range a {
		dst[2*i], dst[2*i+1] = v, b[i]
	}
}
