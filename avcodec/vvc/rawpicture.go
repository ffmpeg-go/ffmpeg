// Headers of a VVC picture and of a slice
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

// Ported to Go from libavcodec/cbs_h266.h and libavcodec/cbs_h266_syntax_template.c in FFmpeg 9.1.

package vvc

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// These are the types of slices.
const (
	sliceB = 0
	sliceP = 1
	sliceI = 2
)

// RawPictureHeader is the header of a picture. It is in its own unit, or in the header of the only slice.
type RawPictureHeader struct {
	GDROrIRAPPicFlag       bool
	NonRefPicFlag          bool
	GDRPicFlag             bool
	InterSliceAllowedFlag  bool
	IntraSliceAllowedFlag  bool
	PicParameterSetID      int
	PicOrderCntLsb         int
	RecoveryPOCCnt         int
	ExtraBit               [16]bool
	POCMsbCyclePresentFlag bool
	POCMsbCycleVal         int

	ALF                              RawALF
	LMCSEnabledFlag                  bool
	LMCSAPSID                        int
	ChromaResidualScaleFlag          bool
	ExplicitScalingListEnabledFlag   bool
	ScalingListAPSID                 int
	VirtualBoundariesPresentFlag     bool
	Boundaries                       RawBoundaries
	PicOutputFlag                    bool
	RefPicLists                      RawRefPicLists
	PartitionConstraintsOverrideFlag bool
	IntraLuma, IntraChroma, Inter    RawPartition
	Intra, Other                     RawQPSubdivisions // These are for slices with only intra prediction, and for the others.

	TemporalMVPEnabledFlag bool
	CollocatedFromL0Flag   bool
	CollocatedRefIdx       int
	MMVDFullpelOnlyFlag    bool
	MVDL1ZeroFlag          bool
	BDOFDisabledFlag       bool
	DMVRDisabledFlag       bool
	PROFDisabledFlag       bool
	PredWeightTable        RawPredWeightTable

	QPDelta                      int
	JointCbCrSignFlag            bool
	SAOLumaEnabledFlag           bool
	SAOChromaEnabledFlag         bool
	DeblockingParamsPresentFlag  bool
	DeblockingFilterDisabledFlag bool
	Deblocking                   RawDeblocking
	ExtensionDataByte            []byte
}

// RawQPSubdivisions tells how small the parts of the picture are that have their own quantizer.
type RawQPSubdivisions struct{ CUQPDeltaSubdiv, CUChromaQPOffsetSubdiv int }

// subdivisionNames contains the names of the elements of [RawQPSubdivisions].
type subdivisionNames struct{ luma, chroma string }

