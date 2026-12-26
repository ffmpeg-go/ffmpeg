// The reference pictures of the x264 encoder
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

// checkOrder finds if the lists of reference pictures have a different order than the default order of the standard.
func (h *coder[P]) checkOrder() {
	for _, r := range h.frames.reference {
		if r.corrupt {
			// The decoder does not know that the picture is not in the lists.
			h.reordered[0] = true
			return
		}
	}
	for list := range 1 + toInt(h.header.kind == sliceB) {
		for i := range h.referenceCounts[list] - 1 {
			a, b := h.references[list][i], h.references[list][i+1]
			var wrong bool
			switch {
			case h.header.kind == sliceP:
				wrong = b.number > a.number
			case list == 1:
				wrong = b.poc < a.poc
			default:
				wrong = b.poc > a.poc
			}
			if wrong {
				h.reordered[list] = true
				return
			}
		}
	}
}

// duplicate adds a copy of a reference picture with a different weight to the list. The copy corrects the errors of the rounding.
// It returns the index of the copy, or -1 if the encoder does not add it.
//
// Parameters:
//   - weights: the weights of the copy.
func (h *coder[P]) duplicate(weights [3]weight) int {
	const index = 1
	count := h.referenceCounts[0]
	if count <= 1 || h.param.Analysis.WeightedP != weightSmart {
		return -1
	}
	if depthOf[P]() > 8 && weights != ([3]weight{}) {
		// The errors are small if the samples have many bits.
		return -1
	}
	source, copied := h.references[0][0], h.takeBlank()
	*copied = *source
	copied.referenceCount, copied.origin, copied.duplicate = 1, source, true
	h.source.weights[index] = weights
	h.reordered[0] = true
	list := h.references[0][:maxReferences]
	if count < maxReferences {
		h.referenceCounts[0]++
	} else if last := list[maxReferences-1]; last.duplicate {
		h.release(last)
	}
	copy(list[index+1:], list[index:])
	list[index] = copied
	return index
}

// prepareWeights gives the weights of the source picture to the header.
func (h *coder[P]) prepareWeights() {
	f, s := h.source, &h.header
	for i := range h.referenceCounts[0] {
		f.weighted[i] = h.references[0][i].filtered[0][0]
	}
	f.weightedRows = 0
	for i := range h.referenceCounts[0] << toInt(s.mbaff) {
		for plane := range s.weights[i] {
			s.weights[i][plane].active = false
		}
	}
	if s.kind != sliceP || h.param.Analysis.WeightedP <= weightNone {
		return
	}
	var used [2]bool // The luma and the chroma have weights.
	buffer := 0
	for plane := range 3 {
		group := toInt(plane > 0)
		for j := range h.referenceCounts[0] {
			w := &s.weights[j][plane]
			if !f.weights[j][plane].active {
				continue
			}
			*w = f.weights[j][plane]
			if w.scale == 1<<w.denom && w.offset == 0 {
				w.active = false
				continue
			}
			if !used[group] {
				used[group] = true
				s.weights[0][group].denom = w.denom
			}
			if plane == 0 {
				f.weighted[j] = h.mb.weightBuffers[buffer]
				buffer++
				if h.param.Threads == 1 {
					h.weighPicture(f, j)
				}
			}
		}
	}
	if used[1] {
		for i := range h.referenceCounts[0] {
			unit := int32(1) << s.weights[0][1].denom
			if a, b := &s.weights[i][1], &s.weights[i][2]; a.active && !b.active {
				b.scale, b.offset = unit, 0
			} else if b.active && !a.active {
				a.scale, a.offset = unit, 0
			}
		}
	}
	for group, u := range used {
		if !u {
			s.weights[0][group].denom = 0
		}
	}
	s.weights[0][2].denom = s.weights[0][1].denom
}

// weighPicture applies a weight to the luma of a complete reference picture.
//
// Parameters:
//   - f: the source picture. It gets the result.
//   - index: the index of the reference picture.
func (h *coder[P]) weighPicture(f *frame[P], index int) {
	pad := padRows << toInt(h.param.Interlaced)
	start, height := f.at[0]-pad*f.stride-padColumns, f.lines[0]+2*pad
	reference := h.references[0][index].filtered[0][0]
	h.k.weighPlane(f.weighted[index][start:], reference[start:], f.stride, f.width+2*padColumns, height, &h.header.weights[index][0])
	f.weightedRows = height
}

// distance returns the distance between the source picture and a reference picture.
//
// Parameters:
//   - f: the reference picture.
func (h *coder[P]) distance(f *frame[P]) int {
	a, b := h.source.index, f.index
	if h.param.FramePacking == 5 {
		// Each pair has the pictures for the left eye and the right eye.
		return abs(a&^1-b&^1) + (a^b)&1
	}
	return abs(a - b)
}

// removeOldest adds the removal of the oldest reference pictures to the header.
func (h *coder[P]) removeOldest() {
	s, list := &h.header, h.references[0][:h.referenceCounts[0]]
	slices.SortStableFunc(list, func(a, b *frame[P]) int { return b.index - a.index })
	for i := len(list) - 1; i >= len(list)-s.removeFromEnd; i-- {
		h.removeReference(list[i])
	}
}

