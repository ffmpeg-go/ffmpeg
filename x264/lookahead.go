// The lookahead of the x264 encoder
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

// Ported to Go from encoder/lookahead.c in x264 core 165, commit b35605ac.

package x264

// lookahead has the pictures that do not have a final type. With SyncLookahead, a separate thread selects the types.
type lookahead[P sample] struct {
	input  *syncList[P] // The new pictures for the thread.
	next   *syncList[P] // The pictures without a final type.
	output *syncList[P] // The pictures with a final type, in the order of the stream.

	last            *frame[P] // The last picture that is not a B picture.
	lastKeyframe    int
	length          int  // The number of pictures that are necessary for a decision.
	analyseKeyframe bool // The macroblock tree and the buffer need an analysis after each I picture.
	exit            bool
	active          bool          // The thread operates.
	done            chan struct{} // The thread closes it at its end.
}

// moveTo moves pictures from the start of a list to the end of a different list. The caller locks the lists.
//
// Parameters:
//   - dst: the other list.
//   - count: the number of pictures.
func (l *syncList[P]) moveTo(dst *syncList[P], count int) {
	if count <= 0 {
		return
	}
	for range count {
		dst.list.push(l.list.shift())
	}
	dst.filled.Broadcast()
	l.emptied.Broadcast()
}

// openLookahead prepares the lookahead, and starts its thread if necessary.
//
// Parameters:
//   - length: the number of pictures that are necessary for a decision.
//   - newCoder: makes the encoder for the thread.
func (h *coder[P]) openLookahead(length int, newCoder func() *coder[P]) {
	p := h.param
	look := &lookahead[P]{
		input: newSyncList[P](p.SyncLookahead + 3), next: newSyncList[P](h.frames.delay + 3), output: newSyncList[P](h.frames.delay + 3),
		lastKeyframe: -p.KeyframeMax, length: length,
		analyseKeyframe: (p.Rate.MacroblockTree || p.Rate.BufferSize != 0 && p.Rate.Lookahead != 0) && !p.Rate.ReadStatistics,
	}
	h.shared.lookahead = look
	if p.SyncLookahead != 0 {
		look.active, look.done = true, make(chan struct{})
		go newCoder().runLookahead()
	}
}

// decideGroup selects the types of the next group and moves the group to the output list. The caller locks the lists.
func (h *coder[P]) decideGroup() {
	look := h.shared.lookahead
	first := look.next.list[0]
	if look.last != nil {
		h.release(look.last)
	}
	look.last = first
	h.retain(first)
	count := first.bFrames + 1
	look.next.mutex.Lock()
	look.next.moveTo(look.output, count)
	look.next.mutex.Unlock()
	if look.analyseKeyframe && look.last.kind.intra() {
		h.analyseTypes(count)
	}
}

// runLookahead is the thread of the lookahead.
func (h *coder[P]) runLookahead() {
	look := h.shared.lookahead
	defer close(look.done)
	decide := func() {
		h.decideTypes()
		look.output.mutex.Lock()
		for len(look.output.list) == look.output.limit {
			look.output.emptied.Wait()
		}
		h.decideGroup()
		look.output.mutex.Unlock()
	}
	take := func(limit int) {
		look.next.mutex.Lock()
		look.input.moveTo(look.next, min(limit-len(look.next.list), len(look.input.list)))
		look.next.mutex.Unlock()
	}
	look.input.mutex.Lock()
	for !look.exit {
		take(look.next.limit)
		if len(look.next.list) <= look.length+toInt(h.param.VariableRate) {
			for len(look.input.list) == 0 && !look.exit {
				look.input.filled.Wait()
			}
			continue
		}
		look.input.mutex.Unlock()
		decide()
		look.input.mutex.Lock()
	}
	// This is the end of the video.
	take(len(look.next.list) + len(look.input.list))
	look.input.mutex.Unlock()
	for len(look.next.list) > 0 {
		decide()
	}
	look.output.mutex.Lock()
	look.active = false
	look.output.filled.Broadcast()
	look.output.mutex.Unlock()
}

// endInput tells the thread of the lookahead that there are no more pictures.
func (l *lookahead[P]) endInput() {
	l.input.mutex.Lock()
	l.exit = true
	l.input.filled.Broadcast()
	l.input.mutex.Unlock()
}

// put gives a picture to the lookahead.
//
// Parameters:
//   - f: the picture.
func (l *lookahead[P]) put(f *frame[P]) {
	if l.done != nil {
		l.input.push(f)
	} else {
		l.next.push(f)
	}
}

// empty tells if the lookahead does not have pictures.
func (l *lookahead[P]) empty() bool {
	l.output.mutex.Lock()
	defer l.output.mutex.Unlock()
	l.next.mutex.Lock()
	defer l.next.mutex.Unlock()
	return len(l.next.list) == 0 && len(l.output.list) == 0
}

// nextGroup moves the next group of pictures from the lookahead to the current pictures.
func (h *coder[P]) nextGroup() {
	look := h.shared.lookahead
	if look.done == nil && (len(h.shared.current) > 0 || len(look.next.list) == 0) {
		return
	}
	look.output.mutex.Lock()
	defer look.output.mutex.Unlock()
	if look.done == nil {
		h.decideTypes()
		h.decideGroup()
	}
	for len(look.output.list) == 0 && look.active {
		look.output.filled.Wait()
	}
	if len(look.output.list) == 0 {
		return
	}
	for range look.output.list[0].bFrames + 1 {
		h.shared.current.push(look.output.list.shift())
	}
	look.output.emptied.Broadcast()
}
