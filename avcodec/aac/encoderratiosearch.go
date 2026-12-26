// Search for lambda and the scale factors with the noise ratio in the AAC encoder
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

// Ported to Go from libavcodec/aaccoder_nmr.h and libavcodec/aacencdsp.c in FFmpeg 9.1.

package aac

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	// coarseStep is the difference between two scale factors in the first part of the search.
	coarseStep = 8

	// noiseBits is the approximate number of bits that a band with noise needs.
	noiseBits = 9

	// maxSearchBits is the largest number of bits of a channel in the search.
	maxSearchBits = 5800

	// finestLambda and coarsestLambda are the limits of lambda.
	finestLambda   = 1e-9
	coarsestLambda = 1e4

	// corridor is the largest ratio between lambda and its center.
	corridor = 1.5

	// lambdaStep and steadyStep are the largest ratios between the lambdas of two frames. The second one is for a frame with
	// short windows after another such frame. A person can hear faster changes of the quality.
	lambdaStep = 1.6
	steadyStep = 1.15

	// edgeCount is the size of the table with the costs for the differences of scale factors.
	edgeCount = 2 * candidates
)

// followPath is one step of the Viterbi algorithm. Refer to [followPathPlain].
var followPath = kernel.New(followPathPlain)

// followPathPlain finds the best candidate of the previous band for each candidate of a band.
//
// Parameters:
//   - costs: gets the cost of the best path to each candidate. The length is a multiple of 8.
//   - origins: gets the best candidate of the previous band.
//   - previous: the costs of the candidates of the previous band.
//   - node: the costs of the candidates of the band.
//   - edges: the costs for the differences. The index is the number of a candidate minus the number of the candidate in the
//     previous band, plus candidates. If a difference is not possible, the cost is infinity.
func followPathPlain(costs []float32, origins []uint8, previous, node, edges []float32) {
	for i := range costs {
		best, origin := float32(math.MaxFloat32), -1
		row := edges[candidates+i-len(previous)+1:][:len(previous)]
		for j, cost := range previous {
			if v := cost + row[len(row)-1-j]; v < best {
				best, origin = v, j
			}
		}
		if origin < 0 {
			costs[i], origins[i] = math.MaxFloat32, 0
		} else {
			costs[i], origins[i] = node[i]+best, uint8(origin)
		}
	}
}

// choose selects the best candidate of each band for a lambda. The result is the number of bits.
//
// Parameters:
//   - p: the channel.
//   - step: the difference between two candidates.
//   - lambda: the weight of the bits.
func (r *ratioCoder) choose(p *ratioChannel, step int, lambda float32) int {
	if len(p.active) == 0 {
		return 0
	}
	var lengths [2*maxScaleStep + 1]float32
	for i := range lengths {
		lengths[i] = lambda * float32(scaleLengths[i])
	}
	costs, node := r.costs[:], r.node[:]
	var last *ratioBand
	for k, n := range p.active {
		b := &p.bands[n]
		for i, ratio := range b.ratios[:b.count] {
			node[i] = ratio + float32(lambda*b.bits[i])
		}
		if k == 0 {
			copy(costs, node[:b.count])
			last = b
			continue
		}
		base := b.first - last.first + maxScaleStep
		count := (b.count + 7) &^ 7 // The vector version calculates 8 candidates at a time.
		for i := 1 - last.count; i < count; i++ {
			edge := float32(math.Inf(1))
			if at := base + i*step; at >= 0 && at < len(lengths) {
				edge = lengths[at]
			}
			r.edges[candidates+i] = edge
		}
		copy(r.previous[:], costs[:last.count])
		followPath.Best(costs[:count], r.origins[k][:], r.previous[:last.count], node, r.edges[:])
		last = b
	}
	last.chosen = 0
	best := float32(math.MaxFloat32)
	for i, cost := range costs[:last.count] {
		if cost < best {
			best, last.chosen = cost, i
		}
	}
	for k := len(p.active) - 1; k > 0; k-- {
		p.bands[p.active[k-1]].chosen = int(r.origins[k][p.bands[p.active[k]].chosen])
	}
	return p.bits(step)
}

// ratioGroup is a group of channels that have the same lambda.
type ratioGroup struct {
	*ratioCoder
	parts    []*ratioChannel
	count    int     // The number of channels. Some of them possibly have no data.
	step     int     // The difference between two candidates.
	lambda   float32 // The lambda of the last test.
	target   int     // The correct number of bits.
	hasShort bool    // True if a channel has short windows.
}

