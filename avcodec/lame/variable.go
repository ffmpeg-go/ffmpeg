// LAME, quantization with a variable bit rate
// Copyright (c) 1999-2000 Mark Taylor
// Copyright (c) 2000-2012 Robert Hegemann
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

// Ported to Go from libmp3lame/vbrquantize.c and libmp3lame/quantize.c in LAME 3.100.

package lame

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// bandGains contains a gain for each scale factor band. A gain is the logarithm of a step, from 0 to 255.
type bandGains [maxBands]int

// variableLoop is the algorithm for a variable bit rate. It finds the gain of each band that gives the permitted noise. It is
// VBR_new_iteration_loop in LAME.
type variableLoop struct {
	bits     [15]int // The largest number of bits of a frame for each bit rate.
	channels [2][2]variableChannel
}

// variableChannel is the state of the search for one channel of a granule. It is algo_t in LAME.
type variableChannel struct {
	*granule
	coarseScales bool // Permit the large steps of the scale factors.
	low          bool // The sample rate is low.

	roots  [granuleSize]float32
	limits noiseLimits
	gains  bandGains
	least  bandGains // The smallest gain of each band. A smaller gain has values that are too large.

	largestLeast  int    // The largest number in least.
	largestInPart [3]int // The same for each part of a short block.
}

// quantize implements [rateLoop].
func (l *variableLoop) quantize(q *quantizer, f *frame) {
	var limits [2][2]int
	q.rateIndex = q.maxIndex
	mean, _ := q.startFrame()
	spare := q.limit
	for i := 1; i <= q.maxIndex; i++ {
		q.rateIndex = i
		_, l.bits[i] = q.startFrame()
	}
	q.rateIndex = q.maxIndex

	total, audible := 0, false
	for i := range q.granules {
		q.divideBits(&f.entropies[i], &limits[i], mean, false)
		if f.midSide {
			midSide(&q.parts[i])
		}
		for j := range q.channels {
			c := &l.channels[i][j]
			c.granule, c.coarseScales, c.low = &q.parts[i][j], q.noiseShaping == 2, q.granules == 1
			q.prepare(c.granule, q.maskAdjust)
			if q.limitNoise(c.granule, &f.masks[i][j], &c.limits) {
				audible = true
			}
			total += limits[i][j]
		}
	}
	largest := l.bits[q.maxIndex]
	for i := range q.granules {
		for j := range q.channels {
			if total > largest {
				limits[i][j] = limits[i][j] * largest / total
			}
			if c := &l.channels[i][j]; !q.calculateRoots(c.granule, &c.roots) {
				limits[i][j] = 0
			}
		}
	}

	used := l.encode(q, &limits)
	index := 1
	for index < q.maxIndex && used > l.bits[index] {
		index++
	}
	if audible && spare > 0 {
		// Use a higher bit rate if the reservoir can keep all unused bits.
		smallest := index
		for index = q.maxIndex; index > smallest && l.bits[index]-used > spare; index-- {
		}
	}
	q.rateIndex = index
	mean, _ = q.startFrame()
	for i := range q.granules {
		for j := range q.channels {
			q.remove(&q.parts[i][j])
		}
	}
	q.endFrame(mean)
}

// encode quantizes the granules of a frame, and returns the number of bits. It is VBR_encode_frame in LAME.
//
// Parameters:
//   - q: the quantizer.
//   - limits: the largest number of bits of each channel. Zero is for a silent channel.
func (l *variableLoop) encode(q *quantizer, limits *[2][2]int) int {
	var used [2][2]int
	total, limit, possible := 0, 0, true
	for i := range q.granules {
		sum := 0
		for j := range q.channels {
			if c := &l.channels[i][j]; limits[i][j] > 0 {
				c.constrain(&c.gains, c.findGains(q))
				q.countScales(c.granule)
				clear(c.values[:])
				c.quantizeAll()
				c.granule.bits = q.countValues(c.granule, nil)
			}
			used[i][j] = l.store(q, i, j)
			limit += limits[i][j]
			sum += used[i][j]
			possible = possible && used[i][j] <= maxChannelBits
		}
		total += sum
		possible = possible && sum <= maxGranuleBits
	}
	if possible && total <= limit {
		return total
	}

	// There are too many bits. Thus each channel gets a new limit.
	targets := l.divide(q, limits, &used, limit)
	q.shared = [2][4]bool{}
	total = 0
	for i := range q.granules {
		for j := range q.channels {
			q.parts[i][j].compression = 0
		}
	}
	for i := range q.granules {
		for j := range q.channels {
			if limits[i][j] > 0 {
				l.channels[i][j].reduce(q, targets[i][j])
			}
			total += l.store(q, i, j)
		}
	}
	return total
}

