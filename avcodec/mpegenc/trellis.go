// Quantizer that finds the best balance of rate and distortion
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegvideo_enc.c and libavcodec/mpegvideoencdsp.c in FFmpeg 9.1.

package mpegenc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// worstScore is larger than all scores of a trellis.
const worstScore = 256 * 256 * 256 * 120

// noLengths is the table for a level that is too large for the other tables.
var noLengths lengthTable

// trellis searches the cheapest path through the coefficients of a block. An index i in the tables is the position after
// coefficient i-1 in the scan.
type trellis struct {
	levels     [64][2]int // The two best values for each coefficient. The largest one is first.
	counts     [64]int    // The number of values: 1 or 2.
	score      [65]int    // The score of the best path to each position.
	run, level [65]int    // The last coefficient of the best path to each position.
	survivors  []int      // The positions that can be the start of a run of zeros.
	storage    [65]int
}

// quantizeTrellis is a [quantizer] that compares the bits and the errors of different coefficients.
func quantizeTrellis(s *slice, b *block, n, qscale int) (last int, overflow bool) {
	plan := s.begin(b, n, qscale)
	usesSteps := s.family.usesSteps()
	plan.bias = 0
	if s.intra && s.mpegMatrix && s.family != familySpeedHQ {
		plan.bias = 1 << (factorShift - 1)
	}
	order := &plan.scan.order
	last = 63
	for last >= plan.first && quantizeLevel(b[order[last]], plan.factors[order[last]], plan.bias) <= 0 {
		last--
	}
	var t trellis
	all := 0
	for i := plan.first; i <= last; i++ {
		v := b[order[i]]
		level := int(quantizeLevel(v, plan.factors[order[i]], plan.bias))
		t.counts[i] = min(max(level, 1), 2)
		all |= max(level, 0)
		level = max(level, 1)
		if v < 0 {
			t.levels[i] = [2]int{-level, 1 - level}
		} else {
			t.levels[i] = [2]int{level, level - 1}
		}
	}
	overflow = all > s.tables.maxLevel
	if last < plan.first {
		clear(b[plan.first:])
		return last, overflow
	}

	lambda := s.lambda2 >> (lambdaShift - 6)
	bestEnd, bestRun, bestLevel, bestScore := plan.first, 0, 0, 0
	t.survivors = append(t.storage[:0], plan.first)
	for i := plan.first; i <= last; i++ {
		exact := absolute(int(b[order[i]]))
		best, run, level := worstScore, 0, 0
		for _, v := range t.levels[i][:t.counts[i]] {
			distortion := square(s.trellisValue(&plan, v, qscale, int(order[i]))-exact) - exact*exact
			// The tables have the lengths for all runs with this level. The distance between two runs is 2*maxLevel.
			normal, final := &noLengths, &noLengths
			column, escape := 0, s.lengths.escape*lambda
			if uint(v+maxLevel) < 2*maxLevel {
				normal, final, column, escape = plan.lengths.normal, plan.lengths.last, v+maxLevel, 0
			}
			for k := len(t.survivors) - 1; k >= 0; k-- {
				start := t.survivors[k]
				length := uint(i-start)*2*maxLevel + uint(column)
				base := distortion + t.score[start] + escape
				if score := base + int(normal[length%lengthCount])*lambda; score < best {
					best, run, level = score, i-start, v
				}
				if usesSteps { // The code tells that this is the last coefficient.
					if score := base + int(final[length%lengthCount])*lambda; score < bestScore {
						bestScore, bestEnd, bestRun, bestLevel = score, i+1, i-start, v
					}
				}
			}
		}
		t.run[i+1], t.level[i+1] = run, level
		t.score[i+1] = best
		// In MPEG-4, one code is one bit shorter than a code with a shorter run and the same level.
		limit := best
		if last > 27 {
			limit += lambda
		}
		for len(t.survivors) > 0 && t.score[t.survivors[len(t.survivors)-1]] > limit {
			t.survivors = t.survivors[:len(t.survivors)-1]
		}
		t.survivors = append(t.survivors, i+1)
	}
	if !usesSteps {
		bestScore = worstScore
		for i := t.survivors[0]; i <= last+1; i++ {
			score := t.score[i]
			if i > 0 {
				score += lambda * 2 // The approximate cost of the end of the block.
			}
			if score < bestScore {
				bestScore, bestEnd, bestLevel, bestRun = score, i, t.level[i], t.run[i]
			}
		}
	}

	s.codedScore[n] = bestScore
	mean := absolute(int(b[0]))
	last = bestEnd - 1
	clear(b[plan.first:])
	if last < plan.first {
		return last, overflow
	}
	if last == 0 && plan.first == 0 {
		return s.quantizeSingle(b, &plan, &t, n, qscale, mean, lambda), overflow
	}
	b[order[last]] = int16(bestLevel)
	for i := bestEnd - bestRun - 1; i > plan.first; i -= t.run[i] + 1 {
		b[order[i-1]] = int16(t.level[i])
	}
	return last, overflow
}