// try selects the best candidates for a lambda. The result is the number of bits.
//
// Parameters:
//   - lambda: the weight of the bits.
func (g *ratioGroup) try(lambda float32) int {
	g.lambda = lambda
	total := 0
	for _, p := range g.parts {
		total += g.choose(p, g.step, lambda)
	}
	return total
}

// bits returns the number of bits for the present candidates.
func (g *ratioGroup) bits() int {
	total := 0
	for _, p := range g.parts {
		total += p.bits(g.step)
	}
	return total
}

// divide finds a lambda with a binary search on a logarithmic scale.
//
// Parameters:
//   - low, high: the limits.
//   - tests: the number of tests.
//   - next: examines the result of a test. The value is the number of bits. The function returns true if lambda must be larger, and
//     false in its second result to stop.
func (g *ratioGroup) divide(low, high float32, tests int, next func(bits int) (isLarger, continues bool)) {
	for ; tests > 0; tests-- {
		bits := g.try(root(low * high))
		if tests == 1 {
			return
		}
		isLarger, continues := next(bits)
		if !continues {
			return
		}
		if isLarger {
			low = g.lambda
		} else {
			high = g.lambda
		}
	}
}

// fit finds the lambda for a number of bits. The result is the number of bits after the search.
//
// Parameters:
//   - bits: the largest number of bits.
//   - low, high: the limits of lambda.
//   - tests: the number of tests.
func (g *ratioGroup) fit(bits int, low, high float32, tests int) int {
	g.divide(low, high, tests, func(used int) (bool, bool) { return used > bits, true })
	return g.bits()
}

// fitRatio finds the lambda for a mean ratio of the noise to the threshold.
//
// Parameters:
//   - ratio: the binary logarithm of the ratio.
//   - low, high: the limits of lambda.
//   - tests: the number of tests.
func (g *ratioGroup) fitRatio(ratio, low, high float32, tests int) {
	g.divide(low, high, tests, func(int) (bool, bool) {
		mean, isValid := g.meanRatio()
		return !(mean > ratio), isValid
	})
}

// levels calls a function for each band that the search uses.
//
// Parameters:
//   - yield: gets the channel and the band. It returns false to stop.
func (g *ratioGroup) levels(yield func(p *ratioChannel, b *ratioBand) bool) {
	for _, p := range g.parts {
		for _, n := range p.active {
			if !yield(p, &p.bands[n]) {
				return
			}
		}
	}
}

// meanRatio returns the mean of the binary logarithm of the ratio of the noise to the mask. The second result is false if there
// are no bands.
func (g *ratioGroup) meanRatio() (float32, bool) {
	sum, count := float32(0), 0
	for _, b := range g.levels {
		if b.mask > 0 && b.threshold > 0 {
			// Quiet bands can have much less noise than necessary. The limit prevents an effect on the other bands.
			sum += maximum(libm.Log232(maximum(b.distortion()/b.mask, 1e-6)), -4)
			count++
		}
	}
	return sum / float32(count), count > 0
}

// searchGroup selects the scale factors of some channels.
//
// Parameters:
//   - parts: the channels with data.
//   - count: the number of channels.
func (r *ratioCoder) searchGroup(parts []*ratioChannel, count int) {
	g := &ratioGroup{ratioCoder: r, parts: parts, count: count, step: coarseStep}
	for _, p := range parts {
		g.hasShort = g.hasShort || p.c.isShort()
	}
	last := &r.lastLambda
	if len(parts) == 1 && r.e.channels > 1 {
		// Each channel must have its own value. If not, one channel limits the lambda of the other one.
		last = &r.channels[parts[0].channel].lastLambda
		if *last <= 0 {
			*last = r.lastLambda
		}
	}
	g.setTarget()

	usesRatio := r.e.isQualityTarget()
	isTypical := false // True if the lambda of this frame is useful for the next frames.
	var wanted, correction float32
	switch {
	case usesRatio:
		isTypical = g.searchQuality(last)
		g.limitQuality(last)
	case r.usesReservoir() && r.usesCenter:
		wanted, correction = g.searchWithCenter()
	default:
		g.searchSize()
		if r.usesReservoir() {
			g.spendReservoir()
		}
	}
	lambda := g.lambda
	if !usesRatio || isTypical {
		for _, p := range parts {
			p.memory.lambda = lambda
		}
	}
	g.updateAverages()
	if !usesRatio && r.usesReservoir() {
		if r.usesCenter {
			// The center follows the lambda that the sound needs, without the effect of the reservoir.
			center := r.center * libm.Pow32(wanted/correction/r.center, 0.1)
			r.center = clip(center, 1e-6, coarsestLambda)
		} else if slices.ContainsFunc(parts, func(p *ratioChannel) bool { return len(p.bands) >= 8 }) {
			// This is the first frame that is not almost silent.
			r.center = clip(lambda, 1e-4, coarsestLambda)
			r.lastLambda = r.center
		}
	}
	replaced := 0
	for _, p := range parts {
		replaced += p.findNoise(lambda)
	}
	if replaced > 0 {
		if usesRatio || r.usesReservoir() && r.usesCenter {
			g.try(lambda)
		} else {
			g.fit(g.target-replaced*noiseBits, finestLambda, coarsestLambda, 14)
		}
	}
	for _, p := range parts {
		p.memory.wasNoise = bandTable[bool]{}
		for i := range p.bands {
			p.memory.wasNoise[p.bands[i].index] = p.bands[i].isNoise
		}
		r.finish(p)
	}
}

