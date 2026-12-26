// Psychoacoustic model of the AAC encoder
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

// Ported to Go from libavcodec/aacpsy.c, libavcodec/psymodel.c and libavcodec/psymodel.h in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	// decibel1 and decibel25 are the ratios for -1 dB and -25 dB.
	decibel1  = 7.9432821e-1
	decibel25 = 3.1622776e-3

	// bitsToEntropy is the perceptual entropy for each bit.
	bitsToEntropy = 1.18

	// maxChannelBits is the largest number of bits that a channel can have on average.
	maxChannelBits = 6144

	// maxDesiredBits is the largest number of bits that the model gives to a channel.
	maxDesiredBits = 2560

	// log2Of10 is the binary logarithm of 10.
	log2Of10 = 3.32192809488736234787

	// maxCodedBands is the largest number of bands of a window.
	maxCodedBands = 51

	// neutralLambda is the usual weight of the distortion.
	neutralLambda = 120
)

// audibility is the result of the model for a band.
type audibility struct {
	energy    float32
	threshold float32 // The largest energy of noise that a person cannot hear.
	spread    float32 // It is near 1 if the energy is equal in all coefficients, and near 0 for a tone.
}

// holeState tells if a band must keep a part of its energy.
type holeState uint8

const (
	holesAllowed holeState = iota
	holesAvoided
	holesLimited // The state after the model limited the threshold of the band.
)

// bandAnalysis contains the values of a band during the analysis.
type bandAnalysis struct {
	energy, threshold float32
	quiet             float32 // The threshold before the control of the pre-echo.
	lines             float32 // The approximate number of coefficients that are not zero.
	activeLines       float32
	entropy           float32
	entropyConstant   float32 // The part of the entropy that does not change with the threshold.
	normalization     float32
	holes             holeState
}

// bandModel contains the constants of the model for a band.
type bandModel struct {
	hearing    float32    // The threshold of a person's hearing in quiet.
	bark       float32    // The position of the band on the Bark scale.
	spreadLow  [2]float32 // The factors that spread the threshold and the energy to the band below.
	spreadHigh [2]float32 // The factors that spread the threshold and the energy to the band above.
	ratio      float32    // The smallest ratio of the energy to the noise.
}

// analysisState contains the values that go from one frame to the next one.
type analysisState struct {
	fill        int // The number of bits in the reservoir.
	low, high   float32
	lastEntropy float32
}

// previousBand contains the values of a band in the previous frame.
type previousBand struct{ threshold, quiet float32 }

// psychoacousticModel calculates which noise a person can hear. The model is similar to 3GPP TS 26.403.
type psychoacousticModel struct {
	analysisState
	saved        analysisState // The values at the start of the frame.
	frame        int           // The frame of the values in saved.
	firstChannel int

	sampleRate    int
	bandwidth     int // The highest frequency that the model uses.
	channelRate   int // The bit rate of a channel.
	frameBits     int
	reservoir     int // The size of the reservoir in bits.
	quality       int // The quality that the user selected, or 0.
	hasQuality    bool
	isUnlimited   bool // True if the coder controls the bit rate and the model must not.
	models        [2][]bandModel
	grids         [2][]uint16 // The starts of the bands for long and for short windows.
	channels      []analyzedChannel
	usedBits      int // The number of bits of the last frame for each channel.
	allocation    int // The number of bits that the model gives to the current channel.
	jointFraction [8]float32
	isIndependent [8]bool // True for each pair of channels that do not have much in common.
}

// analyzedChannel contains the state and the result of the model for one channel.
type analyzedChannel struct {
	attackDetector
	result   bandTable[audibility]
	bands    bandTable[bandAnalysis]
	previous bandTable[previousBand]
	saved    bandTable[previousBand] // The values in previous at the start of the frame.
	frame    int                     // The frame of the values in saved.
}

