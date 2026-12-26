// LAME, quantization
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 1999-2003 Takehiro Tominaga
// Copyright (c) 2000-2011 Robert Hegemann
// Copyright (c) 2001-2005 Gabriel Bouvigne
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

// Ported to Go from libmp3lame/quantize.c in LAME 3.100.

package lame

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// granule contains one channel of a granule. A granule is one half of a frame with a high sample rate, or a full frame with a
// low sample rate. It is gr_info in LAME.
type granule struct {
	// spectrum contains the output of the MDCT. The lines of a short block are in the order of the scale factor bands: all lines of
	// the first part of a band, then those of the second and of the third part.
	spectrum  [granuleSize]float32
	blockType int
	last      int // The last line that is not zero.
	audible   [maxBands]bool
	layout
	quantized
}

// layout describes the bands of a granule. Each part of a short block has its own bands.
type layout struct {
	widths      [maxBands]int // The number of lines of each band.
	parts       [maxBands]int // The part of the short block, or 3 for a long block.
	scaleCount  int           // The number of scale factors.
	firstScales int           // The number of scale factors in the first of the two groups for MPEG-1.
	masks       int           // The number of bands that have a limit for the noise.
}

// quantized is the part of a granule that is a result of the quantization.
type quantized struct {
	values      [granuleSize]int32 // The absolute values.
	scales      [maxBands]int      // The scale factors.
	partition   *[4]uint8          // The numbers of scale factors with the same size, for low sample rates.
	sizes       [4]int             // The number of bits of these scale factors.
	largest     float32            // The largest root. Refer to quantizer.countBits.
	gain        int
	partGains   [4]int // The gains of the parts of a short block. The last one is zero, and is for long blocks.
	emphasis    bool   // Add numbers from a table to the scale factors.
	coarse      int    // 1 for scale factors with large steps.
	compression int    // The number that gives the sizes of the scale factors.
	scaleBits   int    // The number of bits of the scale factors.
	regions
}

// step returns the gain of a band.
//
// Parameters:
//   - band: the number of the band.
func (g *granule) step(band int) int {
	scale := g.scales[band]
	if g.emphasis {
		scale += int(mpegaudio.Emphasis[band])
	}
	return g.gain - scale<<(g.coarse+1) - g.partGains[g.parts[band]]*8
}

// newLayouts calculates the bands for long and for short blocks.
//
// Parameters:
//   - s: the settings of the encoder.
func newLayouts(s *settings) (t [2]layout) {
	long, short := &t[0], &t[1]
	long.scaleCount, long.firstScales = longScales(s.sampleRate), 11
	long.masks = long.scaleCount + btoi(s.highBand)
	for i := range longBands {
		long.widths[i], long.parts[i] = s.long[i+1]-s.long[i], 3
	}
	short.scaleCount = 3 * shortScales(s.sampleRate)
	short.firstScales = short.scaleCount - 18
	short.masks = short.scaleCount + 3*btoi(s.highBand)
	for i := range maxBands {
		short.widths[i], short.parts[i] = s.short[i/3+1]-s.short[i/3], i%3
	}
	return t
}

// frame contains the data of a frame from the analysis.
type frame struct {
	midSide   bool          // The two channels are mid and side.
	masks     [2][]masking  // The results of the psychoacoustic model for each channel of the granules.
	entropies [2][2]float32 // The perceptual entropies.
	sideShare [2]float32    // The energy of the side channel divided by the energy of both channels, for each granule.
}

// quantizer selects the steps for the frequencies, and has the memory for it.
type quantizer struct {
	*settings
	reservoir

	quiet        *quietThreshold
	decay        float32 // The decrease of the permitted noise from one part of a short block to the next one.
	longFactors  [longBands]float32
	shortFactors [shortBands]float32
	layouts      [2]layout
	divisions    *[granuleSize/2 + 1][2]uint8
	loop         rateLoop

	parts  [2][2]granule // The indexes are the granule and the channel.
	shared [2][4]bool    // The groups of scale factors that the second granule copies, for each channel.

	lastGains [2]int // The gain of the last granule of each channel, which is the first value of the next search.
	lastSteps [2]int // The first step of the next search.

	// maskFactor is a factor for the masking thresholds. The psychoacoustic model of the next frame uses it. It is masking_lower in
	// LAME.
	maskFactor float32

	// These fields are buffers.
	half [maxBands]bool // Set the small values of these bands to zero. It is pseudohalf in LAME.
	work granule
}