// setTarget calculates the correct number of bits.
func (g *ratioGroup) setTarget() {
	e := g.e
	allocation, rate := e.model.allocation, e.exactFrameBits()
	switch {
	case allocation < 0:
		divisor := e.channels
		if e.hasQuality {
			divisor = 2
		}
		g.target = int(rate / float64(divisor) * float64(e.lambda/neutralLambda) * float64(g.count))
	case !g.usesReservoir():
		g.target = int(float32(allocation) * (e.lambda / e.usualQuality()) * float32(g.count))
	case g.usesCenter:
		// Use a part of the reservoir, but not more than 30% of the usual size.
		change := min(max(float64(g.reservoir)/2, -0.3*rate), 0.3*rate)
		g.target = int((rate + change) * float64(g.count) / float64(e.channels))
	default:
		g.target = int(rate * float64(g.count) / float64(e.channels))
	}
	g.target = min(g.target, maxSearchBits*g.count)
	if g.hasSide {
		side := int(g.side * float32(g.count) / float32(e.channels))
		g.target = min(max(g.target-side, 64), maxSearchBits*g.count)
	}
	if g.burst > 1 {
		additional := int(float32(g.target) * (g.burst - 1))
		available := max(0, g.share(g.reservoir+g.reserve/2, g.count))
		g.target = min(max(g.target+min(additional, available), 64), 6800*g.count)
	}
}

// largestSize returns the largest number of bits that the decoder can read.
//
// Parameters:
//   - lambda: the first lambda of the encoder. If the current one is smaller, the last attempt was too large.
func (g *ratioGroup) largestSize(lambda float32) int {
	return min(max(int(maxSearchBits*minimum(1, g.e.lambda/lambda)), 256), maxSearchBits) * g.count
}

// largestShare returns the largest number of bits that the reservoir permits.
func (g *ratioGroup) largestShare() int {
	return min(g.largestSize(neutralLambda), g.share(g.reservoir+g.frameBits+g.reserve, g.count))
}

// refine tests more scale factors near the best ones.
func (g *ratioGroup) refine() {
	reach := coarseStep - g.e.speed
	for _, p := range g.parts {
		if len(p.active) == 0 {
			continue
		}
		toPowers.Best(g.e.quantizer.powers[:], p.c.coefficients[:])
		g.e.quantizer.reset()
		for i := range p.bands {
			b := &p.bands[i]
			b.first = min(max(b.scale(coarseStep)-reach, b.lowest), maxScale)
			g.test(p, b, 1, min(candidates, 2*reach+1))
			b.count = max(1, b.count)
		}
	}
	g.step = 1
}

// searchSize finds the lambda for the correct number of bits.
func (g *ratioGroup) searchSize() {
	last := g.parts[0].memory.lambda
	if last > 0 {
		g.fit(g.target, last/32, last*32, 5)
	}
	if !(last > 0) || g.lambda < last/16 || g.lambda > last*16 {
		g.fit(g.target, finestLambda, coarsestLambda, 7)
	}
	g.refine()
	g.fit(g.target, g.lambda/16, g.lambda*16, 9)
}

