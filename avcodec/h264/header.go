// Headers of slices for the H.264 decoder
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_slice.c, h264_parse.c and h264_refs.c in FFmpeg 9.1.

package h264

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// sliceKind tells how many lists of references a slice can use.
type sliceKind uint8

const (
	intraSlice sliceKind = iota
	forwardSlice
	bidirectionalSlice
)

// filterMode tells which edges the deblocking filter changes.
type filterMode uint8

const (
	filterNone filterMode = iota
	filterAll
	filterInside // Not the edges to other slices.
)

// weightMode tells where the weights of the references come from.
type weightMode uint8

const (
	weightNone weightMode = iota
	weightExplicit
	weightImplicit // The weights depend on the distances between the pictures.
)

// weights has the weights for the prediction from other pictures. The references from 16 are for macroblocks from fields
// in a frame.
type weights struct {
	mode     weightMode
	chroma   bool    // The weights for the chroma planes are not all one.
	shifts   [2]uint // The binary logarithm of the scale for luma and chroma.
	explicit [48][2][3]weight
	implicit [48][48][2]int16 // The weight of the first reference. The two weights have a sum of 64. The last index is the field.
}

// referenceChange is a change in the order of the references.
type referenceChange struct {
	operation, value uint32
}

// markOperation is a command for the buffer of the references.
type markOperation uint32

const (
	markEnd markOperation = iota
	markRemoveShort
	markRemoveLong
	markShortToLong
	markMostLong
	markReset
	markCurrentLong
)

// mark is a command with its values.
type mark struct {
	operation markOperation
	number    int // The number of a picture with a short time.
	long      int // The index of a picture with a long time.
}

// header is the header of a slice.
type header struct {
	pps *PPS
	sps *SPS

	firstBlock    int
	kind          sliceKind
	switching     bool // The slice is for a change to a different stream (SP or SI).
	pictureType   avutil.PictureType
	key           bool // The slice belongs to a picture that starts a new sequence (IDR).
	isReference   bool // Other pictures use the picture.
	frameNumber   int
	structure     structure
	keyNumber     int
	low           int // These fields give the position in the output order.
	bottomDelta   int
	deltas        [2]int
	redundant     int
	directSpatial bool

	listCount       int
	referenceCounts [2]int
	changes         [2][]referenceChange
	weights         weights
	marks           []mark
	explicitMarks   bool

	contextSet  int
	startQP     int
	filter      filterMode
	alphaOffset int
	betaOffset  int

	partitioned bool
	sliceNumber int // The partitions of a slice have the same number.
}

// currentNumber returns the number of the current picture in the commands for the references, and the limit of these
// numbers. Each field has a number.
func (h *header) currentNumber() (current, limit int) {
	current, limit = h.frameNumber, 1<<h.sps.FrameNumberBits
	if h.structure != fullFrame {
		current, limit = 2*current+1, 2*limit
	}
	return current, limit
}

