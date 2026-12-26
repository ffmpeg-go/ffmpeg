// Syntax of the parameter sets of HEVC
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
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec/cbs"
	"github.com/ffmpeg-go/ffmpeg/avcodec/h2645"
)

// The types Raw… contain the elements of the syntax with the names from the specification. The function that codes the
// elements of a type reads and writes them.

const (
	mostLayerCount = 63 // The number of layers. It is different from the number of temporal layers.
	mostLayerSets  = 1024
	mostSide       = 16888 // The largest width and height of a picture.
	mostBuffers    = 32
	mostLongTerms  = 32
	mostWindow     = 16384
	mostStep       = math.MaxInt16 // The largest distance between two reference pictures.
	mostTileCols   = 20
	mostTileRows   = 22
)

// RawNALUnitHeader contains the header of a unit.
type RawNALUnitHeader struct{ NALUnitType, NuhLayerID, NuhTemporalIDPlus1 int }

// code codes the header.
//
// Parameters:
//   - c: the coder.
//   - kind: the necessary type, or a negative number for all types.
func (h *RawNALUnitHeader) code(c *cbs.Coder, kind int) {
	c.Fixed(1, "forbidden_zero_bit", 0)
	low, high := kind, kind
	if kind < 0 {
		low, high = 0, 63
	}
	c.Range(6, "nal_unit_type", &h.NALUnitType, low, high)
	c.Range(6, "nuh_layer_id", &h.NuhLayerID, 0, mostLayerCount-1)
	c.Range(3, "nuh_temporal_id_plus1", &h.NuhTemporalIDPlus1, 1, 7)
}

// RawProfile contains the profile of a stream, or of one temporal layer.
type RawProfile struct {
	ProfileSpace, ProfileIDC int
	TierFlag                 bool
	ProfileCompatibilityFlag [32]bool

	ProgressiveSourceFlag, InterlacedSourceFlag       bool
	NonPackedConstraintFlag, FrameOnlyConstraintFlag  bool
	Max14bitConstraintFlag, Max12bitConstraintFlag    bool
	Max10bitConstraintFlag, Max8bitConstraintFlag     bool
	Max422chromaConstraintFlag                        bool
	Max420chromaConstraintFlag                        bool
	MaxMonochromeConstraintFlag                       bool
	IntraConstraintFlag, OnePictureOnlyConstraintFlag bool
	LowerBitRateConstraintFlag                        bool
	InbldFlag                                         bool
}

// profileNames contains the names of the elements of [RawProfile].
type profileNames struct {
	space, tier, profile, compatibility, progressive, interlaced, nonPacked, frameOnly                   string
	max14bit, max12bit, max10bit, max8bit, max422, max420, monochrome, intra, onePicture, lowRate, inbld string
	reserved7, reserved33, reserved34, reservedStill, reserved43, reserved1                              string
}

// newProfileNames returns the names with a prefix.
//
// Parameters:
//   - prefix: the prefix.
//   - still: the name of the last reserved bits for the profile 2. The specification has no consistent name.
func newProfileNames(prefix, still string) *profileNames {
	return &profileNames{
		space: prefix + "profile_space", tier: prefix + "tier_flag", profile: prefix + "profile_idc",
		compatibility: prefix + "profile_compatibility_flag",
		progressive:   prefix + "progressive_source_flag", interlaced: prefix + "interlaced_source_flag",
		nonPacked: prefix + "non_packed_constraint_flag", frameOnly: prefix + "frame_only_constraint_flag",
		max14bit: prefix + "max_14bit_constraint_flag", max12bit: prefix + "max_12bit_constraint_flag",
		max10bit: prefix + "max_10bit_constraint_flag", max8bit: prefix + "max_8bit_constraint_flag",
		max422: prefix + "max_422chroma_constraint_flag", max420: prefix + "max_420chroma_constraint_flag",
		monochrome: prefix + "max_monochrome_constraint_flag", intra: prefix + "intra_constraint_flag",
		onePicture: prefix + "one_picture_only_constraint_flag", lowRate: prefix + "lower_bit_rate_constraint_flag",
		inbld: prefix + "inbld_flag", reserved7: prefix + "reserved_zero_7bits",
		reserved33: prefix + "reserved_zero_33bits", reserved34: prefix + "reserved_zero_34bits",
		reservedStill: prefix + still, reserved43: prefix + "reserved_zero_43bits", reserved1: prefix + "reserved_zero_bit",
	}
}

var (
	generalNames = newProfileNames("general_", "reserved_zero_35bits")
	layerNames   = newProfileNames("sub_layer_", "reserved_zero_43bits")
)

