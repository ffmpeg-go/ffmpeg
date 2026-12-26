// The weights for the prediction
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

// Ported to Go from encoder/slicetype.c in x264 core 165, commit b35605ac.

package x264

import "math"

// weightSearch finds the weight of one plane.
type weightSearch[P sample] struct {
	h      *coder[P]
	f      *frame[P]
	plane  int
	pix    []P // The prediction from the reference picture. It has the stride of the source.
	source []P

	stride, width, lines  int
	blockWidth, blockRows int
	compare               func(a []P, strideA int, b []P, strideB int) int
	limits                []uint16 // The largest cost of each block, or nil.
}

// estimate returns the cost of the plane with a weight.
//
// Parameters:
//   - w: the weight, or nil.
func (s *weightSearch[P]) estimate(w *weight) (cost int) {
	var buffer [16 * 16]P
	block := 0
	for y := 0; y < s.lines; y += s.blockRows {
		for x := 0; x < s.width; x += s.blockWidth {
			at := x + y*s.stride
			pix, stride := s.pix[at:], s.stride
			if w != nil {
				s.h.k.weigh(buffer[:], s.blockWidth, pix, stride, w, s.blockWidth, s.blockRows)
				pix, stride = buffer[:], s.blockWidth
			}
			v := s.compare(pix, stride, s.source[at:], s.stride)
			if s.limits != nil {
				v = min(v, int(s.limits[block]))
				block++
			}
			cost += v
		}
	}
	if w != nil {
		cost += s.h.weightHeaderCost(w, s.plane > 0)
	}
	return cost
}

// weightHeaderCost returns the cost of a weight in the slice headers.
//
// Parameters:
//   - w: the weight.
//   - chroma: the weight is for a chroma plane.
func (h *coder[P]) weightHeaderCost(w *weight, chroma bool) int {
	lambda := int(lambdaTable[lookaheadQuantizer[P]()])
	denominator := unsignedSize(int(w.denom))
	if chroma {
		lambda *= 4 // The search for the chroma uses the complete picture, and not the picture with half the size.
	} else {
		denominator *= 2
	}
	slices := 1
	if h.param.Slices != 0 {
		slices = h.param.Slices
	} else if n := h.param.SliceMaxMacroblocks; n != 0 {
		slices = (h.mb.width*h.mb.height + n - 1) / n
	}
	return lambda * slices * (10 + denominator + 2*(signedSize(int(w.scale))+signedSize(int(w.offset))))
}

// newLumaWeights prepares the search for the weight of the luma. It uses the pictures with half the size.
//
// Parameters:
//   - f, r: the picture and its reference picture.
func (h *coder[P]) newLumaWeights(f, r *frame[P]) *weightSearch[P] {
	s := &weightSearch[P]{
		h: h, f: f, pix: r.low[0][r.lowAt:], source: f.low[0][f.lowAt:], stride: f.lowStride, width: f.lowWidth, lines: f.lowLines,
		blockWidth: 8, blockRows: 8, compare: h.compare[size8x8], limits: f.intraCosts,
	}
	if vectors := f.lowVectors[0][f.index-r.index-1]; vectors[0][0] != noVector {
		s.pix = h.mb.weightBuffers[0]
		position := reference[P]{&r.low, r.lowAt, r.lowStride}
		for y := 0; y < s.lines; y += 8 {
			for x := 0; x < s.width; x += 8 {
				v := vectors[y/8*h.mb.width+x/8]
				h.k.moveLuma(s.pix[y*s.stride+x:], s.stride, &position, int(v[0])+4*x, int(v[1])+4*y, 8, 8, &noWeight)
			}
		}
	}
	return s
}

