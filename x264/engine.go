// The main loop of the x264 encoder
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

import (
	"encoding/binary"
	"slices"
)

// encode adds a picture to the video, and encodes the next picture if there are sufficient pictures.
//
// Parameters:
//   - in: the picture, or nil to get the pictures that wait in the encoder.
//
// The function returns the units and the decoded picture of the oldest complete picture. It returns nil if there is none.
func (e *engine[P]) encode(in *Picture) ([]Unit, *Picture, error) {
	h := e.threads[0]
	oldest := h
	if h.frameThreads > 1 {
		previous, count := e.threads[e.phase], h.frameThreads
		e.phase = (e.phase + 1) % count
		h, oldest = e.threads[e.phase], e.threads[(e.phase+1)%count]
		h.synchronize(&e.state, previous)
		h.rate.syncRate(previous.rate, oldest.rate)
	} else {
		for _, t := range e.threads {
			t.wait()
		}
	}
	h.refreshOffset = h.refreshOffsetNext
	if in != nil {
		if e.shared.lookahead.exit {
			return nil, nil, h.fail("lookahead thread is already stopped")
		}
		if err := h.addPicture(in); err != nil {
			return nil, nil, err
		}
		if h.frames.input <= h.frames.delay+1-h.frameThreads {
			e.state = h.frameState
			return nil, nil, nil
		}
	} else {
		e.shared.lookahead.endInput()
	}
	h.frameIndex++
	if len(e.shared.current) == 0 {
		h.nextGroup()
	}
	if len(e.shared.current) == 0 {
		e.state = h.frameState
		return e.finish(oldest, h, 0)
	}
	h.source = e.shared.current.shift()
	if h.frameIndex == 0 {
		h.reorderedDelay = h.source.reorderedPTS
	}
	if e.changes != nil {
		h.applyParameters(e.changes)
		e.changes = nil
	}
	if h.source.parameters != nil {
		h.applyParameters(h.source.parameters)
		h.source.parameters = nil
	}
	h.startZone()
	h.startPicture()
	quantizerPlus := h.output.quantizerPlus
	e.state = h.frameState
	switch {
	case h.frameThreads > 1:
		h.start()
	case h.param.SlicedThreads:
		h.writeInThreads()
	default:
		h.writeSlices()
	}
	return e.finish(oldest, h, quantizerPlus)
}

// addPicture copies a picture and gives it to the lookahead.
//
// Parameters:
//   - in: the picture.
func (h *coder[P]) addPicture(in *Picture) error {
	f, p, state := h.takeFrame(false), h.param, &h.frames
	if err := h.copyPicture(f, in); err != nil {
		h.release(f)
		return h.fail("%s", err)
	}
	if p.Width != 16*h.mb.width || p.Height != 16*h.mb.height {
		h.expandMacroblocks(f)
	}
	f.index = state.input
	state.input++
	if f.index == 0 {
		state.firstPTS = f.pts
	}
	if state.delayB != 0 && f.index == state.delayB {
		state.delayTime = f.pts - state.firstPTS
	}
	if p.VariableRate && f.pts <= state.largestPTS {
		h.logf(LogWarning, "non-strictly-monotonic PTS\n")
	}
	state.secondPTS, state.largestPTS = state.largestPTS, f.pts
	if f.structure < StructureAutomatic || f.structure > StructureTriple {
		f.structure = StructureAutomatic
	}
	if f.structure == StructureAutomatic {
		current := p
		if f.parameters != nil {
			current = f.parameters
		}
		f.structure = StructureProgressive
		if current.Interlaced {
			f.structure = pick(current.TopFieldFirst, StructureTopBottom, StructureBottomTop)
		}
	}
	if p.Rate.MacroblockTree && p.Rate.ReadStatistics {
		if err := h.readTree(f, in.QuantizerOffsets); err != nil {
			return err
		}
	} else {
		h.adaptQuantizers(f, in.QuantizerOffsets)
	}
	if state.haveLow {
		h.initLow(f)
	}
	h.shared.lookahead.put(f)
	return nil
}