// newQuantizer makes a quantizer. It is iteration_init in LAME.
//
// Parameters:
//   - s: the settings of the encoder.
func newQuantizer(s *settings) *quantizer {
	q := &quantizer{
		settings: s, quiet: newQuietThreshold(s), layouts: newLayouts(s), divisions: newDivisions(&s.long),
		loop:      [...]rateLoop{constantRate: constantLoop{}, averageRate: averageLoop{}, variableRate: new(variableLoop)}[s.control],
		lastGains: [2]int{180, 180}, lastSteps: [2]int{4, 4}, maskFactor: 1,
		decay: float32(libm.Exp(-math.Ln10 / (0.01 * float64(s.sampleRate) / (granuleSize / 3)))),
	}
	q.rateIndex = s.constantIndex
	// Each group of bands has a correction of the permitted noise in dB.
	corrections := [4][2]float32{{-0.5, -2}, {-0.25, -1}, {-0.025, -0.05}, {0.5 + s.highAdjust, 0.5 + s.highAdjust}}
	for i := range q.longFactors {
		group := btoi(i > 6) + btoi(i > 13) + btoi(i > 20)
		q.longFactors[i] = libm.Pow32(10, corrections[group][0]*0.1)
	}
	for i := range q.shortFactors {
		group := btoi(i > 2) + btoi(i > 6) + btoi(i > 11)
		q.shortFactors[i] = libm.Pow32(10, corrections[group][1]*0.1)
	}
	return q
}

// rateLoop is an algorithm that quantizes a frame for one method to control the bit rate.
type rateLoop interface {
	// quantize calculates the values of all granules, and selects the bit rate of the frame.
	//
	// Parameters:
	//   - q: the quantizer.
	//   - f: the data from the analysis.
	quantize(q *quantizer, f *frame)
}

// midSide changes the channels of a granule from left and right to mid and side.
//
// Parameters:
//   - parts: the channels.
func midSide(parts *[2]granule) {
	const factor = float32(math.Sqrt2 * 0.5)
	left, right := &parts[0].spectrum, &parts[1].spectrum
	for i, l := range left {
		r := right[i]
		left[i], right[i] = (l+r)*factor, (l-r)*factor
	}
}

// prepare sets a granule to its first state, and selects maskFactor. It is init_outer_loop in LAME.
//
// Parameters:
//   - g: the granule.
//   - adjust: the correction of the masking thresholds in dB.
func (q *quantizer) prepare(g *granule, adjust float32) {
	q.maskFactor = float32(math.Pow(10, float64(adjust)*0.1))
	g.layout = q.layouts[btoi(g.blockType == blockShort)]
	g.quantized = quantized{gain: middleGain, partition: &mpegaudio.LowRateFactors[0][0]}
	g.last = granuleSize - 1
	if g.blockType != blockShort {
		return
	}
	lines, at := g.spectrum, 0
	for i := range shortBands {
		for part := range 3 {
			for j := q.short[i]; j < q.short[i+1]; j++ {
				g.spectrum[at] = lines[3*j+part]
				at++
			}
		}
	}
}

// calculateRoots calculates v^(3/4) of each line. The result is false if the granule is silent. It is init_xrpow in LAME.
//
// Parameters:
//   - g: the granule.
//   - roots: the function writes the results here.
func (q *quantizer) calculateRoots(g *granule, roots *[granuleSize]float32) bool {
	clear(roots[g.last:])
	g.largest = calculatePowers.Best(roots[:g.last+1], g.spectrum[:g.last+1])
	const audible float32 = 1e-20
	sum := float32(0)
	for i := 0; sum <= audible; i++ {
		if i > g.last {
			clear(g.values[:])
			return false
		}
		sum += float32(math.Abs(float64(g.spectrum[i])))
	}
	for i := range g.masks {
		q.half[i] = q.substep
	}
	return true
}