// store looks for the best coding of a channel, and returns the number of bits. It is reduce_bit_usage in LAME.
//
// Parameters:
//   - q: the quantizer.
//   - index, channel: the numbers of the granule and the channel.
func (l *variableLoop) store(q *quantizer, index, channel int) int {
	g := &q.parts[index][channel]
	q.storeScales(index, channel)
	if q.bestHuffman {
		q.divideRegions(g)
	}
	return g.bits + g.scaleBits
}

// share divides a number of bits. Each part of the result is in proportion to a root of the number that it replaces.
//
// Parameters:
//   - sizes: the numbers to replace.
//   - total: the number of bits.
//   - root: the function that calculates the root.
func share(sizes []int, total int, root func(float64) float64) {
	var weights [2]float32
	sum := float32(0)
	for i, v := range sizes {
		if v > 0 {
			weights[i] = float32(root(float64(v)))
			sum += weights[i]
		}
	}
	for i := range sizes {
		sizes[i] = 0
		if sum > 0 {
			sizes[i] = int(float32(float32(total)*weights[i]) / sum)
		}
	}
}

// balance moves bits to the other part if a part has more bits than it needs. It also limits the size of the parts.
//
// Parameters:
//   - sizes: the numbers of bits of the two parts.
//   - used: the numbers of bits that the parts need.
//   - margin: the number of bits that a part can have more than it needs.
//   - limit: the largest number of bits of a part.
func balance(sizes, used []int, margin, limit int) {
	if len(sizes) < 2 {
		return
	}
	for i := range sizes {
		if most := used[i] + margin; sizes[i] > most {
			sizes[1-i] += sizes[i] - most
			sizes[i] = most
		}
	}
	for i := range sizes {
		sizes[i] = min(sizes[i], limit)
	}
}

// divide calculates a new limit for each channel. It is a part of VBR_encode_frame in LAME.
//
// Parameters:
//   - q: the quantizer.
//   - limits: the first limits. They are the result if there is no better division.
//   - used: the number of bits that each channel used.
//   - limit: the largest number of bits of the frame.
func (l *variableLoop) divide(q *quantizer, limits, used *[2][2]int, limit int) [2][2]int {
	const channelMargin, granuleMargin = 32, 125
	fourthRoot := func(x float64) float64 { return math.Sqrt(math.Sqrt(x)) }
	targets := *used
	var sums, usedSums [2]int
	total := 0
	for i := range q.granules {
		channels, need := targets[i][:q.channels], used[i][:q.channels]
		add := func() {
			sums[i] = 0
			for _, v := range channels {
				sums[i] += v
			}
		}
		for j := range channels {
			usedSums[i] += need[j]
			channels[j] = min(channels[j], maxChannelBits)
		}
		if add(); sums[i] > maxGranuleBits {
			share(channels, maxGranuleBits, fourthRoot)
			balance(channels, need, channelMargin, maxChannelBits)
			add()
		}
		total += sums[i]
	}
	if total > limit {
		share(sums[:q.granules], limit, math.Sqrt)
		balance(sums[:q.granules], usedSums[:], granuleMargin, maxGranuleBits)
		for i := range q.granules {
			share(targets[i][:q.channels], sums[i], math.Sqrt)
			balance(targets[i][:q.channels], used[i][:], channelMargin, maxChannelBits)
		}
	}

	total = 0
	for _, t := range targets[:q.granules] {
		sum := t[0] + t[1]
		total += sum
		if max(t[0], t[1]) > maxChannelBits || sum > maxGranuleBits {
			return *limits
		}
	}
	if total > limit {
		return *limits
	}
	return targets
}

