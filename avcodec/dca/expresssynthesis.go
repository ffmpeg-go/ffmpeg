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

// Ported to Go from libavcodec/dca_lbr.c and libavcodec/dcadsp.c in FFmpeg 9.1.

package dca

import "math"

// speakers returns the speakers in the order of the channels in the stream, without the low-frequency channel.
func (e *express) speakers() (list []speaker) {
	for i, pair := range [2][]speaker{{left, right}, {surroundLeft, surroundRight}} {
		if e.mask>>(i+1)&1 != 0 {
			list = append(list, pair...)
		}
	}
	if e.mask&1 != 0 {
		list = append(list, center) // The pairs come first.
	}
	return list
}

// synthesize makes the samples of a frame.
//
// Parameters:
//   - output: the output for each speaker that the stream contains. The length of a slice is e.frameSize().
func (e *express) synthesize(output *[speakerCount][]float32) {
	speakers := e.speakers()
	for i := range (e.count + 1) / 2 {
		p := e.pair(i)
		for _, c := range p.channels {
			c.calculateLevels(e.subbands)
		}
		for _, c := range p.channels {
			e.addNoise(c)
		}
		p.scaleSubbands()
		if p.hasStereo {
			p.applyStereo()
		}
		for j := range p.channels {
			if n := 2*i + j; n < len(speakers) {
				e.synthesizeChannel(n, output[speakers[n]])
			}
		}
	}
	if e.hasLow {
		e.synthesizeLow(output[lowFrequency])
	}
}

// frameSize returns the number of samples of a frame in each channel.
func (e *express) frameSize() int { return 1024 << e.size }

// calculateLevels calculates the amplitude codes from the first and the third grid.
//
// Parameters:
//   - subbands: the number of subbands.
func (c *expressChannel) calculateLevels(subbands int) {
	for i := range subbands {
		n := grid1ForSubband[i]
		a, b := &c.grid1[n], &c.grid1[n+1]
		wa, wb := int(grid1Weights[n][i]), int(grid1Weights[n+1][i])
		for j := range c.levels[i] {
			level := (wa*int(a[j]) + wb*int(b[j])) >> 7
			if i >= loneSubbands {
				level -= int(c.averages[i-loneSubbands]) + int(c.grid3[i-loneSubbands][j])
			}
			c.levels[i][j] = uint8(level)
		}
	}
}

// addNoise fills the subbands without samples with random numbers.
//
// Parameters:
//   - c: the channel.
func (e *express) addNoise(c *expressChannel) {
	const (
		firstNoise = 2  // The subbands before this one are silent.
		firstLevel = 10 // The amplitudes of these subbands follow those of the subbands 2 to 5.
	)
	for i := range e.subbands {
		if c.present>>i&1 != 0 {
			continue
		}
		samples := c.samples[i][expressHistory:][:expressSamples]
		switch {
		case i < firstNoise:
			clear(samples)
		case i < firstLevel:
			for j := range samples {
				samples[j] = e.randomSample(i)
			}
		default:
			for j := range samples {
				sum := float32(0)
				for k := 2; k < 6; k++ {
					sum += abs(c.samples[k][expressHistory+j])
				}
				samples[j] = float32((float32(sum*0.25) + 0.5) * e.randomSample(i))
			}
		}
	}
}

// abs returns the absolute value.
//
// Parameters:
//   - v: the number.
func abs(v float32) float32 { return math.Float32frombits(math.Float32bits(v) &^ (1 << 31)) }

// scaleSubbands multiplies the samples by the scale factors, and converts them to two independent channels.
func (p *pairDecoder) scaleSubbands() {
	for i := range p.subbands {
		for _, c := range p.channels {
			c.scaleSubband(i)
		}
		if p.second() != nil {
			p.separate(i)
		}
		if i < len(p.first.predictors[0]) {
			for _, c := range p.channels {
				if c.present>>i&1 != 0 {
					c.predict(i, p.number&1)
				}
			}
		}
	}
}

// scaleSubband multiplies the samples of a subband by the scale factors.
//
// Parameters:
//   - i: the subband.
func (c *expressChannel) scaleSubband(i int) {
	samples := c.samples[i][expressHistory:][:expressSamples]
	if i < loneSubbands {
		for j, level := range c.levels[i] {
			amplitude := amplitudes[min(level, silent)]
			part := samples[16*j:][:16]
			for k := range part {
				part[k] *= amplitude
			}
		}
		return
	}
	for j, change := range c.grid2[grid2ForSubband[i]] {
		level := c.levels[i][j/8]
		amplitude := float32(0)
		if change <= level { // As in FFmpeg, a negative level gives silence.
			amplitude = amplitudes[min(level-change, silent)]
		}
		samples[2*j] *= amplitude
		samples[2*j+1] *= amplitude
	}
}