// searchGain finds the smallest gain for a number of bits. It is bin_search_StepSize in LAME.
//
// Parameters:
//   - g: the granule.
//   - roots: refer to quantizer.countBits.
//   - channel: the number of the channel.
//   - target: the largest number of bits.
func (q *quantizer) searchGain(g *granule, roots *[granuleSize]float32, channel, target int) {
	start, step := q.lastGains[channel], q.lastSteps[channel]
	g.gain = start
	target -= g.scaleBits
	size, direction, reduce := 0, 0, false
	for {
		size = q.countBits(g, roots, nil)
		if step == 1 || size == target {
			break
		}
		next := -1
		if size > target {
			next = 1
		}
		// The steps become smaller after the first change of the direction.
		reduce = reduce || direction == -next
		if reduce {
			step /= 2
		}
		direction = next
		g.gain += next * step
		if g.gain < 0 || g.gain > 255 {
			g.gain, reduce = min(max(g.gain, 0), 255), true
		}
	}
	for size > target && g.gain < 255 {
		g.gain++
		size = q.countBits(g, roots, nil)
	}
	q.lastSteps[channel] = 2
	if start-g.gain >= 4 {
		q.lastSteps[channel] = 4
	}
	q.lastGains[channel] = g.gain
	g.bits = size
}

// better tells if a result is better than the best one until now. It is quant_compare in LAME.
//
// Parameters:
//   - best: the best result.
func (r *noiseResult) better(best *noiseResult) bool {
	if best.audible > 0 {
		return r.squares < best.squares || r.squares == best.squares && r.bits < best.bits
	}
	return r.largest < 0 && float32(r.largest*10)+float32(r.bits) <= float32(best.largest*10)+float32(best.bits) &&
		r.bits < best.bits
}

// search looks for the scale factors that give the least audible noise with a number of bits. It is outer_loop in LAME.
//
// Parameters:
//   - g: the granule.
//   - limits: the permitted noise.
//   - roots: refer to quantizer.countBits. The function changes them.
//   - channel: the number of the channel.
//   - target: the largest number of bits.
func (q *quantizer) search(g *granule, limits *noiseLimits, roots *[granuleSize]float32, channel, target int) {
	q.searchGain(g, roots, channel, target)
	if q.noiseShaping == 0 {
		return
	}
	var history noiseHistory
	var distortion noiseLimits
	best := g.measureNoise(limits, &distortion, &history)
	best.bits = g.bits
	work := &q.work
	*work = *g

	patience := 3 // The number of attempts without an improvement.
	if q.substep {
		patience = 20
	}
	previous := math.MaxInt // The number of bits before the last improvement.
	for age := 0; ; {
		if !q.shapeNoise(work, &distortion, roots) || work.scaleBits >= target ||
			!q.raiseGain(work, roots, &history, target-work.scaleBits) ||
			best.audible == 0 && !q.raiseGain(work, roots, &history, previous) {
			return
		}
		result := work.measureNoise(limits, &distortion, &history)
		result.bits = work.bits
		if result.better(&best) {
			previous, best, age = g.bits, result, 0
			g.quantized = work.quantized
		} else if !q.fullSearch {
			if age++; age > patience && best.audible == 0 {
				return
			}
		}
		if work.gain+work.coarse >= 255 {
			return
		}
	}
}

// raiseGain increases the gain until the values do not have too many bits. The result is false if this is not possible.
//
// Parameters:
//   - g: the granule.
//   - roots, history: refer to countBits.
//   - limit: the largest number of bits.
func (q *quantizer) raiseGain(g *granule, roots *[granuleSize]float32, history *noiseHistory, limit int) bool {
	for ; g.gain <= 255-g.coarse; g.gain++ {
		if g.bits = q.countBits(g, roots, history); g.bits <= limit {
			return true
		}
	}
	return false
}

// amplify multiplies the roots of a band.
//
// Parameters:
//   - roots: the roots of the band.
//   - factor: the factor.
func (g *granule) amplify(roots []float32, factor float32) {
	g.largest = max(g.largest, amplifyRoots.Best(roots, factor))
}

// coarseFactor is the change of a root when a scale factor with fine steps increases by one: 2^(3/8).
const coarseFactor = float32(1.29683955465100964055)