var (
	intraSubdivisions = subdivisionNames{"ph_cu_qp_delta_subdiv_intra_slice", "ph_cu_chroma_qp_offset_subdiv_intra_slice"}
	interSubdivisions = subdivisionNames{"ph_cu_qp_delta_subdiv_inter_slice", "ph_cu_chroma_qp_offset_subdiv_inter_slice"}
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - pps, sps: the parameter sets of the picture.
//   - p: the division of the blocks.
func (h *RawQPSubdivisions) code(c *cbs.Coder, names *subdivisionNames, pps *RawPPS, sps *RawSPS, p *RawPartition) {
	most := 2 * (sps.ctbLog2() - sps.minCbLog2() - p.MinQT + p.MaxDepth)
	if pps.CUQPDeltaEnabledFlag {
		c.UE(names.luma, &h.CUQPDeltaSubdiv, 0, most)
	} else {
		c.Infer(names.luma, &h.CUQPDeltaSubdiv, 0)
	}
	if pps.CUChromaQPOffsetListEnabledFlag {
		c.UE(names.chroma, &h.CUChromaQPOffsetSubdiv, 0, most)
	} else {
		c.Infer(names.chroma, &h.CUChromaQPOffsetSubdiv, 0)
	}
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
func (h *RawPictureHeader) code(c *cbs.Coder, sets *rawSets) {
	c.Flag("ph_gdr_or_irap_pic_flag", &h.GDROrIRAPPicFlag)
	c.Flag("ph_non_ref_pic_flag", &h.NonRefPicFlag)
	c.FlagIf(h.GDROrIRAPPicFlag, "ph_gdr_pic_flag", &h.GDRPicFlag, false)
	c.Flag("ph_inter_slice_allowed_flag", &h.InterSliceAllowedFlag)
	c.FlagIf(h.InterSliceAllowedFlag, "ph_intra_slice_allowed_flag", &h.IntraSliceAllowedFlag, true)
	c.UE("ph_pic_parameter_set_id", &h.PicParameterSetID, 0, len(sets.pps)-1)
	pps, sps := sets.findPPS(c, h.PicParameterSetID)
	sets.findVPS(c, sps.VideoParameterSetID)

	h.codePosition(c, sps)
	h.codeFilters(c, pps, sps)
	c.FlagIf(pps.OutputFlagPresentFlag && !h.NonRefPicFlag, "ph_pic_output_flag", &h.PicOutputFlag, true)
	if pps.RPLInfoInPHFlag {
		h.RefPicLists.code(c, sets, pps, sps)
	}
	c.FlagIf(sps.PartitionConstraintsOverrideEnabledFlag, "ph_partition_constraints_override_flag",
		&h.PartitionConstraintsOverrideFlag, false)
	if h.IntraSliceAllowedFlag {
		h.codeIntra(c, pps, sps)
	}
	if h.InterSliceAllowedFlag {
		h.codeInter(c, pps, sps)
	}

	if pps.QPDeltaInfoInPHFlag {
		codeQPDelta(c, "ph_qp_delta", &h.QPDelta, pps, sps)
	}
	c.FlagIf(sps.JointCbCrEnabledFlag, "ph_joint_cbcr_sign_flag", &h.JointCbCrSignFlag, false)
	hasSAO := sps.SAOEnabledFlag && pps.SAOInfoInPHFlag
	c.FlagIf(hasSAO, "ph_sao_luma_enabled_flag", &h.SAOLumaEnabledFlag, false)
	c.FlagIf(hasSAO && sps.hasChroma(), "ph_sao_chroma_enabled_flag", &h.SAOChromaEnabledFlag, false)
	h.codeDeblocking(c, pps)
	if pps.PictureHeaderExtensionPresentFlag {
		codeExtensionBytes(c, "ph_extension_length", "ph_extension_data_byte", &h.ExtensionDataByte)
	}
}

// codeQPDelta codes the change of the quantizer.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the element.
//   - pps, sps: the parameter sets of the picture.
func codeQPDelta(c *cbs.Coder, name string, v *int, pps *RawPPS, sps *RawSPS) {
	start := 26 + pps.InitQPMinus26
	c.SE(name, v, -6*sps.BitdepthMinus8-start, 63-start)
}

// codeExtensionBytes codes the bytes for subsequent versions of the specification.
//
// Parameters:
//   - c: the coder.
//   - countName, name: the names of the elements.
//   - data: the bytes.
func codeExtensionBytes(c *cbs.Coder, countName, name string, data *[]byte) {
	count := len(*data)
	c.UE(countName, &count, 0, 256)
	c.Bytes(name, cbs.Sized(c, data, count), 0)
}

// codePosition codes the position of the picture in the output order.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawPictureHeader) codePosition(c *cbs.Coder, sps *RawSPS) {
	c.U(sps.pocBits(), "ph_pic_order_cnt_lsb", &h.PicOrderCntLsb)
	if h.GDRPicFlag {
		most := cbs.MaxUE // Some streams have a number that is too large. Only the decoder examines it.
		if c.Writing() {
			most = 1<<uint(sps.pocBits()) - 1
		}
		c.UE("ph_recovery_poc_cnt", &h.RecoveryPOCCnt, 0, most)
	}
	for i := range sps.NumExtraPHBytes * 8 {
		if sps.ExtraPHBitPresentFlag[i] {
			c.Flag("ph_extra_bit", &h.ExtraBit[i], i)
		}
	}
	if sps.POCMsbCycleFlag {
		c.Flag("ph_poc_msb_cycle_present_flag", &h.POCMsbCyclePresentFlag)
		if h.POCMsbCyclePresentFlag {
			c.U(sps.POCMsbCycleLenMinus1+1, "ph_poc_msb_cycle_val", &h.POCMsbCycleVal)
		}
	}
}

// codeFilters codes which adaptation parameter sets and which boundaries the picture uses.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
func (h *RawPictureHeader) codeFilters(c *cbs.Coder, pps *RawPPS, sps *RawSPS) {
	if sps.ALFEnabledFlag && pps.ALFInfoInPHFlag {
		h.ALF.code(c, pictureALF, sps)
	}
	c.FlagIf(sps.LMCSEnabledFlag, "ph_lmcs_enabled_flag", &h.LMCSEnabledFlag, false)
	if h.LMCSEnabledFlag {
		c.U(2, "ph_lmcs_aps_id", &h.LMCSAPSID)
		c.FlagIf(sps.hasChroma(), "ph_chroma_residual_scale_flag", &h.ChromaResidualScaleFlag, false)
	}
	c.FlagIf(sps.ExplicitScalingListEnabledFlag, "ph_explicit_scaling_list_enabled_flag", &h.ExplicitScalingListEnabledFlag, false)
	if h.ExplicitScalingListEnabledFlag {
		c.U(3, "ph_scaling_list_aps_id", &h.ScalingListAPSID)
	}
	if sps.VirtualBoundariesEnabledFlag && !sps.VirtualBoundariesPresentFlag {
		c.Flag("ph_virtual_boundaries_present_flag", &h.VirtualBoundariesPresentFlag)
		if h.VirtualBoundariesPresentFlag {
			h.Boundaries.code(c, pictureBoundaries, pps.PicWidthInLumaSamples, pps.PicHeightInLumaSamples)
		}
	}
}

// codeIntra codes the elements for slices with only intra prediction.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
func (h *RawPictureHeader) codeIntra(c *cbs.Coder, pps *RawPPS, sps *RawSPS) {
	if h.PartitionConstraintsOverrideFlag {
		mostChroma := min(mostTransform, sps.ctbLog2())
		mostLuma := sps.ctbLog2()
		if sps.QTBTTDualTreeIntraFlag {
			mostLuma = mostChroma
		}
		h.IntraLuma.code(c, &picturePartition.intraLuma, sps, mostLuma, sps.IntraLuma)
		if sps.QTBTTDualTreeIntraFlag {
			h.IntraChroma.code(c, &picturePartition.intraChroma, sps, mostChroma, sps.IntraChroma)
		}
	} else {
		c.Infer("ph_log2_diff_min_qt_min_cb_intra_slice_luma", &h.IntraLuma, sps.IntraLuma)
		c.Infer("ph_log2_diff_min_qt_min_cb_intra_slice_chroma", &h.IntraChroma, sps.IntraChroma)
	}
	h.Intra.code(c, &intraSubdivisions, pps, sps, &h.IntraLuma)
}

// codeInter codes the elements for slices with prediction from other pictures.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
func (h *RawPictureHeader) codeInter(c *cbs.Coder, pps *RawPPS, sps *RawSPS) {
	if h.PartitionConstraintsOverrideFlag {
		h.Inter.code(c, &picturePartition.inter, sps, sps.ctbLog2(), RawPartition{})
	} else {
		c.Infer("ph_log2_diff_min_qt_min_cb_inter_slice", &h.Inter, sps.Inter)
	}
	h.Other.code(c, &interSubdivisions, pps, sps, &h.Inter)

	if sps.TemporalMVPEnabledFlag {
		c.Flag("ph_temporal_mvp_enabled_flag", &h.TemporalMVPEnabledFlag)
		if h.TemporalMVPEnabledFlag && pps.RPLInfoInPHFlag {
			c.FlagIf(h.RefPicLists.count(1) > 0, "ph_collocated_from_l0_flag", &h.CollocatedFromL0Flag, true)
			codeCollocated(c, "ph_collocated_ref_idx", &h.CollocatedRefIdx, h.CollocatedFromL0Flag,
				[2]int{h.RefPicLists.count(0), h.RefPicLists.count(1)})
		}
	}
	c.FlagIf(sps.MMVDFullpelOnlyEnabledFlag, "ph_mmvd_fullpel_only_flag", &h.MMVDFullpelOnlyFlag, false)
	if !pps.RPLInfoInPHFlag || h.RefPicLists.count(1) > 0 {
		c.Flag("ph_mvd_l1_zero_flag", &h.MVDL1ZeroFlag)
		c.FlagIf(sps.BDOFControlPresentInPHFlag, "ph_bdof_disabled_flag", &h.BDOFDisabledFlag, !sps.BDOFEnabledFlag)
		c.FlagIf(sps.DMVRControlPresentInPHFlag, "ph_dmvr_disabled_flag", &h.DMVRDisabledFlag, !sps.DMVREnabledFlag)
	} else {
		c.Infer("ph_mvd_l1_zero_flag", &h.MVDL1ZeroFlag, true)
	}
	c.FlagIf(sps.PROFControlPresentInPHFlag, "ph_prof_disabled_flag", &h.PROFDisabledFlag, !sps.AffinePROFEnabledFlag)
	if (pps.WeightedPredFlag || pps.WeightedBipredFlag) && pps.WPInfoInPHFlag {
		h.PredWeightTable.code(c, pps, sps, &h.RefPicLists, nil)
	}
}

// codeCollocated codes the number of the reference picture that has the motion for the temporal prediction.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the element.
//   - fromFirst: true if the picture is in the first list.
//   - counts: the number of pictures in each list.
func codeCollocated(c *cbs.Coder, name string, v *int, fromFirst bool, counts [2]int) {
	count := counts[1]
	if fromFirst {
		count = counts[0]
	}
	if count > 1 {
		c.UE(name, v, 0, count-1)
	} else {
		c.Infer(name, v, 0)
	}
}

// codeDeblocking codes the elements for the filter at the edges of the blocks.
//
// Parameters:
//   - c: the coder.
//   - pps: the parameter set of the picture.
func (h *RawPictureHeader) codeDeblocking(c *cbs.Coder, pps *RawPPS) {
	c.FlagIf(pps.DbfInfoInPHFlag, "ph_deblocking_params_present_flag", &h.DeblockingParamsPresentFlag, false)
	switch {
	case !h.DeblockingParamsPresentFlag:
		c.Infer("ph_deblocking_filter_disabled_flag", &h.DeblockingFilterDisabledFlag, pps.DeblockingFilterDisabledFlag)
		if !h.DeblockingFilterDisabledFlag {
			c.Infer("ph_luma_beta_offset_div2", &h.Deblocking, pps.Deblocking)
		}
	case pps.DeblockingFilterDisabledFlag:
		c.Infer("ph_deblocking_filter_disabled_flag", &h.DeblockingFilterDisabledFlag, false)
	default:
		c.Flag("ph_deblocking_filter_disabled_flag", &h.DeblockingFilterDisabledFlag)
		if !h.DeblockingFilterDisabledFlag {
			h.Deblocking.code(c, pictureDeblocking, pps.ChromaToolOffsetsPresentFlag)
		}
	}
}

// RawSliceHeader is the header of a slice.
type RawSliceHeader struct {
	RawNALUnitHeader
	PictureHeaderInSliceHeaderFlag bool
	PictureHeader                  RawPictureHeader // It is empty if the header of the picture is in its own unit.
	SubpicID                       int
	SliceAddress                   int
	ExtraBit                       [16]bool
	NumTilesInSliceMinus1          int
	SliceType                      int
	NoOutputOfPriorPicsFlag        bool

	ALF                          RawALF
	LMCSUsedFlag                 bool
	ExplicitScalingListUsedFlag  bool
	RefPicLists                  RawRefPicLists
	NumRefIdxActiveOverrideFlag  bool
	NumRefIdxActiveMinus1        [2]int
	CABACInitFlag                bool
	CollocatedFromL0Flag         bool
	CollocatedRefIdx             int
	PredWeightTable              RawPredWeightTable
	QPDelta                      int
	QPOffsets                    RawChromaOffset
	CUChromaQPOffsetEnabledFlag  bool
	SAOLumaUsedFlag              bool
	SAOChromaUsedFlag            bool
	DeblockingParamsPresentFlag  bool
	DeblockingFilterDisabledFlag bool
	Deblocking                   RawDeblocking
	DepQuantUsedFlag             bool
	SignDataHidingUsedFlag       bool

	TSResidualCodingDisabledFlag  bool
	TSResidualCodingRiceIdxMinus1 int
	ReverseLastSigCoeffFlag       bool
	ExtensionDataByte             []byte
	EntryOffsetLenMinus1          int
	EntryPointOffsetMinus1        []int

	refsActive [2]int // The number of reference pictures that the slice uses in each list.
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
func (h *RawSliceHeader) code(c *cbs.Coder, sets *rawSets) {
	c.Heading("Slice Header")
	h.RawNALUnitHeader.code(c, -1)
	c.Flag("sh_picture_header_in_slice_header_flag", &h.PictureHeaderInSliceHeaderFlag)
	picture := sets.picture
	if h.PictureHeaderInSliceHeaderFlag {
		picture = &h.PictureHeader
		picture.code(c, sets)
	} else if picture == nil {
		c.Fail("the picture has no header")
	}
	pps, sps := sets.findPPS(c, picture.PicParameterSetID)

	slice := h.codeAddress(c, pps, sps)
	if picture.InterSliceAllowedFlag {
		c.UE("sh_slice_type", &h.SliceType, sliceB, sliceI)
	} else {
		c.Infer("sh_slice_type", &h.SliceType, sliceI)
	}
	if h.NALUnitType >= unitRefreshLeading && h.NALUnitType <= unitGradual {
		c.Flag("sh_no_output_of_prior_pics_flag", &h.NoOutputOfPriorPicsFlag)
	}

	if sps.ALFEnabledFlag {
		if pps.ALFInfoInPHFlag {
			c.Infer("sh_alf_enabled_flag", &h.ALF, picture.ALF)
		} else {
			h.ALF.code(c, sliceALF, sps)
		}
	}
	// If the header of the picture is in this header, then the picture has only this slice.
	isFirst := h.PictureHeaderInSliceHeaderFlag
	c.FlagIf(!isFirst && picture.LMCSEnabledFlag, "sh_lmcs_used_flag", &h.LMCSUsedFlag, picture.LMCSEnabledFlag)
	c.FlagIf(!isFirst && picture.ExplicitScalingListEnabledFlag, "sh_explicit_scaling_list_used_flag",
		&h.ExplicitScalingListUsedFlag, picture.ExplicitScalingListEnabledFlag)

	h.codeReferences(c, sets, picture, pps, sps)
	h.codeQuantizer(c, pps, sps)
	hasSAO := sps.SAOEnabledFlag && !pps.SAOInfoInPHFlag
	c.FlagIf(hasSAO, "sh_sao_luma_used_flag", &h.SAOLumaUsedFlag, picture.SAOLumaEnabledFlag)
	c.FlagIf(hasSAO && sps.hasChroma(), "sh_sao_chroma_used_flag", &h.SAOChromaUsedFlag, picture.SAOChromaEnabledFlag)
	h.codeDeblocking(c, picture, pps)
	h.codeResidual(c, sps)
	if pps.SliceHeaderExtensionPresentFlag {
		codeExtensionBytes(c, "sh_slice_header_extension_length", "sh_slice_header_extension_data_byte", &h.ExtensionDataByte)
	}
	if sps.EntryPointOffsetsPresentFlag {
		h.codeEntryPoints(c, pps, sps, slice)
	}
	h2645.EndMarker(c, "byte_alignment_bit_equal_to_one", "byte_alignment_bit_equal_to_zero")
}

// codeAddress codes the position of the slice. The result is the number of the slice in the picture, if the slices are
// rectangles.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
func (h *RawSliceHeader) codeAddress(c *cbs.Coder, pps *RawPPS, sps *RawSPS) (slice int) {
	subpicture := 0
	if sps.SubpicInfoPresentFlag {
		c.U(sps.SubpicIDLenMinus1+1, "sh_subpic_id", &h.SubpicID)
		if subpicture = slices.Index(pps.subpicIDs, h.SubpicID); subpicture < 0 {
			c.Fail("there is no subpicture %d", h.SubpicID)
		}
	}
	count := pps.tiles() // The number of positions.
	if pps.RectSliceFlag {
		count = pps.subpicSlices[subpicture]
		slice = sum(pps.subpicSlices, 0, subpicture)
	}
	if count > 1 {
		c.Range(ceilLog2(count), "sh_slice_address", &h.SliceAddress, 0, count-1)
	} else {
		c.Infer("sh_slice_address", &h.SliceAddress, 0)
	}
	for i := range sps.NumExtraSHBytes * 8 {
		if sps.ExtraSHBitPresentFlag[i] {
			c.Flag("sh_extra_bit", &h.ExtraBit[i], i)
		}
	}
	if more := pps.tiles() - 1 - h.SliceAddress; !pps.RectSliceFlag && more > 0 {
		c.UE("sh_num_tiles_in_slice_minus1", &h.NumTilesInSliceMinus1, 0, more)
	} else {
		c.Infer("sh_num_tiles_in_slice_minus1", &h.NumTilesInSliceMinus1, 0)
	}
	return slice + h.SliceAddress
}

// codeReferences codes the reference pictures and the elements for the prediction from them.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
//   - picture: the header of the picture.
//   - pps, sps: the parameter sets of the picture.
func (h *RawSliceHeader) codeReferences(c *cbs.Coder, sets *rawSets, picture *RawPictureHeader, pps *RawPPS, sps *RawSPS) {
	lists := &picture.RefPicLists
	if !pps.RPLInfoInPHFlag && (!isRefresh(h.NALUnitType) || sps.IDRRPLPresentFlag) {
		h.RefPicLists.code(c, sets, pps, sps)
		lists = &h.RefPicLists
	}
	uses := [2]bool{h.SliceType != sliceI, h.SliceType == sliceB}
	if uses[0] && lists.count(0) > 1 || uses[1] && lists.count(1) > 1 {
		c.Flag("sh_num_ref_idx_active_override_flag", &h.NumRefIdxActiveOverrideFlag)
		for i := range h.NumRefIdxActiveMinus1 {
			if !h.NumRefIdxActiveOverrideFlag || !uses[i] {
				continue
			}
			if lists.count(i) > 1 {
				c.UE("sh_num_ref_idx_active_minus1", &h.NumRefIdxActiveMinus1[i], 0, 14, i)
			} else {
				c.Infer("sh_num_ref_idx_active_minus1", &h.NumRefIdxActiveMinus1[i], 0)
			}
		}
	} else {
		c.Infer("sh_num_ref_idx_active_override_flag", &h.NumRefIdxActiveOverrideFlag, true)
	}
	h.refsActive = [2]int{}
	for i := range h.refsActive {
		if !uses[i] {
			continue
		}
		h.refsActive[i] = h.NumRefIdxActiveMinus1[i] + 1
		if !h.NumRefIdxActiveOverrideFlag {
			h.refsActive[i] = min(lists.count(i), pps.NumRefIdxDefaultActiveMinus1[i]+1)
		}
		if h.refsActive[i] == 0 {
			c.Fail("the list %d has no reference pictures", i)
		}
	}
	if h.SliceType == sliceI {
		return
	}

	c.FlagIf(pps.CABACInitPresentFlag, "sh_cabac_init_flag", &h.CABACInitFlag, false)
	switch isB := h.SliceType == sliceB; {
	case !picture.TemporalMVPEnabledFlag:
	case pps.RPLInfoInPHFlag:
		c.Infer("sh_collocated_from_l0_flag", &h.CollocatedFromL0Flag, !isB || picture.CollocatedFromL0Flag)
		c.Infer("sh_collocated_ref_idx", &h.CollocatedRefIdx, picture.CollocatedRefIdx)
	default:
		c.FlagIf(isB, "sh_collocated_from_l0_flag", &h.CollocatedFromL0Flag, true)
		codeCollocated(c, "sh_collocated_ref_idx", &h.CollocatedRefIdx, h.CollocatedFromL0Flag, h.refsActive)
	}
	if !pps.WPInfoInPHFlag && (pps.WeightedPredFlag && h.SliceType == sliceP || pps.WeightedBipredFlag && h.SliceType == sliceB) {
		h.PredWeightTable.code(c, pps, sps, lists, &h.refsActive)
	}
}

// codeQuantizer codes the quantizer of the slice.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
func (h *RawSliceHeader) codeQuantizer(c *cbs.Coder, pps *RawPPS, sps *RawSPS) {
	if !pps.QPDeltaInfoInPHFlag {
		codeQPDelta(c, "sh_qp_delta", &h.QPDelta, pps, sps)
	}
	if pps.SliceChromaQPOffsetsPresentFlag {
		offset := func(name string, v *int, start int) {
			c.SE(name, v, -mostOffset, mostOffset)
			c.Check("the sum of the offsets for "+name, start+*v, -mostOffset, mostOffset)
		}
		offset("sh_cb_qp_offset", &h.QPOffsets.Cb, pps.QPOffsets.Cb)
		offset("sh_cr_qp_offset", &h.QPOffsets.Cr, pps.QPOffsets.Cr)
		if sps.JointCbCrEnabledFlag {
			offset("sh_joint_cbcr_qp_offset", &h.QPOffsets.JointCbCr, pps.QPOffsets.JointCbCr)
		}
	} else {
		c.Infer("sh_cb_qp_offset", &h.QPOffsets, RawChromaOffset{})
	}
	c.FlagIf(pps.CUChromaQPOffsetListEnabledFlag, "sh_cu_chroma_qp_offset_enabled_flag", &h.CUChromaQPOffsetEnabledFlag, false)
}

// codeDeblocking codes the elements for the filter at the edges of the blocks.
//
// Parameters:
//   - c: the coder.
//   - picture: the header of the picture.
//   - pps: the parameter set of the picture.
func (h *RawSliceHeader) codeDeblocking(c *cbs.Coder, picture *RawPictureHeader, pps *RawPPS) {
	c.FlagIf(pps.DeblockingFilterOverrideEnabledFlag && !pps.DbfInfoInPHFlag, "sh_deblocking_params_present_flag",
		&h.DeblockingParamsPresentFlag, false)
	if h.DeblockingParamsPresentFlag {
		c.FlagIf(!pps.DeblockingFilterDisabledFlag, "sh_deblocking_filter_disabled_flag", &h.DeblockingFilterDisabledFlag, false)
		if !h.DeblockingFilterDisabledFlag {
			h.Deblocking.code(c, sliceDeblocking, pps.ChromaToolOffsetsPresentFlag)
		}
		return
	}
	c.Infer("sh_deblocking_filter_disabled_flag", &h.DeblockingFilterDisabledFlag, picture.DeblockingFilterDisabledFlag)
	if !h.DeblockingFilterDisabledFlag {
		c.Infer("sh_luma_beta_offset_div2", &h.Deblocking, picture.Deblocking)
	}
}

// codeResidual codes which tools for the coefficients the slice uses.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawSliceHeader) codeResidual(c *cbs.Coder, sps *RawSPS) {
	c.FlagIf(sps.DepQuantEnabledFlag, "sh_dep_quant_used_flag", &h.DepQuantUsedFlag, false)
	c.FlagIf(sps.SignDataHidingEnabledFlag && !h.DepQuantUsedFlag, "sh_sign_data_hiding_used_flag", &h.SignDataHidingUsedFlag, false)
	c.FlagIf(sps.TransformSkipEnabledFlag && !h.DepQuantUsedFlag && !h.SignDataHidingUsedFlag,
		"sh_ts_residual_coding_disabled_flag", &h.TSResidualCodingDisabledFlag, false)
	if !h.TSResidualCodingDisabledFlag && sps.TSResidualCodingRicePresentInSHFlag {
		c.U(3, "sh_ts_residual_coding_rice_idx_minus1", &h.TSResidualCodingRiceIdxMinus1)
	}
	c.FlagIf(sps.ReverseLastSigCoeffEnabledFlag, "sh_reverse_last_sig_coeff_flag", &h.ReverseLastSigCoeffFlag, false)
}

// codeEntryPoints codes the positions in the data where a decoder can start.
//
// Parameters:
//   - c: the coder.
//   - pps, sps: the parameter sets of the picture.
//   - slice: the number of the slice in the picture.
func (h *RawSliceHeader) codeEntryPoints(c *cbs.Coder, pps *RawPPS, sps *RawSPS, slice int) {
	byRow := sps.EntropyCodingSyncEnabledFlag
	parts := 0
	switch {
	case pps.RectSliceFlag:
		columns, rows := pps.tilesInSlice(sps, slice, byRow)
		parts = columns * rows
	case byRow:
		for tile := h.SliceAddress; tile <= h.SliceAddress+h.NumTilesInSliceMinus1; tile++ {
			parts += pps.rowHeights[tile/len(pps.columnWidths)]
		}
	default:
		parts = h.NumTilesInSliceMinus1 + 1
	}
	if parts < 1 || parts-1 > mostEntries {
		c.Fail("the slice has %d parts", parts)
	}
	if parts > 1 {
		c.UE("sh_entry_offset_len_minus1", &h.EntryOffsetLenMinus1, 0, 31)
	}
	for i := range cbs.Sized(c, &h.EntryPointOffsetMinus1, parts-1) {
		c.U(h.EntryOffsetLenMinus1+1, "sh_entry_point_offset_minus1", &h.EntryPointOffsetMinus1[i], i)
	}
}
