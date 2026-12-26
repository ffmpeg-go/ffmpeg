// Syntax of the slices of HEVC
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

// Ported to Go from libavcodec/cbs_h265.h and libavcodec/cbs_h265_syntax_template.c in FFmpeg 9.1.

package hevc

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// These are the values of slice_type.
const (
	sliceB = iota
	sliceP
	sliceI
)

// mostEntryPoints is the largest number of parts in a slice that a decoder can start at.
const mostEntryPoints = mostTileCols * 135

// RawSliceHeader contains the header of a slice segment.
type RawSliceHeader struct {
	RawNALUnitHeader

	FirstSliceSegmentInPicFlag bool
	NoOutputOfPriorPicsFlag    bool
	PicParameterSetID          int
	DependentSliceSegmentFlag  bool // The segment uses the elements of the segment before it.
	SliceSegmentAddress        int

	SliceReservedFlag [8]bool
	SliceType         int
	PicOutputFlag     bool
	ColourPlaneID     int

	PicOrderCntLsb            int
	ShortTermRefPicSetSPSFlag bool
	ShortTermRefPicSet        RawRefPicSet
	ShortTermRefPicSetIdx     int
	NumLongTermSPS            int
	NumLongTermPics           int
	LongTerm                  [mostPictures]RawLongTerm
	TemporalMVPEnabledFlag    bool

	SAOLumaFlag, SAOChromaFlag bool

	NumRefIdxActiveOverrideFlag bool
	Lists                       [2]RawReferences
	MVDL1ZeroFlag               bool
	CABACInitFlag               bool
	CollocatedFromL0Flag        bool
	CollocatedRefIdx            int
	LumaLog2WeightDenom         int
	DeltaChromaLog2WeightDenom  int
	FiveMinusMaxNumMergeCand    int
	UseIntegerMVFlag            bool

	QPDelta                           int
	CbQPOffset, CrQPOffset            int
	ActYQPOffset                      int
	ActCbQPOffset, ActCrQPOffset      int
	CuChromaQPOffsetEnabledFlag       bool
	DeblockingFilterOverrideFlag      bool
	Deblocking                        RawDeblocking
	LoopFilterAcrossSlicesEnabledFlag bool

	NumEntryPointOffsets   int
	OffsetLenMinus1        int
	EntryPointOffsetMinus1 []int

	ExtensionLength int
	ExtensionData   []byte
}

// RawLongTerm identifies a reference picture that is not near to the current picture.
type RawLongTerm struct {
	LtIdxSPS               int // The index in the list of the sequence parameter set. Only the first pictures have it.
	POCLsb                 int
	UsedByCurrPicFlag      bool
	DeltaPOCMsbPresentFlag bool
	DeltaPOCMsbCycle       int
}

// RawReferences contains the elements for one of the two lists of reference pictures.
type RawReferences struct {
	NumRefIdxActiveMinus1 int
	ModificationFlag      bool
	ListEntry             [mostPictures]int
	Weights               []RawWeight
}

// RawWeight contains the weights for the prediction from a picture. The colors are luma, Cb and Cr.
type RawWeight struct {
	LumaFlag, ChromaFlag bool
	DeltaWeight, Offset  [3]int
}

// referenceNames contains the names of the elements of [RawReferences].
type referenceNames struct {
	count, modification, entry, lumaFlag, lumaWeight, lumaOffset, chromaFlag, chromaWeight, chromaOffset string
}

// listNames contains the names for each list.
var listNames = [2]referenceNames{
	{
		"num_ref_idx_l0_active_minus1", "ref_pic_list_modification_flag_l0", "list_entry_l0", "luma_weight_l0_flag",
		"delta_luma_weight_l0", "luma_offset_l0", "chroma_weight_l0_flag", "delta_chroma_weight_l0", "chroma_offset_l0",
	},
	{
		"num_ref_idx_l1_active_minus1", "ref_pic_list_modification_flag_l1", "list_entry_l1", "luma_weight_l1_flag",
		"delta_luma_weight_l1", "luma_offset_l1", "chroma_weight_l1_flag", "delta_chroma_weight_l1", "chroma_offset_l1",
	},
}

