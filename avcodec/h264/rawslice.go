// Syntax of the slices of H.264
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

// Ported to Go from libavcodec/cbs_h264.h and libavcodec/cbs_h264_syntax_template.c in FFmpeg 9.1.

package h264

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

const (
	mostReferences    = 2 * mostFrames
	mostModifications = mostReferences + 1   // The changes to a list of references, with the end marker.
	mostMarkings      = 2*mostReferences + 3 // The changes to the stored pictures, with the end marker.
)

// These are the values of slice_type. The value plus 5 tells that all slices of the picture have the same type.
const (
	sliceP = iota
	sliceB
	sliceI
	sliceSP
	sliceSI
	sliceTypes // The number of types.
)

// RawSliceHeader contains the header of a slice.
type RawSliceHeader struct {
	RawNALUnitHeader

	FirstMBInSlice                int
	SliceType                     int
	PicParameterSetID             int
	ColourPlaneID                 int
	FrameNum                      int
	FieldPicFlag, BottomFieldFlag bool
	IDRPicID                      int
	PicOrderCntLsb                int
	DeltaPicOrderCntBottom        int
	DeltaPicOrderCnt              [2]int
	RedundantPicCnt               int
	DirectSpatialMVPredFlag       bool

	NumRefIdxActiveOverrideFlag                bool
	Lists                                      [2]RawReferences
	LumaLog2WeightDenom, ChromaLog2WeightDenom int

	NoOutputOfPriorPicsFlag       bool
	LongTermReferenceFlag         bool
	AdaptiveRefPicMarkingModeFlag bool
	Markings                      []RawMarking

	CABACInitIDC               int
	SliceQPDelta               int
	SpForSwitchFlag            bool
	SliceQSDelta               int
	DisableDeblockingFilterIDC int
	SliceAlphaC0OffsetDiv2     int
	SliceBetaOffsetDiv2        int
	SliceGroupChangeCycle      int
}

// RawReferences contains the elements for one of the two lists of reference pictures.
type RawReferences struct {
	NumRefIdxActiveMinus1 int
	ModificationFlag      bool
	Modifications         []RawModification
	Weights               []RawWeight
}

// RawModification moves a picture to a different position in a list.
type RawModification struct {
	ModificationOfPicNumsIDC int
	AbsDiffPicNumMinus1      int
	LongTermPicNum           int
}

// RawWeight contains the weights for the prediction from a picture. The colors are luma, Cb and Cr.
type RawWeight struct {
	LumaFlag, ChromaFlag bool
	Weight, Offset       [3]int
}

// RawMarking changes the use of a stored picture.
type RawMarking struct {
	MemoryManagementControlOperation int
	DifferenceOfPicNumsMinus1        int
	LongTermPicNum                   int
	LongTermFrameIdx                 int
	MaxLongTermFrameIdxPlus1         int
}

// referenceNames contains the names of the elements of [RawReferences].
type referenceNames struct{ count, modification, lumaFlag, lumaWeight, lumaOffset, chromaFlag, chromaWeight, chromaOffset string }

// listNames contains the names for each list.
var listNames = [2]referenceNames{
	{
		"num_ref_idx_l0_active_minus1", "ref_pic_list_modification_flag_l0", "luma_weight_l0_flag", "luma_weight_l0",
		"luma_offset_l0", "chroma_weight_l0_flag", "chroma_weight_l0", "chroma_offset_l0",
	},
	{
		"num_ref_idx_l1_active_minus1", "ref_pic_list_modification_flag_l1", "luma_weight_l1_flag", "luma_weight_l1",
		"luma_offset_l1", "chroma_weight_l1_flag", "chroma_weight_l1", "chroma_offset_l1",
	},
}