// spendReservoir makes the frame larger if the reservoir does not have sufficient space for the bits that remain. The result is
// true if it changed lambda.
func (g *ratioGroup) spendReservoir() {
	space := g.reserve - g.reservoir
	if bits := g.share(g.frameBits-space, g.count); g.bits() < bits {
		g.fit(bits, g.lambda/64, g.lambda, 8)
	}
}

// searchWithCenter finds a lambda near the center. The results are the lambda that the sound needs, and the factor for the center
// that comes from the reservoir.
func (g *ratioGroup) searchWithCenter() (wanted, correction float32) {
	// With an empty reservoir, lambda must be larger.
	correction = libm.Exp232(-0.5 * float32(g.reservoir) / float32(g.e.exactFrameBits()))
	center := g.center * correction
	low := center / corridor
	if g.hasShort && g.burst > 1 {
		low /= g.burst
	}
	bits := g.fit(g.target, low, center*corridor, 3)
	if most := g.largestShare(); bits > most {
		// Do not increase lambda too much, because this frame would have a very low quality.
		const largestStep = 3
		bits = g.fit(most, g.lambda, g.lambda*largestStep, 7)
		if bits > most && g.reservoir <= -(g.reserve*9/10) {
			// The reservoir is empty. The limit increases with each such frame.
			g.isFull = true
			bits = g.fit(most, g.lambda, g.lambda*float32(largestStep*(1+min(g.fullFrames, 8))), 7)
		}
		if largest := g.largestSize(neutralLambda); bits > largest {
			g.fit(largest, g.lambda, coarsestLambda, 7)
		}
	}
	g.refine()
	bits = g.fit(g.target, g.lambda/2, g.lambda*2, 4)
	wanted = g.lambda

	most := g.largestShare()
	if bits > most {
		g.fit(most, g.lambda, coarsestLambda, 8)
	}
	// FFmpeg uses the size before the limit here.
	space := g.reserve - g.reservoir
	if least := g.share(g.frameBits-space, g.count); bits < least {
		g.fit(least, g.lambda/64, g.lambda, 8)
	}
	if last := g.lastLambda; last > 0 {
		up, down := float32(lambdaStep), float32(lambdaStep)
		if g.hasShort && g.wasShort {
			up, down = steadyStep, steadyStep
		}
		if g.hasShort && g.burst > 1 {
			down = lambdaStep * g.burst
		}
		if g.lambda > last*up || g.lambda < last/down {
			if g.try(clip(g.lambda, last/down, last*up)) > most {
				g.fit(most, g.lambda, coarsestLambda, 8)
			}
		}
	}
	g.lastLambda = g.lambda
	return wanted, correction
}

// searchQuality finds the lambda for the quality. The result is true if the lambda is useful for the next frames.
//
// Parameters:
//   - last: the lambda of the last usual frame. The function changes it.
func (g *ratioGroup) searchQuality(last *float32) (isTypical bool) {
	target := g.average.target
	if g.e.hasQuality {
		quality := float32(1)
		if g.e.quality > 0 {
			quality = float32(g.e.quality) / scaleOfQuality
		}
		target = maximum(usualRatio-float32(1.2*libm.Log232(quality)), -3.8)
	}
	if g.hasShort {
		g.searchShort(target, minimum(*last, coarsestLambda))
		return false
	}
	previous := minimum(g.parts[0].memory.lambda, coarsestLambda)
	if previous > 0 {
		g.fitRatio(target, previous/32, minimum(previous*32, coarsestLambda), 7)
	}
	if !(previous > 0) || g.lambda < previous/16 || g.lambda > previous*16 {
		g.fitRatio(target, finestLambda, coarsestLambda, 14)
	}
	g.refine()
	g.fitRatio(target, g.lambda/32, minimum(g.lambda*32, coarsestLambda), 9)

	// A frame that is almost silent does not get near the target. Its lambda is not correct for other frames.
	mean, isValid := g.meanRatio()
	active := 0
	for _, p := range g.parts {
		active += len(p.active)
	}
	if active < 8 || !isValid || !(mean > target-0.5 && mean < target+0.5) {
		return false
	}
	if *last > 0 && (g.lambda > *last*lambdaStep || g.lambda < *last/lambdaStep) {
		g.try(clip(g.lambda, *last/lambdaStep, *last*lambdaStep))
	}
	*last, g.lastLambda = g.lambda, g.lambda
	return true
}