// startPicture prepares the references, writes the units before the slices and selects the quantizer.
func (h *coder[P]) startPicture() {
	f := h.source
	h.updateReferences()
	h.output.progress.broadcast(-1)
	h.checkReferences()
	if f.keyframe {
		h.frames.lastKeyframe = f.index
		if f.kind == TypeIDR {
			h.frameNumber, h.frames.lastIDR = 0, f.index
		}
	}
	h.header.removals, h.header.removeFromEnd, h.reordered = 0, 0, [2]bool{}
	h.output.poc = 2 * (f.index - max(h.frames.lastIDR, 0))
	f.poc = h.output.poc
	h.selectUnitType()
	h.copyProperties()
	h.buildLists(h.output.poc)

	h.units.reset()
	overhead := h.writeUnits()
	h.startRate(f.quantizerPlus, overhead*8)
	quantizer := h.pictureQuantizer()
	h.output.quantizerPlus = quantizer + 1
	if h.param.Rate.ReadStatistics && h.header.kind != sliceI {
		h.sortReferences()
		h.checkOrder()
	}
	if h.referenceCounts[0] > 0 {
		h.output.firstPOC = h.references[0][0].poc
	}
	h.startSlices(quantizer)
	if h.header.kind == sliceB {
		h.initBipredict()
	}
	h.prepareWeights()
	if h.unitPriority != priorityDisposable {
		h.frameNumber++
	}
	h.sliceStart, h.sliceEnd = 0, h.mb.height
}

// checkReferences changes the picture to an IDR picture if it has no correct reference picture.
func (h *coder[P]) checkReferences() {
	correct := func(r *frame[P]) bool { return !r.corrupt }
	if !h.source.kind.intra() && !slices.ContainsFunc(h.frames.reference, correct) {
		h.source.keyframe, h.source.kind = true, TypeIDR
	}
}

// selectUnitType selects the type of the units and of the slices, and removes the references that the picture cannot use.
func (h *coder[P]) selectUnitType() {
	f, p := h.source, h.param
	h.unitType, h.unitPriority = UnitSlice, priorityHigh
	switch f.kind {
	case TypeIDR:
		h.unitType, h.unitPriority, h.header.kind = UnitSliceIDR, priorityHighest, sliceI
		h.resetReferences()
		h.frames.lastOpenPOC = -1
	case TypeI:
		h.header.kind = sliceI
		h.resetHierarchy()
		if p.OpenGOP {
			h.frames.lastOpenPOC = pick(f.keyframe, f.poc, -1)
		}
	case TypeP:
		h.header.kind = sliceP
		h.resetHierarchy()
		h.frames.lastOpenPOC = -1
	case TypeReferenceB:
		if p.BPyramid == PyramidStrict {
			h.unitPriority = priorityLow
		}
		h.header.kind = sliceB
		h.resetHierarchy()
	default:
		h.unitPriority, h.header.kind = priorityDisposable, sliceB
	}
}

// copyProperties gives the properties of the source picture to the decoded picture, and calculates the time for the decoder.
func (h *coder[P]) copyProperties() {
	f, out, state := h.source, h.output, &h.frames
	out.kind, out.index = f.kind, f.index
	out.kept = h.unitPriority != priorityDisposable && h.param.KeyframeMax > 1
	f.kept = out.kept
	out.info, f.info = f.info, nil
	out.pts, out.dts = f.pts, f.reorderedPTS
	if count := state.delayB; count > 0 {
		if h.frameIndex > count {
			out.dts = state.previousPTS[(h.frameIndex-count)%count]
		} else {
			out.dts -= state.delayTime
		}
		state.previousPTS[h.frameIndex%count] = f.reorderedPTS
	}
	if f.kind == TypeIDR {
		h.lastIDRTime = out.pts
	}
}