// code codes the elements. After it, the sequence parameter set of the slice is active.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawSliceHeader) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Slice Segment Header")
	h.RawNALUnitHeader.code(c, -1)
	c.Flag("first_slice_segment_in_pic_flag", &h.FirstSliceSegmentInPicFlag)
	if h.NALUnitType >= unitBrokenLink && h.NALUnitType <= unitKeyLast {
		c.Flag("no_output_of_prior_pics_flag", &h.NoOutputOfPriorPicsFlag)
	}
	c.UE("slice_pic_parameter_set_id", &h.PicParameterSetID, 0, mostPPS-1)
	pps := s.pps[h.PicParameterSetID]
	if pps == nil {
		c.Fail("the picture parameter set %d does not exist", h.PicParameterSetID)
	}
	sps := s.findSPS(c, pps.SeqParameterSetID)

	if h.FirstSliceSegmentInPicFlag {
		c.Infer("dependent_slice_segment_flag", &h.DependentSliceSegmentFlag, false)
	} else {
		c.FlagIf(pps.DependentSliceSegmentsEnabledFlag, "dependent_slice_segment_flag", &h.DependentSliceSegmentFlag, false)
		width, height := sps.blocks()
		last := uint32(width*height - 1) // As in FFmpeg, there is no limit if the set has no size.
		c.Range(max(bits.Len32(last), 1), "slice_segment_address", &h.SliceSegmentAddress, 0, int(last))
	}
	if !h.DependentSliceSegmentFlag {
		h.codeIndependent(c, sps, pps)
	}
	if pps.TilesEnabledFlag || pps.EntropyCodingSyncEnabledFlag {
		h.codeEntryPoints(c, sps, pps)
	}
	if pps.SliceSegmentHeaderExtensionPresentFlag {
		c.UE("slice_segment_header_extension_length", &h.ExtensionLength, 0, 256)
		c.Bytes("slice_segment_header_extension_data_byte", cbs.Sized(c, &h.ExtensionData, h.ExtensionLength), 0)
	}
	c.Fixed(1, "alignment_bit_equal_to_one", 1)
	for !c.Aligned() {
		c.Fixed(1, "alignment_bit_equal_to_zero", 0)
	}
}

// codeIndependent codes the elements that a dependent segment does not have.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
func (h *RawSliceHeader) codeIndependent(c *cbs.Coder, sps *RawSPS, pps *RawPPS) {
	for i := range pps.NumExtraSliceHeaderBits {
		c.Flag("slice_reserved_flag", &h.SliceReservedFlag[i], i)
	}
	c.UE("slice_type", &h.SliceType, 0, sliceI)
	if pps.OutputFlagPresentFlag {
		c.Flag("pic_output_flag", &h.PicOutputFlag)
	}
	if sps.SeparateColourPlaneFlag {
		c.Range(2, "colour_plane_id", &h.ColourPlaneID, 0, 2)
	}
	pictures := 0
	if h.NALUnitType != unitInstantRefresh && h.NALUnitType != unitInstantLast {
		pictures = h.codePictures(c, sps, pps)
	}

	c.FlagIf(sps.SampleAdaptiveOffsetEnabledFlag, "slice_sao_luma_flag", &h.SAOLumaFlag, false)
	c.FlagIf(sps.SampleAdaptiveOffsetEnabledFlag && sps.hasChroma(), "slice_sao_chroma_flag", &h.SAOChromaFlag, false)
	if h.SliceType != sliceI {
		h.codeReferences(c, sps, pps, pictures)
	}
	h.codeQuantizer(c, sps, pps)
	h.codeFilter(c, pps)
}