// leastGain returns the smallest gain that does not make a value too large. It is find_lowest_scalefac in LAME.
//
// Parameters:
//   - root: the largest root of the band.
func leastGain(root float32) int {
	gain, best := 128, 255
	for step := 64; ; step /= 2 {
		if float32(inverseSteps[gain]*root) <= largestValue {
			best = gain
			gain -= step
		} else {
			gain += step
		}
		if step == 0 {
			return best
		}
	}
}

// findGains selects the gain of each band, and returns the largest one. It is block_sf in LAME.
//
// Parameters:
//   - q: the quantizer.
func (c *variableChannel) findGains(q *quantizer) int {
	c.largestLeast, c.largestInPart = 0, [3]int{}
	largest, usual := 0, -1 // usual is the largest gain less than 255.
	band := 0
	for at := 0; at <= c.last; band++ {
		width := c.widths[band]
		count := min(width, c.last-at+1)
		roots := c.roots[at:][:count]
		least := leastGain(largestMagnitude.Best(roots))
		c.least[band] = least
		c.largestLeast = max(c.largestLeast, least)
		c.largestInPart[band%3] = max(c.largestInPart[band%3], least)

		gain := 255
		if band >= c.masks || width <= 2 {
			largest = max(largest, least)
			gain = largest
		} else if c.audible[band] {
			if q.noiseShaping == 0 {
				gain = guessGain(c.limits[band], count, least)
			} else {
				gain = findGain(c.spectrum[at:][:count], roots, c.limits[band], least)
			}
			if gain < 255 {
				usual = max(usual, gain)
			}
		}
		largest = max(largest, gain)
		c.gains[band] = gain
		at += width
	}
	for ; band < maxBands; band++ {
		c.gains[band], c.least[band] = largest, 0
	}
	if usual < 0 {
		return largest
	}
	for i, v := range c.gains {
		if v == 255 {
			c.gains[i] = usual
		}
	}
	return usual
}

// guessGain estimates the gain of a band from the permitted noise. It is guess_scalefac_x34 in LAME.
//
// Parameters:
//   - limit: the permitted noise.
//   - count: the number of lines.
//   - least: the smallest gain.
func guessGain(limit float32, count, least int) int {
	const factor float32 = 5.799142446
	return min(max(210+int(float32(factor*libm.Log1032(limit/float32(count)))-.5), least), 255)
}

// findGain finds the largest gain of a band that does not have too much noise. It is find_scalefac_x34 in LAME.
//
// Parameters:
//   - lines, roots: refer to quantizationNoise.
//   - limit: the permitted noise.
//   - least: the smallest gain.
func findGain(lines, roots []float32, limit float32, least int) int {
	var known, bad [256]bool
	isBad := func(gain int) bool {
		if gain < 0 || gain > 255 {
			return false
		}
		if !known[gain] {
			known[gain] = true
			bad[gain] = limit < quantizationNoise.Best(lines, roots, inverseSteps[gain], stepSizes[gain+gainsBelowZero])
		}
		return bad[gain]
	}
	gain, best := 128, -1
	for step := 64; ; step /= 2 {
		if gain <= least {
			gain += step
		} else if isBad(gain) || isBad(gain+1) || isBad(gain-1) {
			// The noise does not always increase with the gain. Thus the gains near this one must also be good.
			gain -= step
		} else {
			best = gain
			gain += step
		}
		if step == 0 {
			break
		}
	}
	if best >= 0 {
		gain = best
	}
	return max(gain, least)
}

// quantizeAll quantizes the lines of all bands. It is quantize_x34 in LAME.
func (c *variableChannel) quantizeAll() {
	for at, band := 0, 0; at <= c.last; band++ {
		count := min(c.widths[band], c.last-at+1)
		quantizeRoots.Best(c.values[at:][:count], c.roots[at:], inverseSteps[c.step(band)])
		at += c.widths[band]
	}
}

