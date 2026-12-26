// The quantizers of the rows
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

// rowSize estimates the size of a row of macroblocks.
//
// Parameters:
//   - y: the row.
//   - scale: the scale of the quantizer.
func (h *coder[P]) rowSize(y int, scale float32) float32 {
	r, out, kind := h.rate, h.output, h.header.kind
	size := r.row[0].size(scale, float32(out.rowCost[y]))
	if kind == sliceI {
		return size
	}
	previous := h.references[0][0]
	if h.frameThreads > 1 && y >= h.knownRows {
		// A different thread can encode this row of the reference picture at the same time.
		return size
	}
	if scale < previous.rowScales[y] {
		// The quality is better than the quality of the reference. It is better to estimate too much than too little.
		return r.row[1].size(scale, float32(out.rowCosts[0][0][y])) + size
	}
	if kind == sliceP && previous.kind == out.kind && previous.rowScales[y] > 0 && previous.rowCost[y] > 0 &&
		abs(previous.rowCost[y]-out.rowCost[y]) < out.rowCost[y]/2 {
		// Also use the size of the same row in the previous picture.
		bits := int32(previous.rowBits[y]) * int32(out.rowCost[y]) / int32(previous.rowCost[y])
		return (size + float32(float32(bits)*previous.rowScales[y])/scale) * 0.5
	}
	return size
}

// sizeToEnd estimates the size of the slice after a row.
//
// Parameters:
//   - y: the row.
//   - quantizer: the quantizer.
func (h *coder[P]) sizeToEnd(y int, quantizer float32) (size float32) {
	scale := toScale(quantizer, quantizerOffset[P]())
	for i := y + 1; i < h.sliceEnd; i++ {
		size += h.rowSize(i, scale)
	}
	return size
}

// otherSlices estimates the size of the slices of the other threads.
//
// Parameters:
//   - reserve: the part of the picture that is a reserve for errors.
//   - mostSize: the largest size of the picture.
func (h *coder[P]) otherSlices(reserve, mostSize float32) float32 {
	r := h.rate
	var size, done float32
	for _, t := range h.shared.threads[:h.param.Threads] {
		if t != h {
			size += t.rate.estimated.load()
			done += t.rate.done.load()
		}
	}
	own := r.estimated.load()
	weight := clip((done+own)/(size+own), 0, 1)
	planned := float32(r.planned - float64(r.planned*float64(reserve)))
	others := max(float32(float64(min(planned, mostSize))-r.plannedSlice), done)
	return float32((size-others)*weight) + others
}

