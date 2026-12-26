// The quantizer of a picture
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

// estimateScale returns the scale for the quantizer of the current picture.
func (h *coder[P]) estimateScale() float32 {
	r, kind := h.rate, h.header.kind
	var e rateEntry
	if r.secondPass {
		e = *r.entry
		if kind != e.slice {
			h.logf(LogError, "slice=%c but 2pass stats say %c\n", sliceNames[kind], sliceNames[e.slice])
		}
	}
	if kind == sliceB {
		return h.estimateB(&e)
	}
	bits := float64(8*(h.totals.sizes[sliceI]+h.totals.sizes[sliceP]+h.totals.sizes[sliceB]) - r.fillerBits)
	predicted := bits
	h.activeThreads(func(_ *rateControl[P], planned float64) { predicted += planned })
	window := 2 * r.tolerance * r.bitrate
	var scale float32
	if r.secondPass {
		scale = h.estimateSecondPass(&e, window, bits, predicted)
	} else {
		scale = h.estimateOnePass(window, predicted)
	}
	r.lastScales[kind], r.lastScale = float64(scale), float64(scale)
	if !(r.secondPass && !r.buffer) && h.source.index == 0 {
		r.lastScales[sliceP] = float64(scale * h.param.Rate.IPFactor)
	}
	if r.secondPass {
		r.planned = e.bits(float64(scale))
	} else {
		r.planned = float64(r.predictors[0][kind].size(scale, float32(r.lastCost)))
	}
	scale = h.limitSize(scale)
	if r.buffer && r.singlePicture {
		r.planned = min(r.fillRate, h.largestSize())
	}
	r.estimated.store(float32(r.planned))
	return scale
}

// largestSize returns the largest size of the current picture in bits.
func (h *coder[P]) largestSize() float64 { return min(h.rate.mostSize, max(h.rate.fill, 0.001)) }

// limitSize increases a scale if the planned size of the picture is too large.
//
// Parameters:
//   - scale: the scale.
func (h *coder[P]) limitSize(scale float32) float32 {
	r := h.rate
	if most := h.largestSize(); r.buffer && r.planned > most {
		scale = float32(float64(scale) * (r.planned / most))
		r.planned = most
	}
	return scale
}

// estimateB returns the scale for a B picture. It is near the mean of the two adjacent P pictures.
//
// Parameters:
//   - e: the entry from the first pass.
func (h *coder[P]) estimateB(e *rateEntry) float32 {
	r, f, offset := h.rate, h.source, quantizerOffset[P]()
	var intra [2]bool
	var distances [2]int
	var quantizers [2]float32
	for i, near := range h.nearest {
		intra[i], distances[i], quantizers[i] = near.kind.intra(), abs(f.poc-near.poc), near.quantizerRate
		if near.kind == TypeReferenceB {
			quantizers[i] = float32(float64(quantizers[i]) - float64(r.offsetB/2))
		}
	}
	var q float32
	switch {
	case intra[0] && intra[1]:
		q = float32(float64((quantizers[0]+quantizers[1])/2) + r.offsetI)
	case intra[0]:
		q = quantizers[1]
	case intra[1]:
		q = quantizers[0]
	default:
		q = (float32(quantizers[0]*float32(distances[1])) + float32(quantizers[1]*float32(distances[0]))) /
			float32(distances[0]+distances[1])
	}
	q = float32(float64(q) + pick(f.kept, r.offsetB/2, r.offsetB))
	r.unlimited = q
	scale := toScale(q, offset)
	if r.secondPass {
		r.planned = e.bits(float64(scale))
	} else {
		r.planned = float64(r.predictorB.size(scale, float32(h.references[1][h.referenceCounts[1]-1].satd)))
	}
	scale = h.limitSize(scale)
	r.estimated.store(float32(r.planned))
	if r.buffer {
		r.lastCost = h.pictureCost()
	}
	return scale
}

// ratio returns the scale of a picture relative to the other pictures from its complexity.
//
// Parameters:
//   - e: the data of the picture.
//   - factor: the scale is the ratio divided by this factor.
//   - number: the picture for the zone, or -1.
func (h *coder[P]) ratio(e *rateEntry, factor float64, number int) float64 {
	r := h.rate
	var q float64
	if h.param.Rate.MacroblockTree {
		seconds := h.clipDuration(float64(e.duration) * h.toSeconds(1))
		q = libm.Pow(float64(h.standardDuration())/seconds, float64(1-h.param.Rate.Compress))
	} else {
		q = libm.Pow(float64(e.blurred), 1-r.compress)
	}
	if math.IsInf(q, 0) || math.IsNaN(q) || e.texture+e.vectors == 0 {
		q = r.lastScales[e.slice]
	} else {
		r.lastRatio = q
		q /= factor
		r.lastScale = q
	}
	return r.zoneOf(number).apply(q, quantizerOffset[P]())
}