// searchShort finds the lambda for the quality of a frame with short windows. The measured ratio of such a frame is larger than
// what a person hears. Thus, lambda stays near the one of the last long windows.
//
// Parameters:
//   - target: the binary logarithm of the ratio of the noise to the mask.
//   - last: the lambda of the last usual frame, or 0.
func (g *ratioGroup) searchShort(target, last float32) {
	limit := func() {
		if !(last > 0) {
			return
		}
		up := float32(lambdaStep)
		if g.wasShort {
			up = steadyStep
		}
		if g.lambda > last*up || g.lambda < last/4 {
			g.try(clip(g.lambda, last/4, last*up))
		}
	}
	inflation := &g.parts[0].memory.inflation
	if last > 0 {
		g.try(last)
		*inflation = g.measureInflation(target)
		g.fitRatio(target+*inflation, last/32, minimum(last*32, coarsestLambda), 7)
	} else {
		g.fitRatio(target, finestLambda, coarsestLambda, 14)
	}
	limit()
	g.refine()
	g.fitRatio(target+*inflation, g.lambda/32, minimum(g.lambda*32, coarsestLambda), 9)
	limit()
}

// measureInflation returns the difference between the present ratio and the target. The difference is important only if most of
// the energy is in the high frequencies, because the high frequencies hide the noise.
//
// Parameters:
//   - target: the binary logarithm of the ratio of the noise to the mask.
func (g *ratioGroup) measureInflation(target float32) float32 {
	mean, isValid := g.meanRatio()
	if !isValid {
		return 0
	}
	const highFrequency = 6000
	var high, total float32
	for p, b := range g.levels {
		total += b.energy
		if float32(float32(p.c.starts[b.band])*float32(float32(g.e.sampleRate)*4))/1024 > highFrequency {
			high += b.energy
		}
	}
	weight := float32(1)
	if total > 0 {
		weight = clip(high/float32(total*0.1), 0, 1)
	}
	return clip(mean-target, 0, 4) * weight
}

// limitQuality makes a frame smaller if the decoder cannot read it. For an average bit rate, it also makes a frame larger if the
// frames before it were too small.
//
// Parameters:
//   - last: the lambda of the last usual frame. The function changes it.
func (g *ratioGroup) limitQuality(last *float32) {
	first := float32(neutralLambda)
	if g.e.hasQuality {
		first = g.e.firstLambda()
	}
	largest := g.largestSize(first)
	if g.hasSide {
		largest = max(largest-int(maximum(g.side, 0)*float32(g.count)/float32(g.e.channels)), 256)
	}
	bits := g.bits()
	if g.usesAverage() && g.average.size < float32(g.frameBits) {
		if most := min(g.average.fill(g.ratioCoder, g.count), largest); bits < most {
			low := g.lambda / 64
			if *last > 0 {
				low = minimum(maximum(low, *last/lambdaStep), g.lambda)
			}
			bits = g.fit(most, low, g.lambda, 8)
			if !g.hasShort {
				*last, g.lastLambda = g.lambda, g.lambda
			}
		}
	}
	if bits <= largest {
		return
	}
	bits = g.fit(largest, g.lambda, coarsestLambda, 8)
	for bits > largest && g.removeHighest() {
		bits = g.try(g.lambda)
	}
}

// fill returns the number of bits that a frame can have if the frames before it were too small.
//
// Parameters:
//   - r: the coder.
//   - channels: the number of channels.
func (a *averageControl) fill(r *ratioCoder, channels int) int {
	shape := float32(1) // The search does not know all needs of a frame. Thus, use the ones from the psychoacoustic model.
	if allocation := float32(r.e.model.allocation); allocation > 0 {
		if a.allocation <= 0 {
			a.allocation = allocation
		} else {
			a.allocation += float32(0.01 * (allocation - a.allocation))
		}
		shape = clip(allocation/a.allocation, 0.6, 1.7)
	}
	bits := int(float32(2*r.frameBits-int(a.size)) * shape)
	return min(r.share(bits, channels), 3*r.frameBits*channels/r.e.channels/2)
}

// removeHighest removes the highest band of each channel. The result is false if there are no more bands to remove.
func (g *ratioGroup) removeHighest() (hasRemoved bool) {
	for _, p := range g.parts {
		if len(p.active) <= 1 {
			continue // The first band is necessary for the global gain.
		}
		highest := 1
		for i := 2; i < len(p.active); i++ {
			if p.bands[p.active[i]].band >= p.bands[p.active[highest]].band {
				highest = i
			}
		}
		p.removeBand(&p.bands[p.active[highest]])
		p.active = slices.Delete(p.active, highest, highest+1)
		hasRemoved = true
	}
	return hasRemoved
}

