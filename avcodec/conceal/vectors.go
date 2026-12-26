// Motion vectors of damaged macroblocks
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

// Ported to Go from libavcodec/error_resilience.c in FFmpeg 9.1.

package conceal

import "slices"

// progress tells what the search knows about the vector of a macroblock.
type progress uint8

const (
	unknown   progress = iota
	listed             // The search looks for a vector in the current step.
	unchanged          // The last search selected the same vector again.
	changed
	frozen // The vector is final.
)

// motion is a vector with its reference.
type motion struct {
	vector    Vector
	reference int
}

// needsVector tells if the motion of a macroblock is not known.
//
// Parameters:
//   - mb: the number of the macroblock.
func (r *repairer[P]) needsVector(mb int) bool {
	return r.isDamaged(mb, Motion) && !r.codec.IsIntra(mb)
}

// repeatMotion moves the macroblocks that have correct vectors and no differences.
func (r *repairer[P]) repeatMotion() {
	codec, isPartCodec := r.codec.(PartCodec)
	if !isPartCodec {
		return
	}
	for mb := range r.states {
		if r.isDamaged(mb, Texture) && !r.isDamaged(mb, Motion) && !r.codec.IsIntra(mb) {
			codec.PredictCorrect(mb)
		}
	}
}

// repeatPrevious copies all damaged macroblocks with motion from the previous picture.
func (r *repairer[P]) repeatPrevious() {
	for mb := range r.states {
		if r.needsVector(mb) && (!r.picture.Bidirectional || r.isDamaged(mb, Texture)) {
			r.codec.Predict(mb, Vector{}, 0)
		}
	}
}

// guessVectors selects the vectors of the damaged macroblocks from the vectors around them. It starts at the correct
// macroblocks and goes one macroblock farther in each step.
func (r *repairer[P]) guessVectors() {
	known := make([]progress, len(r.states))
	count := 0
	for mb := range known {
		if !r.needsVector(mb) {
			known[mb] = frozen
			count++
		} else if r.picture.Previous != nil {
			r.codec.CopyMotion(mb)
		}
	}
	if count <= max(r.width, r.height)/2 {
		r.repeatPrevious()
		return
	}
	var list, next []int
	for mb, state := range known {
		if state == frozen {
			list = r.addNeighbors(list, known, mb)
		}
	}
	for len(list) > 0 {
		if !r.searchVectors(list, known) {
			return
		}
		next = next[:0]
		for _, mb := range list {
			if known[mb] > listed {
				known[mb] = frozen
				next = r.addNeighbors(next, known, mb)
			}
		}
		list, next = next, list
	}
}

// neighbors calls a function for the macroblocks at the left side, at the right side, above and below.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - use: the function.
func (r *repairer[P]) neighbors(mb int, use func(other int)) {
	x := mb % r.width
	if x > 0 {
		use(mb - 1)
	}
	if x+1 < r.width {
		use(mb + 1)
	}
	if mb >= r.width {
		use(mb - r.width)
	}
	if mb+r.width < len(r.states) {
		use(mb + r.width)
	}
}

// addNeighbors adds the unknown macroblocks around a macroblock to a list.
//
// Parameters:
//   - list: the list.
//   - known: the state of the search for each macroblock.
//   - mb: the number of the macroblock.
func (r *repairer[P]) addNeighbors(list []int, known []progress, mb int) []int {
	r.neighbors(mb, func(other int) {
		if known[other] == unknown {
			known[other] = listed
			list = append(list, other)
		}
	})
	return list
}

// mostPasses is the largest number of searches for the same macroblocks.
const mostPasses = 10

// searchVectors finds the best vectors for some macroblocks. It searches again while the vectors around them change. It
// returns false if it did not search for a vector.
//
// Parameters:
//   - list: the numbers of the macroblocks.
//   - known: the state of the search for each macroblock.
func (r *repairer[P]) searchVectors(list []int, known []progress) (searched bool) {
	more := true
	for pass := 0; (more || pass < 2) && pass < mostPasses; pass++ {
		more = false
		for _, mb := range list {
			// Each pass uses every second macroblock, as on a chessboard.
			if (mb%r.width^mb/r.width^pass)&1 != 0 {
				continue
			}
			isChanged := false
			var around []motion
			r.neighbors(mb, func(other int) {
				isChanged = isChanged || known[other] == changed
				if known[other] > listed {
					v, reference := r.codec.Motion(other, 0)
					around = append(around, motion{v, reference})
				}
			})
			if !isChanged && pass > 1 {
				continue
			}
			searched = true
			if len(around) == 0 {
				continue
			}
			old, reference := r.codec.Motion(mb, 0)
			best := r.selectVector(mb, known, append(addAverages(around), motion{}, motion{old, reference}))
			r.codec.SetMotion(mb, best.vector, best.reference)
			r.codec.Predict(mb, best.vector, best.reference)
			known[mb] = unchanged
			if best.vector != old {
				known[mb], more = changed, true
			}
		}
	}
	return searched
}

// addAverages adds the mean and the median of some vectors to them, if all have the same reference.
//
// Parameters:
//   - around: the vectors.
func addAverages(around []motion) []motion {
	count, reference := len(around), around[0].reference
	if count == 1 || slices.ContainsFunc(around, func(m motion) bool { return m.reference != reference }) {
		return around
	}
	sum, least, most := around[0].vector, around[0].vector, around[0].vector
	for _, m := range around[1:] {
		v := m.vector
		sum = sum.add(v)
		least = Vector{min(least.X, v.X), min(least.Y, v.Y)}
		most = Vector{max(most.X, v.X), max(most.Y, v.Y)}
	}
	mean := Vector{sum.X / count, sum.Y / count}
	if count == 2 {
		// The calculation includes a vector of zero.
		least = Vector{min(least.X, 0), min(least.Y, 0)}
		most = Vector{max(most.X, 0), max(most.Y, 0)}
	}
	middle := Vector{sum.X - most.X - least.X, sum.Y - most.Y - least.Y}
	if count == 4 {
		middle = Vector{middle.X / 2, middle.Y / 2}
	}
	return append(around, motion{mean, reference}, motion{middle, reference})
}

// selectVector returns the vector that gives the smallest differences at the edges of a macroblock.
//
// Parameters:
//   - mb: the number of the macroblock.
//   - known: the state of the search for each macroblock.
//   - candidates: the vectors.
func (r *repairer[P]) selectVector(mb int, known []progress, candidates []motion) motion {
	best, bestScore := candidates[0], int(^uint(0)>>1)
	luma := &r.picture.Planes[0]
	at := luma.start(mb%r.width*2, mb/r.width*2)
	try, isTryCodec := r.codec.(TryCodec)
	for _, m := range candidates {
		if isTryCodec {
			try.TryMotion(mb, m.vector)
		}
		if m.reference < 0 {
			continue
		}
		r.codec.Predict(mb, m.vector, m.reference)
		score := 0
		r.neighbors(mb, func(other int) {
			if known[other] <= listed {
				return
			}
			// from is the first sample at the edge, and to is the sample next to it in the other macroblock.
			from, to, step := at, at-1, luma.Stride
			switch other - mb {
			case 1:
				from, to = at+15, at+16
			case -r.width:
				to, step = at-luma.Stride, 1
			case r.width:
				from, to, step = at+15*luma.Stride, at+16*luma.Stride, 1
			}
			for i := range 16 {
				score += distance(luma.Pix[from+i*step], luma.Pix[to+i*step])
			}
		})
		if score <= bestScore { // The last vector is the best one of equal vectors.
			best, bestScore = m, score
		}
	}
	return best
}