// barkOf returns the position of a frequency on the Bark scale.
//
// Parameters:
//   - f: the frequency in Hz.
func barkOf(f float32) float32 {
	ratio := f / 7500
	return float32(13.3*libm.Atan32(float32(0.00076*f))) + float32(3.5*libm.Atan32(ratio*ratio))
}

// hearingAt returns the threshold of hearing at a frequency. The function comes from LAME.
//
// Parameters:
//   - frequency: the frequency in Hz.
func hearingAt(frequency float32) float32 {
	const offset = 4
	f := float64(frequency / 1000)
	return float32(float64(3.64*libm.Exp(-0.8*math.Log(f))) - float64(6.8*libm.Exp(-0.6*(f-3.4)*(f-3.4))) +
		float64(6*libm.Exp(-0.15*(f-8.7)*(f-8.7))) + float64((0.6+0.04*offset)*0.001*f*f*f*f))
}

// powerOf2 returns 2^v.
//
// Parameters:
//   - v: the exponent.
func powerOf2(v float64) float64 { return libm.Exp(v * math.Ln2) }

// newPsychoacousticModel makes the model.
//
// Parameters:
//   - e: the encoder. It has its parameters, but no other state.
func newPsychoacousticModel(e *encoder) *psychoacousticModel {
	m := &psychoacousticModel{
		frame: -1, sampleRate: e.sampleRate, bandwidth: e.bandwidth, quality: e.quality, hasQuality: e.hasQuality,
		isUnlimited: e.isQualityTarget(), channels: make([]analyzedChannel, e.channels),
		grids: [2][]uint16{layout1024.starts[e.rateIndex], layout128.starts[e.rateIndex]},
	}
	quality := e.quality
	if quality == 0 {
		quality = neutralLambda
	}
	divisor := float32(e.channels)
	if e.hasQuality {
		divisor = 2
	}
	m.channelRate = int(float32(e.bitRate) / divisor)
	if e.hasQuality {
		m.channelRate = int(float64(m.channelRate) / 120 * float64(quality))
	}
	m.frameBits = min(maxDesiredBits, m.channelRate*1024/e.sampleRate)
	m.low = 8 * 1024 * float32(e.bandwidth) / float32(float32(e.sampleRate)*2)
	m.high = 12 * 1024 * float32(e.bandwidth) / float32(float32(e.sampleRate)*2)
	m.reservoir = (maxChannelBits - m.frameBits) &^ 7
	m.fill = m.reservoir
	for i, starts := range m.grids {
		m.models[i] = m.makeBands(starts, i == 1)
	}
	threshold := e.attackThreshold()
	for i := range m.channels {
		c := &m.channels[i]
		c.frame = -1
		c.attackDetector.reset(threshold)
	}
	return m
}

// makeBands calculates the constants for all bands of a transform.
//
// Parameters:
//   - starts: the starts of the bands.
//   - isShort: true for short windows.
func (m *psychoacousticModel) makeBands(starts []uint16, isShort bool) []bandModel {
	length, energyLow, energyHigh := float32(1024), 3.0, 2.0
	if isShort {
		length, energyLow, energyHigh = 128, 2, 1.5
	} else if m.channelRate <= 22 {
		energyHigh = 1.5
	}
	bands := make([]bandModel, len(starts)-1)
	frequency := float32(m.sampleRate) / (2 * length)
	last := float32(0)
	for i := range bands {
		bark := barkOf(float32(int(starts[i+1])-1) * frequency)
		bands[i].bark = float32(float64(bark+last) / 2)
		last = bark
	}
	entropy := 0.024 * float32(float32(float32(m.channelRate)*length)/float32(m.sampleRate)*bitsToEntropy) /
		barkOf(float32(m.bandwidth))
	decade := func(width float32, slope float64) float32 {
		return float32(powerOf2(log2Of10 * float64(-width*float32(slope))))
	}
	for i := range len(bands) - 1 {
		b := &bands[i]
		// FFmpeg uses the distance to the first band here, not to the previous one.
		width := bands[i+1].bark - bands[0].bark
		b.spreadLow = [2]float32{decade(width, 3), decade(width, energyLow)}
		b.spreadHigh = [2]float32{decade(width, 1.5), decade(width, energyHigh)}
		ratio := float32(powerOf2(float64(float32(entropy*width)/float32(starts[i+1]-starts[i]))) - 1.5)
		b.ratio = clip(1/ratio, decibel25, decibel1)
	}
	lowest := hearingAt(3410 - 0.733*4)
	for i := range bands {
		quiet := hearingAt(float32(starts[i]) * frequency)
		for line := starts[i] + 1; line < starts[i+1]; line++ {
			quiet = minimum(quiet, hearingAt(float32(line)*frequency))
		}
		bands[i].hearing = quiet - lowest
	}
	return bands
}