// separate converts the samples of a subband, which can be a sum and a difference, to two channels.
//
// Parameters:
//   - i: the subband.
func (p *pairDecoder) separate(i int) {
	const size = 16
	second := p.second()
	hasSecond, isMono := second.present>>i&1 != 0, i >= p.monoStart
	for j := range expressSamples / size {
		a := p.first.samples[i][expressHistory+j*size:][:size]
		b := second.samples[i][expressHistory+j*size:][:size]
		isSide, isSwapped := p.sides[i]>>j&1 != 0, p.swaps[i]>>j&1 != 0
		switch {
		case !isMono && isSide && hasSecond:
			for k, v := range a {
				a[k], b[k] = float32((v+b[k])*0.5), float32((v-b[k])*0.5)
			}
		case !isMono:
		case !hasSecond && isSide && p.hasStereo:
			for k, v := range a {
				b[k] = -v
			}
		case !hasSecond:
			copy(b, a)
		case isSwapped && isSide:
			for k, v := range a {
				a[k], b[k] = b[k], -v
			}
		case isSwapped:
			for k, v := range a {
				a[k], b[k] = b[k], v
			}
		}
	}
}

// predict adds the prediction to the samples of a subband.
//
// Parameters:
//   - i: the subband.
//   - present: the index of the predictors of this frame.
func (c *expressChannel) predict(i, present int) {
	const start = expressHistory
	last, next := &c.predictors[present^1][i], &c.predictors[present][i]
	samples := c.samples[i][:start+expressSamples]
	if i < 2 { // These subbands have two predictors in each frame.
		predictExpress(samples[:start+16], &last[1])
		predictExpress(samples[16:start+80], &next[0])
		predictExpress(samples[80:], &next[1])
		return
	}
	predictExpress(samples[:start+16], &last[0])
	predictExpress(samples[16:], &next[0])
}

// predictExpress adds the prediction to samples.
//
// Parameters:
//   - samples: the samples. The first ones are the last expressHistory samples before the block.
//   - predictor: the coefficients. The first one is for the last sample.
func predictExpress(samples []float32, predictor *[expressHistory]float32) {
	for ; len(samples) > expressHistory; samples = samples[1:] {
		sum := float32(0)
		for i, v := range predictor {
			sum += float32(v * samples[expressHistory-1-i])
		}
		samples[expressHistory] -= sum
	}
}

// applyStereo multiplies the mono subbands by the levels of the two channels.
func (p *pairDecoder) applyStereo() {
	const size = expressSamples / 4
	second := p.second()
	for _, c := range p.channels {
		for i := p.monoStart; i < p.subbands; i++ {
			if second.present>>i&1 != 0 {
				continue
			}
			codes := &c.stereo[(i-p.monoStart)/4]
			for j := range 4 {
				before, after := stereoLevels[codes[j]], stereoLevels[codes[j+1]]
				samples := c.samples[i][expressHistory+j*size:][:size]
				for k := range samples {
					samples[k] *= float32(float32(size-k)*before) + float32(float32(k)*after)
				}
			}
		}
	}
}

// synthesizeChannel makes the samples of a channel from its subbands and tones.
//
// Parameters:
//   - n: the channel.
//   - output: the output.
func (e *express) synthesizeChannel(n int, output []float32) {
	const step = 4 // The number of samples of a subband that make one block of the output.
	c := &e.channels[n]
	var spectrum [4 * expressBands]float32
	var block [8 * expressBands]float32
	size := 32 << e.size
	for i := range expressSamples / step {
		c.analyze(spectrum[:4*e.subbands], i*step)
		e.addTones(n, spectrum[:], i)
		e.transform.Real(block[:2*size], spectrum[:size], 1)
		first, last := block[:size], block[size:2*size]
		dst := output[i*size:][:size]
		overlap, window := c.overlap[:size], e.window[:size]
		for j, w := range window {
			dst[j] = float32(first[j]*w) + overlap[j]
			overlap[j] = float32(last[j] * window[size-1-j])
		}
	}
	for i := range c.samples[:e.subbands] {
		copy(c.samples[i][:expressHistory], c.samples[i][expressSamples:])
	}
}