// newChromaWeights prepares the search for the weight of a chroma plane.
//
// Parameters:
//   - f, r: refer to [coder.newLumaWeights].
//   - plane: the plane.
func (h *coder[P]) newChromaWeights(f, r *frame[P], plane int) *weightSearch[P] {
	vectors := f.lowVectors[0][f.index-r.index-1]
	moved := vectors[0][0] != noVector
	s := &weightSearch[P]{h: h, f: f, plane: plane, stride: f.stride, blockWidth: 16, blockRows: 16}
	if h.chromaFormat() == chroma444 {
		s.width, s.lines, s.compare = f.width, f.lines[plane], h.compare[size16x16]
		s.pix, s.source = r.planes[plane][r.at[plane]:], f.planes[plane][f.at[plane]:]
		if moved {
			h.expandChroma(r, plane)
			s.pix = h.mb.weightBuffers[0]
			for y := 0; y < s.lines; y += 16 {
				for x := 0; x < s.width; x += 16 {
					v := vectors[y/16*h.mb.width+x/16]
					at := r.at[plane] + (y+int(v[1])/2)*s.stride + x + int(v[0])/2
					h.k.copy(s.pix[y*s.stride+x:], s.stride, r.planes[plane][at:], s.stride, 16, 16)
				}
			}
		}
		return s
	}

	// The buffer has the prediction at the left and the source at the right. The blue plane is above the red plane.
	s.width, s.lines, s.blockWidth, s.blockRows = f.width/2, f.lines[1], 8, 16>>h.chromaShiftY
	s.compare = func(a []P, strideA int, b []P, strideB int) int {
		return sumDifference(a, strideA, b, strideB, s.blockRows)
	}
	blue, red := h.mb.weightBuffers[0], h.mb.weightBuffers[0][s.stride*s.lines:]
	s.pix = pick(plane == 1, blue, red)
	s.source = s.pix[s.width:]
	if plane == 2 && f.weightsReady {
		return s
	}
	f.weightsReady = plane == 1
	if moved {
		h.expandChroma(r, 1)
		for y := 0; y < s.lines; y += s.blockRows {
			for x := 0; x < s.width; x += 8 {
				v := vectors[y/s.blockRows*h.mb.width+x/8]
				at := y*s.stride + x
				h.k.moveChroma(
					blue[at:], red[at:], s.stride, r.planes[1], r.at[1]+at+x, s.stride, int(v[0]), 2*int(v[1])>>h.chromaShiftY, 8, s.blockRows,
				)
			}
		}
	} else {
		separate(blue, s.stride, red, s.stride, r.planes[1][r.at[1]:], s.stride, s.width, s.lines)
	}
	separate(blue[s.width:], s.stride, red[s.width:], s.stride, f.planes[1][f.at[1]:], s.stride, s.width, s.lines)
	return s
}

// sampleMeans has the changes of the brightness and the contrast between two pictures.
type sampleMeans struct {
	scale             float32 // The ratio of the contrast.
	source, reference float32 // The mean values.
}

// compareSamples calculates the changes of a plane between two pictures.
//
// Parameters:
//   - f, r: refer to [coder.newLumaWeights].
//   - plane: the plane.
func (h *coder[P]) compareSamples(f, r *frame[P], plane int) sampleMeans {
	if plane > 0 && h.chromaFormat() == chroma400 {
		return sampleMeans{scale: 1}
	}
	bias := toInt(r.sampleSquares[plane] == 0)
	width := f.width
	if plane > 0 {
		width >>= h.chromaShiftX
	}
	size, scale := float32(f.lines[min(plane, 1)]*width), float32(int(1)<<(depthOf[P]()-8))
	mean := func(sum uint32) float32 { return float32(float32(float32(sum+uint32(bias))/size) / scale) }
	ratio := float32(f.sampleSquares[plane]+uint64(bias)) / float32(r.sampleSquares[plane]+uint64(bias))
	return sampleMeans{float32(math.Sqrt(float64(ratio))), mean(f.sampleSums[plane]), mean(r.sampleSums[plane])}
}

// lumaWeight converts a factor to a weight with the largest permitted precision.
//
// Parameters:
//   - scale: the factor with 7 bits for the fraction.
func lumaWeight(scale int32) weight {
	w := weight{denom: 7, scale: scale}
	for w.denom > 0 && w.scale > 127 {
		w.denom--
		w.scale >>= 1
	}
	w.scale = min(w.scale, 127)
	return w
}

// roundAway rounds a number to the nearest integer.
//
// Parameters:
//   - v: the number.
func roundAway(v float32) int32 { return int32(math.Round(float64(v))) }

// weightDistances has the ranges for the scale and the offset for each quality of the search.
var weightDistances = [12][2]int32{
	{0, 0}, {0, 0}, {0, 1}, {0, 1}, {0, 1}, {0, 1}, {0, 1}, {1, 1}, {1, 1}, {2, 1}, {2, 1}, {4, 2},
}