// demand returns the number of bits for a channel.
//
// Parameters:
//   - entropy: the perceptual entropy of the channel.
//   - isShort: true for short windows.
func (m *psychoacousticModel) demand(entropy float32, isShort bool) int {
	saveSlope, saveOffset, spendSlope, spendOffset, highest := float32(-0.46666667), float32(-0.84285712),
		float32(0.66666669), float32(-0.35), float32(0.95)
	if isShort {
		saveSlope, saveOffset, spendSlope, spendOffset, highest = -0.36363637, -0.75, 0.81818181, -0.26111111, 0.75
	}
	m.fill = min(max(m.fill+m.frameBits-m.usedBits, 0), m.reservoir)
	level := clip(float32(m.fill)/float32(m.reservoir), 0.2, highest)
	clipped := clip(entropy, m.low, m.high)
	save := float32((level + saveOffset) * saveSlope)
	spend := float32((level + spendOffset) * spendSlope)
	factor := 1 - save + float32((spend-save)/(m.high-m.low)*(clipped-m.low))
	// The coder needs a stronger change of the bit rate than the specification has.
	factor = 1 + float32((factor-1)*2.5)

	// The model slowly forgets the smallest entropy.
	const memory = 511
	m.high = maximum(entropy, m.high)
	low := (float32(m.low*memory) + maximum(m.low, entropy*(entropy/m.high))) / (memory + 1)
	m.low = minimum(entropy, low)
	return int(minimum(float32(m.frameBits)*factor, float32(max(m.frameBits+m.reservoir-m.usedBits, m.frameBits/8))))
}

// updateEntropy calculates the perceptual entropy of a band.
func (b *bandAnalysis) updateEntropy() {
	b.entropy, b.entropyConstant, b.activeLines = 0, 0, 0
	if !(b.energy > b.threshold) {
		return
	}
	const slope, offset = 0.55935729, 1.3219281
	constant := libm.Log232(b.energy)
	entropy := constant - libm.Log232(b.threshold)
	b.activeLines = b.lines
	if entropy < 3 {
		entropy = float32(entropy*slope) + offset
		constant = float32(constant*slope) + offset
		b.activeLines *= slope
	}
	b.entropy = entropy * b.lines
	b.entropyConstant = constant * b.lines
}

// reduction returns the value that the model adds to the fourth roots of the thresholds.
//
// Parameters:
//   - constant: the constant part of the entropy.
//   - desired: the entropy that the model wants.
//   - entropy: the current entropy.
//   - lines: the number of active coefficients.
func reduction(constant, desired, entropy, lines float32) float32 {
	if lines == 0 {
		return 0
	}
	average := libm.Exp232((constant - entropy) / float32(4*lines))
	return maximum(libm.Exp232((constant-desired)/float32(4*lines))-average, 0)
}

// raise makes the threshold of a band higher.
//
// Parameters:
//   - ratio: the smallest ratio of the energy to the noise.
//   - amount: the result of [reduction].
func (b *bandAnalysis) raise(ratio, amount float32) {
	if !(b.energy > b.threshold) {
		return
	}
	threshold := root(root(b.threshold)) + amount
	threshold *= threshold
	threshold *= threshold
	// This is different from the specification, but the same as in the reference encoder.
	if threshold > b.energy*ratio && b.holes != holesAllowed {
		threshold = maximum(b.threshold, b.energy*ratio)
		b.holes = holesLimited
	}
	b.threshold = threshold
}

