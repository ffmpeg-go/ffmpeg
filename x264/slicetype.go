// The decision about the types of pictures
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

import "bytes"

// fieldDurations has the duration of a picture for each structure, in fields.
var fieldDurations = [10]int64{0, 2, 1, 1, 2, 2, 3, 3, 4, 6}

// setDurations calculates the delays of a picture for the buffer of the decoder.
//
// Parameters:
//   - f: the picture.
//   - delay: the time since the last key picture.
//   - coded: the sum of the durations of the pictures.
func (h *coder[P]) setDurations(f *frame[P], delay, coded *int64) {
	f.removalDelay = *delay
	f.outputDelay = f.fields - *coded + int64(h.sps.reorderFrames)*2
	if f.outputDelay < 0 {
		// Changes of the pulldown and the order of the pictures can cause this.
		f.removalDelay += f.outputDelay
		f.outputDelay = 0
	}
	if f.keyframe && !h.param.IntraRefresh {
		*delay = 0
	}
	*delay += f.duration
	*coded += f.duration
	f.bufferDuration = f.duration
}

// toSeconds converts a duration.
//
// Parameters:
//   - duration: the duration in units of the time scale.
func (h *coder[P]) toSeconds(duration int64) float64 {
	return float64(duration) * float64(h.sps.units) / float64(h.sps.scale)
}

// planBuffer estimates the sizes of the next pictures for the rate control with a buffer.
//
// Parameters:
//   - frames: the pictures in the order of the display.
//   - count: the number of pictures after the first picture.
//   - keyframe: the first picture is a new key picture.
func (e *estimator[P]) planBuffer(frames []*frame[P], count int, keyframe bool) {
	last, current, position := 0, 1, 0
	for current < count && frames[current].kind.bidirectional() {
		current++
	}
	next := pick(keyframe, last, current)
	target := frames[next]
	if f := frames[current]; f.codedFieldsLookahead >= 0 {
		e.codedFieldsLookahead, e.removalLookahead = f.codedFieldsLookahead, f.removalDelayLookahead
	}
	var previous *frame[P]
	plan := func(p0, p1, b int, kind PictureType) {
		f := frames[b]
		cost := e.frameCost(frames, p0, p1, b)
		if e.param.Rate.AQ != AQNone {
			if e.param.Rate.MacroblockTree {
				cost = e.recalculate(f, b-p0, p1-b)
			} else {
				cost = f.costsAQ[b-p0][p1-b]
			}
		}
		target.plannedCosts[position], target.plannedTypes[position] = cost, kind
		f.codedFieldsLookahead, f.removalDelayLookahead = e.codedFieldsLookahead, e.removalLookahead
		e.setDurations(f, &e.removalLookahead, &e.codedFieldsLookahead)
		if previous != nil {
			target.plannedDurations[position-1] = e.toSeconds(previous.bufferDuration)
		}
		target.plannedDurations[position] = e.toSeconds(f.bufferDuration)
		previous = f
		position++
	}
	for current < count {
		if next != current {
			plan(pick(frames[current].kind.intra(), current, last), current, current, frames[current].kind)
		}
		for b := last + 1; b < current; b++ {
			plan(last, current, b, TypeB)
		}
		last = current
		current++
		for current <= count && frames[current].kind.bidirectional() {
			current++
		}
	}
	target.plannedTypes[position] = TypeAutomatic
}

// mostPathCost is larger than the cost of each sequence of pictures.
const mostPathCost = 1 << 60

// pathCost returns the cost of a sequence of picture types. It can stop when the cost is larger than a limit.
//
// Parameters:
//   - frames: the pictures. The first one is before the sequence.
//   - path: the types: 'I', 'P' or 'B'. The last one is not 'B'.
//   - limit: the limit.
func (e *estimator[P]) pathCost(frames []*frame[P], path []byte, limit int) (cost int) {
	current := 0
	for first := 1; first <= len(path); {
		next := first
		for path[next-1] == 'B' {
			next++
		}
		cost += e.frameCost(frames, pick(path[next-1] == 'P', current, next), next, next)
		if cost > limit {
			break
		}
		between := func(p0, p1, first int) {
			for b := first; b < p1 && cost < limit; b++ {
				cost += e.frameCost(frames, p0, p1, b)
			}
		}
		if e.param.BPyramid != PyramidNone && next-current > 2 {
			middle := current + (next-current)/2
			cost += e.frameCost(frames, current, next, middle)
			between(current, middle, first)
			between(middle, next, middle+1)
		} else {
			between(current, next, first)
		}
		first, current = next+1, next
	}
	return cost
}

