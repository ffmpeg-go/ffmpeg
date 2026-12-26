// Frame headers of the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from libavcodec/vp9.c in FFmpeg 9.1.

package vp9

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec/vpx"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// The sizes of the transforms, and the value that lets each block select its size.
const (
	transform4 = iota
	transform8
	transform16
	transform32
	transformPerBlock
)

// The filters for vectors that point between two samples, and the value that lets each block select its filter.
const (
	filterSmooth = iota
	filterRegular
	filterSharp
	filterLinear
	filterPerBlock
)

// The values that tell if blocks use two references.
const (
	compoundNever = iota
	compoundAlways
	compoundPerBlock
)

// segment has the properties of the blocks that belong to one segment.
type segment struct {
	hasQuantizer bool
	quantizer    int
	hasLevel     bool
	level        int
	hasReference bool
	reference    int8 // Zero shows that the blocks do not use motion.
	skip         bool

	factors [2][2]int32 // The factors for the first coefficient and the other coefficients, for luma and chroma.
	levels  [4][2]uint8 // The levels of the loop filter, for each reference and for vectors that are zero or not zero.
}

// header has the properties of the current frame. Some of them are also for subsequent frames.
type header struct {
	key, lastWasKey bool
	hidden          bool
	resilient       bool // The frame does not depend on the probabilities and vectors of other frames.
	intraOnly       bool
	reset           int  // Which probabilities get their initial values.
	refresh         int  // The bits show which references the frame replaces.
	eighths         bool // The vectors can have units of 1/8 sample.
	filter          int
	usesLastVectors bool

	references [3]int  // The indexes of the last, the golden and the alternate reference.
	signs      [3]bool // Shows references that have the opposite direction.
	fixed      int8    // The reference that all blocks with two references use.
	variable   [2]int8

	keepsModel bool // The probabilities of the frame are for subsequent frames.
	parallel   bool // The probabilities do not change after the frame.
	model      int
	compound   int
	transform  int

	level, sharpness int
	hasDeltas        bool
	referenceDeltas  [4]int
	modeDeltas       [2]int
	quantizer        int
	deltaLumaDC      int
	deltaChromaDC    int
	deltaChromaAC    int
	lossless         bool

	segmented      bool
	updatesMap     bool
	predictsMap    bool // The segments can come from the last frame.
	absolute       bool // The values of the segments replace the values of the frame.
	mapTree        [7]uint8
	mapPredictions [3]uint8
	segments       [8]segment
	columnsLog2    int // The numbers of tiles.
	rowsLog2       int
}

// withoutMotion tells if the frame does not use other frames.
func (h *header) withoutMotion() bool { return h.key || h.intraOnly }

// invalid returns an error for data that are not correct.
//
// Parameters:
//   - what: the element with the error.
func invalid(what string) error {
	return fmt.Errorf("invalid %s in a VP9 frame: %w", what, avutil.ErrInvalidData)
}

// setKind copies the elements for the type of the frame.
//
// Parameters:
//   - raw: the elements in the stream.
func (h *header) setKind(raw *vpx.RawVP9Frame) {
	h.lastWasKey, h.key = h.key, !raw.IsInter
	wasHidden := h.hidden
	h.hidden, h.resilient = !raw.ShowFrame, raw.ErrorResilientMode
	h.usesLastVectors = !h.resilient && !wasHidden
	h.refresh = raw.RefreshFrameFlags
	if !h.key {
		h.intraOnly, h.reset = raw.IntraOnly, raw.ResetFrameContext
	}
}

// setReferences copies the elements for the references of a frame with motion.
//
// Parameters:
//   - raw: the elements in the stream.
func (h *header) setReferences(raw *vpx.RawVP9Frame) {
	h.references = raw.RefFrameIdx
	for i := range h.signs {
		h.signs[i] = raw.RefFrameSignBias[i+1] && !h.resilient
	}
}

// setMotion copies the elements for the prediction of a frame with motion.
//
// Parameters:
//   - raw: the elements in the stream.
func (h *header) setMotion(raw *vpx.RawVP9Frame) {
	h.eighths = raw.AllowHighPrecisionMV
	h.filter = raw.RawInterpolationFilterType
	if raw.IsFilterSwitchable {
		h.filter = filterPerBlock
	}
	switch s := h.signs; {
	case s[0] == s[1]:
		h.fixed, h.variable = 2, [2]int8{0, 1}
	case s[0] == s[2]:
		h.fixed, h.variable = 1, [2]int8{0, 2}
	default:
		h.fixed, h.variable = 0, [2]int8{1, 2}
	}
}

// allowsCompound tells if blocks can use two references.
func (h *header) allowsCompound() bool { return h.signs[0] != h.signs[1] || h.signs[0] != h.signs[2] }