// trellisValue returns the value of a coefficient after the unquantizer, in the scale of the transform.
//
// Parameters:
//   - plan: the values for the block.
//   - level: the coefficient.
//   - qscale: the quantizer.
//   - index: the index of the coefficient in the block.
func (s *slice) trellisValue(plan *blockPlan, level, qscale, index int) int {
	level = absolute(level)
	switch {
	case s.family.usesSteps():
		offset := ((qscale - 1) | 1) * 8
		if s.intra && s.advancedIntra {
			offset = 0
		}
		return level*qscale*16 + offset
	case s.family == familyJPEG:
		return level * int(plan.matrix[index]) * 8
	}
	scale := s.tables.scales[qscale] * int(plan.matrix[index])
	if s.intra {
		level = level * scale >> 4
	} else {
		level = (level*2 + 1) * scale >> 5
	}
	return ((level - 1) | 1) << 3
}

// quantizeSingle selects the value of the only coefficient in a block. The inverse transform rounds this coefficient.
//
// Parameters:
//   - b: the block. All of its values are zero.
//   - plan, t: the state of the trellis.
//   - n, qscale: refer to [quantizer].
//   - mean: the absolute coefficient before the quantizer.
//   - lambda: the cost of one bit.
//
// It returns the position of the last coefficient, or -1 if the coefficient becomes zero.
func (s *slice) quantizeSingle(b *block, plan *blockPlan, t *trellis, n, qscale, mean, lambda int) (last int) {
	bestLevel, bestScore := 0, mean*mean
	for _, level := range t.levels[0][:t.counts[0]] {
		value := (s.trellisValue(plan, level, qscale, 0)>>3 + 4) >> 3 << 6
		score := square(value-mean) + plan.lengths.bits(plan.lengths.last, 0, level, s.lengths.escape)*lambda
		if score < bestScore {
			bestScore, bestLevel = score, level
		}
	}
	b[0] = int16(bestLevel)
	s.codedScore[n] = bestScore - mean*mean
	if bestLevel == 0 {
		return -1
	}
	return 0
}

// These are the scales of the numbers in [refiner].
const (
	basisShift = 16
	errorShift = 6
)

// basis has the pixels for each coefficient.
var basis = func() (table [64][64]int16) {
	for i := range 64 {
		scale := 0.25 * (1 << basisShift)
		if i/8 == 0 {
			scale *= math.Sqrt(0.5)
		}
		if i%8 == 0 {
			scale *= math.Sqrt(0.5)
		}
		for j := range 64 {
			vertical := libm.Cos(float64(math.Pi/8*float64(i/8)) * (float64(j/8) + 0.5))
			horizontal := libm.Cos(float64(math.Pi/8*float64(i%8)) * (float64(j%8) + 0.5))
			v := float32(float64(scale*vertical) * horizontal)
			table[i][j] = int16(math.RoundToEven(float64(v)))
		}
	}
	return table
}()

// scaleBasis returns one pixel of a coefficient in the scale of the errors.
//
// Parameters:
//   - v: the value in [basis].
//   - scale: the coefficient.
func scaleBasis(v int16, scale int32) int32 {
	return (int32(v)*scale + 1<<(basisShift-errorShift-1)) >> (basisShift - errorShift)
}

