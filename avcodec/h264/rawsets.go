// Syntax of the parameter sets of H.264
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

// The types Raw… contain the elements of the syntax with the names from the specification. The function that codes the
// elements of a type reads and writes them.

const (
	mostGroups                 = 8 // The largest number of slice groups.
	mostBuffers                = 32
	mostBlocksInRow            = 1055   // The same limit applies to a column.
	mostBlocksInPicture        = 139264 // A block has 16x16 pixels.
	mostSamples                = mostBlocksInRow * 16
	profileHigh, profileCAVLC  = 100, 44 // The second one has only one entropy coder and only key pictures.
	profileScalableHigh        = 86
	profileExtraIntra, noColor = 183, 0
	profileOldHigh444          = 144
)

// RawNALUnitHeader contains the header of a unit.
type RawNALUnitHeader struct{ NALRefIDC, NALUnitType int }

// code codes the header.
//
// Parameters:
//   - c: the coder.
func (h *RawNALUnitHeader) code(c *cbs.Coder) {
	c.Fixed(1, "forbidden_zero_bit", 0)
	c.U(2, "nal_ref_idc", &h.NALRefIDC)
	c.U(5, "nal_unit_type", &h.NALUnitType)
}

// RawScalingLists contains the matrices for the quantizers.
type RawScalingLists struct {
	MatrixPresentFlag bool
	ListPresentFlag   [12]bool
	DeltaScale        [12][64]int // The first 6 lists have 16 elements.
}

// code codes the matrices after their flag.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the flag of a list.
//   - count: the number of lists.
func (h *RawScalingLists) code(c *cbs.Coder, name string, count int) {
	const small, smallSize = 6, 16
	for i := range count {
		c.Flag(name, &h.ListPresentFlag[i], i)
		if !h.ListPresentFlag[i] {
			continue
		}
		list := h.DeltaScale[i][:]
		if i < small {
			list = list[:smallSize]
		}
		scale := 8
		for j := range list {
			c.SE("delta_scale", &list[j], -128, 127, j)
			if scale = (scale + list[j] + 256) % 256; scale == 0 {
				break
			}
		}
	}
}

// RawHRD contains the parameters for the model of a decoder (HRD).
type RawHRD struct {
	CPBCntMinus1                           int
	BitRateScale, CPBSizeScale             int
	BitRateValueMinus1, CPBSizeValueMinus1 [mostBuffers]int
	CBRFlag                                [mostBuffers]bool
	InitialCPBRemovalDelayLengthMinus1     int
	CPBRemovalDelayLengthMinus1            int
	DPBOutputDelayLengthMinus1             int
	TimeOffsetLength                       int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawHRD) code(c *cbs.Coder) {
	c.UE("cpb_cnt_minus1", &h.CPBCntMinus1, 0, mostBuffers-1)
	c.U(4, "bit_rate_scale", &h.BitRateScale)
	c.U(4, "cpb_size_scale", &h.CPBSizeScale)
	for i := range h.CPBCntMinus1 + 1 {
		c.UE("bit_rate_value_minus1", &h.BitRateValueMinus1[i], 0, cbs.MaxUE, i)
		c.UE("cpb_size_value_minus1", &h.CPBSizeValueMinus1[i], 0, cbs.MaxUE, i)
		c.Flag("cbr_flag", &h.CBRFlag[i], i)
	}
	c.U(5, "initial_cpb_removal_delay_length_minus1", &h.InitialCPBRemovalDelayLengthMinus1)
	c.U(5, "cpb_removal_delay_length_minus1", &h.CPBRemovalDelayLengthMinus1)
	c.U(5, "dpb_output_delay_length_minus1", &h.DPBOutputDelayLengthMinus1)
	c.U(5, "time_offset_length", &h.TimeOffsetLength)
}