// removeReference adds the removal of a reference picture to the header.
//
// Parameters:
//   - f: the reference picture.
func (h *coder[P]) removeReference(f *frame[P]) {
	s := &h.header
	s.remove[s.removals].difference, s.remove[s.removals].poc = h.frameNumber-f.number, f.poc
	s.removals++
}

// buildLists makes the lists of the reference pictures.
//
// Parameters:
//   - poc: the position of the current picture in the order of the display.
func (h *coder[P]) buildLists(poc int) {
	h.mb.pic.referenceCounts, h.referenceCounts = [2]int{}, [2]int{}
	if h.header.kind == sliceI {
		return
	}
	counts := &h.referenceCounts
	for _, r := range h.frames.reference {
		if !r.corrupt && r.poc != poc {
			list := toInt(r.poc > poc)
			h.references[list][counts[list]] = r
			counts[list]++
		}
	}
	if h.header.removeFromEnd > 0 {
		h.removeOldest()
	}
	for list := range h.references {
		h.sortList(list)
	}
	h.checkOrder()
	p := h.param
	// The program can decrease the number of references during the encoding.
	counts[1] = min(counts[1], h.frames.mostReferences[1])
	counts[0] = min(counts[0], h.frames.mostReferences[0], p.References)
	if h.source.kind.bidirectional() && p.Bluray {
		// This format does not permit references outside the group.
		counts[0] = min(counts[0], toInt(h.references[0][0].kind.bidirectional())+1)
	}
	if h.source.kind == TypeP {
		h.mb.blindDuplicate = h.addDuplicates()
	}
	h.mb.pic.referenceCounts = *counts
}

// sortList puts the nearest reference pictures at the start of a list.
//
// Parameters:
//   - list: the number of the list.
func (h *coder[P]) sortList(list int) {
	references := h.references[list][:h.referenceCounts[list]]
	h.nearest[list] = h.references[list][0]
	for _, r := range references {
		if list == 0 && r.poc > h.nearest[0].poc || list == 1 && r.poc < h.nearest[1].poc {
			h.nearest[list] = r
		}
	}
	slices.SortStableFunc(references, func(a, b *frame[P]) int { return h.distance(a) - h.distance(b) })
}

// addDuplicates adds copies of the first reference picture with different weights. It returns the index of the copy that has no
// weight in the source picture, or -1.
func (h *coder[P]) addDuplicates() int {
	if h.param.Analysis.WeightedP < weightSimple {
		return -1
	}
	if h.param.Rate.ReadStatistics {
		h.loadWeights(h.source)
	}
	first := &h.source.weights[0][0]
	if !first.active {
		first.denom = 0
		return h.duplicate([3]weight{lumaOffset(1, 0, -1)})
	}
	if first.scale == 1<<first.denom {
		*first = lumaOffset(1, 0, first.offset)
	}
	h.duplicate([3]weight{})
	if first.offset > -128 {
		w := *first
		w.offset--
		return h.duplicate([3]weight{w})
	}
	return -1
}

// lumaOffset returns a weight.
//
// Parameters: refer to [weight].
func lumaOffset(scale, denom, offset int32) weight {
	return weight{active: true, scale: scale, denom: denom, offset: offset}
}

// updateReferences adds the last decoded picture to the reference pictures, and selects the memory for the next one.
func (h *coder[P]) updateReferences() {
	if !h.output.kept {
		if h.frameThreads > 1 {
			h.release(h.output)
			h.output = h.takeFrame(true)
		}
		return
	}
	list, s := &h.frames.reference, &h.header
	for _, r := range s.remove[:s.removals] {
		h.removeWhere(func(f *frame[P]) bool { return f.poc == r.poc })
	}
	list.push(h.output)
	if len(*list) > h.sps.references {
		h.release(list.shift())
	}
	h.output = h.takeFrame(true)
}

// removeWhere removes the reference pictures that have a condition.
//
// Parameters:
//   - condition: tells if the encoder removes a picture.
func (h *coder[P]) removeWhere(condition func(f *frame[P]) bool) {
	h.frames.reference = slices.DeleteFunc(h.frames.reference, func(f *frame[P]) bool {
		remove := condition(f)
		if remove {
			h.release(f)
		}
		return remove
	})
}

// resetReferences removes all reference pictures.
func (h *coder[P]) resetReferences() {
	for len(h.frames.reference) > 0 {
		h.release(h.frames.reference.pop())
	}
	h.output.poc, h.source.poc = 0, 0
}

// resetHierarchy removes the reference pictures that the new group of pictures cannot use.
func (h *coder[P]) resetHierarchy() {
	delayed := false
	for _, f := range h.shared.current {
		if f.kind != TypeB {
			break
		}
		delayed = delayed || f.coded != f.index+h.sps.reorderFrames
	}
	strict := h.param.BPyramid == PyramidStrict
	if !strict && !delayed && h.frames.lastOpenPOC == -1 {
		return
	}
	h.removeWhere(func(f *frame[P]) bool {
		remove := strict && f.kind == TypeReferenceB || f.poc < h.frames.lastOpenPOC && h.header.kind != sliceB
		if remove {
			h.removeReference(f)
			h.reordered[0] = true
		}
		return remove
	})
	if h.param.BPyramid != PyramidNone {
		// The B pictures that the decoder shows later also need space.
		h.header.removeFromEnd = max(len(h.frames.reference)+2-h.sps.bufferFrames, 0)
	}
}