// code codes the elements. After it, the parameter sets of the slice are active.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawSliceHeader) code(c *cbs.Coder, s *syntax) {
	c.Heading("Slice Header")
	h.RawNALUnitHeader.code(c)
	isAuxiliary := h.NALUnitType == unitAuxiliarySlice
	mainType := h.NALUnitType
	if isAuxiliary {
		if mainType = s.lastSlice; mainType == 0 {
			c.Fail("the auxiliary slice has no main picture before it")
		}
	}
	isKey := mainType == unitKeySlice

	c.UE("first_mb_in_slice", &h.FirstMBInSlice, 0, mostBlocksInPicture-1)
	c.UE("slice_type", &h.SliceType, 0, 2*sliceTypes-1)
	kind := h.SliceType % sliceTypes
	isIntra := kind == sliceI || kind == sliceSI
	if isKey && !isIntra {
		c.Fail("a key picture has a slice of the type %d", h.SliceType)
	}
	c.UE("pic_parameter_set_id", &h.PicParameterSetID, 0, mostPPS-1)
	sps, pps := s.sets.activate(c, h.PicParameterSetID)
	if sps.SeparateColourPlaneFlag {
		c.Range(2, "colour_plane_id", &h.ColourPlaneID, 0, 2)
	}
	h.codeOrder(c, sps, pps, isKey)
	if !isAuxiliary && h.RedundantPicCnt == 0 {
		s.lastSlice = h.NALUnitType
	}
	h.codeReferences(c, sps, pps, kind)
	if h.NALRefIDC != 0 {
		h.codeMarkings(c, sps, isKey)
	}
	if pps.EntropyCodingModeFlag && !isIntra {
		c.UE("cabac_init_idc", &h.CABACInitIDC, 0, 2)
	}

	most := 51 + 6*sps.BitDepthLumaMinus8
	c.SE("slice_qp_delta", &h.SliceQPDelta, -most, most)
	if kind == sliceSP {
		c.Flag("sp_for_switch_flag", &h.SpForSwitchFlag)
	}
	if kind == sliceSP || kind == sliceSI {
		c.SE("slice_qs_delta", &h.SliceQSDelta, -51, 51)
	}
	h.codeFilter(c, pps)
	if pps.hasChangeCycle() {
		rate := pps.SliceGroupChangeRateMinus1 + 1
		most := (sps.mapUnits() + rate - 1) / rate
		c.Range(bits.Len(uint(most)), "slice_group_change_cycle", &h.SliceGroupChangeCycle, 0, most)
	}
	if pps.EntropyCodingModeFlag {
		for !c.Aligned() {
			c.Fixed(1, "cabac_alignment_one_bit", 1)
		}
	}
}

// codeOrder codes the numbers that identify the picture.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
//   - isKey: true if the picture starts a new sequence.
func (h *RawSliceHeader) codeOrder(c *cbs.Coder, sps *RawSPS, pps *RawPPS, isKey bool) {
	c.U(sps.Log2MaxFrameNumMinus4+4, "frame_num", &h.FrameNum)
	if sps.FrameMBsOnlyFlag {
		c.Infer("field_pic_flag", &h.FieldPicFlag, false)
	} else {
		c.Flag("field_pic_flag", &h.FieldPicFlag)
	}
	if h.FieldPicFlag {
		c.Flag("bottom_field_flag", &h.BottomFieldFlag)
	} else {
		c.Infer("bottom_field_flag", &h.BottomFieldFlag, false)
	}
	if isKey {
		c.UE("idr_pic_id", &h.IDRPicID, 0, 65535)
	}

	hasBottom := pps.BottomFieldPicOrderInFramePresentFlag && !h.FieldPicFlag
	switch sps.PicOrderCntType {
	case 0:
		c.U(sps.Log2MaxPicOrderCntLsbMinus4+4, "pic_order_cnt_lsb", &h.PicOrderCntLsb)
		if hasBottom {
			c.SE("delta_pic_order_cnt_bottom", &h.DeltaPicOrderCntBottom, -math.MaxInt32, math.MaxInt32)
		}
	case 1:
		count := 0
		if !sps.DeltaPicOrderAlwaysZeroFlag {
			count = 1
			if hasBottom {
				count = 2
			}
		}
		for i, name := range [2]string{"delta_pic_order_cnt[0]", "delta_pic_order_cnt[1]"} {
			if i < count {
				c.SE(name, &h.DeltaPicOrderCnt[i], -math.MaxInt32, math.MaxInt32)
			} else {
				c.Infer(name, &h.DeltaPicOrderCnt[i], 0)
			}
		}
	}
	if pps.RedundantPicCntPresentFlag {
		c.UE("redundant_pic_cnt", &h.RedundantPicCnt, 0, 127)
	} else {
		c.Infer("redundant_pic_cnt", &h.RedundantPicCnt, 0)
	}
}