// updateAverages calculates the averages that show if the bit rate is sufficient.
func (g *ratioGroup) updateAverages() {
	follow := func(average *float32, old, value, weight float32) {
		if *average > 0 {
			*average = float32(old**average) + float32(weight*value)
		} else {
			*average = value
		}
	}
	sum, count := float32(0), 0
	for _, b := range g.levels {
		if b.mask > 0 && b.threshold > 0 && !b.isTapered {
			sum += b.distortion() / b.mask
			count++
		}
	}
	if count >= 8 && !g.hasShort {
		follow(&g.distortion, 0.95, sum/float32(count), 0.05)
	}
	if g.hasShort {
		follow(&g.shortLambda, 0.9, g.lambda, 0.1)
	} else {
		follow(&g.longLambda, 0.9, g.lambda, 0.1)
	}
	if g.lowestLambda > 0 {
		g.lowestLambda = minimum(g.lowestLambda*1.02, g.lambda)
	} else {
		g.lowestLambda = g.lambda
	}

	g.pressure = 0
	if g.longLambda > 0 {
		// For sounds that are similar to noise, lambda is larger than usual, but this does not show a problem.
		scale := 1 + clip(g.distortion/50, 0, 8)
		low, high := float32(120*scale), float32(350*scale)
		g.pressure = clip((g.longLambda-low)/(high-low), 0, 1)
	}
	if g.distortion > 0 {
		g.pressure *= clip((float32(g.longLambda*g.distortion)-60)/60, 0, 1)
	}
}

// findNoise selects the bands that noise replaces. The result is the number of these bands.
//
// Parameters:
//   - lambda: the lambda of the frame.
func (p *ratioChannel) findNoise(lambda float32) (count int) {
	for i := 1; i < len(p.bands); i++ { // The first band is necessary for the global gain.
		b := &p.bands[i]
		if !p.c.allowsNoise[b.index] || p.c.isEmpty[b.index] {
			continue
		}
		if b.isNoise = p.prefersNoise(b, lambda); b.isNoise {
			count++
		}
	}
	if count > 0 {
		p.active = slices.DeleteFunc(p.active, func(n int) bool { return p.bands[n].isNoise })
	}
	return count
}

// prefersNoise reports whether noise is better than the coefficients of a band. The decision changes only after some frames,
// because a person can hear fast changes.
//
// Parameters:
//   - b: the band.
//   - lambda: the lambda of the frame.
func (p *ratioChannel) prefersNoise(b *ratioBand, lambda float32) bool {
	const (
		loudest      = 8   // Noise with more energy than this multiple of the mask can cause clipping.
		holeLambda   = 20  // The smallest lambda to replace a band that is almost empty.
		strainLambda = 100 // The smallest lambda to replace other bands.
		framesToOn   = 8
		framesToOff  = 4
	)
	was := p.memory.wasNoise[b.index]
	isLoud := b.energy > loudest*b.mask
	wants := false
	if !isLoud {
		hole, gate, bias := float32(0.5), float32(1), float32(0.7)
		if was {
			hole *= 0.7
			gate, bias = 0.5, 1.4
		}
		distortion := b.distortion()
		if lambda > holeLambda && distortion/maximum(b.energy, 1e-9) > hole && b.spread > 0.5 {
			wants = true // Without noise, only a few lines of the band remain. This is easy to hear.
		} else if lambda > strainLambda && distortion > float32(4*b.mask*gate) {
			// The distortion of the noise is the part of the energy that is not similar to noise.
			noise := maximum(0, b.energy*(1-float32(b.spread*b.spread))) / maximum(b.threshold, 1e-9)
			usual := b.ratios[b.chosen] + float32(lambda*b.bits[b.chosen])
			wants = noise+float32(lambda*noiseBits) < float32(usual*bias)
		}
	}
	on, off := &p.memory.noiseFrames[b.index], &p.memory.otherFrames[b.index]
	if wants {
		*on, *off = min(*on, 254)+1, 0
	} else {
		*on, *off = 0, min(*off, 254)+1
	}
	isNear := b.energy < 2*b.mask
	switch {
	case isLoud:
		return was && *off < 2
	case was:
		return isNear || *off < framesToOff
	case isNear:
		return *on >= 2 // Without noise, this band is almost silent.
	}
	return *on >= framesToOn
}