// search finds the best weight. It returns false if a weight is not useful.
//
// Parameters:
//   - w: the first estimate. It gets the result.
//   - m: the changes of the plane.
//   - low: this is the search in the lookahead.
//
// The second result is the ratio between the cost with the weight and the cost without a weight.
func (s *weightSearch[P]) search(w *weight, m *sampleMeans, low bool) (bool, float32) {
	original := s.estimate(nil)
	if original == 0 {
		return false, 1
	}
	best, bestCost, found := *w, original, false
	best.offset = 0
	denom := w.denom
	one := float32(int32(1) << denom)
	var ranges [2]int32
	round := float32(0.5)
	if !low {
		ranges, round = weightDistances[s.h.param.Analysis.Subpixel], 0
	}
	last := clip(w.scale+ranges[0], 0, 127)
	for scale := clip(w.scale-ranges[0], 0, 127); scale <= last; scale++ {
		current := scale
		offset := int32(float32(m.source-float32(float32(m.reference*float32(current))/one)) + round)
		if offset < -128 || offset > 127 {
			offset = clip(offset, -128, 127)
			current = int32(clip(float64(float32(float32(one*(m.source-float32(offset)))/m.reference)+0.5), 0, 127))
		}
		first, end := clip(offset-ranges[1], -128, 127), clip(offset+ranges[1], -128, 127)
		for v := first; v <= end; v++ {
			next := weight{true, current, denom, v}
			if cost := s.estimate(&next); cost < bestCost {
				best, bestCost, found = next, cost, true
			}
			if best.offset == first && v != first {
				break // The last offset was better.
			}
		}
	}
	if s.plane == 0 {
		for best.denom > 0 && best.scale&1 == 0 {
			best.denom--
			best.scale >>= 1
		}
	}
	ratio := float32(bestCost) / float32(original)
	if !found || best.scale == 1<<best.denom && best.offset == 0 || ratio > 0.998 {
		return false, ratio
	}
	*w = best
	return true, ratio
}

// findWeights finds the weights for the first reference picture of a P picture.
//
// Parameters:
//   - f, r: the picture and its reference picture.
//   - low: this is the search in the lookahead. It uses only the luma.
func (h *coder[P]) findWeights(f, r *frame[P], low bool) {
	weights := &f.weights[0]
	*weights = [3]weight{}
	f.weightsReady = false
	var means [3]sampleMeans
	for plane := range pick(low, 1, 3) {
		means[plane] = h.compareSamples(f, r, plane)
	}
	denom := int32(7)
	if !low {
		for ; denom > 0; denom-- {
			if limit := 127 / float32(int32(1)<<denom); means[1].scale < limit && means[2].scale < limit {
				break
			}
		}
	}
	for plane := range pick(h.chromaFormat() != chroma400, 3, 1) {
		if plane > 0 && (!weights[0].active || low) {
			break
		}
		m, w := &means[plane], &weights[plane]
		if abs32(m.reference-m.source) < 0.5 && abs32(1-m.scale) < 1.0/128 {
			continue
		}
		var s *weightSearch[P]
		var first weight
		if plane == 0 {
			first = lumaWeight(roundAway(m.scale * 128))
			if !f.intraCalculated {
				h.newEstimator().frameCost([]*frame[P]{f}, 0, 0, 0)
			}
			s = h.newLumaWeights(f, r)
		} else {
			first = weight{denom: denom, scale: clip(roundAway(m.scale*float32(int32(1)<<denom)), 0, 255)}
			if first.scale > 127 {
				weights[1], weights[2] = weight{}, weight{}
				break
			}
			s = h.newChromaWeights(f, r, plane)
		}
		found, ratio := s.search(&first, m, low)
		if !found {
			continue
		}
		*w = first
		if h.param.Analysis.WeightedP == weightFake && plane == 0 {
			f.weightedCostDelta[f.index-r.index-1] = ratio
		}
	}
	unifyDenominators(&weights[1], &weights[2])
	if weights[0].active && low {
		dst := h.mb.weightBuffers[0]
		h.k.weighPlane(dst, r.low[0], r.lowStride, r.lowWidth+2*padColumns, r.lowLines+2*padRows, &weights[0])
		f.weighted[0] = dst
	}
}

// abs32 returns the absolute value of a number.
//
// Parameters:
//   - v: the number.
func abs32(v float32) float32 { return float32(math.Abs(float64(v))) }

// unifyDenominators changes the weights of the two chroma planes to the same denominator, because the stream has only one.
//
// Parameters:
//   - a, b: the weights.
func unifyDenominators(a, b *weight) {
	if !a.active && !b.active {
		return
	}
	denom := pick(a.active, a.denom, b.denom)
	even := func(w *weight) bool { return !w.active || w.scale&1 == 0 }
	// A plane without a weight has the scale one. With 7 bits for the fraction the stream cannot contain this value.
	for !(a.active && b.active) && denom == 7 || denom > 0 && even(a) && even(b) {
		denom--
		for _, w := range [2]*weight{a, b} {
			if w.active {
				w.scale >>= 1
				w.denom = denom
			}
		}
	}
}
