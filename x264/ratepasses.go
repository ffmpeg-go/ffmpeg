// The rate control of the second pass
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

// Ported to Go from encoder/ratecontrol.c in x264 core 165, commit b35605ac.

package x264

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// rateEntry has the statistics of a picture from the first pass, and its plan for the second pass.
type rateEntry struct {
	slice          sliceType
	kind           PictureType
	kept           bool // Other pictures use the picture.
	direct         byte // The better prediction for direct macroblocks: 's' for spatial, 't' for temporal, or '-'.
	scale          float64
	vectors        int // The numbers of bits.
	texture        int
	other          int
	intra, inter   int // The numbers of macroblocks.
	skipped        int
	expectedBits   float64 // The planned number of bits before the picture.
	expectedFill   float64
	newScale       float64
	newQuantizer   float32
	blurred        float32 // The mean complexity of the near pictures.
	weights        [3][2]int
	denominators   [2]int
	uses           []int // The number of macroblocks that use each reference picture.
	duration       int64
	bufferDuration int64
}

// bits estimates the size of the picture with a different scale.
//
// Parameters:
//   - scale: the scale.
func (e *rateEntry) bits(scale float64) float64 {
	scale = max(scale, 0.1)
	// The vectors do not become smaller below the quantizer 12, because the cost of vectors is constant there.
	return float64((float64(e.texture)+0.1)*libm.Pow(e.scale/scale, 1.1)) +
		float64(float64(e.vectors)*libm.Pow(max(e.scale, 1)/max(scale, 1), 0.5)) + float64(e.other)
}

// smoothLimit limits a scale without a hard limit.
//
// Parameters:
//   - scale: the scale.
//   - least, most: the limits.
func smoothLimit(scale, least, most float64) float64 {
	low, high := libm.Log(least), libm.Log(most)
	q := (libm.Log(scale)-low)/(high-low) - 0.5
	q = 1 / (1 + libm.Exp(-4*q))
	return libm.Exp(float64(q*(high-low)) + low)
}

// weightOf returns the part of a picture that uses the previous pictures.
//
// Parameters:
//   - e: the picture.
func (h *coder[P]) weightOf(e *rateEntry) float64 {
	part := float64(float32(e.intra) / float32(h.mb.count))
	return 1 - float64(part*part)
}

// planPasses distributes the bits of the video to its pictures.
func (h *coder[P]) planPasses() error {
	r, p := h.rate, &h.param.Rate
	duration, other := int64(0), 0
	for i := range r.entries {
		duration += r.entries[i].duration
		other += r.entries[i].other
	}
	count := float64(len(r.entries))
	available := math.Trunc(float64(p.Bitrate) * 1000 * (float64(duration) * h.toSeconds(1)))
	if available < float64(other) {
		return h.fail("requested bitrate is too low. estimated minimum is %d kbps", int(float64(other)*r.rate/(count*1000)))
	}
	for i := range r.entries {
		h.blurComplexity(i)
	}
	h.findPlan(available)
	if r.buffer {
		h.planFill(available)
	}
	if expected := r.sumExpected(); math.Abs(expected/available-1) > 0.01 {
		h.reportPlan(expected, available)
	}
	return nil
}

// blurComplexity calculates the mean complexity of the pictures near a picture. This prevents that one simple picture gives a
// bad quantizer to the complex pictures near it.
//
// Parameters:
//   - number: the picture.
func (h *coder[P]) blurComplexity(number int) {
	r, blur := h.rate, float64(h.param.Rate.ComplexityBlur)*2
	var sum, weights float64
	add := func(e *rateEntry, distance int, weight float64) {
		seconds := h.clipDuration(float64(e.duration)*h.toSeconds(1)) / float64(h.standardDuration())
		weight = float64(weight * libm.Exp(float64(-distance*distance)/200))
		weights += weight
		sum += float64(weight * (e.bits(1) - float64(e.other)) / seconds)
	}
	weight := 1.0
	for j := 1; float64(j) < blur && j < len(r.entries)-number; j++ {
		e := &r.entries[number+j]
		if weight *= h.weightOf(e); weight < 0.0001 {
			break
		}
		add(e, j, weight)
	}
	weight = 1
	for j := 0; float64(j) <= blur && j <= number; j++ {
		e := &r.entries[number-j]
		add(e, j, weight)
		if weight *= h.weightOf(e); weight < 0.0001 {
			break
		}
	}
	r.entries[number].blurred = float32(sum / weights)
}