// has tells if the stream agrees with one of some profiles.
//
// Parameters:
//   - profiles: the profiles.
func (h *RawProfile) has(profiles ...int) bool {
	for _, profile := range profiles {
		if h.ProfileIDC == profile || h.ProfileCompatibilityFlag[profile] {
			return true
		}
	}
	return false
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - index: the number of the temporal layer. The profile of the full stream has no number.
func (h *RawProfile) code(c *cbs.Coder, names *profileNames, index ...int) {
	reserved := func(size int, name string) {
		c.Fixed(24, name, 0)
		c.Fixed(size-24, name, 0)
	}
	c.Range(2, names.space, &h.ProfileSpace, 0, 0, index...)
	c.Flag(names.tier, &h.TierFlag, index...)
	c.U(5, names.profile, &h.ProfileIDC, index...)
	position := append(index[:len(index):len(index)], 0)
	for i := range h.ProfileCompatibilityFlag {
		position[len(index)] = i
		c.Flag(names.compatibility, &h.ProfileCompatibilityFlag[i], position...)
	}
	c.Flag(names.progressive, &h.ProgressiveSourceFlag, index...)
	c.Flag(names.interlaced, &h.InterlacedSourceFlag, index...)
	c.Flag(names.nonPacked, &h.NonPackedConstraintFlag, index...)
	c.Flag(names.frameOnly, &h.FrameOnlyConstraintFlag, index...)

	// The profile selects the meaning of the next 43 bits.
	switch {
	case h.has(4, 5, 6, 7, 8, 9, 10, 11):
		c.Flag(names.max12bit, &h.Max12bitConstraintFlag, index...)
		c.Flag(names.max10bit, &h.Max10bitConstraintFlag, index...)
		c.Flag(names.max8bit, &h.Max8bitConstraintFlag, index...)
		c.Flag(names.max422, &h.Max422chromaConstraintFlag, index...)
		c.Flag(names.max420, &h.Max420chromaConstraintFlag, index...)
		c.Flag(names.monochrome, &h.MaxMonochromeConstraintFlag, index...)
		c.Flag(names.intra, &h.IntraConstraintFlag, index...)
		c.Flag(names.onePicture, &h.OnePictureOnlyConstraintFlag, index...)
		c.Flag(names.lowRate, &h.LowerBitRateConstraintFlag, index...)
		if h.has(5, 9, 10, 11) {
			c.Flag(names.max14bit, &h.Max14bitConstraintFlag, index...)
			reserved(33, names.reserved33)
		} else {
			reserved(34, names.reserved34)
		}
	case h.has(2):
		c.Fixed(7, names.reserved7, 0)
		c.Flag(names.onePicture, &h.OnePictureOnlyConstraintFlag, index...)
		reserved(35, names.reservedStill)
	default:
		reserved(43, names.reserved43)
	}
	if h.has(1, 2, 3, 4, 5, 9, 11) {
		c.Flag(names.inbld, &h.InbldFlag, index...)
	} else {
		c.Fixed(1, names.reserved1, 0)
	}
}

// RawProfileTierLevel contains the profile and the level of a stream and of its temporal layers.
type RawProfileTierLevel struct {
	RawProfile
	LevelIDC  int
	SubLayers [mostLayers]RawSubLayerLevel // The last layer has no elements.
}

// RawSubLayerLevel contains the profile and the level of one temporal layer.
type RawSubLayerLevel struct {
	ProfilePresentFlag, LevelPresentFlag bool
	RawProfile
	LevelIDC int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - last: the number of the last temporal layer.
func (h *RawProfileTierLevel) code(c *cbs.Coder, last int) {
	h.RawProfile.code(c, generalNames)
	c.U(8, "general_level_idc", &h.LevelIDC)

	for i := range last {
		c.Flag("sub_layer_profile_present_flag", &h.SubLayers[i].ProfilePresentFlag, i)
		c.Flag("sub_layer_level_present_flag", &h.SubLayers[i].LevelPresentFlag, i)
	}
	if last > 0 {
		for range 8 - last {
			c.Fixed(2, "reserved_zero_2bits", 0)
		}
	}
	for i := range last {
		layer := &h.SubLayers[i]
		if layer.ProfilePresentFlag {
			layer.RawProfile.code(c, layerNames, i)
		}
		if layer.LevelPresentFlag {
			c.U(8, "sub_layer_level_idc", &layer.LevelIDC, i)
		}
	}
}

// RawBuffer contains the parameters of one buffer in the model of a decoder.
type RawBuffer struct {
	BitRateValueMinus1, CPBSizeValueMinus1     int
	CPBSizeDuValueMinus1, BitRateDuValueMinus1 int
	CBRFlag                                    bool
}

// RawHRD contains the parameters for the model of a decoder (HRD).
type RawHRD struct {
	NALHRDParametersPresentFlag, VCLHRDParametersPresentFlag bool

	SubPicHRDParamsPresentFlag             bool
	TickDivisorMinus2                      int
	DuCPBRemovalDelayIncrementLengthMinus1 int
	SubPicCPBParamsInPicTimingSEIFlag      bool
	DPBOutputDelayDuLengthMinus1           int

	BitRateScale, CPBSizeScale, CPBSizeDuScale int
	InitialCPBRemovalDelayLengthMinus1         int
	AuCPBRemovalDelayLengthMinus1              int
	DPBOutputDelayLengthMinus1                 int

	SubLayers [mostLayers]RawSubLayerHRD
}

// RawSubLayerHRD contains the parameters for one temporal layer.
type RawSubLayerHRD struct {
	FixedPicRateGeneralFlag, FixedPicRateWithinCVSFlag bool
	ElementalDurationInTcMinus1                        int
	LowDelayHRDFlag                                    bool
	CPBCntMinus1                                       int
	NAL, VCL                                           []RawBuffer
}

// isPresent tells if there are parameters for the full units, or for the units with pictures only.
func (h *RawHRD) isPresent() bool {
	return h.NALHRDParametersPresentFlag || h.VCLHRDParametersPresentFlag
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - hasCommon: true if there are elements that apply to all temporal layers.
//   - last: the number of the last temporal layer.
func (h *RawHRD) code(c *cbs.Coder, hasCommon bool, last int) {
	if hasCommon {
		h.codeCommon(c)
	}
	for i := range last + 1 {
		layer := &h.SubLayers[i]
		c.Flag("fixed_pic_rate_general_flag", &layer.FixedPicRateGeneralFlag, i)
		c.FlagIf(!layer.FixedPicRateGeneralFlag, "fixed_pic_rate_within_cvs_flag", &layer.FixedPicRateWithinCVSFlag, true, i)
		if layer.FixedPicRateWithinCVSFlag {
			c.UE("elemental_duration_in_tc_minus1", &layer.ElementalDurationInTcMinus1, 0, 2047, i)
			c.Infer("low_delay_hrd_flag", &layer.LowDelayHRDFlag, false)
		} else {
			c.Flag("low_delay_hrd_flag", &layer.LowDelayHRDFlag, i)
		}
		if layer.LowDelayHRDFlag {
			c.Infer("cpb_cnt_minus1", &layer.CPBCntMinus1, 0)
		} else {
			c.UE("cpb_cnt_minus1", &layer.CPBCntMinus1, 0, mostBuffers-1, i)
		}
		if h.NALHRDParametersPresentFlag {
			h.codeBuffers(c, &layer.NAL, layer.CPBCntMinus1+1)
		}
		if h.VCLHRDParametersPresentFlag {
			h.codeBuffers(c, &layer.VCL, layer.CPBCntMinus1+1)
		}
	}
}

// codeCommon codes the elements that apply to all temporal layers.
//
// Parameters:
//   - c: the coder.
func (h *RawHRD) codeCommon(c *cbs.Coder) {
	c.Flag("nal_hrd_parameters_present_flag", &h.NALHRDParametersPresentFlag)
	c.Flag("vcl_hrd_parameters_present_flag", &h.VCLHRDParametersPresentFlag)
	if !h.isPresent() {
		c.Infer("sub_pic_hrd_params_present_flag", &h.SubPicHRDParamsPresentFlag, false)
		c.Infer("initial_cpb_removal_delay_length_minus1", &h.InitialCPBRemovalDelayLengthMinus1, 23)
		c.Infer("au_cpb_removal_delay_length_minus1", &h.AuCPBRemovalDelayLengthMinus1, 23)
		c.Infer("dpb_output_delay_length_minus1", &h.DPBOutputDelayLengthMinus1, 23)
		return
	}
	c.Flag("sub_pic_hrd_params_present_flag", &h.SubPicHRDParamsPresentFlag)
	if h.SubPicHRDParamsPresentFlag {
		c.U(8, "tick_divisor_minus2", &h.TickDivisorMinus2)
		c.U(5, "du_cpb_removal_delay_increment_length_minus1", &h.DuCPBRemovalDelayIncrementLengthMinus1)
		c.Flag("sub_pic_cpb_params_in_pic_timing_sei_flag", &h.SubPicCPBParamsInPicTimingSEIFlag)
		c.U(5, "dpb_output_delay_du_length_minus1", &h.DPBOutputDelayDuLengthMinus1)
	}
	c.U(4, "bit_rate_scale", &h.BitRateScale)
	c.U(4, "cpb_size_scale", &h.CPBSizeScale)
	if h.SubPicHRDParamsPresentFlag {
		c.U(4, "cpb_size_du_scale", &h.CPBSizeDuScale)
	}
	c.U(5, "initial_cpb_removal_delay_length_minus1", &h.InitialCPBRemovalDelayLengthMinus1)
	c.U(5, "au_cpb_removal_delay_length_minus1", &h.AuCPBRemovalDelayLengthMinus1)
	c.U(5, "dpb_output_delay_length_minus1", &h.DPBOutputDelayLengthMinus1)
}

// codeBuffers codes the parameters of some buffers.
//
// Parameters:
//   - c: the coder.
//   - buffers: the buffers.
//   - count: the number of buffers.
func (h *RawHRD) codeBuffers(c *cbs.Coder, buffers *[]RawBuffer, count int) {
	for i := range sized(c, buffers, count) {
		b := &(*buffers)[i]
		c.UE("bit_rate_value_minus1", &b.BitRateValueMinus1, 0, cbs.MaxUE, i)
		c.UE("cpb_size_value_minus1", &b.CPBSizeValueMinus1, 0, cbs.MaxUE, i)
		if h.SubPicHRDParamsPresentFlag {
			c.UE("cpb_size_du_value_minus1", &b.CPBSizeDuValueMinus1, 0, cbs.MaxUE, i)
			c.UE("bit_rate_du_value_minus1", &b.BitRateDuValueMinus1, 0, cbs.MaxUE, i)
		}
		c.Flag("cbr_flag", &b.CBRFlag, i)
	}
}

// sized makes a list with a given number of items, if the coder reads. If it writes, the list must have this number of items.
//
// Parameters:
//   - c: the coder.
//   - list: the list.
//   - count: the number of items.
func sized[T any](c *cbs.Coder, list *[]T, count int) []T {
	if c.Reading() {
		*list = make([]T, count)
	}
	if len(*list) != count {
		c.Fail("a list has %d items, but the unit needs %d", len(*list), count)
	}
	return *list
}

// RawTiming contains the unit of time.
type RawTiming struct {
	InfoPresentFlag             bool
	NumUnitsInTick, TimeScale   int
	POCProportionalToTimingFlag bool
	NumTicksPOCDiffOneMinus1    int
}

// timingNames contains the names of the elements of [RawTiming].
type timingNames struct{ present, units, scale, proportional, ticks string }

var (
	vpsTimingNames = timingNames{
		"vps_timing_info_present_flag", "vps_num_units_in_tick", "vps_time_scale", "vps_poc_proportional_to_timing_flag",
		"vps_num_ticks_poc_diff_one_minus1",
	}
	vuiTimingNames = timingNames{
		"vui_timing_info_present_flag", "vui_num_units_in_tick", "vui_time_scale", "vui_poc_proportional_to_timing_flag",
		"vui_num_ticks_poc_diff_one_minus1",
	}
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
func (h *RawTiming) code(c *cbs.Coder, names *timingNames) {
	c.Flag(names.present, &h.InfoPresentFlag)
	if !h.InfoPresentFlag {
		return
	}
	c.Range(32, names.units, &h.NumUnitsInTick, 1, math.MaxUint32)
	c.Range(32, names.scale, &h.TimeScale, 1, math.MaxUint32)
	c.Flag(names.proportional, &h.POCProportionalToTimingFlag)
	if h.POCProportionalToTimingFlag {
		c.UE(names.ticks, &h.NumTicksPOCDiffOneMinus1, 0, cbs.MaxUE)
	}
}

// RawOrdering contains the limits for the order of the pictures in each temporal layer.
type RawOrdering struct {
	InfoPresentFlag bool // Each layer has its own limits. If it is false, all layers have the limits of the last one.
	SubLayers       [mostLayers]RawOrder
}

// RawOrder contains the limits for the order of the pictures in one temporal layer.
type RawOrder struct{ MaxDecPicBufferingMinus1, MaxNumReorderPics, MaxLatencyIncreasePlus1 int }

// orderingNames contains the names of the elements of [RawOrdering].
type orderingNames struct{ present, buffering, reorder, latency string }

var (
	vpsOrderingNames = orderingNames{
		"vps_sub_layer_ordering_info_present_flag", "vps_max_dec_pic_buffering_minus1", "vps_max_num_reorder_pics",
		"vps_max_latency_increase_plus1",
	}
	spsOrderingNames = orderingNames{
		"sps_sub_layer_ordering_info_present_flag", "sps_max_dec_pic_buffering_minus1", "sps_max_num_reorder_pics",
		"sps_max_latency_increase_plus1",
	}
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - names: the names of the elements.
//   - last: the number of the last temporal layer.
func (h *RawOrdering) code(c *cbs.Coder, names *orderingNames, last int) {
	c.Flag(names.present, &h.InfoPresentFlag)
	first := last
	if h.InfoPresentFlag {
		first = 0
	}
	for i := first; i <= last; i++ {
		layer := &h.SubLayers[i]
		c.UE(names.buffering, &layer.MaxDecPicBufferingMinus1, 0, mostPictures-1, i)
		c.UE(names.reorder, &layer.MaxNumReorderPics, 0, layer.MaxDecPicBufferingMinus1, i)
		c.UE(names.latency, &layer.MaxLatencyIncreasePlus1, 0, cbs.MaxUE, i)
	}
	for i := range first {
		c.Infer("the limits of a temporal layer", &h.SubLayers[i], h.SubLayers[last])
	}
}

// RawVPS contains a video parameter set.
type RawVPS struct {
	RawNALUnitHeader

	VideoParameterSetID                           int
	BaseLayerInternalFlag, BaseLayerAvailableFlag bool
	MaxLayersMinus1, MaxSubLayersMinus1           int
	TemporalIDNestingFlag                         bool
	ProfileTierLevel                              RawProfileTierLevel
	Ordering                                      RawOrdering
	MaxLayerID                                    int
	NumLayerSetsMinus1                            int
	LayerIDIncludedFlag                           [][mostLayerCount]bool

	Timing           RawTiming
	NumHRDParameters int
	HRDParameters    []RawVPSHRD

	ExtensionFlag bool
	ExtensionData h2645.ExtensionData
}

// RawVPSHRD contains the parameters for the model of a decoder that applies to one set of layers.
type RawVPSHRD struct {
	LayerSetIdx      int
	CprmsPresentFlag bool // There are elements that apply to all temporal layers.
	RawHRD
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawVPS) code(c *cbs.Coder) {
	c.Heading("Video Parameter Set")
	h.RawNALUnitHeader.code(c, unitVPS)
	c.U(4, "vps_video_parameter_set_id", &h.VideoParameterSetID)
	c.Flag("vps_base_layer_internal_flag", &h.BaseLayerInternalFlag)
	c.Flag("vps_base_layer_available_flag", &h.BaseLayerAvailableFlag)
	c.Range(6, "vps_max_layers_minus1", &h.MaxLayersMinus1, 0, mostLayerCount-1)
	c.Range(3, "vps_max_sub_layers_minus1", &h.MaxSubLayersMinus1, 0, mostLayers-1)
	c.Flag("vps_temporal_id_nesting_flag", &h.TemporalIDNestingFlag)
	if h.MaxSubLayersMinus1 == 0 && !h.TemporalIDNestingFlag {
		c.Fail("vps_temporal_id_nesting_flag must be 1 if there is only one temporal layer")
	}
	c.Fixed(16, "vps_reserved_0xffff_16bits", 0xffff)
	h.ProfileTierLevel.code(c, h.MaxSubLayersMinus1)
	h.Ordering.code(c, &vpsOrderingNames, h.MaxSubLayersMinus1)

	c.Range(6, "vps_max_layer_id", &h.MaxLayerID, 0, mostLayerCount-1)
	c.UE("vps_num_layer_sets_minus1", &h.NumLayerSetsMinus1, 0, mostLayerSets-1)
	sets := sized(c, &h.LayerIDIncludedFlag, h.NumLayerSetsMinus1+1)
	for i := range sets {
		for j := range h.MaxLayerID + 1 {
			if i == 0 {
				c.Infer("layer_id_included_flag", &sets[i][j], j == 0)
			} else {
				c.Flag("layer_id_included_flag", &sets[i][j], i, j)
			}
		}
	}

	h.Timing.code(c, &vpsTimingNames)
	if h.Timing.InfoPresentFlag {
		c.UE("vps_num_hrd_parameters", &h.NumHRDParameters, 0, h.NumLayerSetsMinus1+1)
		h.codeModels(c)
	}
	c.Flag("vps_extension_flag", &h.ExtensionFlag)
	if h.ExtensionFlag {
		h.ExtensionData.Code(c)
	}
	h2645.TrailingBits(c)
}

// codeModels codes the parameters for the models of a decoder.
//
// Parameters:
//   - c: the coder.
func (h *RawVPS) codeModels(c *cbs.Coder) {
	firstSet := 1
	if h.BaseLayerInternalFlag {
		firstSet = 0
	}
	for i := range sized(c, &h.HRDParameters, h.NumHRDParameters) {
		hrd := &h.HRDParameters[i]
		c.UE("hrd_layer_set_idx", &hrd.LayerSetIdx, firstSet, h.NumLayerSetsMinus1, i)
		c.FlagIf(i > 0, "cprms_present_flag", &hrd.CprmsPresentFlag, true, i)
		hrd.RawHRD.code(c, hrd.CprmsPresentFlag, h.MaxSubLayersMinus1)
	}
}

// RawVUI contains the usability information of a sequence.
type RawVUI struct {
	h2645.RawDisplay

	NeutralChromaIndicationFlag bool
	FieldSeqFlag                bool
	FrameFieldInfoPresentFlag   bool
	DefaultDisplayWindow        h2645.RawWindow

	Timing                   RawTiming
	HRDParametersPresentFlag bool
	HRDParameters            RawHRD

	BitstreamRestrictionFlag                           bool
	TilesFixedStructureFlag                            bool
	MotionVectorsOverPicBoundariesFlag                 bool
	RestrictedRefPicListsFlag                          bool
	MinSpatialSegmentationIDC                          int
	MaxBytesPerPicDenom, MaxBitsPerMinCuDenom          int
	Log2MaxMVLengthHorizontal, Log2MaxMVLengthVertical int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - last: the number of the last temporal layer.
func (h *RawVUI) code(c *cbs.Coder, last int) {
	h.RawDisplay.Code(c)
	c.Flag("neutral_chroma_indication_flag", &h.NeutralChromaIndicationFlag)
	c.Flag("field_seq_flag", &h.FieldSeqFlag)
	c.Flag("frame_field_info_present_flag", &h.FrameFieldInfoPresentFlag)

	window := &h.DefaultDisplayWindow
	c.Flag("default_display_window_flag", &window.Flag)
	if window.Flag {
		c.UE("def_disp_win_left_offset", &window.LeftOffset, 0, mostWindow)
		c.UE("def_disp_win_right_offset", &window.RightOffset, 0, mostWindow)
		c.UE("def_disp_win_top_offset", &window.TopOffset, 0, mostWindow)
		c.UE("def_disp_win_bottom_offset", &window.BottomOffset, 0, mostWindow)
	}

	h.Timing.code(c, &vuiTimingNames)
	if h.Timing.InfoPresentFlag {
		c.Flag("vui_hrd_parameters_present_flag", &h.HRDParametersPresentFlag)
		if h.HRDParametersPresentFlag {
			h.HRDParameters.code(c, true, last)
		}
	}

	c.Flag("bitstream_restriction_flag", &h.BitstreamRestrictionFlag)
	if !h.BitstreamRestrictionFlag {
		h.inferRestrictions(c)
		return
	}
	c.Flag("tiles_fixed_structure_flag", &h.TilesFixedStructureFlag)
	c.Flag("motion_vectors_over_pic_boundaries_flag", &h.MotionVectorsOverPicBoundariesFlag)
	c.Flag("restricted_ref_pic_lists_flag", &h.RestrictedRefPicListsFlag)
	c.UE("min_spatial_segmentation_idc", &h.MinSpatialSegmentationIDC, 0, 4095)
	c.UE("max_bytes_per_pic_denom", &h.MaxBytesPerPicDenom, 0, 16)
	c.UE("max_bits_per_min_cu_denom", &h.MaxBitsPerMinCuDenom, 0, 16)
	c.UE("log2_max_mv_length_horizontal", &h.Log2MaxMVLengthHorizontal, 0, 16)
	c.UE("log2_max_mv_length_vertical", &h.Log2MaxMVLengthVertical, 0, 16)
}

// infer gives the elements the values for a sequence without usability information.
//
// Parameters:
//   - c: the coder.
func (h *RawVUI) infer(c *cbs.Coder) {
	h.RawDisplay.Infer(c)
	h.inferRestrictions(c)
}

// inferRestrictions gives the restrictions of the stream their usual values.
//
// Parameters:
//   - c: the coder.
func (h *RawVUI) inferRestrictions(c *cbs.Coder) {
	c.Infer("tiles_fixed_structure_flag", &h.TilesFixedStructureFlag, false)
	c.Infer("motion_vectors_over_pic_boundaries_flag", &h.MotionVectorsOverPicBoundariesFlag, true)
	c.Infer("min_spatial_segmentation_idc", &h.MinSpatialSegmentationIDC, 0)
	c.Infer("max_bytes_per_pic_denom", &h.MaxBytesPerPicDenom, 2)
	c.Infer("max_bits_per_min_cu_denom", &h.MaxBitsPerMinCuDenom, 1)
	c.Infer("log2_max_mv_length_horizontal", &h.Log2MaxMVLengthHorizontal, 15)
	c.Infer("log2_max_mv_length_vertical", &h.Log2MaxMVLengthVertical, 15)
}

// RawScalingList contains the matrices for the quantizers. The index is the size of a block and the number of the matrix.
type RawScalingList struct {
	PredModeFlag      [4][6]bool
	PredMatrixIDDelta [4][6]int
	DcCoefMinus8      [2][6]int // Only the two largest sizes have it.
	DeltaCoeff        [4][6][64]int8
}

// code codes the matrices.
//
// Parameters:
//   - c: the coder.
func (h *RawScalingList) code(c *cbs.Coder) {
	for size := range h.PredModeFlag {
		step := 1
		if size == 3 {
			step = 3 // The largest size has only two matrices.
		}
		for matrix := 0; matrix < 6; matrix += step {
			c.Flag("scaling_list_pred_mode_flag", &h.PredModeFlag[size][matrix], size, matrix)
			if !h.PredModeFlag[size][matrix] {
				c.UE("scaling_list_pred_matrix_id_delta", &h.PredMatrixIDDelta[size][matrix], 0, matrix/step, size, matrix)
				continue
			}
			if size > 1 {
				c.SE("scaling_list_dc_coef_minus8", &h.DcCoefMinus8[size-2][matrix], -7, 247, size-2, matrix)
			}
			for i := range min(64, 16<<uint(2*size)) {
				value := int(h.DeltaCoeff[size][matrix][i])
				c.SE("scaling_list_delta_coeff", &value, math.MinInt8, math.MaxInt8, size, matrix, i)
				h.DeltaCoeff[size][matrix][i] = int8(value)
			}
		}
	}
}

// RawSPS contains a sequence parameter set.
type RawSPS struct {
	RawNALUnitHeader

	VideoParameterSetID     int
	MaxSubLayersMinus1      int
	ExtOrMaxSubLayersMinus1 int
	TemporalIDNestingFlag   bool
	ProfileTierLevel        RawProfileTierLevel
	SeqParameterSetID       int

	// These elements select the format of the other layers.
	UpdateRepFormatFlag bool
	RepFormatIdx        int

	ChromaFormatIDC                               int
	SeparateColourPlaneFlag                       bool
	PicWidthInLumaSamples, PicHeightInLumaSamples int
	ConformanceWindow                             h2645.RawWindow
	BitDepthLumaMinus8, BitDepthChromaMinus8      int

	Log2MaxPicOrderCntLsbMinus4 int
	Ordering                    RawOrdering

	Log2MinLumaCodingBlockSizeMinus3     int
	Log2DiffMaxMinLumaCodingBlockSize    int
	Log2MinLumaTransformBlockSizeMinus2  int
	Log2DiffMaxMinLumaTransformBlockSize int
	MaxTransformHierarchyDepthInter      int
	MaxTransformHierarchyDepthIntra      int

	ScalingListEnabledFlag     bool
	InferScalingListFlag       bool
	ScalingListRefLayerID      int
	ScalingListDataPresentFlag bool
	ScalingList                RawScalingList

	AmpEnabledFlag                  bool
	SampleAdaptiveOffsetEnabledFlag bool

	PCMEnabledFlag                       bool
	PCMSampleBitDepthLumaMinus1          int
	PCMSampleBitDepthChromaMinus1        int
	Log2MinPCMLumaCodingBlockSizeMinus3  int
	Log2DiffMaxMinPCMLumaCodingBlockSize int
	PCMLoopFilterDisabledFlag            bool

	NumShortTermRefPicSets     int
	ShortTermRefPicSets        []RawRefPicSet
	LongTermRefPicsPresentFlag bool
	NumLongTermRefPics         int
	LongTermRefPics            [mostLongTerms]RawLongTermRefPic

	TemporalMVPEnabledFlag          bool
	StrongIntraSmoothingEnabledFlag bool

	VUIParametersPresentFlag bool
	VUI                      RawVUI

	ExtensionPresentFlag    bool
	RangeExtensionFlag      bool
	MultilayerExtensionFlag bool
	ThreeDExtensionFlag     bool
	SCCExtensionFlag        bool
	Extension4bits          int
	ExtensionData           h2645.ExtensionData

	RangeExtension                RawSPSRangeExtension
	InterViewMVVertConstraintFlag bool // This is the extension for some layers.
	SCCExtension                  RawSPSSCCExtension
}

// RawLongTermRefPic identifies a picture that the decoder keeps for a long time.
type RawLongTermRefPic struct {
	POCLsb            int
	UsedByCurrPicFlag bool
}

// blocks returns the size of a picture in coding tree blocks.
func (h *RawSPS) blocks() (width, height int) {
	size := uint(h.log2BlockSize())
	round := 1<<size - 1
	return (h.PicWidthInLumaSamples + round) >> size, (h.PicHeightInLumaSamples + round) >> size
}

// log2BlockSize returns the logarithm of the size of a coding tree block.
func (h *RawSPS) log2BlockSize() int {
	return h.Log2MinLumaCodingBlockSizeMinus3 + 3 + h.Log2DiffMaxMinLumaCodingBlockSize
}

// hasChroma tells if a slice contains the colors.
func (h *RawSPS) hasChroma() bool { return !h.SeparateColourPlaneFlag && h.ChromaFormatIDC != 0 }

// grainFormat returns the format of the pictures.
func (h *RawSPS) grainFormat() h2645.GrainFormat {
	return h2645.GrainFormat{
		BitDepthLumaMinus8: h.BitDepthLumaMinus8, BitDepthChromaMinus8: h.BitDepthChromaMinus8,
		FullRangeFlag: h.VUI.VideoFullRangeFlag, ColourPrimaries: h.VUI.ColourPrimaries,
		TransferCharacteristics: h.VUI.TransferCharacteristics, MatrixCoefficients: h.VUI.MatrixCoefficients,
	}
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawSPS) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Sequence Parameter Set")
	h.RawNALUnitHeader.code(c, unitSPS)
	c.U(4, "sps_video_parameter_set_id", &h.VideoParameterSetID)
	isExtension := h.codeLayers(c, s.findVPS(c, h.VideoParameterSetID))
	c.UE("sps_seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	if isExtension {
		c.Flag("update_rep_format_flag", &h.UpdateRepFormatFlag)
		if h.UpdateRepFormatFlag {
			c.U(8, "sps_rep_format_idx", &h.RepFormatIdx)
		}
	} else {
		h.codeFormat(c)
	}
	c.UE("log2_max_pic_order_cnt_lsb_minus4", &h.Log2MaxPicOrderCntLsbMinus4, 0, 12)
	if !isExtension {
		h.Ordering.code(c, &spsOrderingNames, h.MaxSubLayersMinus1)
	}
	h.codeBlocks(c)

	c.Flag("scaling_list_enabled_flag", &h.ScalingListEnabledFlag)
	if h.ScalingListEnabledFlag {
		h.codeScaling(c, isExtension)
	} else {
		c.Infer("sps_scaling_list_data_present_flag", &h.ScalingListDataPresentFlag, false)
	}
	c.Flag("amp_enabled_flag", &h.AmpEnabledFlag)
	c.Flag("sample_adaptive_offset_enabled_flag", &h.SampleAdaptiveOffsetEnabledFlag)
	c.Flag("pcm_enabled_flag", &h.PCMEnabledFlag)
	if h.PCMEnabledFlag {
		h.codePCM(c)
	}

	c.UE("num_short_term_ref_pic_sets", &h.NumShortTermRefPicSets, 0, mostShortReferences)
	sets := sized(c, &h.ShortTermRefPicSets, h.NumShortTermRefPicSets)
	for i := range sets {
		sets[i].code(c, sets[:i], false)
	}
	c.Flag("long_term_ref_pics_present_flag", &h.LongTermRefPicsPresentFlag)
	if h.LongTermRefPicsPresentFlag {
		c.UE("num_long_term_ref_pics_sps", &h.NumLongTermRefPics, 0, mostLongTerms)
		for i := range h.NumLongTermRefPics {
			picture := &h.LongTermRefPics[i]
			c.U(h.Log2MaxPicOrderCntLsbMinus4+4, "lt_ref_pic_poc_lsb_sps", &picture.POCLsb, i)
			c.Flag("used_by_curr_pic_lt_sps_flag", &picture.UsedByCurrPicFlag, i)
		}
	}
	c.Flag("sps_temporal_mvp_enabled_flag", &h.TemporalMVPEnabledFlag)
	c.Flag("strong_intra_smoothing_enabled_flag", &h.StrongIntraSmoothingEnabledFlag)

	c.Flag("vui_parameters_present_flag", &h.VUIParametersPresentFlag)
	if h.VUIParametersPresentFlag {
		h.VUI.code(c, h.MaxSubLayersMinus1)
	} else {
		h.VUI.infer(c)
	}
	h.codeExtensions(c)
	h2645.TrailingBits(c)
}

// codeLayers codes the number of temporal layers, and their profiles. The result tells if the set is an extension of the set
// of a different layer. Then it does not have all elements.
//
// Parameters:
//   - c: the coder.
//   - vps: the video parameter set.
func (h *RawSPS) codeLayers(c *cbs.Coder, vps *RawVPS) (isExtension bool) {
	if h.NuhLayerID == 0 {
		c.Range(3, "sps_max_sub_layers_minus1", &h.MaxSubLayersMinus1, 0, vps.MaxSubLayersMinus1)
	} else {
		c.Range(3, "sps_ext_or_max_sub_layers_minus1", &h.ExtOrMaxSubLayersMinus1, 0, mostLayers)
		isExtension = h.ExtOrMaxSubLayersMinus1 == mostLayers
		last := h.ExtOrMaxSubLayersMinus1
		if isExtension {
			last = vps.MaxSubLayersMinus1
		}
		c.Infer("sps_max_sub_layers_minus1", &h.MaxSubLayersMinus1, last)
	}
	if isExtension {
		c.Infer("sps_temporal_id_nesting_flag", &h.TemporalIDNestingFlag, h.MaxSubLayersMinus1 == 0 || vps.TemporalIDNestingFlag)
		return true
	}
	c.Flag("sps_temporal_id_nesting_flag", &h.TemporalIDNestingFlag)
	if !h.TemporalIDNestingFlag && (vps.TemporalIDNestingFlag || h.MaxSubLayersMinus1 == 0) {
		c.Fail("sps_temporal_id_nesting_flag must be 1 if there is only one temporal layer, or if the video parameter set has the flag")
	}
	h.ProfileTierLevel.code(c, h.MaxSubLayersMinus1)
	return false
}

// codeFormat codes the format of the pictures.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeFormat(c *cbs.Coder) {
	c.UE("chroma_format_idc", &h.ChromaFormatIDC, 0, 3)
	c.FlagIf(h.ChromaFormatIDC == 3, "separate_colour_plane_flag", &h.SeparateColourPlaneFlag, false)
	c.UE("pic_width_in_luma_samples", &h.PicWidthInLumaSamples, 1, mostSide)
	c.UE("pic_height_in_luma_samples", &h.PicHeightInLumaSamples, 1, mostSide)

	window := &h.ConformanceWindow
	c.Flag("conformance_window_flag", &window.Flag)
	if window.Flag {
		c.UE("conf_win_left_offset", &window.LeftOffset, 0, h.PicWidthInLumaSamples)
		c.UE("conf_win_right_offset", &window.RightOffset, 0, h.PicWidthInLumaSamples)
		c.UE("conf_win_top_offset", &window.TopOffset, 0, h.PicHeightInLumaSamples)
		c.UE("conf_win_bottom_offset", &window.BottomOffset, 0, h.PicHeightInLumaSamples)
	} else {
		c.Infer("the conformance window", window, h2645.RawWindow{})
	}
	c.UE("bit_depth_luma_minus8", &h.BitDepthLumaMinus8, 0, 8)
	c.UE("bit_depth_chroma_minus8", &h.BitDepthChromaMinus8, 0, 8)
}

// codeBlocks codes the sizes of the blocks.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeBlocks(c *cbs.Coder) {
	c.UE("log2_min_luma_coding_block_size_minus3", &h.Log2MinLumaCodingBlockSizeMinus3, 0, 3)
	c.UE("log2_diff_max_min_luma_coding_block_size", &h.Log2DiffMaxMinLumaCodingBlockSize, 0, 3)
	smallest := 8 << uint(h.Log2MinLumaCodingBlockSizeMinus3)
	if (h.PicWidthInLumaSamples|h.PicHeightInLumaSamples)%smallest != 0 {
		c.Fail("the size of the picture is %dx%d, but it must be a multiple of %d", h.PicWidthInLumaSamples,
			h.PicHeightInLumaSamples, smallest)
	}
	size := h.log2BlockSize()
	c.UE("log2_min_luma_transform_block_size_minus2", &h.Log2MinLumaTransformBlockSizeMinus2, 0, h.Log2MinLumaCodingBlockSizeMinus3)
	transform := h.Log2MinLumaTransformBlockSizeMinus2 + 2
	c.UE("log2_diff_max_min_luma_transform_block_size", &h.Log2DiffMaxMinLumaTransformBlockSize, 0, min(size, 5)-transform)
	c.UE("max_transform_hierarchy_depth_inter", &h.MaxTransformHierarchyDepthInter, 0, size-transform)
	c.UE("max_transform_hierarchy_depth_intra", &h.MaxTransformHierarchyDepthIntra, 0, size-transform)
}

// codeScaling codes the elements for the matrices of the quantizers.
//
// Parameters:
//   - c: the coder.
//   - isExtension: refer to [RawSPS.codeLayers].
func (h *RawSPS) codeScaling(c *cbs.Coder, isExtension bool) {
	c.FlagIf(isExtension, "sps_infer_scaling_list_flag", &h.InferScalingListFlag, false)
	if h.InferScalingListFlag {
		c.U(6, "sps_scaling_list_ref_layer_id", &h.ScalingListRefLayerID)
		return
	}
	c.Flag("sps_scaling_list_data_present_flag", &h.ScalingListDataPresentFlag)
	if h.ScalingListDataPresentFlag {
		h.ScalingList.code(c)
	}
}

// codePCM codes the elements for the blocks without compression.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codePCM(c *cbs.Coder) {
	c.Range(4, "pcm_sample_bit_depth_luma_minus1", &h.PCMSampleBitDepthLumaMinus1, 0, h.BitDepthLumaMinus8+7)
	c.Range(4, "pcm_sample_bit_depth_chroma_minus1", &h.PCMSampleBitDepthChromaMinus1, 0, h.BitDepthChromaMinus8+7)
	smallest, largest := min(h.Log2MinLumaCodingBlockSizeMinus3, 2), min(h.log2BlockSize(), 5)-3
	c.UE("log2_min_pcm_luma_coding_block_size_minus3", &h.Log2MinPCMLumaCodingBlockSizeMinus3, smallest, largest)
	c.UE("log2_diff_max_min_pcm_luma_coding_block_size", &h.Log2DiffMaxMinPCMLumaCodingBlockSize, 0,
		largest-h.Log2MinPCMLumaCodingBlockSizeMinus3)
	c.Flag("pcm_loop_filter_disabled_flag", &h.PCMLoopFilterDisabledFlag)
}

// codeExtensions codes the extensions of the set.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeExtensions(c *cbs.Coder) {
	c.Flag("sps_extension_present_flag", &h.ExtensionPresentFlag)
	if !h.ExtensionPresentFlag {
		return
	}
	c.Flag("sps_range_extension_flag", &h.RangeExtensionFlag)
	c.Flag("sps_multilayer_extension_flag", &h.MultilayerExtensionFlag)
	c.Flag("sps_3d_extension_flag", &h.ThreeDExtensionFlag)
	c.Flag("sps_scc_extension_flag", &h.SCCExtensionFlag)
	c.U(4, "sps_extension_4bits", &h.Extension4bits)
	if h.RangeExtensionFlag {
		h.RangeExtension.code(c)
	}
	if h.MultilayerExtensionFlag {
		c.Flag("inter_view_mv_vert_constraint_flag", &h.InterViewMVVertConstraintFlag)
	}
	if h.ThreeDExtensionFlag {
		c.Fail("the port does not support the extension for depth")
	}
	if h.SCCExtensionFlag {
		h.SCCExtension.code(c, h)
	}
	if h.Extension4bits != 0 {
		h.ExtensionData.Code(c)
	}
}

// RawSPSRangeExtension contains the tools for video with a high quality.
type RawSPSRangeExtension struct {
	TransformSkipRotationEnabledFlag    bool
	TransformSkipContextEnabledFlag     bool
	ImplicitRDPCMEnabledFlag            bool
	ExplicitRDPCMEnabledFlag            bool
	ExtendedPrecisionProcessingFlag     bool
	IntraSmoothingDisabledFlag          bool
	HighPrecisionOffsetsEnabledFlag     bool
	PersistentRiceAdaptationEnabledFlag bool
	CABACBypassAlignmentEnabledFlag     bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawSPSRangeExtension) code(c *cbs.Coder) {
	c.Flag("transform_skip_rotation_enabled_flag", &h.TransformSkipRotationEnabledFlag)
	c.Flag("transform_skip_context_enabled_flag", &h.TransformSkipContextEnabledFlag)
	c.Flag("implicit_rdpcm_enabled_flag", &h.ImplicitRDPCMEnabledFlag)
	c.Flag("explicit_rdpcm_enabled_flag", &h.ExplicitRDPCMEnabledFlag)
	c.Flag("extended_precision_processing_flag", &h.ExtendedPrecisionProcessingFlag)
	c.Flag("intra_smoothing_disabled_flag", &h.IntraSmoothingDisabledFlag)
	c.Flag("high_precision_offsets_enabled_flag", &h.HighPrecisionOffsetsEnabledFlag)
	c.Flag("persistent_rice_adaptation_enabled_flag", &h.PersistentRiceAdaptationEnabledFlag)
	c.Flag("cabac_bypass_alignment_enabled_flag", &h.CABACBypassAlignmentEnabledFlag)
}

// RawPalette contains the first colors of a palette, for each component.
type RawPalette [3][]int

// code codes the colors.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the elements.
//   - count: the number of colors.
//   - components: the number of components.
//   - luma, chroma: the numbers of bits for each value.
func (h *RawPalette) code(c *cbs.Coder, name string, count, components, luma, chroma int) {
	for i := range components {
		size := chroma
		if i == 0 {
			size = luma
		}
		for j := range sized(c, &h[i], count) {
			c.U(size, name, &h[i][j], i, j)
		}
	}
}

// RawSPSSCCExtension contains the tools for video that a computer makes, such as text.
type RawSPSSCCExtension struct {
	CurrPicRefEnabledFlag                  bool
	PaletteModeEnabledFlag                 bool
	PaletteMaxSize                         int
	DeltaPaletteMaxPredictorSize           int
	PalettePredictorInitializerPresentFlag bool
	NumPalettePredictorInitializerMinus1   int
	PalettePredictorInitializers           RawPalette
	MotionVectorResolutionControlIDC       int
	IntraBoundaryFilteringDisableFlag      bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the set that contains the extension.
func (h *RawSPSSCCExtension) code(c *cbs.Coder, sps *RawSPS) {
	c.Flag("sps_curr_pic_ref_enabled_flag", &h.CurrPicRefEnabledFlag)
	c.Flag("palette_mode_enabled_flag", &h.PaletteModeEnabledFlag)
	if h.PaletteModeEnabledFlag {
		c.UE("palette_max_size", &h.PaletteMaxSize, 0, 64)
		c.UE("delta_palette_max_predictor_size", &h.DeltaPaletteMaxPredictorSize, 0, 128)
		c.Flag("sps_palette_predictor_initializer_present_flag", &h.PalettePredictorInitializerPresentFlag)
		if h.PalettePredictorInitializerPresentFlag {
			c.UE("sps_num_palette_predictor_initializer_minus1", &h.NumPalettePredictorInitializerMinus1, 0, 127)
			components := 3
			if sps.ChromaFormatIDC == 0 {
				components = 1
			}
			h.PalettePredictorInitializers.code(c, "sps_palette_predictor_initializers",
				h.NumPalettePredictorInitializerMinus1+1, components, sps.BitDepthLumaMinus8+8, sps.BitDepthChromaMinus8+8)
		}
	}
	c.Range(2, "motion_vector_resolution_control_idc", &h.MotionVectorResolutionControlIDC, 0, 2)
	c.Flag("intra_boundary_filtering_disable_flag", &h.IntraBoundaryFilteringDisableFlag)
}