// scaleRange returns the largest scale factor of a band.
//
// Parameters:
//   - band: the number of the band.
//   - emphasis: true if the scale factors have an emphasis.
func (c *variableChannel) scaleRange(band int, emphasis bool) int {
	switch {
	case c.blockType == blockShort:
		return [3]int{15, 7, 0}[band/18]
	case emphasis && c.low:
		return [3]int{7, 3, 0}[btoi(band >= 6)+btoi(band >= 11)]
	}
	return [3]int{15, 7, 0}[btoi(band >= 11)+btoi(band >= 21)]
}

// constrain selects the parameters of a granule that give the nearest gains to the wanted ones.
//
// Parameters:
//   - gains: the wanted gains.
//   - largest: the largest one.
func (c *variableChannel) constrain(gains *bandGains, largest int) {
	differences := *gains
	if c.blockType == blockShort {
		c.selectShortScales(gains, largest)
	} else {
		c.selectLongScales(gains, largest)
	}
	gain := c.gain
	for i := range differences {
		differences[i] -= gain
	}
	c.gain = min(max(gain, 0), 255)
	if c.blockType == blockShort {
		c.setPartGains(&differences)
	}
	c.setScales(&differences)
}

// selectShortScales selects the gain and the steps of the scale factors for a short block. It is a part of short_block_constrain in
// LAME.
//
// Parameters: refer to constrain.
func (c *variableChannel) selectShortScales(gains *bandGains, largest int) {
	most, overFine, overCoarse := 0, 0, 0
	for i, v := range gains[:c.masks] {
		v = largest - v
		most = max(most, v)
		overFine = max(overFine, v-(4*14+2*c.scaleRange(i, false)))
		overCoarse = max(overCoarse, v-(4*14+4*c.scaleRange(i, false)))
	}
	over := overFine
	if c.coarseScales {
		over = min(overFine, overCoarse)
	}
	if overFine == over {
		c.coarse = 0
	} else if overCoarse == over {
		c.coarse = 1
	}
	c.gain = max(largest-min(most, over), c.largestLeast)
}

// selectLongScales selects the gain and the type of the scale factors for a long block. It is a part of long_block_constrain in LAME.
//
// Parameters: refer to constrain.
func (c *variableChannel) selectLongScales(gains *bandGains, largest int) {
	most := 0
	var over [2][2]int // The indexes are 1 for the coarse steps, and 1 for the emphasis.
	for i, v := range gains[:c.masks] {
		v = largest - v
		most = max(most, v)
		for coarse := range over {
			over[coarse][0] = max(over[coarse][0], v-c.scaleRange(i, false)<<(coarse+1))
			over[coarse][1] = max(over[coarse][1], v-(c.scaleRange(i, true)+int(mpegaudio.Emphasis[i]))<<(coarse+1))
		}
	}
	possible := true
	for coarse := range over {
		gain := max(largest-over[coarse][1], c.largestLeast)
		for i := range c.masks {
			possible = possible && gain-c.least[i] > int(mpegaudio.Emphasis[i])<<(coarse+1)
		}
		if !possible {
			over[coarse][1] = over[coarse][0]
		}
	}
	if !c.coarseScales {
		over[1] = over[0]
	}

	smallest := min(over[0][0], over[0][1], over[1][0], over[1][1])
	c.gain = max(largest-min(most, smallest), c.largestLeast)
	for i, v := range [4]int{over[0][0], over[0][1], over[1][0], over[1][1]} {
		if v == smallest {
			c.coarse, c.emphasis = i>>1, i&1 != 0
			return
		}
	}
}

// setPartGains selects the gains of the parts of a short block. It is set_subblock_gain in LAME.
//
// Parameters:
//   - differences: the differences between the wanted gains and the gain of the granule. The function adds the gains of the parts.
func (c *variableChannel) setPartGains(differences *bandGains) {
	const range1, range2 = 15, 7
	divider := min(18, c.masks)
	smallest := 7
	for part := range 3 {
		least, most := 1000, [2]int{}
		for i := part; i < maxBands; i += 3 {
			v, second := -differences[i], btoi(i >= divider)
			most[second] = max(most[second], v)
			least = min(least, v)
		}
		over := max(most[0]-range1<<(c.coarse+1), most[1]-range2<<(c.coarse+1))
		gain := max(least, 0) >> 3
		if over > 0 {
			gain = max(gain, (over+7)>>3)
		}
		if gain > 0 && c.largestInPart[part] > c.gain-8*gain {
			gain = (c.gain - c.largestInPart[part]) >> 3
		}
		gain = min(gain, 7)
		c.partGains[part] = gain
		smallest = min(smallest, gain)
	}
	for i := range differences {
		differences[i] += 8 * c.partGains[i%3]
	}
	if smallest > 0 {
		for i := range 3 {
			c.partGains[i] -= smallest
		}
		c.gain -= 8 * smallest
	}
}