// findPlan searches the factor for the scales that gives the available number of bits.
//
// Parameters:
//   - available: the number of bits.
func (h *coder[P]) findPlan(available float64) {
	r := h.rate
	scales := make([]float64, len(r.entries))
	expected := 1.0
	for i := range r.entries {
		e := &r.entries[i]
		q := h.ratio(e, 1, i)
		expected += e.bits(q)
		r.lastScales[e.slice] = q
	}
	complexity, _ := h.pictureComplexity()
	step, factor := available/expected, 0.0
	for change := 1e4 * step; change > 1e-7*step; change *= 0.5 {
		factor += change
		r.lastKind, r.lastNormP, r.normP = -1, 1, 0
		first := libm.Pow(complexity, 1-r.compress) / factor
		r.lastScales = [3]float64{first, first, first}
		for i := range r.entries {
			e := &r.entries[i]
			scales[i] = h.ratio(e, factor, -1)
			r.lastScales[e.slice] = scales[i]
		}
		for i := len(r.entries) - 1; i >= 0; i-- {
			scales[i] = h.limitChange(&r.entries[i], scales[i], i)
		}
		expected = 0
		for i, scale := range h.blurScales(scales) {
			e := &r.entries[i]
			e.newScale = h.limitScale(e.slice, scale)
			expected += e.bits(e.newScale)
		}
		if expected > available {
			factor -= change
		}
	}
}

// limitChange limits the difference between the scales of adjacent pictures. The scales of I and B pictures depend on the scales
// of the P pictures.
//
// Parameters:
//   - e: the picture.
//   - scale: its scale.
//   - number: the number of the picture.
func (h *coder[P]) limitChange(e *rateEntry, scale float64, number int) float64 {
	r, p, offset := h.rate, &h.param.Rate, quantizerOffset[P]()
	switch {
	case e.slice == sliceI:
		scaleP := func() float64 { return float64(toScale(float32(r.sumP/r.normP), offset)) / float64(p.IPFactor) }
		if r.normP >= 1 {
			scale = scaleP()
		} else if r.normP > 0 {
			scale = float64(r.normP*scaleP()) + float64((1-r.normP)*scale)
		}
	case e.slice == sliceB:
		scale = r.lastScales[max(r.lastKind, 0)]
		if !e.kept {
			scale *= float64(p.PBFactor)
		}
	case r.lastKind == sliceP && e.texture == 0:
		scale = r.lastScales[sliceP]
	}
	if r.lastKind == e.slice && (e.slice != sliceI || r.lastNormP < 1) {
		last := r.lastScales[e.slice]
		scale = max(min(scale, last*r.step), last/r.step)
	}
	r.lastScales[e.slice] = scale
	if e.slice != sliceB {
		r.lastKind = e.slice
	}
	switch e.slice {
	case sliceI:
		r.lastNormP, r.normP, r.sumP = r.normP, 0, 0
	case sliceP:
		weight := float64(float32(h.weightOf(e)))
		r.sumP = weight * (float64(toQuantizer(float32(scale), offset)) + r.sumP)
		r.normP = weight * (1 + r.normP)
	}
	return r.zoneOf(number).apply(scale, offset)
}

// blurScales makes the curve of the scales smooth.
//
// Parameters:
//   - scales: the scales.
func (h *coder[P]) blurScales(scales []float64) []float64 {
	r, blur := h.rate, float64(h.param.Rate.QuantizerBlur)
	size := int(blur*4) | 1
	if size <= 1 {
		return scales
	}
	result := make([]float64, len(scales))
	for i := range scales {
		var sum, weights float64
		for d := -size / 2; d <= size/2; d++ {
			j := i + d
			if j < 0 || j >= len(scales) || r.entries[j].slice != r.entries[i].slice {
				continue
			}
			weight := libm.Exp(float64(-d*d) / float64(blur*blur))
			sum += float64(scales[j] * weight)
			weights += weight
		}
		result[i] = sum / weights
	}
	return result
}

// sumExpected calculates the planned position of each picture in the stream, and returns the planned size of the stream.
func (r *rateShared) sumExpected() (bits float64) {
	for _, e := range r.ordered {
		e.expectedBits = bits
		bits += e.bits(e.newScale)
	}
	return bits
}

// fillPlan is the planned content of the buffer after each picture. The first entry is before the first picture.
type fillPlan []float64

