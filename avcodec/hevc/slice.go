// HEVC slices
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/hevcdec.c and hevc/refs.c in FFmpeg 9.1.

package hevc

// slice is a slice segment after its header.
type slice struct {
	start     int  // The position of the first coding tree block in the picture.
	first     int  // The position of the first block of the independent segment.
	dependent bool // The segment has the parameters of the segment before it.
	kind      int
	data      []byte
	owner     uint16 // The index of the references of the slice in the picture.

	quantizer        int
	chromaOffsets    [3]int // The offsets of the quantizer for each plane.
	hasChromaOffsets bool   // The coding blocks can have more offsets.
	swapsContexts    bool   // The slice starts with the contexts of the other type with motion.

	filterStrength, filterThreshold int8
	skipsDeblocking                 bool
	skipsFilters                    bool // The user does not want the filters.
	filtersAcross                   bool // The filters can use the samples of other slices.
	usesOffsets                     [3]bool

	*referenceLists
	candidates     int      // The number of candidates for the motion of a different block.
	usesTime       bool     // The slice can use the motion of a different picture.
	collocated     *picture // That picture.
	collocatedList int      // The list of that picture.
	onlyPast       bool     // No reference is after the current picture in the output sequence.
	zeroDifference bool     // Vectors in the second list have no difference if a block uses both lists.
	isWeighted     bool
	weightShifts   [2]uint // For luma and chroma.
	weights        [2][mostListed][3]weights
}

// listCount returns the number of lists that the slice uses.
func (s *slice) listCount() int {
	if s.kind == sliceB {
		return 2
	}
	return 1
}

// reference returns an element of a list of references.
//
// Parameters:
//   - list: the list.
//   - index: the number of the element.
func (s *slice) reference(list int, index int8) *reference {
	return &s.lists[list][index&(mostListed-1)]
}

// weight returns the parameters for the brightness of a prediction.
//
// Parameters:
//   - list, index: the reference.
//   - plane: the plane.
func (s *slice) weight(list int, index int8, plane int) weights {
	return s.weights[list][index&(mostListed-1)][plane]
}

// weightShift returns the number of additional low bits in the factors of the weights.
//
// Parameters:
//   - plane: the plane.
func (s *slice) weightShift(plane int) uint { return s.weightShifts[min(plane, 1)] }

// newSlice changes the elements in the stream to the parameters for the decoding. The caller sets the references.
//
// Parameters:
//   - h: the header.
//   - l: the layout of the picture.
func newSlice(h *RawSlice, l *layout) (*slice, error) {
	s := &slice{
		start: h.SliceSegmentAddress, first: h.SliceSegmentAddress, kind: h.SliceType, data: h.Data,
		quantizer:        26 + l.pps.InitQPMinus26 + h.QPDelta,
		hasChromaOffsets: h.CuChromaQPOffsetEnabledFlag, swapsContexts: h.CABACInitFlag,
		filterStrength: int8(2 * h.Deblocking.TcOffsetDiv2), filterThreshold: int8(2 * h.Deblocking.BetaOffsetDiv2),
		skipsDeblocking: h.Deblocking.DisabledFlag, filtersAcross: h.LoopFilterAcrossSlicesEnabledFlag,
		usesOffsets: [3]bool{h.SAOLumaFlag, h.SAOChromaFlag, h.SAOChromaFlag},
		candidates:  5 - h.FiveMinusMaxNumMergeCand, usesTime: h.TemporalMVPEnabledFlag, zeroDifference: h.MVDL1ZeroFlag,
	}
	s.chromaOffsets = [3]int{0, l.pps.CbQPOffset + h.CbQPOffset, l.pps.CrQPOffset + h.CrQPOffset}
	if s.quantizer > 51 || s.quantizer < -l.depthOffset {
		return nil, invalid("quantizer of a slice")
	}
	if s.kind == sliceP && l.pps.WeightedPredFlag || s.kind == sliceB && l.pps.WeightedBipredFlag {
		if !s.setWeights(h, l) {
			return nil, invalid("weights of a slice")
		}
	}
	return s, nil
}

// setWeights calculates the parameters for the brightness of the predictions. The result is false if they are not correct.
//
// Parameters:
//   - h: the header.
//   - l: the layout of the picture.
func (s *slice) setWeights(h *RawSlice, l *layout) bool {
	chromaShift := h.LumaLog2WeightDenom + h.DeltaChromaLog2WeightDenom
	if chromaShift < 0 || chromaShift > 7 {
		return false
	}
	s.isWeighted, s.weightShifts = true, [2]uint{uint(h.LumaLog2WeightDenom), uint(chromaShift)}
	// The offsets usually are for 8 bits.
	scale, half := uint(l.depth-8), 128
	if l.sps.RangeExtension.HighPrecisionOffsetsEnabledFlag {
		scale, half = 0, 1<<uint(l.depth-1)
	}
	for list := range s.listCount() {
		for i, raw := range h.Lists[list].Weights {
			if i >= mostListed {
				break
			}
			for plane := range 3 {
				shift := s.weightShift(plane)
				factor, offset := 1<<shift, 0
				if plane == 0 && raw.LumaFlag || plane > 0 && raw.ChromaFlag {
					factor += raw.DeltaWeight[plane]
					if offset = raw.Offset[plane]; plane > 0 {
						offset = min(max(half+offset-half*factor>>shift, -half), half-1)
					}
				}
				s.weights[list][i][plane] = weights{int32(factor), int32(offset) << scale}
			}
		}
	}
	return true
}

// continueWith returns a dependent segment with the parameters of this one.
//
// Parameters:
//   - h: the header of the dependent segment.
func (s *slice) continueWith(h *RawSlice) *slice {
	next := *s
	next.start, next.dependent, next.data = h.SliceSegmentAddress, true, h.Data
	return &next
}

// setReferences makes the lists of references.
//
// Parameters:
//   - h: the header.
//   - sets: the references of the picture.
//   - current: the current picture.
func (s *slice) setReferences(h *RawSlice, sets *referenceSets, current *picture) error {
	s.onlyPast = true
	lists := &referenceLists{}
	s.referenceLists = lists
	if s.kind == sliceI {
		return nil
	}
	orders := [2][3]int{{setBefore, setAfter, setFar}, {setAfter, setBefore, setFar}}
	for list := range s.listCount() {
		raw := &h.Lists[list]
		count := raw.NumRefIdxActiveMinus1 + 1
		if count >= mostPictures {
			return invalid("number of references")
		}
		var candidates []reference
		for len(candidates) < count {
			before := len(candidates)
			for _, set := range orders[list] {
				candidates = append(candidates, sets[set]...)
			}
			if len(candidates) == before {
				return invalid("number of references")
			}
		}
		lists.counts[list] = count
		for i := range count {
			from := i
			if raw.ModificationFlag {
				from = raw.ListEntry[i]
			}
			if from >= min(len(candidates), mostPictures) {
				return invalid("number of a reference")
			}
			lists.lists[list][i] = candidates[from]
			s.onlyPast = s.onlyPast && candidates[from].order <= current.order
		}
	}
	if !h.CollocatedFromL0Flag {
		s.collocatedList = 1
	}
	if s.usesTime {
		if h.CollocatedRefIdx >= lists.counts[s.collocatedList] {
			return invalid("number of the picture with the motion")
		}
		s.collocated = lists.lists[s.collocatedList][h.CollocatedRefIdx].picture
	}
	return nil
}