// codePictures codes the reference pictures that the decoder keeps. The result is the number of pictures that the slice can
// use.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
func (h *RawSliceHeader) codePictures(c *cbs.Coder, sps *RawSPS, pps *RawPPS) (count int) {
	orderBits := sps.Log2MaxPicOrderCntLsbMinus4 + 4
	c.U(orderBits, "slice_pic_order_cnt_lsb", &h.PicOrderCntLsb)
	set := &h.ShortTermRefPicSet
	c.Flag("short_term_ref_pic_set_sps_flag", &h.ShortTermRefPicSetSPSFlag)
	switch sets := sps.ShortTermRefPicSets; {
	case !h.ShortTermRefPicSetSPSFlag:
		set.code(c, sets, true)
	case len(sets) > 1:
		c.Range(bits.Len(uint(len(sets)-1)), "short_term_ref_pic_set_idx", &h.ShortTermRefPicSetIdx, 0, len(sets)-1)
		set = &sets[h.ShortTermRefPicSetIdx]
	default:
		c.Infer("short_term_ref_pic_set_idx", &h.ShortTermRefPicSetIdx, 0)
		if len(sets) > 0 {
			set = &sets[0]
		}
	}

	free := mostPictures - 1 - set.count() // The number of pictures that the decoder can also keep.
	usesCurrent := pps.SCCExtension.CurrPicRefEnabledFlag
	hasFilter := sps.SampleAdaptiveOffsetEnabledFlag || !pps.Deblocking.DisabledFlag || pps.DeblockingFilterOverrideEnabledFlag
	if usesCurrent && hasFilter {
		// The decoder must also keep the current picture without the effect of its filters.
		if free--; free < 0 {
			c.Fail("the set of reference pictures has too many pictures")
		}
	}
	count = set.used()
	if sps.LongTermRefPicsPresentFlag {
		count += h.codeLongTerm(c, sps, orderBits, free)
	}
	c.FlagIf(sps.TemporalMVPEnabledFlag, "slice_temporal_mvp_enabled_flag", &h.TemporalMVPEnabledFlag, false)
	if usesCurrent {
		count++
	}
	return count
}

// codeLongTerm codes the reference pictures that are not near to the current picture. The result is the number of pictures
// that the slice can use.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set.
//   - orderBits: the number of bits in the number of a picture.
//   - free: the largest number of pictures.
func (h *RawSliceHeader) codeLongTerm(c *cbs.Coder, sps *RawSPS, orderBits, free int) (count int) {
	if known := sps.NumLongTermRefPics; known > 0 {
		c.UE("num_long_term_sps", &h.NumLongTermSPS, 0, min(known, free))
	} else {
		c.Infer("num_long_term_sps", &h.NumLongTermSPS, 0)
	}
	c.UE("num_long_term_pics", &h.NumLongTermPics, 0, free-h.NumLongTermSPS)
	for i := range h.NumLongTermSPS + h.NumLongTermPics {
		picture := &h.LongTerm[i]
		var isUsed bool
		if i < h.NumLongTermSPS {
			if last := sps.NumLongTermRefPics - 1; last > 0 {
				c.Range(bits.Len(uint(last)), "lt_idx_sps", &picture.LtIdxSPS, 0, last, i)
			}
			isUsed = sps.LongTermRefPics[picture.LtIdxSPS].UsedByCurrPicFlag
		} else {
			c.U(orderBits, "poc_lsb_lt", &picture.POCLsb, i)
			c.Flag("used_by_curr_pic_lt_flag", &picture.UsedByCurrPicFlag, i)
			isUsed = picture.UsedByCurrPicFlag
		}
		if isUsed {
			count++
		}
		c.Flag("delta_poc_msb_present_flag", &picture.DeltaPOCMsbPresentFlag, i)
		if picture.DeltaPOCMsbPresentFlag {
			c.UE("delta_poc_msb_cycle_lt", &picture.DeltaPOCMsbCycle, 0, cbs.MaxUE, i)
		} else {
			c.Infer("delta_poc_msb_cycle_lt", &picture.DeltaPOCMsbCycle, 0)
		}
	}
	return count
}