// bestPaths has the best sequence for each of the last lengths.
type bestPaths [maxBFrames + 1][]byte

// extendPath finds the best sequence of a length from the best sequences that are shorter.
//
// Parameters:
//   - frames: the pictures.
//   - length: the length.
//   - best: the best sequences. It gets the result.
func (e *estimator[P]) extendPath(frames []*frame[P], length int, best *bestPaths) {
	var result []byte
	cost, valid := mostPathCost, false
	for tail := range min(e.param.BFrames+1, length) {
		start := length - tail - 1
		path := append(bytes.Clone(best[start%len(best)][:start]), bytes.Repeat([]byte{'B'}, tail)...)
		path = append(path, 'P')
		// Obey the types that the user selected.
		possible := true
		for i := 1; i <= length; i++ {
			switch kind := frames[i].kind; {
			case kind == TypeAutomatic:
			case kind.bidirectional():
				possible = possible && (i < start || i == length || path[i-1] == 'B')
			default:
				possible = possible && (i < start || path[i-1] != 'B')
				path[i-1] = pick[byte](kind.intra(), 'I', 'P')
			}
		}
		if possible || !valid {
			if possible && !valid {
				cost = mostPathCost
			}
			if c := e.pathCost(frames, path, cost); c < cost {
				cost, valid, result = c, possible, path
			}
		}
	}
	best[length%len(best)] = result
}

// compareScenes tells if a picture is the start of a scene.
//
// Parameters:
//   - frames: the pictures.
//   - p0, p1: the indexes of the picture before and of the picture.
//   - final: this is the final decision and not a search for flashes.
func (e *estimator[P]) compareScenes(frames []*frame[P], p0, p1 int, final bool) bool {
	f, p := frames[p1], e.param
	if final && p.FramePacking == 5 && f.index&1 != 0 {
		return false // The picture is the right view.
	}
	e.frameCost(frames, p0, p1, p1)
	intra, inter := f.costs[0][0], f.costs[p1-p0][0]
	distance := f.index - e.shared.lookahead.lastKeyframe
	most := float32(float64(p.SceneCut) / 100)
	least := float32(float64(most) * 0.25)
	if p.KeyframeMin == p.KeyframeMax {
		least = most
	}
	var bias float32
	switch {
	case distance <= p.KeyframeMin/4 || p.IntraRefresh:
		bias = least / 4
	case distance <= p.KeyframeMin:
		bias = float32(least*float32(distance)) / float32(p.KeyframeMin)
	default:
		bias = least + float32(float32((most-least)*float32(distance-p.KeyframeMin))/float32(p.KeyframeMax-p.KeyframeMin))
	}
	cut := float64(inter) >= (1-float64(bias))*float64(intra)
	if cut && final {
		count := f.intraMacroblocks[p1-p0]
		e.logf(
			LogDebug, "scene cut at %d Icost:%d Pcost:%d ratio:%.4f bias:%.4f gop:%d (imb:%d pmb:%d)\n",
			f.index, intra, inter, 1-float64(inter)/float64(intra), bias, distance, count, e.estimatedCount()-count,
		)
	}
	return cut
}

// estimatedCount returns the number of macroblocks that the lookahead uses for the costs.
func (h *coder[P]) estimatedCount() int {
	width, height := h.mb.width, h.mb.height
	if width > 2 && height > 2 {
		return (width - 2) * (height - 2)
	}
	return width * height
}

