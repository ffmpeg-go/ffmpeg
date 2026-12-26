// The model of the buffer of the decoder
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

import "math"

// fillerOverhead is the smallest number of bytes in a unit with filler data.
const fillerOverhead = 6

// activeThreads calls a function for each thread that encodes a different picture, in the order of the stream.
//
// Parameters:
//   - use: the function.
func (h *coder[P]) activeThreads(use func(t *rateControl[P], planned float64)) {
	for i := 1; i < h.frameThreads; i++ {
		if t := h.shared.threads[(h.index+i)%h.frameThreads]; t.active {
			use(t.rate, max(t.rate.planned, float64(t.rate.estimated.load())))
		}
	}
}

// startBuffer calculates the content of the buffer and the largest size of the current picture.
//
// Parameters:
//   - overhead: refer to [coder.startRate].
func (h *coder[P]) startBuffer(overhead int) {
	r, f := h.rate, h.source
	clear(h.output.rowBits)
	clear(h.output.rowQuantizers)
	clear(h.output.rowScales)
	r.row = &r.rows[h.header.kind]
	r.fillRate = float64(f.bufferDuration) * r.maxRate * float64(h.sps.units) / float64(h.sps.scale)

	r.fill = float64(r.leastFill / int64(h.sps.scale))
	h.activeThreads(func(t *rateControl[P], planned float64) {
		r.fill = min(max(r.fill-planned, 0)+t.fillRate, r.size)
	})
	r.fill = min(r.fill, r.size) - float64(overhead)

	// The standard has a limit for the size of a picture.
	if h.sps.profile > profileHigh {
		r.mostSize = 1e9
		return
	}
	l := &levels[0]
	for i := range levels {
		if levels[i].number == h.param.Level {
			l = &levels[i]
		}
	}
	divisor := float64(pick(h.param.Bluray, 4, l.minCompress))
	unit := float64(384 * depthOf[P]())
	if h.frameIndex == 0 {
		seconds := 1 / pick(h.param.Level >= 60, 300.0, 172)
		r.mostSize = unit * max(float64(h.mb.count), seconds*float64(l.rate)) / divisor
	} else {
		r.mostSize = unit * h.toSeconds(f.bufferDuration) * float64(l.rate) / divisor
	}
}

// updateBuffer changes the content of the buffer after a picture. It returns the number of bytes of filler data.
//
// Parameters:
//   - size: the size of the picture in bits.
func (h *coder[P]) updateBuffer(size int) (filler int) {
	r, scale := h.rate, int64(h.sps.scale)
	capacity := int64(h.sps.hrd.size) * scale
	if r.lastCost >= h.mb.count {
		r.predictors[0][h.header.kind].update(toScale(r.sum, quantizerOffset[P]()), float32(r.lastCost), float32(size))
	}
	if !r.buffer {
		return 0
	}
	change := func(v int64) {
		r.bufferFill += v
		r.leastFill += v
	}
	change(-int64(size) * scale)
	if r.leastFill < 0 {
		level, reason := LogWarning, ""
		if r.qualityIncrement != 0 && r.quantizer >= r.unlimited+r.qualityIncrement {
			level, reason = LogDebug, " due to CRF-max"
		}
		h.logf(level, "VBV underflow%s (frame %d, %.0f bits)\n", reason, h.frameIndex, float64(r.leastFill)/float64(scale))
		r.bufferFill, r.leastFill = 0, 0
	}
	if h.param.AVCIntraClass != 0 {
		change(capacity)
	} else {
		change(int64(h.sps.hrd.rate) * int64(h.sps.units) * h.source.bufferDuration)
	}
	if r.bufferFill <= capacity {
		return 0
	}
	if !h.param.Rate.Filler {
		r.bufferFill, r.leastFill = min(r.bufferFill, capacity), min(r.leastFill, capacity)
		return 0
	}
	unit := scale * 8
	filler = int((r.bufferFill - capacity + unit - 1) / unit)
	change(-int64(h.fillerSize(filler)) * unit)
	return filler
}