// analyze converts samples of the subbands to a spectrum with four lines for each subband.
//
// Parameters:
//   - spectrum: the output.
//   - start: the first sample.
func (c *expressChannel) analyze(spectrum []float32, start int) {
	const firstAlias = 12
	w, t := bankCoefficients[:4], bankCoefficients[4:8]
	near, far := bankCoefficients[8], bankCoefficients[9]
	for i := range len(spectrum) / 4 {
		src := c.samples[i][expressHistory+start-4:][:8]
		a := float32(src[0]*w[0]) - float32(src[3]*w[3])
		b := float32(src[1]*w[1]) - float32(src[2]*w[2])
		c := float32(src[6]*w[1]) + float32(src[5]*w[2])
		d := float32(src[7]*w[0]) + float32(src[4]*w[3])
		dst := spectrum[4*i:][:4]
		dst[0] = float32(t[0]*b) - float32(t[1]*c) + float32(t[3]*a) - float32(t[2]*d)
		dst[1] = float32(t[0]*d) - float32(t[1]*a) - float32(t[3]*b) - float32(t[2]*c)
		dst[2] = float32(t[2]*b) + float32(t[1]*d) - float32(t[3]*c) + float32(t[0]*a)
		dst[3] = float32(t[2]*a) - float32(t[1]*b) + float32(t[3]*d) - float32(t[0]*c)
	}
	// Remove the alias between two subbands.
	for i := 4 * firstAlias; i+4 < len(spectrum); i += 4 {
		pair := spectrum[i+2:][:4]
		removeAlias(&pair[1], &pair[2], near)
		removeAlias(&pair[0], &pair[3], far)
	}
}

// removeAlias removes the parts of two values that are in the opposite subband.
//
// Parameters:
//   - low, high: the values.
//   - level: the level of the alias.
func removeAlias(low, high *float32, level float32) {
	a, b := float32(*low*level), float32(*high*level)
	*low += b - a
	*high -= b + a
}

// addTones adds the tones of all groups to the spectrum of one block.
//
// Parameters:
//   - channel: the channel.
//   - spectrum: the spectrum.
//   - block: the number of the block.
func (e *express) addTones(channel int, spectrum []float32, block int) {
	const delay = 22 // The number of blocks between a tone and the other samples.
	block -= delay
	for group := range toneGroups {
		subframe := e.number<<group + block>>(5-group)
		position := (block&31)<<group&31 + 1<<group - 1
		e.addToneGroup(channel, spectrum, &e.toneRanges[group][(subframe-1)&31], 30-position)
		e.addToneGroup(channel, spectrum, &e.toneRanges[group][subframe&31], position)
	}
}

// cosines contains a full period of the cosine.
var cosines = func() (table [256]float32) {
	for i := range table {
		table[i] = float32(math.Cos(math.Pi * float64(i) / 128))
	}
	return table
}()

// addToneGroup adds some tones to a spectrum.
//
// Parameters:
//   - channel: the channel.
//   - spectrum: the spectrum.
//   - limits: the first tone and the one after the last tone.
//   - position: the time in toneEnvelope. If it is negative, there are no tones.
func (e *express) addToneGroup(channel int, spectrum []float32, limits *[2]int, position int) {
	if position < 0 {
		return
	}
	for i := limits[0]; i != limits[1]; i = (i + 1) % toneCount {
		t := &e.tones[i]
		phase := t.phases[channel]
		t.phases[channel] += t.step
		if t.amplitudes[channel] == 0 {
			continue
		}
		amplitude := float32(toneEnvelope[position] * amplitudes[t.amplitudes[channel]])
		c, s := float32(amplitude*cosines[phase]), float32(amplitude*cosines[phase+64])
		values := [4]float32{-s, c, s, -c}
		for j, v := range toneSpread[t.offset] {
			line := int(t.line) - 5 + j
			if line < 0 {
				if t.line == 0 {
					continue
				}
				line = -1 - line
			}
			spectrum[line] += float32(v * values[j&3])
		}
	}
}

// synthesizeLow makes the samples of the low-frequency channel.
//
// Parameters:
//   - output: the output.
func (e *express) synthesizeLow(output []float32) {
	factor := 16 << e.size
	for i := range output {
		v := float32(0)
		if i%factor == 0 {
			v = e.low.samples[i/factor]
		}
		for j := range e.low.history {
			h, f := &e.low.history[j], &lowFilters[j]
			next := float32(h[0]*f[0]) + float32(h[1]*f[1]) + v
			v = float32(h[0]*f[2]) + float32(h[1]*f[3]) + next
			h[0], h[1] = h[1], next
		}
		output[i] = v
	}
}