// read reads the header.
//
// Parameters:
//   - r: the slice without its unit header. After the function, it is at the start of the data.
//   - sets: the parameter sets.
//   - kind: the type of the NAL unit.
//   - isReference: other pictures use the picture.
func (h *header) read(r *bitio.Reader, sets *ParameterSets, kind byte, isReference bool) error {
	h.key, h.isReference, h.partitioned = kind == unitKeySlice, isReference, false
	h.firstBlock = int(r.UE())
	number := r.UE()
	if number > 9 {
		return invalid("type of a slice")
	}
	h.pictureType = pictureTypes[number%5]
	h.switching = h.pictureType == avutil.PictureSP || h.pictureType == avutil.PictureSI
	h.kind = [5]sliceKind{forwardSlice, bidirectionalSlice, intraSlice, forwardSlice, intraSlice}[number%5]
	if h.key && h.kind != intraSlice {
		return invalid("type of a slice in a key picture")
	}
	id := r.UE()
	if id >= mostPPS || sets.PPS[id] == nil {
		return invalid("number of the PPS in a slice")
	}
	h.pps, h.sps = sets.PPS[id], sets.PPS[id].SPS
	pps, s := h.pps, h.sps
	h.frameNumber = int(r.Bits(s.FrameNumberBits))

	h.structure = fullFrame
	if !s.FramesOnly {
		if !s.Direct8x8 && h.kind == bidirectionalSlice {
			return invalid("size of the blocks with direct prediction")
		}
		if r.Flag() {
			h.structure = topField + structure(r.Bit())
		}
	}
	if h.key {
		if number := r.UE(); number < 1<<16 {
			h.keyNumber = int(number)
		}
	}
	h.readOrder(r)
	h.redundant = 0
	if pps.HasRedundantSlices {
		h.redundant = int(r.UE())
	}
	if h.kind == bidirectionalSlice {
		h.directSpatial = r.Flag()
	}
	if err := h.readReferences(r); err != nil {
		h.referenceCounts = [2]int{}
		return err
	}
	h.weights.mode, h.weights.chroma = weightNone, false
	if pps.Weighted && h.kind == forwardSlice || pps.WeightedBipred == 1 && h.kind == bidirectionalSlice {
		if err := h.readWeights(r); err != nil {
			return err
		}
	}
	h.explicitMarks, h.marks = false, h.marks[:0]
	if isReference {
		h.readMarks(r)
	}
	if h.kind != intraSlice && pps.Arithmetic {
		if h.contextSet = int(r.UE()); h.contextSet > 2 {
			return invalid("number of the contexts")
		}
	}
	h.startQP = pps.InitialQP + int(r.SE())
	if h.startQP < 0 || h.startQP > 51+6*(int(s.BitDepth)-8) {
		return invalid("quantizer of a slice")
	}
	if h.pictureType == avutil.PictureSP {
		r.Skip(1)
	}
	if h.switching {
		r.SE() // The quantizer for a change to a different stream.
	}
	return h.readFilter(r)
}

// readOrder reads the position in the output order.
//
// Parameters:
//   - r: the header.
func (h *header) readOrder(r *bitio.Reader) {
	h.low, h.bottomDelta, h.deltas = 0, 0, [2]int{}
	hasDelta := h.pps.HasOrderDelta && h.structure == fullFrame
	switch {
	case h.sps.OrderType == 0:
		h.low = int(r.Bits(h.sps.OrderBits))
		if hasDelta {
			h.bottomDelta = int(r.SE())
		}
	case h.sps.OrderType == 1 && !h.sps.OrderDeltaAlwaysZero:
		h.deltas[0] = int(r.SE())
		if hasDelta {
			h.deltas[1] = int(r.SE())
		}
	}
}

// readReferences reads the number of references and the changes in their order.
//
// Parameters:
//   - r: the header.
func (h *header) readReferences(r *bitio.Reader) error {
	h.listCount, h.referenceCounts = int(h.kind), h.pps.ReferenceCounts
	h.changes[0], h.changes[1] = h.changes[0][:0], h.changes[1][:0]
	if h.kind == intraSlice {
		h.referenceCounts = [2]int{}
		return nil
	}
	if r.Flag() {
		for list := range h.listCount {
			h.referenceCounts[list] = int(r.UE()) + 1
		}
	}
	most := mostFrames
	if h.structure != fullFrame {
		most *= 2
	}
	for list := range h.listCount {
		if h.referenceCounts[list] > most {
			return invalid("number of references in a slice")
		}
	}
	for list := range h.listCount {
		if !r.Flag() {
			continue
		}
		for {
			operation := r.UE()
			if operation == 3 {
				break
			}
			if operation > 3 || len(h.changes[list]) >= h.referenceCounts[list] {
				return invalid("list of changes for the references")
			}
			h.changes[list] = append(h.changes[list], referenceChange{operation, r.UE()})
		}
	}
	return nil
}