// refiner changes one coefficient at a time to put the errors where a person does not see them.
type refiner struct {
	*slice
	b       *block
	errors  block // The difference between the result and the original pixels.
	weights block // The importance of each pixel.
	lengths *runLengths
	runs    [65]int // The number of zeros before each coefficient that is not zero.
	order   *[64]uint8
	first   int // Refer to [blockPlan].
	last    int
	lambda  int

	mean, multiplier, offset int // The scales of the coefficients.
}

// change is a candidate for a new value of a coefficient.
type change struct {
	position   int // In the scan.
	step       int // 1 or -1, or 0 to keep the block.
	difference int // The change of the value after the unquantizer.
	score      int
}

// refine improves the coefficients of a block.
//
// Parameters:
//   - b: the coefficients.
//   - weights: the difference of each pixel to its neighbors. The function changes the values.
//   - original: the pixels, or the differences from the prediction.
//   - n, qscale: refer to [quantizer].
//
// It returns the new position of the last coefficient.
func (s *slice) refine(b, weights, original *block, n, qscale int) (last int) {
	r := refiner{
		slice: s, b: b, lengths: &s.lengths.inter, order: &s.interScan.order, last: s.lastIndex[n],
		multiplier: qscale * 2, offset: (qscale - 1) | 1,
	}
	mean := 0
	if s.intra {
		r.first, r.lengths, r.order = 1, s.intraLengths(n), &s.scan.order
		r.mean = s.codedMeanScale(n) << (errorShift - 3)
		if s.advancedIntra {
			r.offset = 0
		}
		mean = int(b[0]) * r.mean
	}
	mean += 1 << (errorShift - 1)
	sum := 0
	for i, v := range original {
		r.errors[i] = int16(mean - int(v)<<errorShift)
		const one, strength = 36, 4
		w := absolute(int(weights[i])) + strength*one
		w = 15 + (48*strength*one+w/2)/w
		r.weights[i] = int16(w)
		sum += w * w
	}
	r.lambda = int(int32(uint64(sum) * uint64(s.lambda2) >> (lambdaShift - 6 + 6 + 6 + 6)))
	for i := r.first; i <= r.last; i++ {
		if j := r.order[i]; b[j] != 0 {
			r.add(int(j), r.value(int(b[j])))
		}
	}
	r.findRuns()
	for {
		c := r.search()
		if c.step == 0 {
			return r.last
		}
		j := int(r.order[c.position])
		b[j] += int16(c.step)
		if c.position > r.last {
			r.last = c.position
		} else {
			for r.last >= r.first && b[r.order[r.last]] == 0 {
				r.last--
			}
		}
		r.findRuns()
		r.add(j, c.difference)
	}
}

// value returns a coefficient after the unquantizer.
//
// Parameters:
//   - level: the coefficient.
func (r *refiner) value(level int) int {
	switch {
	case level > 0:
		return level*r.multiplier + r.offset
	case level < 0:
		return level*r.multiplier - r.offset
	}
	return 0
}

// findRuns counts the zeros before each coefficient.
func (r *refiner) findRuns() {
	run, count := 0, 0
	for i := r.first; i <= r.last; i++ {
		if r.b[r.order[i]] == 0 {
			run++
			continue
		}
		r.runs[count] = run
		count, run = count+1, 0
	}
}

// add adds the pixels of a coefficient to the errors.
//
// Parameters:
//   - index: the index of the coefficient in the block.
//   - value: the value after the unquantizer.
func (r *refiner) add(index, value int) {
	for i, v := range &basis[index] {
		r.errors[i] += int16(scaleBasis(v, int32(value)))
	}
}

// try returns the sum of the squared errors after a change.
//
// Parameters: refer to [refiner.add].
func (r *refiner) try(index, value int) int {
	sum := uint32(0)
	for i, v := range &basis[index] {
		e := (int32(r.errors[i]) + scaleBasis(v, int32(value))) >> errorShift
		e *= int32(r.weights[i])
		sum += uint32(e*e) >> 4
	}
	return int(sum >> 2)
}