// RawVUI contains the usability information of a sequence.
type RawVUI struct {
	h2645.RawDisplay

	TimingInfoPresentFlag     bool
	NumUnitsInTick, TimeScale int
	FixedFrameRateFlag        bool

	NALHRDParametersPresentFlag bool
	NALHRDParameters            RawHRD
	VCLHRDParametersPresentFlag bool
	VCLHRDParameters            RawHRD
	LowDelayHRDFlag             bool

	PicStructPresentFlag bool

	BitstreamRestrictionFlag                           bool
	MotionVectorsOverPicBoundariesFlag                 bool
	MaxBytesPerPicDenom, MaxBitsPerMBDenom             int
	Log2MaxMVLengthHorizontal, Log2MaxMVLengthVertical int
	MaxNumReorderFrames, MaxDecFrameBuffering          int
}

// hrd returns the model of a decoder that gives the sizes of the elements in messages. It is nil if there is no model.
func (h *RawVUI) hrd() *RawHRD {
	switch {
	case h.NALHRDParametersPresentFlag:
		return &h.NALHRDParameters
	case h.VCLHRDParametersPresentFlag:
		return &h.VCLHRDParameters
	}
	return nil
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set that contains the information.
func (h *RawVUI) code(c *cbs.Coder, sps *RawSPS) {
	h.RawDisplay.Code(c)

	c.Flag("timing_info_present_flag", &h.TimingInfoPresentFlag)
	if h.TimingInfoPresentFlag {
		c.Range(32, "num_units_in_tick", &h.NumUnitsInTick, 1, math.MaxUint32)
		c.Range(32, "time_scale", &h.TimeScale, 1, math.MaxUint32)
		c.Flag("fixed_frame_rate_flag", &h.FixedFrameRateFlag)
	} else {
		c.Infer("fixed_frame_rate_flag", &h.FixedFrameRateFlag, false)
	}

	c.Flag("nal_hrd_parameters_present_flag", &h.NALHRDParametersPresentFlag)
	if h.NALHRDParametersPresentFlag {
		h.NALHRDParameters.code(c)
	}
	c.Flag("vcl_hrd_parameters_present_flag", &h.VCLHRDParametersPresentFlag)
	if h.VCLHRDParametersPresentFlag {
		h.VCLHRDParameters.code(c)
	}
	if h.hrd() != nil {
		c.Flag("low_delay_hrd_flag", &h.LowDelayHRDFlag)
	} else {
		c.Infer("low_delay_hrd_flag", &h.LowDelayHRDFlag, !h.FixedFrameRateFlag)
	}

	c.Flag("pic_struct_present_flag", &h.PicStructPresentFlag)

	c.Flag("bitstream_restriction_flag", &h.BitstreamRestrictionFlag)
	if !h.BitstreamRestrictionFlag {
		h.inferRestrictions(c, sps)
		return
	}
	c.Flag("motion_vectors_over_pic_boundaries_flag", &h.MotionVectorsOverPicBoundariesFlag)
	c.UE("max_bytes_per_pic_denom", &h.MaxBytesPerPicDenom, 0, 16)
	c.UE("max_bits_per_mb_denom", &h.MaxBitsPerMBDenom, 0, 16)
	// The present version of the specification does not permit 16 for the lengths, but old versions do.
	c.UE("log2_max_mv_length_horizontal", &h.Log2MaxMVLengthHorizontal, 0, 16)
	c.UE("log2_max_mv_length_vertical", &h.Log2MaxMVLengthVertical, 0, 16)
	c.UE("max_num_reorder_frames", &h.MaxNumReorderFrames, 0, mostFrames)
	c.UE("max_dec_frame_buffering", &h.MaxDecFrameBuffering, 0, mostFrames)
}

// infer gives the elements the values for a sequence without usability information.
//
// Parameters:
//   - c, sps: refer to [RawVUI.code].
func (h *RawVUI) infer(c *cbs.Coder, sps *RawSPS) {
	h.RawDisplay.Infer(c)
	c.Infer("fixed_frame_rate_flag", &h.FixedFrameRateFlag, false)
	c.Infer("low_delay_hrd_flag", &h.LowDelayHRDFlag, true)
	c.Infer("pic_struct_present_flag", &h.PicStructPresentFlag, false)
	h.inferRestrictions(c, sps)
}

// inferRestrictions gives the restrictions of the stream their usual values.
//
// Parameters:
//   - c, sps: refer to [RawVUI.code].
func (h *RawVUI) inferRestrictions(c *cbs.Coder, sps *RawSPS) {
	c.Infer("motion_vectors_over_pic_boundaries_flag", &h.MotionVectorsOverPicBoundariesFlag, true)
	c.Infer("max_bytes_per_pic_denom", &h.MaxBytesPerPicDenom, 2)
	c.Infer("max_bits_per_mb_denom", &h.MaxBitsPerMBDenom, 1)
	c.Infer("log2_max_mv_length_horizontal", &h.Log2MaxMVLengthHorizontal, 15)
	c.Infer("log2_max_mv_length_vertical", &h.Log2MaxMVLengthVertical, 15)

	frames := mostFrames
	switch sps.ProfileIDC {
	case profileCAVLC, profileScalableHigh, profileHigh, profileHigh10, profileHigh422, profileHigh444:
		if sps.ConstraintSetFlag[3] {
			frames = 0 // The stream has only key pictures.
		}
	}
	c.Infer("max_num_reorder_frames", &h.MaxNumReorderFrames, frames)
	c.Infer("max_dec_frame_buffering", &h.MaxDecFrameBuffering, frames)
}

// RawSPS contains a sequence parameter set.
type RawSPS struct {
	RawNALUnitHeader

	ProfileIDC        int
	ConstraintSetFlag [6]bool
	ReservedZero2bits int
	LevelIDC          int
	SeqParameterSetID int

	ChromaFormatIDC                          int
	SeparateColourPlaneFlag                  bool
	BitDepthLumaMinus8, BitDepthChromaMinus8 int
	QpprimeYZeroTransformBypassFlag          bool
	Scaling                                  RawScalingLists

	Log2MaxFrameNumMinus4          int
	PicOrderCntType                int
	Log2MaxPicOrderCntLsbMinus4    int
	DeltaPicOrderAlwaysZeroFlag    bool
	OffsetForNonRefPic             int
	OffsetForTopToBottomField      int
	NumRefFramesInPicOrderCntCycle int
	OffsetForRefFrame              [255]int

	MaxNumRefFrames                                int
	GapsInFrameNumAllowedFlag                      bool
	PicWidthInMBsMinus1, PicHeightInMapUnitsMinus1 int
	FrameMBsOnlyFlag                               bool
	MBAdaptiveFrameFieldFlag                       bool
	Direct8x8InferenceFlag                         bool
	FrameCrop                                      h2645.RawWindow

	VUIParametersPresentFlag bool
	VUI                      RawVUI
}

// mapUnits returns the number of units in the map of the slice groups.
func (h *RawSPS) mapUnits() int {
	return (h.PicWidthInMBsMinus1 + 1) * (h.PicHeightInMapUnitsMinus1 + 1)
}

// grainFormat returns the format of the pictures.
func (h *RawSPS) grainFormat() h2645.GrainFormat {
	return h2645.GrainFormat{
		BitDepthLumaMinus8: h.BitDepthLumaMinus8, BitDepthChromaMinus8: h.BitDepthChromaMinus8,
		FullRangeFlag: h.VUI.VideoFullRangeFlag, ColourPrimaries: h.VUI.ColourPrimaries,
		TransferCharacteristics: h.VUI.TransferCharacteristics, MatrixCoefficients: h.VUI.MatrixCoefficients,
	}
}

// constraintNames contains the names of the elements of [RawSPS.ConstraintSetFlag].
var constraintNames = [6]string{
	"constraint_set0_flag", "constraint_set1_flag", "constraint_set2_flag", "constraint_set3_flag", "constraint_set4_flag",
	"constraint_set5_flag",
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) code(c *cbs.Coder) {
	c.Heading("Sequence Parameter Set")
	h.RawNALUnitHeader.code(c)

	c.U(8, "profile_idc", &h.ProfileIDC)
	for i, name := range constraintNames {
		c.Flag(name, &h.ConstraintSetFlag[i])
	}
	c.Range(2, "reserved_zero_2bits", &h.ReservedZero2bits, 0, 0)
	c.U(8, "level_idc", &h.LevelIDC)
	c.UE("seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	h.codeFormat(c)
	h.codeOrder(c)

	c.UE("max_num_ref_frames", &h.MaxNumRefFrames, 0, mostFrames)
	c.Flag("gaps_in_frame_num_allowed_flag", &h.GapsInFrameNumAllowedFlag)
	c.UE("pic_width_in_mbs_minus1", &h.PicWidthInMBsMinus1, 0, mostBlocksInRow)
	c.UE("pic_height_in_map_units_minus1", &h.PicHeightInMapUnitsMinus1, 0, mostBlocksInRow)
	c.Flag("frame_mbs_only_flag", &h.FrameMBsOnlyFlag)
	if !h.FrameMBsOnlyFlag {
		c.Flag("mb_adaptive_frame_field_flag", &h.MBAdaptiveFrameFieldFlag)
	}
	c.Flag("direct_8x8_inference_flag", &h.Direct8x8InferenceFlag)

	c.Flag("frame_cropping_flag", &h.FrameCrop.Flag)
	if h.FrameCrop.Flag {
		c.UE("frame_crop_left_offset", &h.FrameCrop.LeftOffset, 0, mostSamples)
		c.UE("frame_crop_right_offset", &h.FrameCrop.RightOffset, 0, mostSamples)
		c.UE("frame_crop_top_offset", &h.FrameCrop.TopOffset, 0, mostSamples)
		c.UE("frame_crop_bottom_offset", &h.FrameCrop.BottomOffset, 0, mostSamples)
	}

	c.Flag("vui_parameters_present_flag", &h.VUIParametersPresentFlag)
	if h.VUIParametersPresentFlag {
		h.VUI.code(c, h)
	} else {
		h.VUI.infer(c, h)
	}
	h2645.TrailingBits(c)
}

// codeFormat codes the elements for the format of the pictures.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeFormat(c *cbs.Coder) {
	const color420, color444 = 1, 3
	if !hasFormat(uint8(h.ProfileIDC)) || h.ProfileIDC == profileOldHigh444 {
		format := color420
		if h.ProfileIDC == profileExtraIntra {
			format = noColor
		}
		c.Infer("chroma_format_idc", &h.ChromaFormatIDC, format)
		c.Infer("separate_colour_plane_flag", &h.SeparateColourPlaneFlag, false)
		c.Infer("bit_depth_luma_minus8", &h.BitDepthLumaMinus8, 0)
		c.Infer("bit_depth_chroma_minus8", &h.BitDepthChromaMinus8, 0)
		return
	}
	lists := 8
	c.UE("chroma_format_idc", &h.ChromaFormatIDC, 0, 3)
	if h.ChromaFormatIDC == color444 {
		lists = 12
		c.Flag("separate_colour_plane_flag", &h.SeparateColourPlaneFlag)
	} else {
		c.Infer("separate_colour_plane_flag", &h.SeparateColourPlaneFlag, false)
	}
	c.UE("bit_depth_luma_minus8", &h.BitDepthLumaMinus8, 0, 6)
	c.UE("bit_depth_chroma_minus8", &h.BitDepthChromaMinus8, 0, 6)
	c.Flag("qpprime_y_zero_transform_bypass_flag", &h.QpprimeYZeroTransformBypassFlag)
	c.Flag("seq_scaling_matrix_present_flag", &h.Scaling.MatrixPresentFlag)
	if h.Scaling.MatrixPresentFlag {
		h.Scaling.code(c, "seq_scaling_list_present_flag", lists)
	}
}

// codeOrder codes the elements for the numbers and the order of the pictures.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeOrder(c *cbs.Coder) {
	c.UE("log2_max_frame_num_minus4", &h.Log2MaxFrameNumMinus4, 0, 12)
	c.UE("pic_order_cnt_type", &h.PicOrderCntType, 0, 2)
	switch h.PicOrderCntType {
	case 0:
		c.UE("log2_max_pic_order_cnt_lsb_minus4", &h.Log2MaxPicOrderCntLsbMinus4, 0, 12)
	case 1:
		c.Flag("delta_pic_order_always_zero_flag", &h.DeltaPicOrderAlwaysZeroFlag)
		c.SE("offset_for_non_ref_pic", &h.OffsetForNonRefPic, -math.MaxInt32, math.MaxInt32)
		c.SE("offset_for_top_to_bottom_field", &h.OffsetForTopToBottomField, -math.MaxInt32, math.MaxInt32)
		c.UE("num_ref_frames_in_pic_order_cnt_cycle", &h.NumRefFramesInPicOrderCntCycle, 0, 255)
		for i := range h.NumRefFramesInPicOrderCntCycle {
			c.SE("offset_for_ref_frame", &h.OffsetForRefFrame[i], -math.MaxInt32, math.MaxInt32, i)
		}
	}
}