// isSceneCut tells if a picture is the start of a scene. A short flash is not a scene.
//
// Parameters:
//   - frames, p0, p1, final: refer to [estimator.compareScenes].
//   - count: the number of pictures.
//   - searched: the largest number of pictures that the lookahead can use.
func (e *estimator[P]) isSceneCut(frames []*frame[P], p0, p1 int, final bool, count, searched int) bool {
	if final && e.param.BFrames != 0 {
		farthest := p0 + 1 + pick(e.param.BAdapt == AdaptTrellis, e.param.BFrames, 1)
		last := min(farthest, count)
		// The scene A continues after a short part B: AAAAAABBBAAAAAA.
		for current := p1; current <= last; current++ {
			if !e.compareScenes(frames, p0, current, false) {
				for i := current; i > p0; i-- {
					frames[i].sceneCut = false
				}
			}
		}
		// There are many short scenes: AAAAABBCCDDEEFFFFFF. Only the first picture of F is a cut.
		for current := p0; current <= last; current++ {
			if farthest > searched || current < last && e.compareScenes(frames, current, last, false) {
				frames[current].sceneCut = false
			}
		}
	}
	return frames[p1].sceneCut && e.compareScenes(frames, p0, p1, final)
}

// automaticOr tells if a type is automatic or in a group.
//
// Parameters:
//   - t: the type.
//   - group: the function for the group.
func automaticOr(t PictureType, group func(PictureType) bool) bool {
	return t == TypeAutomatic || group(t)
}

// analyseTypes selects the types of the pictures in the lookahead.
//
// Parameters:
//   - removed: zero, or the number of pictures that the encoder removed from the lookahead before an analysis of the key picture.
func (h *coder[P]) analyseTypes(removed int) {
	look, p := h.shared.lookahead, h.param
	searched := min(len(look.next.list), maxLookahead)
	bufferPlan := p.Rate.BufferSize != 0 && p.Rate.Lookahead != 0
	if p.Deterministic {
		searched = min(searched, look.length+1-removed)
	}
	keyframe := removed != 0
	if look.last == nil {
		return
	}
	available := max(searched, 0)
	frames := append([]*frame[P]{look.last}, look.next.list[:available]...)
	e := h.newEstimator()
	if available == 0 {
		if p.Rate.MacroblockTree {
			e.tree(frames, 0, keyframe)
		}
		return
	}
	count := available
	if !p.IntraRefresh {
		count = min(count, p.KeyframeMax-frames[0].index+look.lastKeyframe-1)
	}
	limited := count
	switch {
	case p.Analysis.Psy && p.Rate.MacroblockTree || bufferPlan:
		// The quality before a key picture must not decrease only because fewer pictures use the pictures there.
		count = available
	case p.OpenGOP && count < available:
		count++
	case count == 0:
		frames[1].kind = TypeI
		return
	}
	if automaticOr(frames[1].kind, PictureType.intra) && p.SceneCut != 0 && e.isSceneCut(frames, 0, 1, true, limited, searched) {
		if frames[1].kind == TypeAutomatic {
			frames[1].kind = TypeI
		}
		return
	}
	key := pick(p.OpenGOP, TypeI, TypeIDR)
	for _, f := range frames[1 : max(count, 0)+1] {
		if f.kind == TypeKeyframe {
			f.kind = key
		}
	}
	for j := 2; j <= count; j++ {
		if frames[j].kind == TypeIDR {
			endGroup(frames[j-1])
		}
	}
	start := pick(keyframe, 1, 2)
	if p.BFrames != 0 {
		start = e.selectB(frames, count, limited, searched, keyframe)
	} else {
		for j := 1; j <= count; j++ {
			endGroup(frames[j])
		}
	}
	if p.Rate.MacroblockTree {
		e.tree(frames, min(count, p.KeyframeMax), keyframe)
	}
	if !p.IntraRefresh {
		h.limitGroups(frames, count)
	}
	if bufferPlan {
		e.planBuffer(frames, count, keyframe)
	}
	// The next analysis selects these types again.
	for j := start; j <= count; j++ {
		frames[j].kind = frames[j].forcedKind
	}
}

// endGroup makes a picture a P picture if its type is automatic or B.
//
// Parameters:
//   - f: the picture.
func endGroup[P sample](f *frame[P]) {
	if automaticOr(f.kind, PictureType.bidirectional) {
		f.kind = TypeP
	}
}