// measure calculates the energy and the first threshold of all bands.
//
// Parameters:
//   - c: the channel.
//   - coefficients: the coefficients.
//   - starts: the starts of the bands.
//   - windows: the number of windows.
func (m *psychoacousticModel) measure(c *analyzedChannel, coefficients *[1024]float32, starts []uint16, windows int) {
	last := m.bandwidth * 2048 / windows / m.sampleRate
	for w := range windows {
		for i := range len(starts) - 1 {
			b := &c.bands[w*bandStride+i]
			b.energy = 0
			form := float32(0)
			start, end := int(starts[i]), int(starts[i+1])
			if start < last {
				for _, v := range coefficients[w*shortStride:][start:end] {
					b.energy += float32(v * v)
					form += root(absolute(v))
				}
			}
			ratio := float32(0)
			if b.energy > 0 {
				ratio = root(float32(end-start) / b.energy)
			}
			b.threshold = b.energy * 0.001258925
			b.lines = form * root(ratio)
		}
	}
}

// analyzeElement calculates the thresholds for the channels of an element. The encoder can call this function again for the
// same frame. Then the function starts from the same state.
//
// Parameters:
//   - first: the first channel.
//   - channels: the channels with their coefficients.
//   - frame: the number of the frame.
func (m *psychoacousticModel) analyzeElement(first int, channels []codedChannel, frame int) {
	if frame != m.frame {
		m.frame, m.firstChannel, m.saved = frame, first, m.analysisState
	} else if first == m.firstChannel {
		m.analysisState = m.saved
	}
	for i := range channels {
		c := &m.channels[first+i]
		if frame != c.frame {
			c.frame, c.saved = frame, c.previous
		} else {
			c.previous = c.saved
		}
		m.analyze(c, &channels[i])
	}
}

// totals contains sums over the bands of a channel.
type totals struct{ entropy, constant, lines float32 }

// add adds a band.
//
// Parameters:
//   - b: the band.
func (t *totals) add(b *bandAnalysis) {
	t.entropy += b.entropy
	t.constant += b.entropyConstant
	t.lines += b.activeLines
}

// analyze calculates the thresholds for one channel.
//
// Parameters:
//   - c: the state of the channel in the model.
//   - input: the channel with its coefficients.
func (m *psychoacousticModel) analyze(c *analyzedChannel, input *codedChannel) {
	kind := 0
	if input.isShort() {
		kind = 1
	}
	starts, models := m.grids[kind], m.models[kind]
	m.measure(c, &input.coefficients, starts, input.windows)
	var sum totals
	if m.channelRate <= 32000 {
		sum.entropy = maximum(50, 100-float32(float32(m.channelRate)*100)/32000)
	}
	m.findThresholds(c, input, &sum)

	desired := m.desiredEntropy(sum.entropy, input.isShort())
	if desired < sum.entropy {
		m.reduce(c, input.windows, models, desired, sum)
	}
	m.limit(c, input.windows, starts, models)
	for w := range input.windows {
		for i := range models {
			index := w*bandStride + i
			b := &c.bands[index]
			width := float32(starts[i+1] - starts[i])
			c.result[index] = audibility{b.energy, b.threshold, b.activeLines * 2 / width}
		}
	}
	for i := range c.bands {
		c.previous[i] = previousBand{c.bands[i].threshold, c.bands[i].quiet}
	}
}