// amplifyBands increases the scale factors of the bands with much noise. It is amp_scalefac_bands in LAME.
//
// Parameters:
//   - g: the granule.
//   - distortion: the noise divided by the permitted noise.
//   - roots: refer to countBits.
func (q *quantizer) amplifyBands(g *granule, distortion *noiseLimits, roots *[granuleSize]float32) {
	factor := coarseFactor
	if g.coarse != 0 {
		factor = 1.68179283050742922612
	}
	trigger := max(0, slices.Max(distortion[:g.scaleCount]))
	switch {
	case q.amplification == 2:
	case trigger <= 1:
		trigger = float32(float64(trigger) * .95)
	case q.amplification == 1:
		trigger = float32(math.Sqrt(float64(trigger)))
	default:
		trigger = 1
	}
	at := 0
	for i := range g.scaleCount {
		start := at
		at += g.widths[i]
		if distortion[i] < trigger {
			continue
		}
		if q.substep {
			if q.half[i] = !q.half[i]; !q.half[i] && q.amplification == 2 {
				return
			}
		}
		g.scales[i]++
		g.amplify(roots[start:at], factor)
		if q.amplification == 2 {
			return
		}
	}
}

// useCoarseScales changes the scale factors to large steps. It is inc_scalefac_scale in LAME.
//
// Parameters:
//   - roots: refer to quantizer.countBits.
func (g *granule) useCoarseScales(roots *[granuleSize]float32) {
	at := 0
	for i := range g.scaleCount {
		start, scale := at, g.scales[i]
		at += g.widths[i]
		if g.emphasis {
			scale += int(mpegaudio.Emphasis[i])
		}
		if scale&1 != 0 {
			scale++
			g.amplify(roots[start:at], coarseFactor)
		}
		g.scales[i] = scale >> 1
	}
	g.emphasis, g.coarse = false, 1
}

// raisePartGains increases the gains of the parts of a short block that have large scale factors. The result is false if a gain is
// too large. It is inc_subblock_gain in LAME.
//
// Parameters:
//   - roots: refer to quantizer.countBits.
func (g *granule) raisePartGains(roots *[granuleSize]float32) bool {
	for part := range 3 {
		var largest [2]int
		for i := part; i < g.scaleCount; i += 3 {
			second := btoi(i >= g.firstScales)
			largest[second] = max(largest[second], g.scales[i])
		}
		if largest[0] < 16 && largest[1] < 8 {
			continue
		}
		if g.partGains[part] >= 7 {
			return false
		}
		g.partGains[part]++
		at := 0
		for i := part; i < maxBands; i += 3 {
			width := g.widths[i]
			band := roots[at+width*part:][:width]
			at += 3 * width
			if i >= g.scaleCount {
				g.amplify(band, inverseSteps[202]) // This band has no scale factor.
				break
			}
			scale := g.scales[i] - 4>>g.coarse
			g.scales[i] = max(scale, 0)
			if scale < 0 {
				g.amplify(band, inverseSteps[middleGain+scale<<(g.coarse+1)])
			}
		}
	}
	return true
}

// allAmplified tells if there is no band that has its first gain. More scale factors would then not change the noise. It is
// loop_break in LAME.
func (g *granule) allAmplified() bool {
	for i, scale := range g.scales[:g.scaleCount] {
		if scale+g.partGains[g.parts[i]] == 0 {
			return false
		}
	}
	return true
}

// shapeNoise changes the scale factors to make the noise less audible. The result is false if it is not possible. It is
// balance_noise in LAME.
//
// Parameters: refer to amplifyBands.
func (q *quantizer) shapeNoise(g *granule, distortion *noiseLimits, roots *[granuleSize]float32) bool {
	q.amplifyBands(g, distortion, roots)
	if g.allAmplified() {
		return false
	}
	if q.countScales(g) {
		return true
	}
	if q.noiseShaping < 2 {
		return false
	}
	// A scale factor is too large. There are two methods to make the scale factors smaller.
	q.half = [maxBands]bool{}
	if g.coarse == 0 {
		g.useCoarseScales(roots)
	} else if g.blockType != blockShort || !g.raisePartGains(roots) || g.allAmplified() {
		return false
	}
	return q.countScales(g)
}

// finish stores a granule after the search, and removes its bits from the reservoir. It is iteration_finish_one in LAME.
//
// Parameters:
//   - index: the number of the granule in the frame.
//   - channel: the number of the channel.
func (q *quantizer) finish(index, channel int) {
	g := &q.parts[index][channel]
	q.storeScales(index, channel)
	if q.bestHuffman {
		q.divideRegions(g)
	}
	q.remove(g)
}