// moveRefresh moves the column of intra macroblocks of an intra refresh.
func (h *coder[P]) moveRefresh() {
	f, out, p, width := h.source, h.output, h.param, h.mb.width
	if f.kind.intra() {
		// The complete picture is new.
		out.sinceRefresh, out.refreshPosition, h.queuedRefresh = 0, float32(width), false
		return
	}
	if f.kind != TypeP {
		return
	}
	r := h.references[0][0]
	distance := (out.poc - r.poc) / 2
	increment := max((float32(width)-1)/float32(p.KeyframeMax), 1)
	out.refreshPosition, out.sinceRefresh = r.refreshPosition, r.sinceRefresh+distance
	if out.sinceRefresh >= p.KeyframeMax || h.queuedRefresh && float64(out.refreshPosition)+0.5 >= float64(width) {
		out.refreshPosition, out.sinceRefresh, h.queuedRefresh = 0, 0, false
		f.keyframe = true
	}
	out.refreshStart = int(float64(out.refreshPosition) + 0.5)
	out.refreshPosition += float32(increment * float32(distance))
	out.refreshEnd = int(float64(out.refreshPosition) + 0.5)
	if out.refreshEnd >= width-1 {
		// The column is at the right side of the picture.
		out.refreshPosition, out.refreshEnd = float32(width), width-1
	}
}

// writeUnits writes the units before the slices. It returns the number of bytes.
func (h *coder[P]) writeUnits() int {
	f, p, w := h.source, h.param, &h.units
	size := unitOverhead
	if p.Delimiters {
		w.begin(UnitDelimiter, priorityDisposable)
		w.Bits(3, uint32([3]int{sliceI: 0, sliceP: 1, sliceB: 2}[h.header.kind]))
		w.trail()
		size += w.end() + unitOverhead
	}
	if p.IntraRefresh {
		h.moveRefresh()
	}
	if f.keyframe {
		if p.RepeatHeaders {
			size += h.writeSets()
		}
		// Threads for pictures write this message when the size of the pictures before is known.
		if h.frameThreads == 1 && h.sps.hrdPresent {
			h.setInitialDelay()
			size += h.writeBufferingPeriod()
		}
	}
	for _, m := range f.messages {
		size += h.writeMessage(m.Type, m.Data)
	}
	f.messages = nil
	if f.keyframe {
		size += h.writeKeyframeMessages()
	}
	if p.FramePacking >= 0 && (f.keyframe || p.FramePacking == 5) {
		size += h.writeFramePacking()
	}
	if h.sps.structurePresent || h.sps.hrdPresent {
		size += h.writePictureTiming()
	}
	if !f.kind.bidirectional() && h.headerBackup != nil {
		size += h.writeMarkingRepetition()
		h.headerBackup = nil
	}
	if f.keyframe && p.IntraRefresh {
		h.refreshOffsetNext = f.removalDelay
	}
	if p.AVCIntraClass != 0 && p.AVCIntraFlavor != FlavorSony {
		size += h.writeAVCIntraMessages()
	}
	return size
}

// writeKeyframeMessages writes the messages for a keyframe. It returns the number of bytes.
func (h *coder[P]) writeKeyframeMessages() (size int) {
	f, p := h.source, h.param
	// Some decoders for the AVC-Intra format permit only two messages.
	if p.RepeatHeaders && f.index == 0 && p.AVCIntraClass == 0 {
		size += h.writeVersion()
	}
	if f.kind != TypeIDR {
		count := 0
		if !p.OpenGOP {
			count = min(h.mb.width-1, p.KeyframeMax) + p.BFrames - 1
		}
		size += h.writeRecoveryPoint(count)
	}
	return size + h.writeColorMessages()
}