// selectB selects the B pictures. It returns the index of the first picture whose type is not final.
//
// Parameters:
//   - frames: the pictures.
//   - count: the number of pictures after the first one.
//   - limited: the same number, with the limit for the distance between the key pictures.
//   - searched: refer to [estimator.isSceneCut].
//   - keyframe: refer to [estimator.tree].
func (e *estimator[P]) selectB(frames []*frame[P], count, limited, searched int, keyframe bool) int {
	p := e.param
	switch p.BAdapt {
	case AdaptTrellis:
		if count > 1 {
			best := bestPaths{1: {'P'}}
			for length := 2; length <= count; length++ {
				e.extendPath(frames, length, &best)
			}
			for j, kind := range best[count%len(best)][:count-1] {
				if f := frames[j+1]; kind != 'B' {
					endGroup(f)
				} else if f.kind == TypeAutomatic {
					f.kind = TypeB
				}
			}
		}
	case AdaptFast:
		e.selectFast(frames, count)
	default:
		left := p.BFrames
		for j := 1; j < count; j++ {
			if left == 0 {
				endGroup(frames[j])
			} else if frames[j].kind == TypeAutomatic {
				frames[j].kind = pick(frames[j+1].kind.bidirectional(), TypeP, TypeB)
			}
			left = pick(frames[j].kind.bidirectional(), left-1, p.BFrames)
		}
	}
	endGroup(frames[count])

	group := 0
	for group < count && frames[group+1].kind.bidirectional() {
		group++
	}
	analysed := count
	for j := 1; j <= group; j++ {
		if frames[j].forcedKind == TypeAutomatic && automaticOr(frames[j+1].forcedKind, PictureType.intra) && p.SceneCut != 0 &&
			e.isSceneCut(frames, j, j+1, false, limited, searched) {
			frames[j].kind = TypeP
			analysed = j
			break
		}
	}
	return pick(keyframe, 1, min(group+2, analysed+1))
}

// selectFast selects the B pictures with a fast method. It compares only the types of one picture at a time.
//
// Parameters:
//   - frames: the pictures.
//   - count: the number of pictures after the first one.
func (e *estimator[P]) selectFast(frames []*frame[P], count int) {
	last, left := 0, e.param.BFrames
	for j := 1; j < count; j++ {
		if j > 1 && frames[j-1].kind.bidirectional() {
			left--
		} else {
			last, left = j-1, e.param.BFrames
		}
		f := frames[j]
		switch {
		case left == 0:
			endGroup(f)
		case f.kind != TypeAutomatic:
		case frames[j+1].kind.bidirectional():
			f.kind = TypeP
		default:
			path := append(bytes.Repeat([]byte{'B'}, j-last-1), 'P', 'P')
			costP := e.pathCost(frames[last:], path, mostPathCost)
			path[j-last-1] = 'B'
			costB := e.pathCost(frames[last:], path, costP)
			f.kind = pick(costB < costP, TypeB, TypeP)
		}
	}
}

// limitGroups obeys the limits for the distance between key pictures.
//
// Parameters:
//   - frames: the pictures.
//   - count: the number of pictures after the first one.
func (h *coder[P]) limitGroups(frames []*frame[P], count int) {
	p := h.param
	last, possible := h.shared.lookahead.lastKeyframe, 0
	for j := 1; j <= count; j++ {
		f := frames[j]
		distance := f.index - last
		if automaticOr(f.forcedKind, PictureType.intra) && (p.OpenGOP || !frames[j-1].forcedKind.bidirectional()) {
			possible = j
		}
		if distance >= p.KeyframeMax {
			if possible != 0 && possible != j {
				j = possible
				f = frames[j]
				distance = f.index - last
			}
			possible = 0
			if f.kind != TypeIDR {
				f.kind = pick(p.OpenGOP, TypeI, TypeIDR)
			}
		}
		if f.kind == TypeI && distance >= p.KeyframeMin {
			if p.OpenGOP {
				last = f.index
				if p.Bluray {
					for i := j - 1; i > 0 && frames[i].kind.bidirectional(); i-- {
						last--
					}
				}
			} else if f.forcedKind != TypeI {
				f.kind = TypeIDR
			}
		}
		if f.kind == TypeIDR {
			last = f.index
			if j > 1 && frames[j-1].kind.bidirectional() {
				frames[j-1].kind = TypeP
			}
		}
	}
}