// codeReferences codes the elements for the lists of reference pictures.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
//   - kind: the type of the slice.
func (h *RawSliceHeader) codeReferences(c *cbs.Coder, sps *RawSPS, pps *RawPPS, kind int) {
	var lists []RawReferences
	switch kind {
	case sliceB:
		c.Flag("direct_spatial_mv_pred_flag", &h.DirectSpatialMVPredFlag)
		lists = h.Lists[:]
	case sliceP, sliceSP:
		lists = h.Lists[:1]
	default:
		return
	}

	c.Flag("num_ref_idx_active_override_flag", &h.NumRefIdxActiveOverrideFlag)
	if h.NumRefIdxActiveOverrideFlag {
		for i := range lists {
			c.UE(listNames[i].count, &lists[i].NumRefIdxActiveMinus1, 0, mostReferences-1)
		}
	} else {
		for i := range h.Lists {
			c.Infer(listNames[i].count, &h.Lists[i].NumRefIdxActiveMinus1, pps.NumRefIdxDefaultActiveMinus1[i])
		}
	}
	mostNumber := 1 << uint(sps.Log2MaxFrameNumMinus4+4)
	if h.FieldPicFlag {
		mostNumber *= 2
	}
	for i := range lists {
		c.Flag(listNames[i].modification, &lists[i].ModificationFlag)
		if lists[i].ModificationFlag {
			lists[i].codeModifications(c, mostNumber, sps.mostLongTerm())
		}
	}

	isWeighted := pps.WeightedPredFlag
	if kind == sliceB {
		isWeighted = pps.WeightedBipredIDC == 1
	}
	if !isWeighted {
		return
	}
	hasChroma := !sps.SeparateColourPlaneFlag && sps.ChromaFormatIDC != 0
	c.UE("luma_log2_weight_denom", &h.LumaLog2WeightDenom, 0, 7)
	if hasChroma {
		c.UE("chroma_log2_weight_denom", &h.ChromaLog2WeightDenom, 0, 7)
	}
	for i := range lists {
		lists[i].codeWeights(c, &listNames[i], hasChroma)
	}
}

// mostLongTerm returns the largest number of a picture that the decoder keeps for a long time. If the decoder keeps no
// pictures, there is no limit, as in FFmpeg.
func (h *RawSPS) mostLongTerm() int { return int(uint32(h.MaxNumRefFrames - 1)) }

// codeModifications codes the changes to the order of the list.
//
// Parameters:
//   - c: the coder.
//   - mostNumber: the largest difference of the numbers of two pictures.
//   - mostLongTerm: refer to [RawSPS.mostLongTerm].
func (h *RawReferences) codeModifications(c *cbs.Coder, mostNumber, mostLongTerm int) {
	const longTerm, end = 2, 3
	for i := range mostModifications {
		if c.Reading() {
			h.Modifications = append(h.Modifications, RawModification{})
		}
		if i >= len(h.Modifications) {
			c.Fail("the changes to the reference list have no end")
		}
		m := &h.Modifications[i]
		c.UE("modification_of_pic_nums_idc", &m.ModificationOfPicNumsIDC, 0, end)
		switch m.ModificationOfPicNumsIDC {
		case end:
			return
		case longTerm:
			c.UE("long_term_pic_num", &m.LongTermPicNum, 0, mostLongTerm)
		default:
			c.UE("abs_diff_pic_num_minus1", &m.AbsDiffPicNumMinus1, 0, mostNumber)
		}
	}
}