// findThresholds spreads the thresholds to the bands near each band and limits them for the pre-echo.
//
// Parameters:
//   - c: the state of the channel in the model.
//   - input: the channel.
//   - sum: gets the sums over all bands.
func (m *psychoacousticModel) findThresholds(c *analyzedChannel, input *codedChannel, sum *totals) {
	models, holeRatio := m.models[0], float32(0.5)
	if input.isShort() {
		models, holeRatio = m.models[1], 0.63
	}
	isAfterStart := input.previous == longStart
	var spread [maxCodedBands]float32
	for w := range input.windows {
		bands := c.bands[w*bandStride:][:len(models)]
		spread[0] = bands[0].energy
		for i := 1; i < len(bands); i++ {
			bands[i].threshold = maximum(bands[i].threshold, bands[i-1].threshold*models[i].spreadHigh[0])
			spread[i] = maximum(bands[i].energy, spread[i-1]*models[i].spreadHigh[1])
		}
		for i := len(bands) - 2; i >= 0; i-- {
			bands[i].threshold = maximum(bands[i].threshold, bands[i+1].threshold*models[i].spreadLow[0])
			spread[i] = maximum(spread[i], spread[i+1]*models[i].spreadLow[1])
		}
		for i := range bands {
			b := &bands[i]
			b.threshold = maximum(b.threshold, models[i].hearing)
			b.quiet = b.threshold
			limit, isLimited := float32(0), true
			switch {
			case input.sequence != longStop && (w != 0 || !isAfterStart):
				limit = 2 * c.previous[w*bandStride+i].quiet
			case w == 0 && isAfterStart && input.isShort():
				// The previous frame had other bands.
				limit = 2 * c.previous[m.longBand(min(i, 15))].threshold / 8
			default:
				isLimited = false
			}
			if isLimited {
				b.threshold = maximum(float32(0.01*b.threshold), minimum(b.threshold, limit))
			}
			b.updateEntropy()
			sum.add(b)
			b.holes = holesAvoided
			if float32(spread[i]*holeRatio) > b.energy || models[i].ratio > 1 {
				b.holes = holesAllowed
			}
		}
	}
}

// longBand returns the band of a long window that has the same frequency as a band of a short window.
//
// Parameters:
//   - band: the band of the short window.
func (m *psychoacousticModel) longBand(band int) int {
	long, short := m.grids[0], m.grids[1]
	if band >= len(short)-1 {
		return 0
	}
	center := (int(short[band]) + int(short[band+1]-short[band])/2) * 8
	i := 0
	for i < len(long)-2 && int(long[i+1]) <= center {
		i++
	}
	return i
}

// desiredEntropy returns the perceptual entropy that the model wants for a channel.
//
// Parameters:
//   - entropy: the entropy of the channel.
//   - isShort: true for short windows.
func (m *psychoacousticModel) desiredEntropy(entropy float32, isShort bool) float32 {
	var desired, desiredBits float32
	if m.isUnlimited || m.hasQuality {
		// The coder has its own target for the quality. Thus the model uses a constant quality for it.
		quality := float32(neutralLambda)
		if !m.isUnlimited && m.quality != 0 {
			quality = float32(m.quality)
		}
		desired = entropy * quality / 600
		desiredBits = minimum(maxDesiredBits, desired/bitsToEntropy)
		desired = desiredBits * bitsToEntropy
		if !m.isUnlimited && m.usedBits > 0 {
			desiredBits = minimum(maxDesiredBits, desired/bitsToEntropy)
			desired = desiredBits * bitsToEntropy
		}
		m.high = maximum(entropy, m.high)
		m.low = minimum(entropy, m.low)
	} else {
		desiredBits = float32(m.demand(entropy, isShort))
		desired = desiredBits * bitsToEntropy
		if m.usedBits > 0 {
			desired *= clip(m.lastEntropy/float32(float32(m.usedBits)*bitsToEntropy), 1.0/1.15, 1.15)
		}
	}
	m.lastEntropy = desiredBits * bitsToEntropy
	m.allocation = int(desiredBits)
	return desired
}