// fillerSize returns the size of a unit with filler data.
//
// Parameters:
//   - filler: the necessary number of bytes.
func (h *coder[P]) fillerSize(filler int) int {
	if h.param.AVCIntraClass != 0 {
		return filler
	}
	return max(fillerOverhead-toInt(h.param.AnnexB), filler)
}

// setInitialDelay calculates the time between the arrival of a key picture and its decoding.
func (h *coder[P]) setInitialDelay() {
	const clock = 90000
	r, hrd, scale := h.rate, &h.sps.hrd, uint64(h.sps.scale)
	denominator := uint64(hrd.rate) * scale / r.delayDivisor
	capacity, factor := uint64(hrd.size)*scale, clock/r.delayDivisor
	if r.bufferFill < 0 || r.bufferFill > int64(capacity) {
		h.logf(
			LogWarning, "CPB %s: %.0f bits in a %.0f-bit buffer\n", pick(r.bufferFill < 0, "underflow", "overflow"),
			float64(r.bufferFill)/float64(scale), float64(capacity)/float64(scale),
		)
	}
	h.initialDelay = int(factor * uint64(r.bufferFill) / denominator)
	h.initialOffset = int(factor*capacity/denominator) - h.initialDelay
	r.leastFill = min(r.leastFill, int64(uint64(h.initialDelay)*denominator/factor))
}

// setTiming calculates the times when the decoder gets and decodes a picture.
//
// Parameters:
//   - size: the size of the picture in bits.
//   - filler: the number of bytes of filler data.
func (h *coder[P]) setTiming(size, filler int) {
	const clock = 90000
	r, f := h.rate, h.source
	t := &f.timing
	if f.index == 0 {
		r.initialDelay, r.initialOffset = h.initialDelay, h.initialOffset
		r.firstRemoval = float64(r.initialDelay) / clock
		t.InitialArrival, t.Removal = 0, r.firstRemoval
	} else {
		t.Removal = r.firstRemoval + h.toSeconds(f.removalDelay-h.refreshOffset)
		if f.keyframe {
			r.firstRemoval = t.Removal
			r.initialDelay, r.initialOffset = h.initialDelay, h.initialOffset
		}
		earliest := t.Removal - float64(r.initialDelay)/clock
		if !f.keyframe {
			earliest -= float64(r.initialOffset) / clock
		}
		t.InitialArrival = r.previousArrivalTime
		if !h.sps.hrd.constant {
			t.InitialArrival = max(t.InitialArrival, earliest)
		}
	}
	if filler != 0 {
		size += max(fillerOverhead-toInt(h.param.AnnexB), filler) * 8
	}
	t.FinalArrival = t.InitialArrival + float64(size)/float64(h.sps.hrd.rate)
	r.previousArrivalTime = t.FinalArrival
	t.Output = h.toSeconds(f.outputDelay) + t.Removal
}

// limitToBuffer changes a scale such that the buffer of the decoder does not become empty.
//
// Parameters:
//   - scale: the scale.
func (h *coder[P]) limitToBuffer(scale float64) float64 {
	r, p, kind := h.rate, &h.param.Rate, h.header.kind
	if r.buffer && r.lastCost > 0 {
		first, seconds, cost := scale, h.toSeconds(h.source.bufferDuration), float32(r.lastCost)
		if p.Lookahead != 0 {
			scale = h.limitToLookahead(scale, seconds)
		} else {
			if (kind == sliceP || kind == sliceI && r.lastKind == sliceI) && r.fill/r.size < 0.5 {
				scale /= clip(2*r.fill/r.size, 0.5, 1)
			}
			// This limit is mostly for I pictures.
			bits := float64(r.predictors[0][kind].size(float32(scale), cost))
			most := pick(float64(p.BufferSize) >= float64(5*p.BufferRate)/r.rate, 2.0, 1)
			least := pick(r.singlePicture, 1.0, 2)
			if bits > r.fill/most {
				factor := clip(r.fill/(most*bits), 0.2, 1)
				scale /= factor
				bits *= factor
			}
			if bits < r.fillRate/least {
				scale *= clip(bits*least/r.fillRate, 0.001, 1)
			}
			scale = max(first, scale)
		}
		if kind == sliceP && !r.singlePicture {
			scale = max(first/2, h.useOverflow(scale, seconds))
		}
		if !r.constantBuffer {
			scale = max(first, scale)
		}
	}
	return h.limitScale(kind, scale)
}