// codeReferences codes the elements for the prediction from the reference pictures.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
//   - pictures: the number of pictures that the slice can use.
func (h *RawSliceHeader) codeReferences(c *cbs.Coder, sps *RawSPS, pps *RawPPS, pictures int) {
	isB := h.SliceType == sliceB
	lists := h.Lists[:1]
	if isB {
		lists = h.Lists[:]
	}
	c.Flag("num_ref_idx_active_override_flag", &h.NumRefIdxActiveOverrideFlag)
	for i := range h.Lists {
		if h.NumRefIdxActiveOverrideFlag && i < len(lists) {
			c.UE(listNames[i].count, &h.Lists[i].NumRefIdxActiveMinus1, 0, mostDefaultReferences)
		} else {
			c.Infer(listNames[i].count, &h.Lists[i].NumRefIdxActiveMinus1, pps.NumRefIdxDefaultActiveMinus1[i])
		}
	}
	if pps.ListsModificationPresentFlag && pictures > 1 {
		for i := range lists {
			lists[i].codeModification(c, &listNames[i], pictures-1)
		}
	}

	if isB {
		c.Flag("mvd_l1_zero_flag", &h.MVDL1ZeroFlag)
	}
	c.FlagIf(pps.CABACInitPresentFlag, "cabac_init_flag", &h.CABACInitFlag, false)
	if h.TemporalMVPEnabledFlag {
		c.FlagIf(isB, "collocated_from_l0_flag", &h.CollocatedFromL0Flag, true)
		last := h.Lists[1].NumRefIdxActiveMinus1
		if h.CollocatedFromL0Flag {
			last = h.Lists[0].NumRefIdxActiveMinus1
		}
		if last > 0 {
			c.UE("collocated_ref_idx", &h.CollocatedRefIdx, 0, last)
		} else {
			c.Infer("collocated_ref_idx", &h.CollocatedRefIdx, 0)
		}
	}
	if isB && pps.WeightedBipredFlag || !isB && pps.WeightedPredFlag {
		h.codeWeights(c, sps, lists)
	}
	c.UE("five_minus_max_num_merge_cand", &h.FiveMinusMaxNumMergeCand, 0, 4)
	const perSlice = 2
	resolution := sps.SCCExtension.MotionVectorResolutionControlIDC
	c.FlagIf(resolution == perSlice, "use_integer_mv_flag", &h.UseIntegerMVFlag, resolution != 0)
}

// codeModification codes a different order of the list.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - last: the largest number of a picture.
func (h *RawReferences) codeModification(c *cbs.Coder, names *referenceNames, last int) {
	c.Flag(names.modification, &h.ModificationFlag)
	if h.ModificationFlag {
		for i := range h.NumRefIdxActiveMinus1 + 1 {
			c.Range(bits.Len(uint(last)), names.entry, &h.ListEntry[i], 0, last, i)
		}
	}
}

// codeWeights codes the weights for the prediction.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set.
//   - lists: the lists that the slice uses.
func (h *RawSliceHeader) codeWeights(c *cbs.Coder, sps *RawSPS, lists []RawReferences) {
	hasChroma := sps.hasChroma()
	c.UE("luma_log2_weight_denom", &h.LumaLog2WeightDenom, 0, 7)
	if hasChroma {
		c.SE("delta_chroma_log2_weight_denom", &h.DeltaChromaLog2WeightDenom, -7, 7)
	} else {
		c.Infer("delta_chroma_log2_weight_denom", &h.DeltaChromaLog2WeightDenom, 0)
	}
	luma, chroma := 1<<uint(sps.BitDepthLumaMinus8+7), 4<<uint(sps.BitDepthChromaMinus8+7)
	for i := range lists {
		names := &listNames[i]
		weights := cbs.Sized(c, &lists[i].Weights, lists[i].NumRefIdxActiveMinus1+1)
		for j := range weights {
			c.Flag(names.lumaFlag, &weights[j].LumaFlag, j)
		}
		if hasChroma {
			for j := range weights {
				c.Flag(names.chromaFlag, &weights[j].ChromaFlag, j)
			}
		}
		for j := range weights {
			w := &weights[j]
			if w.LumaFlag {
				c.SE(names.lumaWeight, &w.DeltaWeight[0], -128, 127, j)
				c.SE(names.lumaOffset, &w.Offset[0], -luma, luma-1, j)
			}
			if w.ChromaFlag {
				for k := range 2 {
					c.SE(names.chromaWeight, &w.DeltaWeight[1+k], -128, 127, j, k)
					c.SE(names.chromaOffset, &w.Offset[1+k], -chroma, chroma-1, j, k)
				}
			}
		}
	}
}

