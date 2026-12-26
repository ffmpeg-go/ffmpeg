// The macroblock tree
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/slicetype.c and common/mc.c in x264 core 165, commit b35605ac.

package x264

import "math"

// treePrecision decreases the precision of the macroblock tree, to increase its range.
const treePrecision = 0.5

// clipDuration limits the duration of a picture for the rate control.
//
// Parameters:
//   - seconds: the duration.
func (h *coder[P]) clipDuration(seconds float64) float64 {
	views := h.viewCount()
	return clip(seconds, float64(float32(0.01)/views), float64(1/views))
}

// viewCount returns the number of pictures that a viewer sees as one picture. It is two if each view has its own picture.
func (h *coder[P]) viewCount() float32 { return float32(1 + toInt(h.param.FramePacking == 5)) }

// addLimited adds a part to an amount of the macroblock tree.
//
// Parameters:
//   - sum: the amount.
//   - part: the part.
func addLimited(sum *uint16, part int) { *sum = uint16(min(int(*sum)+part, 32767)) }

// propagateRow adds the amounts of a row of macroblocks to the reference picture.
//
// Parameters:
//   - target: the amounts of the reference picture.
//   - vectors: the vectors of the row.
//   - amounts: the amounts of the row.
//   - costs: the costs of the row, which have the lists.
//   - weight: the weight of the list for macroblocks with two predictions.
//   - y: the row.
//   - list: the list.
func (h *coder[P]) propagateRow(target []uint16, vectors []vector, amounts []int16, costs []uint16, weight, y, list int) {
	width, height := h.mb.width, h.mb.height
	for i, amount := range amounts {
		lists := costs[i] >> costShift
		if lists>>list&1 == 0 {
			continue
		}
		part := int(amount)
		if lists == 3 {
			part = (part*weight + 32) >> 6
		}
		if vectors[i] == (vector{}) {
			addLimited(&target[y*width+i], part)
			continue
		}
		// The block covers parts of four macroblocks.
		vx, vy := int(vectors[i][0]), int(vectors[i][1])
		column, row := vx>>5+i, vy>>5+y
		vx, vy = vx&31, vy&31
		for j, share := range [4]int{(32 - vy) * (32 - vx), (32 - vy) * vx, vy * (32 - vx), vy * vx} {
			if x, y := column+j&1, row+j>>1; x >= 0 && x < width && y >= 0 && y < height {
				addLimited(&target[y*width+x], (share*part+512)>>10)
			}
		}
	}
}

// finishTree calculates the changes of the quantizer from the amounts of the macroblocks.
//
// Parameters:
//   - f: the picture.
//   - average: the mean duration of the pictures.
//   - distance: the distance to the first reference picture, or zero.
func (h *coder[P]) finishTree(f *frame[P], average float32, distance int) {
	ratio := h.clipDuration(float64(average)) / h.clipDuration(float64(f.seconds))
	factor := int(math.Round(float64(ratio * (256 / treePrecision))))
	delta := float32(0)
	if distance > 0 && f.weightedCostDelta[distance-1] > 0 {
		delta = 1 - f.weightedCostDelta[distance-1]
	}
	strength := 5 * (1 - h.param.Rate.Compress)
	for i := range h.mb.count {
		intra := (int(f.intraCosts[i])*int(f.inverseScales[i]) + 128) >> 8
		if intra != 0 {
			amount := (int(f.propagated[i])*factor + 128) >> 8
			fraction, exponent := log2Parts(uint32(intra + amount))
			intraFraction, intraExponent := log2Parts(uint32(intra))
			ratio := fraction - intraExponent + (exponent + delta) - intraFraction
			f.quantizerOffsets[i] = f.offsetsAQ[i] - float32(strength*ratio)
		}
	}
}