// setCoding copies the elements for the coefficients, the loop filter and the segments.
//
// Parameters:
//   - raw: the elements in the stream.
//   - depth: the number of bits in a sample.
func (h *header) setCoding(raw *vpx.RawVP9Frame, depth int) {
	h.keepsModel, h.parallel, h.model = raw.RefreshFrameContext, raw.FrameParallelDecodingMode, raw.FrameContextIdx
	if h.resilient {
		h.keepsModel, h.parallel = false, true
	}
	if h.withoutMotion() {
		h.model = 0 // The reference decoder ignores the element in these frames.
	}

	if h.withoutMotion() || h.resilient {
		h.referenceDeltas, h.modeDeltas = [4]int{1, 0, -1, -1}, [2]int{}
		h.segments = [8]segment{}
	}
	h.level, h.sharpness, h.hasDeltas = raw.LoopFilterLevel, raw.LoopFilterSharpness, raw.LoopFilterDeltaEnabled
	for i, change := range raw.RefDeltas {
		if change.Update {
			h.referenceDeltas[i] = change.Value
		}
	}
	for i, change := range raw.ModeDeltas {
		if change.Update {
			h.modeDeltas[i] = change.Value
		}
	}

	h.quantizer = raw.BaseQIdx
	h.deltaLumaDC, h.deltaChromaDC, h.deltaChromaAC = raw.DeltaQYDC, raw.DeltaQUVDC, raw.DeltaQUVAC
	h.lossless = h.quantizer == 0 && h.deltaLumaDC == 0 && h.deltaChromaDC == 0 && h.deltaChromaAC == 0

	h.setSegments(raw)
	for i := range h.segments {
		h.prepareSegment(&h.segments[i], depth)
	}
	h.columnsLog2, h.rowsLog2 = raw.TileColsLog2, raw.TileRowsLog2
}

// setSegments copies the elements for the segments.
//
// Parameters:
//   - raw: the elements in the stream.
func (h *header) setSegments(raw *vpx.RawVP9Frame) {
	h.segmented, h.updatesMap = raw.SegmentationEnabled, raw.SegmentationUpdateMap
	h.predictsMap = raw.SegmentationTemporalUpdate
	if h.updatesMap {
		for i, p := range raw.SegmentationTreeProbs {
			h.mapTree[i] = uint8(p)
		}
		for i, p := range raw.SegmentationPredProb {
			h.mapPredictions[i] = uint8(p)
		}
	}
	if !raw.SegmentationUpdateData {
		return
	}
	h.absolute = raw.SegmentationAbsOrDeltaUpdate
	value := func(f vpx.RawVP9Feature, old int) int {
		switch {
		case !f.Enabled:
			return old
		case f.Sign:
			return -f.Value
		}
		return f.Value
	}
	for i := range h.segments {
		s, f := &h.segments[i], &raw.Features[i]
		s.hasQuantizer, s.quantizer = f[0].Enabled, value(f[0], s.quantizer)
		s.hasLevel, s.level = f[1].Enabled, value(f[1], s.level)
		s.hasReference, s.reference = f[2].Enabled, int8(value(f[2], int(s.reference)))
		s.skip = f[3].Enabled
	}
}

// clip limits a value to a number of bits.
//
// Parameters:
//   - v: the value.
//   - n: the number of bits.
func clip(v, n int) int { return min(max(v, 0), 1<<uint(n)-1) }

// prepareSegment calculates the factors and the levels of a segment.
//
// Parameters:
//   - s: the segment.
//   - depth: the number of bits in a sample.
func (h *header) prepareSegment(s *segment, depth int) {
	quantizer, level := h.quantizer, h.level
	if h.segmented && s.hasQuantizer {
		if h.absolute {
			quantizer = 0
		}
		quantizer = clip(quantizer+s.quantizer, 8)
	}
	if h.segmented && s.hasLevel {
		if h.absolute {
			level = 0
		}
		level = clip(level+s.level, 6)
	}
	dc, ac := &dcQuantizers[(depth-8)/2], &acQuantizers[(depth-8)/2]
	s.factors = [2][2]int32{
		{int32(dc[clip(quantizer+h.deltaLumaDC, 8)]), int32(ac[quantizer])},
		{int32(dc[clip(quantizer+h.deltaChromaDC, 8)]), int32(ac[clip(quantizer+h.deltaChromaAC, 8)])},
	}
	for reference := range s.levels {
		for mode := range s.levels[reference] {
			delta := 0
			if h.hasDeltas {
				if delta = h.referenceDeltas[reference]; reference > 0 {
					delta += h.modeDeltas[mode]
				}
				if h.level >= 32 {
					delta *= 2
				}
			}
			s.levels[reference][mode] = uint8(clip(level+delta, 6))
		}
	}
}

// readChange decodes a new value of a probability.
//
// Parameters:
//   - c: the decoder.
//   - old: the old value.
func readChange(c *rangeCoder, old uint8) uint8 {
	var code int
	switch {
	case !c.bit(128):
		code = c.bits(4)
	case !c.bit(128):
		code = c.bits(4) + 16
	case !c.bit(128):
		code = c.bits(5) + 32
	default:
		code = c.bits(7)
		if code >= 65 {
			code = code<<1 - 65 + c.number(128)
		}
		code += 64
	}

	// The first 20 codes are for coarse steps in the full range. The other codes are for all other distances.
	const coarse, step = 20, 13
	distance := 7 + step*code
	if code >= coarse {
		distance = code - coarse + 1
		distance += (distance + step - 8) / (step - 1)
		if distance > 253 {
			distance = 253
		}
	}
	// Small distances have both directions. Larger distances have only the direction that has sufficient space.
	apply := func(space int) int {
		switch {
		case distance > 2*space:
			return distance
		case distance&1 != 0:
			return space - (distance+1)>>1
		}
		return space + distance>>1
	}
	if old <= 128 {
		return uint8(1 + apply(int(old)-1))
	}
	return uint8(255 - apply(255-int(old)))
}