// search finds the best change. The result has the step 0 if no change makes the block better.
func (r *refiner) search() (best change) {
	best.score = r.try(0, 0)
	useGradient := r.last > 2 || r.options.noiseShaping >= 3
	var gradient block
	if useGradient {
		for i, v := range &r.errors {
			w := int(r.weights[i])
			gradient[i] = int16((int(v)*w*w + 1<<(errorShift+12-1)) >> (errorShift + 12))
		}
		blocks.Forward.Best(&gradient)
	}
	if r.first > 0 {
		for step := -1; step <= 1; step += 2 {
			value := r.mean * (int(r.b[0]) + step)
			if value >= 2048 || value < 0 {
				continue
			}
			if score := r.try(0, r.mean*step); score < best.score {
				best = change{0, step, r.mean * step, score}
			}
		}
	}

	w := walk{next: r.runs[0], previousLevel: -maxLevel}
	coefficient := 1
	for i := r.first; i < 64; i++ {
		if r.options.noiseShaping < 3 && i > r.last+1 {
			break
		}
		j := int(r.order[i])
		level := int(r.b[j])
		if level != 0 {
			w.next = r.runs[coefficient]
			coefficient++
		} else {
			w.next--
		}
		for step := -1; step <= 1; step += 2 {
			changed := level + step
			if r.options.noiseShaping < 2 && absolute(changed) > absolute(level) {
				continue
			}
			value := r.value(changed)
			if value >= 2048 || value <= -2048 {
				continue
			}
			if level == 0 && useGradient {
				// The change must decrease the errors.
				if g := int(gradient[j]); g != 0 && g^changed >= 0 {
					continue
				}
			}
			difference := value - r.value(level)
			score := int(int32(r.changeBits(&w, i, level, changed)*r.lambda)) + r.try(j, difference)
			if score < best.score {
				best = change{i, step, difference, score}
			}
		}
		if level != 0 {
			w.previousLevel, w.previousRun, w.run = limitIndex(level), w.run, 0
		} else {
			w.run++
		}
	}
	return best
}

// walk is the position of [refiner.search] between the coefficients that are not zero.
type walk struct {
	run  int // The number of zeros before the position.
	next int // The number of zeros after the position.

	previousRun, previousLevel int // The coefficient before the position.
}

// limitIndex returns a coefficient for the tables of lengths. The result is -64 if the coefficient is too large for the tables.
//
// Parameters:
//   - level: the coefficient.
func limitIndex(level int) int {
	if uint(level+maxLevel) >= 2*maxLevel {
		return -maxLevel
	}
	return level
}

// changeBits returns the number of bits that a change adds.
//
// Parameters:
//   - w: the position.
//   - i: the position in the scan.
//   - level, changed: the old value and the new value of the coefficient.
func (r *refiner) changeBits(w *walk, i, level, changed int) int {
	bits := func(table *lengthTable, run, level int) int { return int(table[run*2*maxLevel+level+maxLevel]) }
	normal, last := r.lengths.normal, r.lengths.last
	if level != 0 && changed != 0 {
		if absolute(level) >= 63 {
			return 0
		}
		table := normal
		if i >= r.last {
			table = last
		}
		return bits(table, w.run, changed) - bits(table, w.run, level)
	}
	// The coefficient becomes zero, or it was zero. These are the bits that a new coefficient adds.
	added := 0
	if i < r.last {
		next := i + w.next + 1
		following := limitIndex(int(r.b[r.order[next]]))
		table := normal
		if next >= r.last {
			table = last
		}
		added = bits(normal, w.run, 1) + bits(table, w.next, following) - bits(table, w.run+w.next+1, following)
	} else {
		added = bits(last, w.run, 1)
		// In FFmpeg, the index zero of the previous coefficient also means that there is none.
		if w.previousLevel != -maxLevel {
			added += bits(normal, w.previousRun, w.previousLevel) - bits(last, w.previousRun, w.previousLevel)
		}
	}
	if changed == 0 {
		return -added
	}
	return added
}