// startSlices prepares the header and the tables for the slices.
//
// Parameters:
//   - quantizer: the quantizer of the picture.
func (h *coder[P]) startSlices(quantizer int) {
	s, p, out := &h.header, h.param, h.output
	if h.unitType == UnitSliceIDR {
		h.initHeader(h.idrID, quantizer)
		if p.AVCIntraClass != 0 {
			h.idrID = [6]int{5, 5, 5, 4, 5, 3}[h.idrID]
		} else {
			h.idrID ^= 1
		}
	} else {
		h.initHeader(-1, quantizer)
		s.counts = [2]int{max(h.referenceCounts[0], 1), max(h.referenceCounts[1], 1)}
		s.overrideCounts = s.counts[0] != h.pps.references[0] || s.kind == sliceB && s.counts[1] != h.pps.references[1]
	}
	if h.source.kind == TypeReferenceB && p.Bluray && s.removals > 0 {
		h.headerBackup = new(*s)
	}
	out.number = s.number
	if h.sps.pocType == 0 {
		s.poc, s.bottomDifference, out.deltaPOC = out.poc, 0, [2]int{}
		if p.Interlaced {
			s.bottomDifference = pick(p.TopFieldFirst, 1, -1)
			s.poc += toInt(!p.TopFieldFirst)
			out.deltaPOC = [2]int{toInt(!p.TopFieldFirst), toInt(p.TopFieldFirst)}
		}
	}
	h.initSliceTables()
}

// finish completes the oldest picture.
//
// Parameters:
//   - h: the thread of the oldest picture.
//   - current: the thread of the last picture.
//   - quantizerPlus: the quantizer of the last picture plus one, or zero if there is none. With frame threads, x264 reports this
//     quantizer and not the quantizer of the oldest picture.
//
// The results are the results of [engine.encode].
func (e *engine[P]) finish(h, current *coder[P], quantizerPlus int) ([]Unit, *Picture, error) {
	if h.frameThreads > 1 {
		h.wait()
	}
	if len(h.units.list) == 0 {
		return nil, nil, nil
	}
	f, out, p := h.source, h.output, h.param
	if h.frameThreads > 1 && f.keyframe && h.sps.hrdPresent {
		h.insertBufferingPeriod()
	}
	units := p.complete(h.units.list, true)
	size := 0
	for i := range units {
		size += len(units[i].Data)
	}
	if out.pts < out.dts {
		h.logf(LogWarning, "invalid DTS: PTS is less than DTS\n")
	}
	current.release(f)
	filler, err := h.endRate(size * 8)
	if err != nil {
		return nil, nil, err
	}
	fill := h.fill(units, filler)
	for _, u := range fill[len(units):] {
		size += len(u.Data)
	}
	if p.AVCIntraClass != 0 {
		size += filler
	}
	h.units.list = h.units.list[:0]
	h.updateNoise()

	h.totals = e.threads[0].totals
	picture := &Picture{
		Type: f.kind, Keyframe: f.keyframe, Structure: f.structure, PTS: out.pts, DTS: out.dts, Opaque: f.opaque,
		QuantizerPlus: quantizerPlus, Timing: f.timing,
	}
	picture.Quality.CRF = float64(out.quality)
	h.updateTotals(picture, size)
	e.threads[0].totals, current.totals = h.totals, h.totals
	for i, r := range h.references[0][:h.referenceCounts[0]] {
		if r != nil && r.duplicate {
			h.release(r)
			h.references[0][i] = nil
		}
	}
	if p.FullReconstruction {
		h.copyOutput(picture)
	}
	if p.DumpFile != "" {
		for _, t := range e.threads {
			if p.SlicedThreads {
				t.wait()
			}
		}
		if err := h.dump(); err != nil {
			return nil, nil, h.fail("dump_yuv: %s", err)
		}
	}
	return fill, picture, nil
}