// changeEach decodes the changes of a list of probabilities.
//
// Parameters:
//   - c: the decoder.
//   - list: the probabilities.
func changeEach(c *rangeCoder, list []uint8) {
	for i := range list {
		if c.bit(252) {
			list[i] = readChange(c, list[i])
		}
	}
}

// replaceEach decodes new values for a list of probabilities.
//
// Parameters:
//   - c: the decoder.
//   - list: the probabilities.
func replaceEach(c *rangeCoder, list ...*uint8) {
	for _, p := range list {
		if c.bit(252) {
			*p = uint8(c.bits(7)<<1 | 1)
		}
	}
}

// pointers returns the addresses of the elements of a list.
//
// Parameters:
//   - list: the list.
func pointers(list []uint8) (result []*uint8) {
	for i := range list {
		result = append(result, &list[i])
	}
	return result
}

// readModel decodes the second part of the header, which has the probabilities of the frame.
//
// Parameters:
//   - c: the decoder.
//   - base: the probabilities that the stream changes.
//   - used: the output.
func (h *header) readModel(c *rangeCoder, base *model, used *frameModel) {
	used.probabilities = base.probabilities
	h.transform = transform4
	if !h.lossless {
		if h.transform = c.bits(2); h.transform == transform32 {
			h.transform += c.number(128)
		}
		if h.transform == transformPerBlock {
			changeEach(c, used.transform8[:])
			for i := range used.transform16 {
				changeEach(c, used.transform16[i][:])
			}
			for i := range used.transform32 {
				changeEach(c, used.transform32[i][:])
			}
		}
	}
	for size := range min(h.transform, transform32) + 1 {
		readTokenModel(c, &base.coefficients[size], &used.tokens[size])
	}
	changeEach(c, used.skip[:])
	if h.withoutMotion() {
		return
	}

	for i := range used.motionModes {
		changeEach(c, used.motionModes[i][:])
	}
	if h.filter == filterPerBlock {
		for i := range used.filters {
			changeEach(c, used.filters[i][:])
		}
	}
	changeEach(c, used.inter[:])
	h.compound = compoundNever
	if h.allowsCompound() {
		if h.compound = c.number(128); h.compound != compoundNever {
			h.compound += c.number(128)
		}
		if h.compound == compoundPerBlock {
			changeEach(c, used.compound[:])
		}
	}
	if h.compound != compoundAlways {
		for i := range used.single {
			changeEach(c, used.single[i][:])
		}
	}
	if h.compound != compoundNever {
		changeEach(c, used.pair[:])
	}
	for i := range used.luma {
		changeEach(c, used.luma[i][:])
	}
	for level := len(used.partitions) - 1; level >= 0; level-- {
		for i := range used.partitions[level] {
			changeEach(c, used.partitions[level][i][:])
		}
	}
	h.readVectorModel(c, &used.probabilities)
}

// readVectorModel decodes the probabilities of the vectors.
//
// Parameters:
//   - c: the decoder.
//   - used: the output.
func (h *header) readVectorModel(c *rangeCoder, used *probabilities) {
	replaceEach(c, pointers(used.joint[:])...)
	for i := range used.components {
		p := &used.components[i]
		replaceEach(c, &p.sign)
		replaceEach(c, pointers(p.classes[:])...)
		replaceEach(c, &p.small)
		replaceEach(c, pointers(p.bits[:])...)
	}
	for i := range used.components {
		p := &used.components[i]
		for j := range p.smallFractions {
			replaceEach(c, pointers(p.smallFractions[j][:])...)
		}
		replaceEach(c, pointers(p.fractions[:])...)
	}
	if h.eighths {
		for i := range used.components {
			replaceEach(c, &used.components[i].smallEighth, &used.components[i].eighth)
		}
	}
}

// readTokenModel decodes the probabilities of the coefficients for one size of the transform.
//
// Parameters:
//   - c: the decoder.
//   - base: the probabilities that the stream changes.
//   - used: the output.
func readTokenModel(c *rangeCoder, base *[2][2][6][6][3]uint8, used *[2][2][6][6][11]uint8) {
	changes := c.bit(128)
	for plane := range base {
		for inter := range base[plane] {
			for band := range base[plane][inter] {
				for context := range contextsOf(band) {
					p := &used[plane][inter][band][context]
					copy(p[:], base[plane][inter][band][context][:])
					if changes {
						changeEach(c, p[:3])
					}
					copy(p[3:], tailProbabilities[p[2]][:])
				}
			}
		}
	}
}