// findInterval finds pictures that make the buffer empty or too full. The interval starts at the first picture that can change
// the buffer at the end of the interval. The function returns false if there is no such interval.
//
// Parameters:
//   - fills: the content of the buffer. The function calculates it.
//   - first: the start of the search.
//   - overflow: find pictures that make the buffer too full.
func (h *coder[P]) findInterval(fills fillPlan, first int, overflow bool) (start, end int, found bool) {
	r := h.rate
	low, high := 0.1*r.size, 0.9*r.size
	fill := fills[first]
	start, end = -1, -1
	for i := first; i < len(r.ordered); i++ {
		e := r.ordered[i]
		change := float64(e.bufferDuration)*r.maxRate*float64(h.sps.units)/float64(h.sps.scale) - e.bits(e.newScale)
		if !overflow {
			change = -change
		}
		fill = clip(fill+change, 0, r.size)
		fills[i+1] = fill
		if fill <= low || i == 0 {
			if end >= 0 {
				break
			}
			start = i
		} else if fill >= high && start >= 0 {
			end = i
		}
	}
	return start, end, start >= 0 && end >= 0
}

// scaleInterval changes the scales of an interval. It returns false if the limits prevent a change.
//
// Parameters:
//   - start, end: the interval.
//   - factor: the factor.
func (h *coder[P]) scaleInterval(start, end int, factor float64) (changed bool) {
	r, p, offset := h.rate, &h.param.Rate, quantizerOffset[P]()
	least, most := float64(toScale(float32(p.QuantizerMin), offset)), float64(toScale(float32(p.QuantizerMax), offset))
	if start > 0 {
		start++
	}
	for _, e := range r.ordered[start : end+1] {
		old := clip(e.newScale, least, most)
		e.newScale = clip(old*factor, least, most)
		changed = changed || e.newScale != old
	}
	return changed
}

// planFill changes the plan such that the buffer never becomes empty.
//
// Parameters:
//   - available: the number of bits for the video.
func (h *coder[P]) planFill(available float64) {
	r, begin := h.rate, float64(h.param.Rate.BufferStart)
	fills := make(fillPlan, len(r.entries)+1)
	possible, expected := true, 0.0
	for {
		previous := expected
		if expected != 0 {
			// Use bits that the buffer cannot keep.
			factor := max(min(expected/available, 0.999), 0.9)
			fills[0] = r.size * begin
			for first, changed := 0, true; changed; {
				start, end, found := h.findInterval(fills, first, true)
				if !found {
					break
				}
				changed = h.scaleInterval(start, end, factor)
				first = end
			}
		}
		fills[0] = r.size * (1 - begin)
		possible = true
		for first := 0; possible; {
			start, end, found := h.findInterval(fills, first, false)
			if !found {
				break
			}
			possible = h.scaleInterval(start, end, 1.001)
			first = start
		}
		expected = r.sumExpected()
		if expected >= 0.995*available || int64(expected+0.5) <= int64(previous+0.5) {
			break
		}
	}
	if !possible {
		h.logf(LogWarning, "vbv-maxrate issue, qpmax or vbv-maxrate too low\n")
	}
	for i, e := range r.ordered {
		e.expectedFill = r.size - fills[i+1]
	}
}

// reportPlan tells the user that the plan does not have the correct bit rate.
//
// Parameters:
//   - expected: the planned number of bits.
//   - available: the number of bits for the video.
func (h *coder[P]) reportPlan(expected, available float64) {
	r, p := h.rate, &h.param.Rate
	mean, count := 0.0, float64(len(r.entries))
	for i := range r.entries {
		mean += r.entries[i].newScale
	}
	mean = float64(toQuantizer(float32(mean/count), quantizerOffset[P]()))
	if expected > available || !r.buffer {
		h.logf(LogWarning, "Error: 2pass curve failed to converge\n")
	}
	h.logf(
		LogWarning, "target: %.2f kbit/s, expected: %.2f kbit/s, avg QP: %.4f\n",
		float64(p.Bitrate), expected*r.rate/(count*1000), mean,
	)
	switch {
	case expected < available && mean < float64(p.QuantizerMin+2):
		if p.QuantizerMin > 0 {
			h.logf(LogWarning, "try reducing target bitrate or reducing qp_min (currently %d)\n", p.QuantizerMin)
		} else {
			h.logf(LogWarning, "try reducing target bitrate\n")
		}
	case expected > available && mean > float64(p.QuantizerMax-2):
		if p.QuantizerMax < maxQuantizer[P]() {
			h.logf(LogWarning, "try increasing target bitrate or increasing qp_max (currently %d)\n", p.QuantizerMax)
		} else {
			h.logf(LogWarning, "try increasing target bitrate\n")
		}
	case !(r.secondPass && r.buffer):
		h.logf(LogWarning, "internal error\n")
	}
}