// readWeights reads the weights of the references.
//
// Parameters:
//   - r: the header.
func (h *header) readWeights(r *bitio.Reader) error {
	w := &h.weights
	planes := 1
	for i := range w.shifts {
		if i == 1 {
			if h.sps.ChromaFormat == 0 {
				break
			}
			planes = 3
		}
		if w.shifts[i] = uint(r.UE()); w.shifts[i] > 7 {
			w.shifts[i] = 0
		}
	}
	for list := range h.listCount {
		for i := range h.referenceCounts[list] {
			entry := &w.explicit[i][list]
			for plane := range planes {
				entry[plane] = weight{scale: 1 << w.shifts[min(plane, 1)]}
			}
			for group, first := range [2]int{0, 1} {
				if first >= planes || !r.Flag() {
					continue
				}
				for plane := first; plane <= 2*group; plane++ {
					usual := entry[plane]
					scale, offset := r.SE(), r.SE()
					if scale != int32(int8(scale)) || offset != int32(int8(offset)) {
						return fmt.Errorf("H.264 with a weight of %d and an offset of %d: %w", scale, offset, avutil.ErrUnsupported)
					}
					entry[plane] = weight{int16(scale), int16(offset)}
					if entry[plane] != usual {
						w.mode = weightExplicit
						w.chroma = w.chroma || plane > 0
					}
				}
			}
			if h.structure == fullFrame {
				w.explicit[16+2*i][list], w.explicit[17+2*i][list] = *entry, *entry
			}
		}
	}
	return nil
}

// readMarks reads the commands for the buffer of the references. The function keeps the commands before a damaged one.
//
// Parameters:
//   - r: the header.
func (h *header) readMarks(r *bitio.Reader) {
	if h.key {
		h.explicitMarks = true
		r.Skip(1)
		if r.Flag() {
			h.marks = append(h.marks, mark{operation: markCurrentLong})
		}
		return
	}
	if h.explicitMarks = r.Flag(); !h.explicitMarks {
		return
	}
	current, limit := h.currentNumber()
	for range 66 {
		m := mark{operation: markOperation(r.UE())}
		switch m.operation {
		case markEnd:
			return
		case markRemoveShort, markShortToLong:
			m.number = (current - int(r.UE()) - 1) & (limit - 1)
		}
		switch m.operation {
		case markShortToLong, markRemoveLong, markCurrentLong, markMostLong:
			long := r.UE()
			most := uint32(mostFrames - 1)
			if m.operation == markMostLong {
				most = mostFrames
			} else if m.operation == markRemoveLong && h.structure != fullFrame {
				most = 2*mostFrames - 1
			}
			if long > most {
				return
			}
			m.long = int(long)
		}
		if m.operation > markCurrentLong {
			return
		}
		h.marks = append(h.marks, m)
	}
}

// readFilter reads the parameters of the deblocking filter.
//
// Parameters:
//   - r: the header.
func (h *header) readFilter(r *bitio.Reader) error {
	h.filter, h.alphaOffset, h.betaOffset = filterAll, 0, 0
	if !h.pps.HasDeblocking {
		return nil
	}
	mode := r.UE()
	if mode > 2 {
		return invalid("mode of the deblocking filter")
	}
	h.filter = [3]filterMode{filterAll, filterNone, filterInside}[mode]
	if h.filter != filterNone {
		alpha, beta := r.SE(), r.SE()
		if max(alpha, -alpha) > 6 || max(beta, -beta) > 6 {
			return invalid("offset of the deblocking filter")
		}
		h.alphaOffset, h.betaOffset = 2*int(alpha), 2*int(beta)
	}
	return nil
}

// readPartition reads the number that connects the partitions of a slice.
//
// Parameters:
//   - r: the slice, after its header.
func (h *header) readPartition(r *bitio.Reader) error {
	if h.pps.Arithmetic {
		return invalid("entropy coder of a slice with partitions")
	}
	count := h.sps.WidthInBlocks * h.sps.HeightInBlocks
	if h.structure != fullFrame || h.sps.AdaptiveFields {
		count /= 2
	}
	h.sliceNumber = int(r.UE())
	if h.sliceNumber >= count {
		return invalid("number of a slice with partitions")
	}
	h.partitioned = true
	return nil
}

// ownsPartition reads the header of a partition with coefficients. It tells if the partition belongs to the slice.
//
// Parameters:
//   - r: the partition without its unit header. After the function, it is at the start of the data.
//   - size: the number of bits in the partition.
func (h *header) ownsPartition(r *bitio.Reader, size int) bool {
	number, redundant := int(r.UE()), 0
	if h.pps.HasRedundantSlices {
		redundant = int(r.UE())
	}
	return h.partitioned && r.Position() <= size && number == h.sliceNumber && redundant == h.redundant
}