// setTimes calculates the durations of the pictures in the lookahead.
func (h *coder[P]) setTimes() {
	list := h.shared.lookahead.next.list
	left := len(list)
	for i, f := range list {
		if h.param.VariableRate {
			if left > 1 {
				f.duration = 2 * (list[i+1].pts - f.pts)
			} else {
				f.duration = h.previousDuration
			}
			left--
		} else {
			f.duration = fieldDurations[f.structure]
		}
		h.previousDuration = f.duration
		f.seconds = float32(h.toSeconds(f.duration))
		if f.index > h.lastDisplayedFields && left > 0 {
			f.fields = h.displayedFields
			h.displayedFields += f.duration
			h.lastDisplayedFields = f.index
		} else if left == 0 {
			f.fields = h.displayedFields
			f.duration = h.previousDuration
		}
	}
}

// decideTypes selects the types of the next group of pictures, and puts the group in the order of the stream.
func (h *coder[P]) decideTypes() {
	look, p := h.shared.lookahead, h.param
	list := look.next.list
	if len(list) == 0 {
		return
	}
	h.setTimes()
	if p.Rate.ReadStatistics {
		for _, f := range list {
			f.kind = h.rate.pictureType(h, f.index)
		}
	} else if p.BFrames != 0 && p.BAdapt != AdaptNone || p.SceneCut != 0 || p.Rate.MacroblockTree ||
		p.Rate.BufferSize != 0 && p.Rate.Lookahead != 0 {
		h.analyseTypes(0)
	}
	bFrames, references := h.finishGroup(list)

	last := list[bFrames]
	if bFrames > 0 {
		list[bFrames-1].lastB = true
	}
	last.bFrames = bFrames
	if p.BPyramid != PyramidNone && bFrames > 1 && references == 0 {
		list[(bFrames-1)/2].kind = TypeReferenceB
		references++
	}
	if p.Rate.Method != RateConstantQuantizer {
		h.costGroup(append([]*frame[P]{look.last}, list[:bFrames+1]...))
	}
	if !p.Rate.ReadStatistics && last.kind == TypeP && p.Analysis.WeightedP >= weightSimple {
		h.findWeights(last, look.last, false)
	}
	h.reorderGroup(list[:bFrames+1], references)
}

// finishGroup makes the types of the next group final. It returns the number of B pictures, and the number of them that other
// pictures use.
//
// Parameters:
//   - list: the pictures.
func (h *coder[P]) finishGroup(list []*frame[P]) (bFrames, references int) {
	look, p := h.shared.lookahead, h.param
	for ; ; bFrames++ {
		f := list[bFrames]
		if f.forcedKind != TypeAutomatic && f.kind != f.forcedKind && !(f.forcedKind == TypeKeyframe && f.kind.intra()) {
			h.logf(LogWarning, "forced frame type (%d) at %d was changed to frame type (%d)\n", f.forcedKind, f.index, f.kind)
		}
		if f.kind == TypeReferenceB {
			// More than one reference B picture needs a buffer that keeps the P picture before.
			if p.BPyramid < PyramidNormal && references == int(p.BPyramid) {
				f.kind = TypeB
				h.logf(LogWarning, "B-ref at frame %d incompatible with B-pyramid %s \n", f.index, p.BPyramid)
			} else if p.BPyramid == PyramidNormal && references != 0 && p.References <= references+3 {
				f.kind = TypeB
				h.logf(
					LogWarning, "B-ref at frame %d incompatible with B-pyramid %s and %d reference frames\n",
					f.index, p.BPyramid, p.References,
				)
			}
		}
		if f.kind == TypeKeyframe {
			f.kind = pick(p.OpenGOP, TypeI, TypeIDR)
		}
		if (!p.IntraRefresh || f.index == 0) && f.index-look.lastKeyframe >= p.KeyframeMax {
			key := pick(p.OpenGOP && look.lastKeyframe >= 0, TypeI, TypeIDR)
			if f.kind == TypeAutomatic || f.kind == TypeI {
				f.kind = key
			}
			if f.kind != TypeIDR && !(p.OpenGOP && f.kind == TypeI) {
				h.logf(LogWarning, "specified frame type (%d) at %d is not compatible with keyframe interval\n", f.kind, f.index)
				f.kind = key
			}
		}
		if f.kind == TypeI && f.index-look.lastKeyframe >= p.KeyframeMin {
			if p.OpenGOP {
				look.lastKeyframe = f.index
				if p.Bluray {
					look.lastKeyframe -= bFrames
				}
				f.keyframe = true
			} else {
				f.kind = TypeIDR
			}
		}
		if f.kind == TypeIDR {
			look.lastKeyframe = f.index
			f.keyframe = true
			if bFrames > 0 {
				// The key picture is the start of the next group.
				bFrames--
				list[bFrames].kind = TypeP
			}
		}
		if bFrames == p.BFrames || bFrames+1 == len(list) {
			if f.kind.bidirectional() {
				h.logf(LogWarning, "specified frame type is not compatible with max B-frames\n")
			}
			endGroup(f)
		}
		if f.kind == TypeReferenceB {
			references++
		}
		if f.kind == TypeAutomatic {
			f.kind = TypeB
		} else if !f.kind.bidirectional() {
			return bFrames, references
		}
	}
}