// countMacroblock gives the size of a macroblock to the rate control. At the end of a row, the function can change the
// quantizer. It returns false if the encoder must encode the row again.
//
// Parameters:
//   - bits: the size of the macroblock.
func (h *coder[P]) countMacroblock(bits int) bool {
	const step = 0.5
	r, out, p, y, kind := h.rate, h.output, &h.param.Rate, h.mb.y, h.header.kind
	r.sumAQ += h.mb.quantizer
	if r.buffer {
		out.rowBits[y] += bits
	}
	if h.mb.x != h.mb.width-1 {
		return true
	}
	r.sum += float32(r.quantizer * float32(h.mb.width))
	if !r.buffer {
		return true
	}
	scale := toScale(r.quantizer, quantizerOffset[P]())
	out.rowQuantizers[y], out.rowScales[y] = r.quantizer, scale
	r.row[0].update(scale, float32(out.rowCost[y]), float32(out.rowBits[y]))
	if kind != sliceI && r.quantizer < h.references[0][0].rowQuantizers[y] {
		r.row[1].update(scale, float32(out.rowCosts[0][0][y]), float32(out.rowBits[y]))
	}
	mbaff := toInt(h.header.mbaff)
	if h.header.mbaff && y&1 == 0 {
		return true
	}

	repeatable := h.header.first <= (y-mbaff)*h.mb.width
	previous := out.rowQuantizers[y]
	limit := float32(p.QuantizerMax)
	if r.qualityIncrement != 0 {
		limit = min(limit, r.unlimited+r.qualityIncrement)
	}
	most := min(previous+float32(p.QuantizerStep), limit)
	least := max(previous-float32(p.QuantizerStep), float32(p.QuantizerMin))
	done := 0
	for _, n := range out.rowBits[h.sliceStart : y+1] {
		done += n
	}
	r.done.store(float32(done))
	reserve := float32(clip(1/float64(h.mb.height), 0.05, 0.25))
	mostSize := float32(r.mostSize - float64(r.mostSize*float64(reserve)))
	mostSize = float32(min(float64(mostSize), r.fill-float64(r.fillRate*float64(reserve))))
	others := float32(0)
	if h.param.SlicedThreads {
		others = h.otherSlices(reserve, mostSize)
	}

	// again prepares the thread to encode the row again.
	again := func(quantizer float32) bool {
		r.quantizer = quantizer
		r.sum, r.sumAQ = r.previousSum, r.previousSumAQ
		out.rowBits[y], out.rowBits[y-mbaff] = 0, 0
		return false
	}
	if y >= h.sliceEnd-1 {
		r.estimated.store(float32(done))
		if r.quantizer < most && repeatable && float64(float32(done)+others) > min(r.mostSize, r.fill) {
			return again(most)
		}
		r.previousSum, r.previousSumAQ = r.sum, r.sumAQ
		return true
	}

	if kind == sliceB {
		least = max(least, h.references[0][0].rowQuantizers[y+1], h.references[1][0].rowQuantizers[y+1])
		r.quantizer = max(r.quantizer, least)
	}
	estimate := func() float32 { return float32(done) + h.sizeToEnd(y, r.quantizer) + others }
	left := max(float32(r.fill-r.planned), 0)
	// With more threads, the rate control must be more careful with additional bits.
	tolerance := float32(float64(left/float32(h.param.Threads)) * r.tolerance)
	planned := float32(pick(h.param.SlicedThreads, r.plannedSlice, r.planned))
	trust := clip(float32(done)/planned, 0, 1)
	if trust < 0.05 {
		// The first rows can be flat, and thus they do not tell the size of the picture.
		most, limit = previous, previous
	}
	if kind != sliceI {
		tolerance *= 0.5
	}
	if !r.constantBuffer {
		least = max(least, r.unlimited)
	}
	size := estimate()
	for r.quantizer < most && (float64(size) > r.planned+float64(tolerance) ||
		float64(size) > r.planned && r.quantizer < r.unlimited || float64(size) > r.fill-float64(left*0.5)) {
		r.quantizer += step
		size = estimate()
	}
	// The first row of the slice is the limit. The reference encoder uses the first row of the picture, but with slices in
	// different threads the result is then different each time.
	low := float32(float64(size) + float64((float64((r.fill-r.size+r.fillRate)*float64(float32(0.9)))-float64(size))*float64(trust)))
	r.quantizer -= step
	next := estimate()
	for r.quantizer > least && r.quantizer < previous && (r.quantizer > out.rowQuantizers[h.sliceStart] || r.singlePicture) &&
		next < mostSize && (float64(next) < r.planned*float64(float32(0.8)) || next < low) {
		size = next
		r.quantizer -= step
		next = estimate()
	}
	r.quantizer += step
	for r.quantizer < limit && size > mostSize {
		r.quantizer += step
		size = estimate()
	}
	r.estimated.store(size - others)
	if r.quantizer > most && previous < most && repeatable {
		// The row has much more detail than the last row. Half the difference is sufficient.
		return again(clip((previous+r.quantizer)*0.5, previous+1, most))
	}
	r.previousSum, r.previousSumAQ = r.sum, r.sumAQ
	return true
}

// distributeRate divides the planned size of the picture between the slices of the threads.
func (h *coder[P]) distributeRate() {
	r, threads := h.rate, h.shared.threads[:h.param.Threads]
	scale := toScale(r.quantizer, quantizerOffset[P]())
	planned := r.buffer && r.planned != 0
	for i, t := range threads {
		if t != h {
			rows := t.rate.rows
			if h.frameIndex == 0 {
				rows = r.rows
			}
			*t.rate = *r
			t.rate.rows = rows
		}
		t.rate.row = &t.rate.rows[h.header.kind]
		t.rate.plannedSlice = 0
		if planned {
			t.rate.plannedSlice = float64(r.predictors[i+1][h.header.kind].size(scale, float32(h.costOfRows(t))))
		}
	}
	if !planned {
		return
	}
	normalize := func() {
		total := 0.0
		for _, t := range threads {
			total += t.rate.plannedSlice
		}
		for _, t := range threads {
			t.rate.plannedSlice *= r.planned / total
		}
	}
	normalize()
	if r.singlePicture {
		// The reserve for errors is relatively large for small slices.
		for _, t := range threads {
			reserve := float32(clip(1/float64(t.sliceEnd-t.sliceStart), 0.05, 0.25))
			t.rate.plannedSlice += float64(float64(2*reserve) * r.planned)
		}
		normalize()
	}
	for _, t := range threads {
		t.rate.estimated.store(float32(t.rate.plannedSlice))
	}
}

// costOfRows returns the estimated cost of the slice of a thread.
//
// Parameters:
//   - t: the thread.
func (h *coder[P]) costOfRows(t *coder[P]) (cost int) {
	for _, v := range h.output.rowCost[t.sliceStart:t.sliceEnd] {
		cost += v
	}
	return cost
}

// mergeRate adds the results of the threads to the rate control of the picture.
func (h *coder[P]) mergeRate() {
	r := h.rate
	for i, t := range h.shared.threads[:h.param.Threads] {
		if h.param.Rate.BufferSize != 0 {
			s, count := &t.stat, (t.sliceEnd-t.sliceStart)*h.mb.width
			scale := toScale(t.rate.sum/float32(count), quantizerOffset[P]())
			size := s.vectorBits + s.textureBits + s.otherBits
			r.predictors[i+1][h.header.kind].update(scale, float32(h.costOfRows(t)), float32(size))
		}
		if i > 0 {
			r.sum += t.rate.sum
			r.sumAQ += t.rate.sumAQ
		}
	}
}