// insertBufferingPeriod writes the message about the buffer, and moves it to its position before the other messages.
func (h *coder[P]) insertBufferingPeriod() {
	h.setInitialDelay()
	h.writeBufferingPeriod()
	list := h.units.list
	message := list[len(list)-1]
	index := slices.IndexFunc(list, func(u Unit) bool {
		return u.Type != UnitDelimiter && u.Type != UnitSequenceSet && u.Type != UnitPictureSet
	})
	copy(list[index+1:], list[index:])
	list[index] = message
}

// fill adds data without information if the stream needs a constant rate.
//
// Parameters:
//   - units: the units of the picture.
//   - size: the number of bytes to add.
func (h *coder[P]) fill(units []Unit, size int) []Unit {
	p := h.param
	if p.AVCIntraClass != 0 {
		last := &units[len(units)-1]
		last.Data = append(last.Data, make([]byte, size)...)
		last.Padding = size
		if !p.AnnexB {
			binary.BigEndian.PutUint32(last.Data, uint32(len(last.Data)-4))
		}
		return units
	}
	for size > 0 {
		overhead := fillerOverhead - toInt(p.AnnexB)
		count := max(0, size-overhead)
		if most := p.SliceMaxSize; most != 0 && size > most {
			// The next unit must have sufficient space for its header.
			count = most - overhead - max(overhead-(size-most), 0)
		}
		h.writeFiller(count)
		unit := p.complete(h.units.list[len(h.units.list)-1:], false)
		units = append(units, unit...)
		size -= len(unit[0].Data)
	}
	return units
}

// refresh starts an intra refresh at the next picture.
func (e *engine[P]) refresh() {
	e.state.queuedRefresh = true // The next thread gets this state.
	if h := e.threads[0]; h.frameThreads == 1 {
		h.queuedRefresh = true
	}
}

// invalidate tells that the decoder does not have a picture and the pictures after it.
//
// Parameters:
//   - pts: the time of the picture.
func (e *engine[P]) invalidate(pts int64) error {
	h := e.threads[e.phase]
	switch {
	case h.param.BFrames != 0:
		return h.fail("invalidation of references is not supported with B-frames enabled")
	case h.param.IntraRefresh:
		return h.fail("invalidation of references is not supported with intra refresh enabled")
	case pts < h.lastIDRTime:
		return nil
	}
	for _, r := range append(slices.Clone(h.frames.reference), h.output) {
		r.corrupt = r.corrupt || pts <= r.pts
	}
	return nil
}

// headers returns the parameter sets and the version of the encoder.
func (e *engine[P]) headers() []Unit {
	h := e.threads[0]
	old := h.units
	h.units = unitWriter{}
	h.writeSets()
	h.writeVersion()
	units := h.param.complete(h.units.list, true)
	h.units = old
	return units
}

// delayed returns the number of pictures that wait in the encoder.
func (e *engine[P]) delayed() (count int) {
	for _, t := range e.threads {
		if t.frameThreads > 1 {
			count += toInt(t.active)
		}
	}
	look := e.shared.lookahead
	for _, l := range []*syncList[P]{look.output, look.input, look.next} {
		l.mutex.Lock()
		defer l.mutex.Unlock()
		count += len(l.list)
	}
	return count + len(e.shared.current)
}

// mostDelayed returns the largest number of pictures that wait in the encoder.
func (e *engine[P]) mostDelayed() int { return e.threads[0].frames.delay }

// settings returns the settings of the last picture.
func (e *engine[P]) settings() *Parameters { return e.threads[e.phase].param }

// close stops the encoder and reports the statistics.
func (e *engine[P]) close() error {
	h := e.threads[0]
	e.closeLookahead()
	for _, t := range e.threads {
		t.wait()
	}
	if count := h.frameThreads; count > 1 {
		last := e.threads[e.phase]
		h.rate.syncRate(last.rate, h.rate)
		last.rate.syncRate(last.rate, h.rate)
		h.frameIndex = last.frameIndex + 1 - count
	}
	h.frameIndex++
	h.report()
	return h.closeRate()
}