// codeWeights codes the weights for the prediction.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - hasChroma: true if there are weights for the colors.
func (h *RawReferences) codeWeights(c *cbs.Coder, names *referenceNames, hasChroma bool) {
	if c.Reading() || len(h.Weights) == 0 {
		// A slice can come from a stream without weights. Then the writer gives usual weights.
		h.Weights = make([]RawWeight, h.NumRefIdxActiveMinus1+1)
	}
	for i := range h.Weights {
		w := &h.Weights[i]
		c.Flag(names.lumaFlag, &w.LumaFlag, i)
		if w.LumaFlag {
			c.SE(names.lumaWeight, &w.Weight[0], -128, 127, i)
			c.SE(names.lumaOffset, &w.Offset[0], -128, 127, i)
		}
		if !hasChroma {
			continue
		}
		c.Flag(names.chromaFlag, &w.ChromaFlag, i)
		if w.ChromaFlag {
			for j := range 2 {
				c.SE(names.chromaWeight, &w.Weight[1+j], -128, 127, i, j)
				c.SE(names.chromaOffset, &w.Offset[1+j], -128, 127, i, j)
			}
		}
	}
}

// codeMarkings codes the changes to the pictures that the decoder keeps.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set.
//   - isKey: true if the picture starts a new sequence.
func (h *RawSliceHeader) codeMarkings(c *cbs.Coder, sps *RawSPS, isKey bool) {
	if isKey {
		c.Flag("no_output_of_prior_pics_flag", &h.NoOutputOfPriorPicsFlag)
		c.Flag("long_term_reference_flag", &h.LongTermReferenceFlag)
		return
	}
	c.Flag("adaptive_ref_pic_marking_mode_flag", &h.AdaptiveRefPicMarkingModeFlag)
	if !h.AdaptiveRefPicMarkingModeFlag {
		return
	}
	for i := range mostMarkings {
		if c.Reading() {
			h.Markings = append(h.Markings, RawMarking{})
		}
		if i >= len(h.Markings) {
			break
		}
		m := &h.Markings[i]
		c.UE("memory_management_control_operation", &m.MemoryManagementControlOperation, 0, 6)
		operation := m.MemoryManagementControlOperation
		if operation == 0 {
			return
		}
		if operation == 1 || operation == 3 {
			c.UE("difference_of_pic_nums_minus1", &m.DifferenceOfPicNumsMinus1, 0, math.MaxInt32)
		}
		if operation == 2 {
			c.UE("long_term_pic_num", &m.LongTermPicNum, 0, sps.mostLongTerm())
		}
		if operation == 3 || operation == 6 {
			c.UE("long_term_frame_idx", &m.LongTermFrameIdx, 0, sps.mostLongTerm())
		}
		if operation == 4 {
			c.UE("max_long_term_frame_idx_plus1", &m.MaxLongTermFrameIdxPlus1, 0, sps.MaxNumRefFrames)
		}
	}
	c.Fail("the changes to the stored pictures have no end")
}

// codeFilter codes the parameters of the deblocking filter.
//
// Parameters:
//   - c: the coder.
//   - pps: the parameter set.
func (h *RawSliceHeader) codeFilter(c *cbs.Coder, pps *RawPPS) {
	const disabled = 1
	if pps.DeblockingFilterControlPresentFlag {
		c.UE("disable_deblocking_filter_idc", &h.DisableDeblockingFilterIDC, 0, 2)
		if h.DisableDeblockingFilterIDC != disabled {
			c.SE("slice_alpha_c0_offset_div2", &h.SliceAlphaC0OffsetDiv2, -6, 6)
			c.SE("slice_beta_offset_div2", &h.SliceBetaOffsetDiv2, -6, 6)
			return
		}
	} else {
		c.Infer("disable_deblocking_filter_idc", &h.DisableDeblockingFilterIDC, 0)
	}
	c.Infer("slice_alpha_c0_offset_div2", &h.SliceAlphaC0OffsetDiv2, 0)
	c.Infer("slice_beta_offset_div2", &h.SliceBetaOffsetDiv2, 0)
}

// RawSlice contains a slice.
type RawSlice struct {
	RawSliceHeader
	h2645.SliceData
}