// standardDuration returns the duration of a picture for which the rate control does not change the quality.
func (h *coder[P]) standardDuration() float32 { return float32(0.04) / h.viewCount() }

// estimateOnePass returns the scale for an I or a P picture without a first pass. The function finds the scale that gives the
// bit rate for all pictures until now. Then it changes the scale for the complexity of the picture and for the difference from
// the bit rate.
//
// Parameters:
//   - window: the number of bits that the stream can differ from the bit rate.
//   - predicted: the number of bits, with the planned sizes of the pictures that are not complete.
func (h *coder[P]) estimateOnePass(window, predicted float64) float32 {
	r, p, f, kind, offset := h.rate, &h.param.Rate, h.source, h.header.kind, quantizerOffset[P]()
	r.lastCost = h.pictureCost()
	r.complexity = float64(r.complexity*0.5) +
		float64(r.lastCost)/(h.clipDuration(float64(f.seconds))/float64(h.standardDuration()))
	r.complexityCount = float64(r.complexityCount*0.5) + 1
	e := rateEntry{
		texture: r.lastCost, blurred: float32(r.complexity / r.complexityCount), scale: 1, slice: kind, duration: f.duration,
	}
	overflow := 1.0
	var scale float32
	if p.Method == RateConstantQuality {
		scale = float32(h.ratio(&e, r.qualityFactor, f.index))
	} else {
		scale = float32(h.ratio(&e, r.wantedBits/r.complexitySum, f.index))
		// This correction is not good for a constant bit rate with a buffer, and not for pictures without content.
		if !r.constantBuffer && r.lastCost != 0 {
			seconds := float64(h.frameIndex) / r.rate
			if h.param.VariableRate && h.frameIndex > 0 {
				seconds = float64(f.reorderedPTS-h.reorderedDelay) * float64(h.param.TimeNum) / float64(h.param.TimeDen)
			}
			if wanted := float64(seconds * r.bitrate); wanted > 0 {
				window *= roundedSquareRoot(seconds)
				overflow = clip(1+float64((predicted-wanted)/window), 0.5, 2)
				scale = float32(float64(scale) * overflow)
			}
		}
	}
	switch {
	case kind == sliceI && h.param.KeyframeMax > 1 && r.lastKind != sliceI:
		scale = toScale(float32(r.sumP/r.normP), offset) / p.IPFactor
	case h.frameIndex > 0:
		if p.Method != RateConstantQuality {
			// The limits are not symmetric. Symmetric limits prevent the correction if the complexity changes quickly.
			least, most := r.lastScales[kind]/r.step, r.lastScales[kind]*r.step
			if overflow > 1.1 && h.frameIndex > 3 {
				most *= r.step
			} else if overflow < 0.9 {
				least /= r.step
			}
			scale = float32(clip(float64(scale), least, most))
		}
	case p.Method == RateConstantQuality && r.compress != 1:
		scale = toScale(h.firstQuantizer(), offset) / p.IPFactor
	}
	r.unlimited = toQuantizer(scale, offset)
	return float32(h.limitToBuffer(float64(scale)))
}

// estimateSecondPass returns the scale for an I or a P picture from the results of the first pass.
//
// Parameters:
//   - e: the entry from the first pass.
//   - window, predicted: refer to [coder.estimateOnePass].
//   - bits: the number of bits of the complete pictures.
func (h *coder[P]) estimateSecondPass(e *rateEntry, window, bits, predicted float64) float32 {
	r, kind := h.rate, h.header.kind
	least, most := r.least[kind], r.most[kind]
	if count := len(r.entries); count > h.frameIndex {
		// Decrease the window near the end of the video.
		position := e.expectedBits / r.ordered[count-1].expectedBits
		window *= 0.5 * max(math.Sqrt((1-position)*float64(count)), 0.5)
	}
	scale := float32(e.newScale)
	scale = float32(float64(scale) / clip((window-(predicted-e.expectedBits))/window, 0.5, 2))
	if float64(h.frameIndex) >= r.rate && r.expectedBits >= 1 {
		weight := clip(float64(h.frameIndex)/float64(len(r.entries))*100, 0, 1)
		scale = float32(float64(scale) * libm.Pow(bits/r.expectedBits, weight))
	}
	r.unlimited = toQuantizer(scale, quantizerOffset[P]())
	if r.buffer {
		fill := func() float64 { return r.fill + r.fillRate - e.bits(float64(scale)) }
		expected, fullness := fill(), e.expectedFill/r.size
		limit := most
		if fullness >= 0.05 {
			limit = min(max(float64(scale)*(2-fullness), e.newScale), most)
		}
		for expected < e.expectedFill/(1+fullness) && float64(scale) < limit || expected < 0 && float64(scale) < most {
			scale = float32(float64(scale) * 1.05)
			expected = fill()
		}
		r.lastCost = h.pictureCost()
	}
	return float32(clip(float64(scale), least, most))
}