// setScales calculates the scale factors. It is set_scalefacs in LAME.
//
// Parameters:
//   - differences: the differences between the wanted gains and the gains of the bands with scale factors of zero.
func (c *variableChannel) setScales(differences *bandGains) {
	shift := c.coarse + 1
	c.scales = [maxBands]int{}
	for i := range c.scaleCount {
		v, gain := differences[i], c.step(i)
		if c.emphasis && i >= 11 {
			v += int(mpegaudio.Emphasis[i]) << shift
		}
		if v < 0 {
			scale := min((1<<shift-1-v)>>shift, c.scaleRange(i, c.emphasis))
			if room := gain - c.least[i]; scale > 0 && scale<<shift > room {
				scale = room >> shift
			}
			c.scales[i] = scale
		}
	}
}

// try quantizes the granule with other gains, and returns the number of bits.
//
// Parameters:
//   - q: the quantizer.
//   - gains, largest: refer to constrain.
func (c *variableChannel) try(q *quantizer, gains *bandGains, largest int) int {
	c.constrain(gains, largest)
	q.countScales(c.granule)
	c.quantizeAll()
	c.granule.bits = q.countValues(c.granule, nil)
	return c.granule.bits + c.scaleBits
}

// bisect looks for the smallest number that gives a good result, and uses it last. The result is false if there is no such number.
//
// Parameters:
//   - low, high: the smallest and the largest number.
//   - try: this function uses a number and tells if the result is good.
func bisect(low, high int, try func(int) bool) bool {
	last, best := -1, -1
	for low <= high {
		last = (low + high) / 2
		if try(last) {
			best, high = last, last-1
		} else {
			low = last + 1
		}
	}
	if best >= 0 && best != last {
		try(best)
	}
	return best >= 0
}

// reduce increases the gains until the granule does not have too many bits. It is outOfBitsStrategy in LAME.
//
// Parameters:
//   - q: the quantizer.
//   - target: the largest number of bits.
func (c *variableChannel) reduce(q *quantizer, target int) {
	first := c.gain
	depth := 0
	for i := range c.gains {
		c.gains[i] = min(c.gains[i], first)
		depth = max(depth, 255-c.gains[i])
	}
	var work bandGains
	// tryFlat moves the gains in the direction of one gain. A part of 0 changes nothing, and a part of depth makes them equal.
	tryFlat := func(part, gain int) bool {
		largest := 0
		for i, v := range c.gains {
			if depth > 0 {
				v = min(max(v+part*(gain-v)/depth, 0), 255)
			}
			work[i] = v
			largest = max(largest, v)
		}
		return c.try(q, &work, largest) <= target
	}
	if bisect(0, depth, func(part int) bool { return tryFlat(part, first) }) ||
		bisect(first, 255, func(gain int) bool { return tryFlat(depth, gain) }) {
		return
	}
	c.raise(q, work, target)
}

// raise adds the same number to all gains. It is searchGlobalStepsizeMax in LAME.
//
// Parameters:
//   - q: the quantizer.
//   - gains: the gains.
//   - target: refer to reduce.
func (c *variableChannel) raise(q *quantizer, gains bandGains, target int) {
	first := c.gain
	try := func(gain int) bool {
		work, largest := gains, 0
		for i, v := range work {
			work[i] = min(max(v+gain-first, c.least[i]), 255)
			largest = max(largest, work[i])
		}
		size := c.try(q, &work, largest)
		return c.granule.bits == 0 || size < target
	}
	if !bisect(first, 512, try) {
		try((first + 512) / 2) // As in LAME, the result is then the first attempt.
	}
}