// RawSPSExtension contains the format of an extra picture for the transparency.
type RawSPSExtension struct {
	RawNALUnitHeader

	SeqParameterSetID                       int
	AuxFormatIDC                            int
	BitDepthAuxMinus8                       int
	AlphaIncrFlag                           bool
	AlphaOpaqueValue, AlphaTransparentValue int
	AdditionalExtensionFlag                 bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawSPSExtension) code(c *cbs.Coder) {
	c.Heading("Sequence Parameter Set Extension")
	h.RawNALUnitHeader.code(c)
	c.UE("seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	c.UE("aux_format_idc", &h.AuxFormatIDC, 0, 3)
	if h.AuxFormatIDC != 0 {
		c.UE("bit_depth_aux_minus8", &h.BitDepthAuxMinus8, 0, 4)
		c.Flag("alpha_incr_flag", &h.AlphaIncrFlag)
		size := h.BitDepthAuxMinus8 + 9
		c.U(size, "alpha_opaque_value", &h.AlphaOpaqueValue)
		c.U(size, "alpha_transparent_value", &h.AlphaTransparentValue)
	}
	c.Flag("additional_extension_flag", &h.AdditionalExtensionFlag)
	h2645.TrailingBits(c)
}

// RawPPS contains a picture parameter set.
type RawPPS struct {
	RawNALUnitHeader

	PicParameterSetID, SeqParameterSetID  int
	EntropyCodingModeFlag                 bool
	BottomFieldPicOrderInFramePresentFlag bool

	NumSliceGroupsMinus1          int
	SliceGroupMapType             int
	RunLengthMinus1               [mostGroups]int
	TopLeft, BottomRight          [mostGroups]int
	SliceGroupChangeDirectionFlag bool
	SliceGroupChangeRateMinus1    int
	PicSizeInMapUnitsMinus1       int
	SliceGroupID                  []int

	NumRefIdxDefaultActiveMinus1       [2]int
	WeightedPredFlag                   bool
	WeightedBipredIDC                  int
	PicInitQPMinus26                   int
	PicInitQSMinus26                   int
	ChromaQPIndexOffset                int
	DeblockingFilterControlPresentFlag bool
	ConstrainedIntraPredFlag           bool
	RedundantPicCntPresentFlag         bool

	MoreData                  bool // The set has the next elements.
	Transform8x8ModeFlag      bool
	Scaling                   RawScalingLists
	SecondChromaQPIndexOffset int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawPPS) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Picture Parameter Set")
	h.RawNALUnitHeader.code(c)
	c.UE("pic_parameter_set_id", &h.PicParameterSetID, 0, mostPPS-1)
	c.UE("seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	sps := s.findSPS(c, h.SeqParameterSetID)
	c.Flag("entropy_coding_mode_flag", &h.EntropyCodingModeFlag)
	c.Flag("bottom_field_pic_order_in_frame_present_flag", &h.BottomFieldPicOrderInFramePresentFlag)
	c.UE("num_slice_groups_minus1", &h.NumSliceGroupsMinus1, 0, mostGroups-1)
	if h.NumSliceGroupsMinus1 > 0 {
		h.codeGroups(c, sps.mapUnits()-1)
	}

	c.UE("num_ref_idx_l0_default_active_minus1", &h.NumRefIdxDefaultActiveMinus1[0], 0, mostReferences-1)
	c.UE("num_ref_idx_l1_default_active_minus1", &h.NumRefIdxDefaultActiveMinus1[1], 0, mostReferences-1)
	c.Flag("weighted_pred_flag", &h.WeightedPredFlag)
	c.Range(2, "weighted_bipred_idc", &h.WeightedBipredIDC, 0, 2)
	c.SE("pic_init_qp_minus26", &h.PicInitQPMinus26, -26-6*sps.BitDepthLumaMinus8, 25)
	c.SE("pic_init_qs_minus26", &h.PicInitQSMinus26, -26, 25)
	c.SE("chroma_qp_index_offset", &h.ChromaQPIndexOffset, -12, 12)
	c.Flag("deblocking_filter_control_present_flag", &h.DeblockingFilterControlPresentFlag)
	c.Flag("constrained_intra_pred_flag", &h.ConstrainedIntraPredFlag)
	c.Flag("redundant_pic_cnt_present_flag", &h.RedundantPicCntPresentFlag)

	if h2645.MoreData(c, &h.MoreData) {
		c.Flag("transform_8x8_mode_flag", &h.Transform8x8ModeFlag)
		c.Flag("pic_scaling_matrix_present_flag", &h.Scaling.MatrixPresentFlag)
		if h.Scaling.MatrixPresentFlag {
			lists := 6
			switch {
			case !h.Transform8x8ModeFlag:
			case sps.ChromaFormatIDC == 3:
				lists = 12
			default:
				lists = 8
			}
			h.Scaling.code(c, "pic_scaling_list_present_flag", lists)
		}
		c.SE("second_chroma_qp_index_offset", &h.SecondChromaQPIndexOffset, -12, 12)
	} else {
		c.Infer("transform_8x8_mode_flag", &h.Transform8x8ModeFlag, false)
		c.Infer("pic_scaling_matrix_present_flag", &h.Scaling.MatrixPresentFlag, false)
		c.Infer("second_chroma_qp_index_offset", &h.SecondChromaQPIndexOffset, h.ChromaQPIndexOffset)
	}
	h2645.TrailingBits(c)
}

// hasChangeCycle tells if the slices contain the number of the current change of the slice groups.
func (h *RawPPS) hasChangeCycle() bool {
	return h.NumSliceGroupsMinus1 > 0 && h.SliceGroupMapType >= 3 && h.SliceGroupMapType <= 5
}

// codeGroups codes the map of the slice groups.
//
// Parameters:
//   - c: the coder.
//   - last: the number of the last unit of the map.
func (h *RawPPS) codeGroups(c *cbs.Coder, last int) {
	c.UE("slice_group_map_type", &h.SliceGroupMapType, 0, 6)
	switch h.SliceGroupMapType {
	case 0:
		for i := range h.NumSliceGroupsMinus1 + 1 {
			c.UE("run_length_minus1", &h.RunLengthMinus1[i], 0, last, i)
		}
	case 2:
		for i := range h.NumSliceGroupsMinus1 {
			c.UE("top_left", &h.TopLeft[i], 0, last, i)
			c.UE("bottom_right", &h.BottomRight[i], h.TopLeft[i], last, i)
		}
	case 3, 4, 5:
		c.Flag("slice_group_change_direction_flag", &h.SliceGroupChangeDirectionFlag)
		c.UE("slice_group_change_rate_minus1", &h.SliceGroupChangeRateMinus1, 0, last)
	case 6:
		c.UE("pic_size_in_map_units_minus1", &h.PicSizeInMapUnitsMinus1, last, last)
		size := bits.Len(uint(h.NumSliceGroupsMinus1))
		if c.Reading() {
			if size*(last+1) > c.Left() {
				c.Fail("the map of the slice groups is too short")
			}
			h.SliceGroupID = make([]int, last+1)
		}
		for i := range h.SliceGroupID {
			c.Range(size, "slice_group_id", &h.SliceGroupID[i], 0, h.NumSliceGroupsMinus1, i)
		}
	}
}