// costGroup calculates the costs of a group for the rate control.
//
// Parameters:
//   - frames: the reference picture and the pictures of the group.
func (h *coder[P]) costGroup(frames []*frame[P]) {
	e, last := h.newEstimator(), len(frames)-1
	p0 := pick(frames[last].kind.intra(), last, 0)
	e.frameCost(frames, p0, last, last)
	if p0 == last && last == 1 || h.param.Rate.BufferSize == 0 {
		return
	}
	// The rate control for the rows needs the costs of the intra types and of the B pictures.
	e.frameCost(frames, last, last, last)
	p0 = 0
	for b := 1; b < last; b++ {
		p1 := last
		if frames[b].kind == TypeB {
			for p1 = b; frames[p1].kind == TypeB; {
				p1++
			}
		}
		e.frameCost(frames, p0, p1, b)
		if frames[b].kind == TypeReferenceB {
			p0 = b
		}
	}
}

// reorderGroup puts a group in the order of the stream.
//
// Parameters:
//   - group: the pictures of the group.
//   - references: the number of B pictures that other pictures use.
func (h *coder[P]) reorderGroup(group []*frame[P], references int) {
	coded, last := group[0].index, len(group)-1
	ordered := make([]*frame[P], len(group))
	next := [2]int{references + 1, 1}
	for _, f := range group[:last] {
		kind := toInt(f.kind == TypeReferenceB)
		ordered[next[kind]] = f
		f.reorderedPTS = group[next[kind]].pts
		next[kind]++
	}
	ordered[0] = group[last]
	ordered[0].reorderedPTS = group[0].pts
	copy(group, ordered)
	for i, f := range group {
		f.coded = coded + i
		h.setDurations(f, &h.removalDelay, &h.codedFields)
		if i > 0 {
			group[0].plannedDurations[i-1] = h.toSeconds(f.bufferDuration)
		}
	}
}

// pictureCost returns the estimated cost of the current picture. It also gives the costs of the rows to the output picture.
func (h *coder[P]) pictureCost() int {
	f, out, rate := h.source, h.output, &h.param.Rate
	d0, d1 := 0, 0
	switch {
	case f.kind.intra():
	case f.kind == TypeP:
		d0 = f.bFrames + 1
	default:
		d0, d1 = (f.poc-h.nearest[0].poc)/2, (h.nearest[1].poc-f.poc)/2
	}
	cost := f.costs[d0][d1]
	if rate.MacroblockTree && !rate.ReadStatistics {
		cost = h.recalculate(f, d0, d1)
		if d0 != 0 && rate.BufferSize != 0 {
			h.recalculate(f, 0, 0)
		}
	} else if rate.AQ != AQNone {
		cost = f.costsAQ[d0][d1]
	}
	f.rowCost, out.rowCost = f.rowCosts[d0][d1], out.rowCosts[d0][d1]
	out.satd = cost
	copy(out.rowCost, f.rowCost)
	if !f.kind.intra() {
		copy(out.rowCosts[0][0], f.rowCosts[0][0])
	}
	if h.param.IntraRefresh && rate.BufferSize != 0 && f.kind == TypeP {
		// The macroblocks in the refresh columns are always intra macroblocks.
		factor := int(256 * rate.IPFactor)
		for y := range h.mb.height {
			for x := out.refreshStart; x <= out.refreshEnd; x++ {
				at := y*h.mb.width + x
				change := (int(f.intraCosts[at])*factor+128)>>8 - int(f.lowCosts[d0][d1][at]&costMask)
				out.rowCost[y] += h.scaleForAQ(f, at, change)
				cost += change
			}
		}
	}
	return cost
}
