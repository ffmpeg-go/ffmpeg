// The threads of the x264 encoder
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

// Ported to Go from encoder/encoder.c in x264 core 165, commit b35605ac.

package x264

import "slices"

// newThread returns a coder that has the settings of this coder. The caller allocates the tables.
func (h *coder[P]) newThread() *coder[P] {
	t := newCoder(new(*h.param), h.shared)
	t.frameState = h.frameState
	t.mb.position = h.mb.position
	t.setFormat()
	t.selectComparisons()
	return t
}

// synchronize gives the state after a picture to the thread for the next picture.
//
// Parameters:
//   - state: the state after the start of the last picture.
//   - src: the thread of the last picture. It can operate at this time.
func (h *coder[P]) synchronize(state *frameState[P], src *coder[P]) {
	for _, f := range state.frames.reference {
		h.retain(f)
	}
	for _, f := range h.frames.reference {
		h.release(f)
	}
	h.retain(state.output)
	h.release(h.output)
	h.frameState = *state
	h.frames.reference = slices.Clone(state.frames.reference)
	*h.param = *src.param
	h.totals = src.totals
	h.selectComparisons()
}

// start starts the slices of the thread. They operate at the same time as the caller.
func (h *coder[P]) start() {
	h.active = true
	go func() {
		h.writeSlices()
		h.done <- struct{}{}
	}()
}

// wait waits until the slices of the thread are complete.
func (h *coder[P]) wait() {
	if h.active {
		h.active = false
		<-h.done
	}
}

// writeInThreads encodes and writes the slices of a picture. Each thread has one slice.
func (h *coder[P]) writeInThreads() {
	threads := h.shared.threads[:h.param.Threads]
	for i, t := range threads {
		if t != h {
			*t.param = *h.param
			t.frameState, t.mb = h.frameState, h.mb
			t.units.reset()
		}
		t.index = i
		t.sliceStart, t.sliceEnd = h.partStart(i, len(threads)), h.partStart(i+1, len(threads))
		t.header.first, t.header.last = t.sliceStart*h.mb.width, t.sliceEnd*h.mb.width-1
	}
	h.weighReferences(h.mb.height*16 + 16)
	h.distributeRate()
	for _, t := range threads {
		t.slicePass = 0
	}
	for _, t := range threads {
		t.start()
	}
	for _, t := range threads {
		t.waitPass(1)
	}
	h.mergeRate()
	for _, t := range threads[1:] {
		h.units.list = append(h.units.list, t.units.list...)
		h.stat.add(&t.stat)
	}
}

// add adds the statistics of a different thread.
//
// Parameters:
//   - other: the statistics of the thread.
func (s *frameStatistics) add(other *frameStatistics) {
	s.vectorBits += other.vectorBits
	s.textureBits += other.textureBits
	s.otherBits += other.otherBits
	addTo(s.macroblocks[:], other.macroblocks[:])
	addTo(s.transform8x8[:], other.transform8x8[:])
	addTo(s.partitions[:], other.partitions[:])
	addTo(s.patterns[:], other.patterns[:])
	addTo(s.fields[:], other.fields[:])
	addTo(s.directScores[:], other.directScores[:])
	addTo(s.squaredErrors[:], other.squaredErrors[:])
	for i := range s.references {
		addTo(s.references[i][:], other.references[i][:])
	}
	for i := range s.modes {
		addTo(s.modes[i][:], other.modes[i][:])
	}
	s.ssim += other.ssim
	s.ssimCount += other.ssimCount
}

// addTo adds each number of a list to the number at the same position of a different list.
//
// Parameters:
//   - dst: gets the sums.
//   - src: the numbers.
func addTo[S, D ~int | ~int64](dst []D, src []S) {
	for i, v := range src {
		dst[i] += D(v)
	}
}