// codeQuantizer codes the elements for the quantizer.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
func (h *RawSliceHeader) codeQuantizer(c *cbs.Coder, sps *RawSPS, pps *RawPPS) {
	const most = 12
	// offset codes an element that is zero if it is not present. The value base is the offset in the parameter set.
	offset := func(present bool, name string, v *int, base int) {
		if present {
			c.SE(name, v, -most-base, most-base)
		} else {
			c.Infer(name, v, 0)
		}
	}
	quantizer := pps.InitQPMinus26 + 26
	c.SE("slice_qp_delta", &h.QPDelta, -6*sps.BitDepthLumaMinus8-quantizer, 51-quantizer)
	offset(pps.SliceChromaQPOffsetsPresentFlag, "slice_cb_qp_offset", &h.CbQPOffset, 0)
	offset(pps.SliceChromaQPOffsetsPresentFlag, "slice_cr_qp_offset", &h.CrQPOffset, 0)
	scc := &pps.SCCExtension
	offset(scc.SliceActQPOffsetsPresentFlag, "slice_act_y_qp_offset", &h.ActYQPOffset, scc.ActYQPOffsetPlus5-5)
	offset(scc.SliceActQPOffsetsPresentFlag, "slice_act_cb_qp_offset", &h.ActCbQPOffset, scc.ActCbQPOffsetPlus5-5)
	offset(scc.SliceActQPOffsetsPresentFlag, "slice_act_cr_qp_offset", &h.ActCrQPOffset, scc.ActCrQPOffsetPlus3-3)
	hasList := pps.RangeExtension.ChromaQPOffsetListEnabledFlag
	c.FlagIf(hasList, "cu_chroma_qp_offset_enabled_flag", &h.CuChromaQPOffsetEnabledFlag, false)
}

// codeFilter codes the parameters of the filters.
//
// Parameters:
//   - c: the coder.
//   - pps: the parameter set.
func (h *RawSliceHeader) codeFilter(c *cbs.Coder, pps *RawPPS) {
	c.FlagIf(pps.DeblockingFilterOverrideEnabledFlag, "deblocking_filter_override_flag", &h.DeblockingFilterOverrideFlag, false)
	if h.DeblockingFilterOverrideFlag {
		h.Deblocking.code(c, "slice_deblocking_filter_disabled_flag", "slice_beta_offset_div2", "slice_tc_offset_div2",
			pps.Deblocking)
	} else {
		c.Infer("the parameters of the deblocking filter", &h.Deblocking, pps.Deblocking)
	}
	acrossSlices := pps.LoopFilterAcrossSlicesEnabledFlag
	hasFilter := h.SAOLumaFlag || h.SAOChromaFlag || !h.Deblocking.DisabledFlag
	c.FlagIf(acrossSlices && hasFilter, "slice_loop_filter_across_slices_enabled_flag", &h.LoopFilterAcrossSlicesEnabledFlag,
		acrossSlices)
}

// codeEntryPoints codes the sizes of the parts of the slice that a decoder can decode at the same time.
//
// Parameters:
//   - c: the coder.
//   - sps, pps: the parameter sets.
func (h *RawSliceHeader) codeEntryPoints(c *cbs.Coder, sps *RawSPS, pps *RawPPS) {
	_, rows := sps.blocks()
	columns := pps.Tiles.NumColumnsMinus1 + 1
	most := columns*rows - 1
	switch {
	case !pps.TilesEnabledFlag:
		most = rows - 1
	case !pps.EntropyCodingSyncEnabledFlag:
		most = columns * (pps.Tiles.NumRowsMinus1 + 1)
	}
	c.UE("num_entry_point_offsets", &h.NumEntryPointOffsets, 0, most)
	if h.NumEntryPointOffsets > mostEntryPoints {
		c.Fail("the slice has %d entry points, which is too many", h.NumEntryPointOffsets)
	}
	if h.NumEntryPointOffsets > 0 {
		c.UE("offset_len_minus1", &h.OffsetLenMinus1, 0, 31)
		for i := range cbs.Sized(c, &h.EntryPointOffsetMinus1, h.NumEntryPointOffsets) {
			c.U(h.OffsetLenMinus1+1, "entry_point_offset_minus1", &h.EntryPointOffsetMinus1[i], i)
		}
	}
}

// RawSlice contains a slice segment.
type RawSlice struct {
	RawSliceHeader
	h2645.SliceData
}