// reduce makes the thresholds higher until the channel has the entropy that the model wants.
//
// Parameters:
//   - c: the state of the channel in the model.
//   - windows: the number of windows.
//   - models: the constants of the bands.
//   - desired: the entropy that the model wants.
//   - sum: the sums over all bands.
func (m *psychoacousticModel) reduce(c *analyzedChannel, windows int, models []bandModel, desired float32, sum totals) {
	amount := float32(math.NaN())
	for w := range windows {
		amount = reduction(sum.constant, desired, sum.entropy, sum.lines)
		sum = totals{}
		for i := range models {
			b := &c.bands[w*bandStride+i]
			b.raise(models[i].ratio, amount)
			b.updateEntropy()
			sum.add(b)
		}
	}
	entropy := sum.entropy

	var difference, normalization float32
	for range 2 {
		var free totals // The sums over the bands that the model can still change.
		for w := range windows {
			for i := range models {
				if b := &c.bands[w*bandStride+i]; b.holes != holesLimited {
					free.add(b)
				}
			}
		}
		if free.lines > 0 {
			amount = reduction(free.constant, maximum(desired-(entropy-free.entropy), 0), free.entropy, free.lines)
		}
		entropy = 0
		for w := range windows {
			for i := range models {
				b := &c.bands[w*bandStride+i]
				if free.lines > 0 {
					b.raise(models[i].ratio, amount)
				}
				b.updateEntropy()
				entropy += b.entropy
				b.normalization = 0
				if b.threshold > 0 {
					b.normalization = b.activeLines / b.threshold
				}
				normalization += b.normalization
			}
		}
		difference = desired - entropy
		if absolute(difference) > float32(0.05*desired) {
			break
		}
	}

	if entropy < float32(1.15*desired) {
		if normalization != 0 {
			normalization = 1 / normalization
		}
		for w := range windows {
			for i := range models {
				c.bands[w*bandStride+i].finish(models[i].ratio, normalization, difference)
			}
		}
		return
	}
	for i := len(models) - 1; i >= 0 && entropy > desired; i-- {
		for w := range windows {
			b := &c.bands[w*bandStride+i]
			if b.holes != holesAllowed && models[i].ratio < decibel1 {
				// FFmpeg keeps this value for all frames that follow.
				models[i].ratio = decibel1
				b.threshold = maximum(b.threshold, b.energy*decibel1)
				entropy += float32(b.activeLines*1.5) - b.entropy
			}
		}
	}
}

// finish does the last change of a threshold.
//
// Parameters:
//   - ratio: the smallest ratio of the energy to the noise.
//   - normalization: the inverse of the sum of all normalizations.
//   - difference: the difference between the entropy that the model wants and the entropy of the channel.
func (b *bandAnalysis) finish(ratio, normalization, difference float32) {
	if !(b.activeLines > 0.5) {
		return
	}
	threshold := b.threshold * libm.Exp232(b.normalization*normalization*difference/b.activeLines)
	if threshold > ratio*b.energy && b.holes == holesAvoided {
		threshold = maximum(b.threshold, ratio*b.energy)
	}
	b.threshold = threshold
}

// limit keeps the thresholds below the energy of the bands. Without the limit, the encoder can remove bands that a person can
// hear.
//
// Parameters:
//   - c: the state of the channel in the model.
//   - windows: the number of windows.
//   - starts: the starts of the bands.
//   - models: the constants of the bands.
func (m *psychoacousticModel) limit(c *analyzedChannel, windows int, starts []uint16, models []bandModel) {
	ratio, lowest := libm.Exp232(float32(log2Of10*float64(float32(-0.6)))), float32(8000)
	if m.isUnlimited || m.hasQuality {
		ratio, lowest = libm.Exp232(float32(-log2Of10)), 0
	}
	frequency := float32(m.sampleRate) / 2 / float32(1024/windows)
	for w := range windows {
		for i := range models {
			if float32(float32(starts[i])*frequency) >= lowest {
				b := &c.bands[w*bandStride+i]
				b.threshold = minimum(b.threshold, maximum(models[i].hearing, b.energy*ratio))
			}
		}
	}
}