// maskAdjustment returns the correction of the masking thresholds for a granule in dB.
//
// Parameters:
//   - g: the granule.
func (q *quantizer) maskAdjustment(g *granule) float32 {
	if g.blockType == blockShort {
		return q.maskAdjustS
	}
	return q.maskAdjust
}

// constantLoop is the algorithm for a constant bit rate. It is CBR_iteration_loop in LAME.
type constantLoop struct{}

// quantize implements [rateLoop].
func (constantLoop) quantize(q *quantizer, f *frame) {
	var limits noiseLimits
	var roots [granuleSize]float32
	var targets [2]int
	mean, _ := q.startFrame()
	for i := range q.granules {
		limit := q.divideBits(&f.entropies[i], &targets, mean, i > 0)
		if f.midSide {
			midSide(&q.parts[i])
			favorMid(&targets, f.sideShare[i], mean, limit)
		}
		for j := range q.channels {
			g := &q.parts[i][j]
			q.prepare(g, q.maskAdjustment(g))
			if q.calculateRoots(g, &roots) {
				q.limitNoise(g, &f.masks[i][j], &limits)
				q.search(g, &limits, &roots, j, targets[j])
			}
			q.finish(i, j)
		}
	}
	q.endFrame(mean)
}

// averageLoop is the algorithm for an average bit rate. It is ABR_iteration_loop in LAME.
type averageLoop struct{}

// targets calculates the number of bits for each channel. It is calc_target_bits in LAME.
//
// Parameters: refer to quantize.
func (averageLoop) targets(q *quantizer, f *frame) (targets [2][2]int, silent int) {
	q.rateIndex = q.maxIndex
	_, limit := q.startFrame()
	q.rateIndex = 1
	parts := q.granules * q.channels
	silent = (q.currentBits() - q.sideSize*8) / parts
	mean := (q.bitRate*granuleSize*q.granules*1000/q.sampleRate - q.sideSize*8) / parts
	ratio := float32(float64(q.sampleRate*16*q.channels) / (1e3 * float64(q.bitRate)))
	factor := float32(.93 + float64(.07*(11.0-float64(ratio))/(11.0-5.5)))
	factor = min(max(factor, .90), 1)

	total := 0
	for i := range q.granules {
		t, sum := &targets[i], 0
		for j := range q.channels {
			t[j] = int(factor * float32(mean))
			if entropy := f.entropies[i][j]; entropy > 700 {
				more := int(float64(entropy-700) / 1.4)
				if q.parts[i][j].blockType == blockShort {
					more = max(more, mean/2)
				}
				t[j] += max(min(more, mean*3/2), 0)
			}
			t[j] = min(t[j], maxChannelBits)
			sum += t[j]
		}
		if sum > maxGranuleBits {
			for j := range q.channels {
				t[j] = t[j] * maxGranuleBits / sum
			}
		}
		if f.midSide {
			favorMid(t, f.sideShare[i], mean*q.channels, maxGranuleBits)
		}
		for j := range q.channels {
			t[j] = min(t[j], maxChannelBits)
			total += t[j]
		}
	}
	if total > limit && total > 0 {
		for i := range q.granules {
			for j := range q.channels {
				targets[i][j] = targets[i][j] * limit / total
			}
		}
	}
	return targets, silent
}

// quantize implements [rateLoop].
func (l averageLoop) quantize(q *quantizer, f *frame) {
	var limits noiseLimits
	var roots [granuleSize]float32
	targets, silent := l.targets(q, f)
	for i := range q.granules {
		if f.midSide {
			midSide(&q.parts[i])
		}
		for j := range q.channels {
			g := &q.parts[i][j]
			q.prepare(g, q.maskAdjustment(g))
			if q.calculateRoots(g, &roots) {
				if !q.limitNoise(g, &f.masks[i][j], &limits) {
					targets[i][j] = silent
				}
				q.search(g, &limits, &roots, j, targets[i][j])
			}
			q.finish(i, j)
		}
	}
	mean := 0
	for q.rateIndex = 1; q.rateIndex <= q.maxIndex; q.rateIndex++ {
		var limit int
		if mean, limit = q.startFrame(); limit >= 0 {
			break
		}
	}
	q.endFrame(mean)
}