// limitToLookahead increases or decreases a scale until the pictures in the lookahead keep the buffer in a good state.
//
// Parameters:
//   - scale: the scale.
//   - seconds: the duration of the picture.
func (h *coder[P]) limitToLookahead(scale, seconds float64) float64 {
	const most = 1000 // This prevents an infinite loop.
	r, p, f, kind := h.rate, &h.param.Rate, h.source, h.header.kind
	increased, decreased := false, false
	for i := 0; i < most && !(increased && decreased); i++ {
		var scales [3]float64
		scales[sliceP] = scale
		if kind == sliceI {
			scales[sliceP] = scale * float64(p.IPFactor)
		}
		scales[sliceB] = scales[sliceP] * float64(p.PBFactor)
		scales[sliceI] = scales[sliceP] / float64(p.IPFactor)
		fill := r.fill - float64(r.predictors[0][kind].size(float32(scale), float32(r.lastCost)))
		total, last := 0.0, seconds
		for j := 0; fill >= 0 && fill <= r.size; j++ {
			total += last
			fill += float64(r.maxRate * last)
			if f.plannedTypes[j] == TypeAutomatic {
				break
			}
			next := sliceP
			if f.plannedTypes[j].intra() {
				next = sliceI
			} else if f.plannedTypes[j].bidirectional() {
				next = sliceB
			}
			fill -= float64(r.predictors[0][next].size(float32(scales[next]), float32(f.plannedCosts[j])))
			last = f.plannedDurations[j]
		}
		// Try to fill at least half of the buffer.
		change := float64(total * r.maxRate * 0.5)
		if fill < min(r.fill+change, r.size*0.5) {
			scale *= 1.01
			increased = true
			continue
		}
		// Try not to fill more than 80 percent.
		if r.constantBuffer && fill > clip(r.fill-change, r.size*0.8, r.size) {
			scale /= 1.01
			decreased = true
			continue
		}
		break
	}
	return scale
}

// useOverflow decreases the scale of a P picture if the buffer has bits that it cannot keep until the next P picture.
//
// Parameters:
//   - scale, seconds: refer to [coder.limitToLookahead].
func (h *coder[P]) useOverflow(scale, seconds float64) float64 {
	r, cost := h.rate, float32(h.rate.lastCost)
	count := r.bFrames
	bits := float64(r.predictors[0][h.header.kind].size(float32(scale), cost))
	bitsB := float64(r.predictorB.size(float32(scale*float64(h.param.Rate.PBFactor)), cost))
	duration := 0.0
	for _, v := range h.source.plannedDurations[:count] {
		duration += v
	}
	if bitsB*float64(count) > duration*r.maxRate {
		count, duration = 0, 0
	}
	group := bits + float64(float64(count)*bitsB)
	if space := r.fill + float64((duration+seconds)*r.maxRate) - r.size; group < space {
		scale *= max(group/space, bits/(0.5*r.size))
	}
	return scale
}

// limitScale obeys the limits for the quantizers.
//
// Parameters:
//   - kind: the type of the slice.
//   - scale: the scale.
func (h *coder[P]) limitScale(kind sliceType, scale float64) float64 {
	r := h.rate
	least, most := r.least[kind], r.most[kind]
	if r.qualityIncrement != 0 {
		most = min(most, float64(toScale(r.unlimited+r.qualityIncrement, quantizerOffset[P]())))
	}
	if least == most {
		return least
	}
	if r.secondPass {
		return smoothLimit(scale, least, most)
	}
	return clip(scale, least, most)
}

// roundedSquareRoot returns the larger of one and a square root.
//
// Parameters:
//   - v: the number.
func roundedSquareRoot(v float64) float64 { return max(1, math.Sqrt(v)) }