// propagate adds the amounts of a picture to its reference pictures.
//
// Parameters:
//   - frames, p0, p1, b: refer to [estimator.frameCost].
//   - average: the mean duration of the pictures.
//   - referenced: other pictures use the picture.
func (h *coder[P]) propagate(frames []*frame[P], average float32, p0, p1, b int, referenced bool) {
	f, width := frames[b], h.mb.width
	weight := 32
	if h.param.Analysis.WeightedB {
		weight = 64 - ((b-p0)<<8+(p1-p0)>>1)/(p1-p0)>>2
	}
	factor := float32(h.clipDuration(float64(f.seconds)) / (h.clipDuration(float64(average)) * 256) * treePrecision)
	if !referenced {
		clear(f.propagated[:width]) // All rows use this row.
	}
	costs := f.lowCosts[b-p0][p1-b]
	h.scratch.found = resize(h.scratch.found, width)
	for y := range h.mb.height {
		at := y * width
		incoming := f.propagated[pick(referenced, at, 0):]
		propagateCosts(h.scratch.found, incoming, f.intraCosts[at:], costs[at:], f.inverseScales[at:], factor)
		if b != p0 {
			h.propagateRow(frames[p0].propagated, f.lowVectors[0][b-p0-1][at:], h.scratch.found, costs[at:], weight, y, 0)
		}
		if b != p1 {
			h.propagateRow(frames[p1].propagated, f.lowVectors[1][p1-b-1][at:], h.scratch.found, costs[at:], 64-weight, y, 1)
		}
	}
	if h.param.Rate.BufferSize != 0 && h.param.Rate.Lookahead != 0 && referenced {
		h.finishTree(f, average, pick(b == p1, b-p0, 0))
	}
}

// resize returns a slice with the necessary length. It uses the memory again if possible.
//
// Parameters:
//   - s: the slice.
//   - n: the length.
func resize[T any](s []T, n int) []T {
	if cap(s) < n {
		return make([]T, n)
	}
	return s[:n]
}

// tree finds how much later pictures use each macroblock, and gives a better quantizer to the macroblocks with much use.
//
// Parameters:
//   - frames: the pictures in the order of the display.
//   - count: the number of pictures after the first picture.
//   - intra: the first picture is a new key picture.
func (e *estimator[P]) tree(frames []*frame[P], count int, intra bool) {
	first, bFrames := toInt(!intra), 0
	total := float32(0)
	for _, f := range frames[:count+1] {
		total += f.seconds
	}
	average := total / float32(count+1)
	i := count
	if intra {
		e.frameCost(frames, 0, 0, 0)
	}
	for i > 0 && frames[i].kind.bidirectional() {
		i--
	}
	last := i
	extrapolate := e.param.Rate.Lookahead == 0
	if extrapolate {
		// Without a lookahead, the amounts of the previous pictures replace the amounts of the later pictures.
		if intra {
			clear(frames[0].propagated)
			copy(frames[0].quantizerOffsets, frames[0].offsetsAQ)
			return
		}
		frames[last].propagated, frames[0].propagated = frames[0].propagated, frames[last].propagated
		clear(frames[0].propagated)
	} else {
		if last < first {
			return
		}
		clear(frames[last].propagated)
	}
	step := func(p0, p1, b int, referenced bool) { e.propagate(frames, average, p0, p1, b, referenced) }
	for ; i > first; i-- {
		current := i - 1
		for current > 0 && frames[current].kind.bidirectional() {
			current--
		}
		if current < first {
			break
		}
		e.frameCost(frames, current, last, last)
		clear(frames[current].propagated)
		bFrames = last - current - 1
		if e.param.BPyramid != PyramidNone && bFrames > 1 {
			middle := (bFrames+1)/2 + current
			e.frameCost(frames, current, last, middle)
			clear(frames[middle].propagated)
			for b := last - 1; b > current; b-- {
				if b != middle {
					p0, p1 := pick(b > middle, middle, current), pick(b < middle, middle, last)
					e.frameCost(frames, p0, p1, b)
					step(p0, p1, b, false)
				}
			}
			step(current, last, middle, true)
		} else {
			for b := last - 1; b > current; b-- {
				e.frameCost(frames, current, last, b)
				step(current, last, b, false)
			}
		}
		step(current, last, last, true)
		last = current
		i = current + 1 // The loop continues at the current picture.
	}
	if extrapolate {
		e.frameCost(frames, 0, last, last)
		step(0, last, last, true)
		frames[last].propagated, frames[0].propagated = frames[0].propagated, frames[last].propagated
	}
	e.finishTree(frames[last], average, last)
	if e.param.BPyramid != PyramidNone && bFrames > 1 && e.param.Rate.BufferSize == 0 {
		e.finishTree(frames[last+(bFrames+1)/2], average, 0)
	}
}
