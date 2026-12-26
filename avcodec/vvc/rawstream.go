// Parameters of a VVC stream and of its layers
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
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// The types Raw… contain the elements of the syntax with the names from the specification. The function that codes the
// elements of a type reads and writes them.

const (
	mostSublayers  = 7
	mostLayerSets  = 257
	mostBuffers    = 16
	mostSide       = 25332 // The largest width and height of a picture.
	mostSlices     = 1000
	mostTiles      = 990
	mostTileCols   = 30
	mostRefs       = mostBuffers + 13 // The number of reference pictures in a list.
	mostRefLists   = 64
	mostBoundaries = 3
	mostEntries    = mostTileCols * 135 // The number of rows of blocks with a size of 32 in a picture of 8K.
)

// RawNALUnitHeader contains the header of a unit.
type RawNALUnitHeader struct {
	NuhReservedZeroBit                          bool
	NuhLayerID, NALUnitType, NuhTemporalIDPlus1 int
}

// code codes the header.
//
// Parameters:
//   - c: the coder.
//   - kind: the necessary type, or a negative number for all types.
func (h *RawNALUnitHeader) code(c *cbs.Coder, kind int) {
	c.Fixed(1, "forbidden_zero_bit", 0)
	c.Flag("nuh_reserved_zero_bit", &h.NuhReservedZeroBit)
	c.Range(6, "nuh_layer_id", &h.NuhLayerID, 0, 55)
	low, high := kind, kind
	if kind < 0 {
		low, high = 0, 31
	}
	c.Range(5, "nal_unit_type", &h.NALUnitType, low, high)
	c.Range(3, "nuh_temporal_id_plus1", &h.NuhTemporalIDPlus1, 1, 7)
}

// header returns the header. It lets the program find the header in the elements of each unit.
func (h *RawNALUnitHeader) header() *RawNALUnitHeader { return h }

// extension codes the flag and the bits for a subsequent version of the specification.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the flag.
//   - present: the flag.
//   - data: the bits.
func extension(c *cbs.Coder, name string, present *bool, data *h2645.ExtensionData) {
	c.Flag(name, present)
	if *present {
		data.Code(c)
	}
}

// constraints contains the elements that tell which tools the stream does not use. The number of an element is its index in
// [RawConstraints.Limits].
var constraints = [...]struct {
	name       string
	size, most int
}{
	// These are for the full stream, and for the format of the pictures.
	{"intra_only", 1, 1}, {"all_layers_independent", 1, 1}, {"one_au_only", 1, 1},
	{"sixteen_minus_max_bitdepth", 4, 8}, {"three_minus_max_chroma_format", 2, 3},

	// These are for the types of units.
	{"no_mixed_nalu_types_in_pic", 1, 1}, {"no_trail", 1, 1}, {"no_stsa", 1, 1}, {"no_rasl", 1, 1}, {"no_radl", 1, 1},
	{"no_idr", 1, 1}, {"no_cra", 1, 1}, {"no_gdr", 1, 1}, {"no_aps", 1, 1}, {"no_idr_rpl", 1, 1},

	// These are for the tiles, slices, subpictures and blocks.
	{"one_tile_per_pic", 1, 1}, {"pic_header_in_slice_header", 1, 1}, {"one_slice_per_pic", 1, 1},
	{"no_rectangular_slice", 1, 1}, {"one_slice_per_subpic", 1, 1}, {"no_subpic_info", 1, 1},
	{"three_minus_max_log2_ctu_size", 2, 3}, {"no_partition_constraints_override", 1, 1}, {"no_mtt", 1, 1},
	{"no_qtbtt_dual_tree_intra", 1, 1},

	// These are for the prediction in a picture.
	{"no_palette", 1, 1}, {"no_ibc", 1, 1}, {"no_isp", 1, 1}, {"no_mrl", 1, 1}, {"no_mip", 1, 1}, {"no_cclm", 1, 1},

	// These are for the prediction from other pictures.
	{"no_ref_pic_resampling", 1, 1}, {"no_res_change_in_clvs", 1, 1}, {"no_weighted_prediction", 1, 1},
	{"no_ref_wraparound", 1, 1}, {"no_temporal_mvp", 1, 1}, {"no_sbtmvp", 1, 1}, {"no_amvr", 1, 1}, {"no_bdof", 1, 1},
	{"no_smvd", 1, 1}, {"no_dmvr", 1, 1}, {"no_mmvd", 1, 1}, {"no_affine_motion", 1, 1}, {"no_prof", 1, 1},
	{"no_bcw", 1, 1}, {"no_ciip", 1, 1}, {"no_gpm", 1, 1},

	// These are for the transform and the quantization.
	{"no_luma_transform_size_64", 1, 1}, {"no_transform_skip", 1, 1}, {"no_bdpcm", 1, 1}, {"no_mts", 1, 1},
	{"no_lfnst", 1, 1}, {"no_joint_cbcr", 1, 1}, {"no_sbt", 1, 1}, {"no_act", 1, 1},
	{"no_explicit_scaling_list", 1, 1}, {"no_dep_quant", 1, 1}, {"no_sign_data_hiding", 1, 1},
	{"no_cu_qp_delta", 1, 1}, {"no_chroma_qp_offset", 1, 1},

	// These are for the filters after the decoder.
	{"no_sao", 1, 1}, {"no_alf", 1, 1}, {"no_ccalf", 1, 1}, {"no_lmcs", 1, 1}, {"no_ladf", 1, 1},
	{"no_virtual_boundaries", 1, 1},
}

// moreConstraints contains the names of the flags that the second version of the specification has. They are the first ones of
// the additional bits.
var moreConstraints = [...]string{
	"gci_all_rap_pictures_constraint_flag", "gci_no_extended_precision_processing_constraint_flag",
	"gci_no_ts_residual_coding_rice_constraint_flag", "gci_no_rrc_rice_extension_constraint_flag",
	"gci_no_persistent_rice_adaptation_constraint_flag", "gci_no_reverse_last_sig_coeff_constraint_flag",
}

func init() {
	for i := range constraints {
		suffix := "_constraint_flag"
		if constraints[i].size > 1 {
			suffix = "_constraint_idc"
		}
		constraints[i].name = "gci_" + constraints[i].name + suffix
	}
}

// RawConstraints tells which tools the stream does not use.
type RawConstraints struct {
	PresentFlag    bool
	Limits         [len(constraints)]uint8 // Refer to the variable constraints for the names.
	AdditionalBits []bool                  // The first bits have the names from the variable moreConstraints.
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawConstraints) code(c *cbs.Coder) {
	c.Flag("gci_present_flag", &h.PresentFlag)
	if h.PresentFlag {
		for i, element := range constraints {
			value := int(h.Limits[i])
			c.Range(element.size, element.name, &value, 0, element.most)
			h.Limits[i] = uint8(value)
		}
		count := len(h.AdditionalBits)
		c.U(8, "gci_num_additional_bits", &count)
		bits := cbs.Sized(c, &h.AdditionalBits, count)
		if len(bits) >= len(moreConstraints) {
			for i, name := range moreConstraints {
				c.Flag(name, &bits[i])
			}
			bits = bits[len(moreConstraints):]
		}
		for i := range bits {
			c.Flag("gci_reserved_bit", &bits[i], i)
		}
	}
	for !c.Aligned() {
		c.Fixed(1, "gci_alignment_zero_bit", 0)
	}
}

// RawProfileTierLevel contains the profile and the level of a stream and of its temporal layers.
type RawProfileTierLevel struct {
	GeneralProfileIDC        int
	GeneralTierFlag          bool
	GeneralLevelIDC          int
	FrameOnlyConstraintFlag  bool
	MultilayerEnabledFlag    bool
	Constraints              RawConstraints
	SublayerLevelPresentFlag [mostSublayers - 1]bool
	ReservedZeroBits         [7]bool
	SublayerLevelIDC         [mostSublayers - 1]int
	GeneralSubProfileIDC     []int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - hasProfile: true if there is a profile. If not, there is only a level.
//   - last: the number of the last temporal layer.
func (h *RawProfileTierLevel) code(c *cbs.Coder, hasProfile bool, last int) {
	if hasProfile {
		c.U(7, "general_profile_idc", &h.GeneralProfileIDC)
		c.Flag("general_tier_flag", &h.GeneralTierFlag)
	}
	c.U(8, "general_level_idc", &h.GeneralLevelIDC)
	c.Flag("ptl_frame_only_constraint_flag", &h.FrameOnlyConstraintFlag)
	c.Flag("ptl_multilayer_enabled_flag", &h.MultilayerEnabledFlag)
	if hasProfile {
		h.Constraints.code(c)
	}
	for i := last - 1; i >= 0; i-- {
		c.Flag("ptl_sublayer_level_present_flag", &h.SublayerLevelPresentFlag[i], i)
	}
	for i := 0; !c.Aligned(); i++ {
		c.Flag("ptl_reserved_zero_bit", &h.ReservedZeroBits[i])
	}
	for i := last - 1; i >= 0; i-- {
		if h.SublayerLevelPresentFlag[i] {
			c.U(8, "sublayer_level_idc", &h.SublayerLevelIDC[i], i)
		}
	}
	if hasProfile {
		count := len(h.GeneralSubProfileIDC)
		c.U(8, "ptl_num_sub_profiles", &count)
		for i := range cbs.Sized(c, &h.GeneralSubProfileIDC, count) {
			c.U(32, "general_sub_profile_idc", &h.GeneralSubProfileIDC[i], i)
		}
	}
}

// RawDPB contains the limits for the buffer of decoded pictures of one temporal layer.
type RawDPB struct{ MaxDecPicBufferingMinus1, MaxNumReorderPics, MaxLatencyIncreasePlus1 int }

// codeDPB codes the limits of the temporal layers.
//
// Parameters:
//   - c: the coder.
//   - layers: the limits.
//   - last: the number of the last temporal layer.
//   - all: true if there are elements for all layers. If not, there are only elements for the last layer.
func codeDPB(c *cbs.Coder, layers *[mostSublayers]RawDPB, last int, all bool) {
	first := last
	if all {
		first = 0
	}
	for i := first; i <= last; i++ {
		h := &layers[i]
		c.UE("dpb_max_dec_pic_buffering_minus1", &h.MaxDecPicBufferingMinus1, 0, mostBuffers-1, i)
		c.UE("dpb_max_num_reorder_pics", &h.MaxNumReorderPics, 0, h.MaxDecPicBufferingMinus1, i)
		c.UE("dpb_max_latency_increase_plus1", &h.MaxLatencyIncreasePlus1, 0, cbs.MaxUE, i)
	}
}

// RawTiming contains the unit of time, and the parts of the model of the buffers that all sets of layers use.
type RawTiming struct {
	NumUnitsInTick, TimeScale    int
	NALHRDParamsPresentFlag      bool
	VCLHRDParamsPresentFlag      bool
	SamePicTimingInAllOLSFlag    bool
	DUHRDParamsPresentFlag       bool
	TickDivisorMinus2            int
	BitRateScale, CPBSizeScale   int
	CPBSizeDUScale, CPBCntMinus1 int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawTiming) code(c *cbs.Coder) {
	c.U(32, "num_units_in_tick", &h.NumUnitsInTick)
	c.Range(32, "time_scale", &h.TimeScale, 1, math.MaxUint32)
	c.Flag("general_nal_hrd_params_present_flag", &h.NALHRDParamsPresentFlag)
	c.Flag("general_vcl_hrd_params_present_flag", &h.VCLHRDParamsPresentFlag)
	if !h.NALHRDParamsPresentFlag && !h.VCLHRDParamsPresentFlag {
		c.Infer("general_du_hrd_params_present_flag", &h.DUHRDParamsPresentFlag, false)
		return
	}
	c.Flag("general_same_pic_timing_in_all_ols_flag", &h.SamePicTimingInAllOLSFlag)
	c.Flag("general_du_hrd_params_present_flag", &h.DUHRDParamsPresentFlag)
	if h.DUHRDParamsPresentFlag {
		c.U(8, "tick_divisor_minus2", &h.TickDivisorMinus2)
	}
	c.U(4, "bit_rate_scale", &h.BitRateScale)
	c.U(4, "cpb_size_scale", &h.CPBSizeScale)
	if h.DUHRDParamsPresentFlag {
		c.U(4, "cpb_size_du_scale", &h.CPBSizeDUScale)
	}
	c.UE("hrd_cpb_cnt_minus1", &h.CPBCntMinus1, 0, 31)
}

// RawHRD contains the model of the buffers for one temporal layer.
type RawHRD struct {
	FixedPicRateGeneralFlag     bool
	FixedPicRateWithinCVSFlag   bool
	ElementalDurationInTcMinus1 int
	LowDelayHRDFlag             bool
	NAL, VCL                    []RawBuffer // The buffers for all units, and for the units with slices.
}

// RawBuffer contains the size of a buffer and the speed of its input.
type RawBuffer struct {
	BitRateValueMinus1, CPBSizeValueMinus1     int
	CPBSizeDUValueMinus1, BitRateDUValueMinus1 int
	CBRFlag                                    bool
}

// codeHRD codes the models for the temporal layers of a set of layers.
//
// Parameters:
//   - c: the coder.
//   - layers: the models.
//   - first, last: the numbers of the temporal layers.
//   - timing: the parts that are the same for all sets.
func codeHRD(c *cbs.Coder, layers *[mostSublayers]RawHRD, first, last int, timing *RawTiming) {
	hasBuffers := timing.NALHRDParamsPresentFlag || timing.VCLHRDParamsPresentFlag
	for i := first; i <= last; i++ {
		h := &layers[i]
		c.Flag("fixed_pic_rate_general_flag", &h.FixedPicRateGeneralFlag, i)
		c.FlagIf(!h.FixedPicRateGeneralFlag, "fixed_pic_rate_within_cvs_flag", &h.FixedPicRateWithinCVSFlag, true, i)
		if h.FixedPicRateWithinCVSFlag {
			c.UE("elemental_duration_in_tc_minus1", &h.ElementalDurationInTcMinus1, 0, 2047, i)
		}
		hasDelay := !h.FixedPicRateWithinCVSFlag && hasBuffers && timing.CPBCntMinus1 == 0
		c.FlagIf(hasDelay, "low_delay_hrd_flag", &h.LowDelayHRDFlag, false, i)
		if timing.NALHRDParamsPresentFlag {
			codeBuffers(c, &h.NAL, i, timing)
		}
		if timing.VCLHRDParamsPresentFlag {
			codeBuffers(c, &h.VCL, i, timing)
		}
	}
}

// codeBuffers codes the buffers for one temporal layer.
//
// Parameters:
//   - c: the coder.
//   - buffers: the buffers.
//   - layer: the number of the temporal layer.
//   - timing: refer to [codeHRD].
func codeBuffers(c *cbs.Coder, buffers *[]RawBuffer, layer int, timing *RawTiming) {
	for i := range cbs.Sized(c, buffers, timing.CPBCntMinus1+1) {
		h := &(*buffers)[i]
		c.UE("bit_rate_value_minus1", &h.BitRateValueMinus1, 0, cbs.MaxUE, layer, i)
		c.UE("cpb_size_value_minus1", &h.CPBSizeValueMinus1, 0, cbs.MaxUE, layer, i)
		if timing.DUHRDParamsPresentFlag {
			c.UE("cpb_size_du_value_minus1", &h.CPBSizeDUValueMinus1, 0, cbs.MaxUE, layer, i)
			c.UE("bit_rate_du_value_minus1", &h.BitRateDUValueMinus1, 0, cbs.MaxUE, layer, i)
		}
		c.Flag("cbr_flag", &h.CBRFlag, layer, i)
	}
}

// RawOPI tells which layers a decoder must decode (operating point information).
type RawOPI struct {
	RawNALUnitHeader
	OLSInfoPresentFlag, HTIDInfoPresentFlag bool
	OLSIdx, HTIDPlus1                       int
	ExtensionFlag                           bool
	ExtensionData                           h2645.ExtensionData
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawOPI) code(c *cbs.Coder) {
	c.Heading("Operating point information")
	h.RawNALUnitHeader.code(c, unitOperatingPoint)
	c.Flag("opi_ols_info_present_flag", &h.OLSInfoPresentFlag)
	c.Flag("opi_htid_info_present_flag", &h.HTIDInfoPresentFlag)
	if h.OLSInfoPresentFlag {
		c.UE("opi_ols_idx", &h.OLSIdx, 0, mostLayerSets-1)
	}
	if h.HTIDInfoPresentFlag {
		c.U(3, "opi_htid_plus1", &h.HTIDPlus1)
	}
	extension(c, "opi_extension_flag", &h.ExtensionFlag, &h.ExtensionData)
	h2645.TrailingBits(c)
}

// RawDCI tells the profiles and levels of all sequences in the stream (decoding capability information).
type RawDCI struct {
	RawNALUnitHeader
	ReservedZero4bits int
	ProfileTierLevel  []RawProfileTierLevel
	ExtensionFlag     bool
	ExtensionData     h2645.ExtensionData
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawDCI) code(c *cbs.Coder) {
	c.Heading("Decoding capability information")
	h.RawNALUnitHeader.code(c, unitDecoding)
	c.U(4, "dci_reserved_zero_4bits", &h.ReservedZero4bits)
	last := len(h.ProfileTierLevel) - 1
	c.U(4, "dci_num_ptls_minus1", &last)
	for i := range cbs.Sized(c, &h.ProfileTierLevel, last+1) {
		h.ProfileTierLevel[i].code(c, true, 0)
	}
	extension(c, "dci_extension_flag", &h.ExtensionFlag, &h.ExtensionData)
	h2645.TrailingBits(c)
}

// RawVPS is a video parameter set. It describes the layers of a stream.
type RawVPS struct {
	RawNALUnitHeader
	VideoParameterSetID        int
	MaxSublayersMinus1         int
	DefaultPTLDPBHRDMaxTidFlag bool
	AllIndependentLayersFlag   bool
	Layers                     []RawLayer
	EachLayerIsAnOLSFlag       bool
	OLSModeIDC                 int
	OLSOutputLayerFlag         [][]bool // The output layers of each set of layers after the first one.
	PTLs                       []RawLayerLevel
	OLSPTLIdx                  []int // The profile and the level for each set of layers.

	// The next elements are for the sets that have more than one layer.
	SublayerDPBParamsPresentFlag bool
	DPBParams                    []RawLayerDPB
	OLSDPB                       []RawLayerSetDPB
	TimingHRDParamsPresentFlag   bool
	Timing                       RawTiming
	SublayerCPBParamsPresentFlag bool
	OLSTiming                    []RawLayerHRD
	OLSTimingHRDIdx              []int

	ExtensionFlag bool
	ExtensionData h2645.ExtensionData
}

// RawLayer describes a layer.
type RawLayer struct {
	LayerID              int
	IndependentLayerFlag bool
	MaxTidRefPresentFlag bool

	// These are for each layer before this one.
	DirectRefLayerFlag   []bool
	MaxTidILRefPicsPlus1 []int
}

// RawLayerLevel contains the profile and the level of some sets of layers.
type RawLayerLevel struct {
	PTPresentFlag    bool
	MaxTid           int
	ProfileTierLevel RawProfileTierLevel
}

// RawLayerDPB contains the limits for the buffer of decoded pictures of some sets of layers.
type RawLayerDPB struct {
	MaxTid int
	Params [mostSublayers]RawDPB
}

// RawLayerSetDPB contains the largest format of the pictures of a set of layers.
type RawLayerSetDPB struct{ PicWidth, PicHeight, ChromaFormat, BitdepthMinus8, ParamsIdx int }

// RawLayerHRD contains the model of the buffers for some sets of layers.
type RawLayerHRD struct {
	MaxTid int
	Params [mostSublayers]RawHRD
}

// modeOutputLayers is the value of vps_ols_mode_idc for sets that list their output layers.
const modeOutputLayers = 2

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawVPS) code(c *cbs.Coder) {
	c.Heading("Video Parameter Set")
	h.RawNALUnitHeader.code(c, unitVPS)
	c.Range(4, "vps_video_parameter_set_id", &h.VideoParameterSetID, 1, 15)
	h.codeLayers(c)
	sets := h.codeLayerSets(c)
	h.codeLevels(c, sets)
	if !h.EachLayerIsAnOLSFlag {
		h.codeBuffers(c, h.countMultiLayerSets(c, sets))
	}
	extension(c, "vps_extension_flag", &h.ExtensionFlag, &h.ExtensionData)
	h2645.TrailingBits(c)
}

// codeLayers codes the description of the layers.
//
// Parameters:
//   - c: the coder.
func (h *RawVPS) codeLayers(c *cbs.Coder) {
	last := len(h.Layers) - 1
	c.U(6, "vps_max_layers_minus1", &last)
	c.Range(3, "vps_max_sublayers_minus1", &h.MaxSublayersMinus1, 0, mostSublayers-1)
	c.FlagIf(last > 0 && h.MaxSublayersMinus1 > 0, "vps_default_ptl_dpb_hrd_max_tid_flag", &h.DefaultPTLDPBHRDMaxTidFlag, true)
	c.FlagIf(last > 0, "vps_all_independent_layers_flag", &h.AllIndependentLayersFlag, true)
	for i := range cbs.Sized(c, &h.Layers, last+1) {
		l := &h.Layers[i]
		c.U(6, "vps_layer_id", &l.LayerID, i)
		if i > 0 && l.LayerID <= h.Layers[i-1].LayerID {
			c.Fail("the number %d of the layer %d must be larger than the previous one", l.LayerID, i)
		}
		c.FlagIf(i > 0 && !h.AllIndependentLayersFlag, "vps_independent_layer_flag", &l.IndependentLayerFlag, true, i)
		cbs.Sized(c, &l.DirectRefLayerFlag, i)
		cbs.Sized(c, &l.MaxTidILRefPicsPlus1, i)
		if l.IndependentLayerFlag {
			continue
		}
		c.Flag("vps_max_tid_ref_present_flag", &l.MaxTidRefPresentFlag, i)
		for j := range i {
			c.Flag("vps_direct_ref_layer_flag", &l.DirectRefLayerFlag[j], i, j)
			if l.MaxTidRefPresentFlag && l.DirectRefLayerFlag[j] {
				c.U(3, "vps_max_tid_il_ref_pics_plus1", &l.MaxTidILRefPicsPlus1[j], i, j)
			} else {
				c.Infer("vps_max_tid_il_ref_pics_plus1", &l.MaxTidILRefPicsPlus1[j], h.MaxSublayersMinus1+1)
			}
		}
	}
}

// codeLayerSets codes the sets of layers that a decoder can select. The result is the number of sets. It is 0 if the stream
// has only one layer.
//
// Parameters:
//   - c: the coder.
func (h *RawVPS) codeLayerSets(c *cbs.Coder) (sets int) {
	if len(h.Layers) == 1 {
		c.Infer("vps_each_layer_is_an_ols_flag", &h.EachLayerIsAnOLSFlag, true)
		return 0
	}
	c.FlagIf(h.AllIndependentLayersFlag, "vps_each_layer_is_an_ols_flag", &h.EachLayerIsAnOLSFlag, false)
	if h.EachLayerIsAnOLSFlag {
		return len(h.Layers)
	}
	if h.AllIndependentLayersFlag {
		c.Infer("vps_ols_mode_idc", &h.OLSModeIDC, modeOutputLayers)
	} else {
		c.Range(2, "vps_ols_mode_idc", &h.OLSModeIDC, 0, modeOutputLayers)
	}
	if h.OLSModeIDC != modeOutputLayers {
		return len(h.Layers)
	}
	more := len(h.OLSOutputLayerFlag) - 1
	c.U(8, "vps_num_output_layer_sets_minus2", &more)
	for i := range cbs.Sized(c, &h.OLSOutputLayerFlag, more+1) {
		for j := range cbs.Sized(c, &h.OLSOutputLayerFlag[i], len(h.Layers)) {
			c.Flag("vps_ols_output_layer_flag", &h.OLSOutputLayerFlag[i][j], i+1, j)
		}
	}
	return more + 2
}

// codeLevels codes the profiles and the levels.
//
// Parameters:
//   - c: the coder.
//   - sets: the number of sets of layers.
func (h *RawVPS) codeLevels(c *cbs.Coder, sets int) {
	last := len(h.PTLs) - 1
	if len(h.Layers) > 1 {
		c.Range(8, "vps_num_ptls_minus1", &last, 0, min(sets-1, math.MaxUint8))
	} else {
		if c.Reading() {
			last = 0
		}
		c.Infer("vps_num_ptls_minus1", &last, 0)
	}
	for i := range cbs.Sized(c, &h.PTLs, last+1) {
		c.FlagIf(i > 0, "vps_pt_present_flag", &h.PTLs[i].PTPresentFlag, true, i)
		h.codeMaxTid(c, "vps_ptl_max_tid", &h.PTLs[i].MaxTid, i)
	}
	for !c.Aligned() {
		c.Fixed(1, "vps_ptl_alignment_zero_bit", 0)
	}
	if !h.EachLayerIsAnOLSFlag {
		h.countMultiLayerSets(c, sets) // FFmpeg finds this error before it reads the levels.
	}
	for i := range h.PTLs {
		h.PTLs[i].ProfileTierLevel.code(c, h.PTLs[i].PTPresentFlag, h.PTLs[i].MaxTid)
	}
	for i := range cbs.Sized(c, &h.OLSPTLIdx, sets) {
		codeIndex(c, "vps_ols_ptl_idx", &h.OLSPTLIdx[i], len(h.PTLs), sets, i, func(name string, v *int, most int) {
			c.Range(8, name, v, 0, most, i)
		})
	}
}

// codeMaxTid codes the number of the last temporal layer for a part of the set.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the element.
//   - i: the index of the element.
func (h *RawVPS) codeMaxTid(c *cbs.Coder, name string, v *int, i int) {
	if h.DefaultPTLDPBHRDMaxTidFlag {
		c.Infer(name, v, h.MaxSublayersMinus1)
	} else {
		c.Range(3, name, v, 0, h.MaxSublayersMinus1, i)
	}
}

// codeIndex codes an element that selects one of some descriptions for a set of layers.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element.
//   - v: the element.
//   - choices: the number of descriptions. If there is one, or one for each set, then the data do not have the element.
//   - sets: the number of sets.
//   - i: the number of the set.
//   - code: codes the element. The parameter most is the largest value.
func codeIndex(c *cbs.Coder, name string, v *int, choices, sets, i int, code func(name string, v *int, most int)) {
	switch choices {
	case 1:
		c.Infer(name, v, 0)
	case sets:
		c.Infer(name, v, i)
	default:
		code(name, v, choices-1)
	}
}

// countMultiLayerSets returns the number of sets that have more than one layer.
//
// Parameters:
//   - c: the coder. It stops if there is no such set, or if a set has no output layer.
//   - sets: the number of sets.
func (h *RawVPS) countMultiLayerSets(c *cbs.Coder, sets int) (count int) {
	if h.OLSModeIDC != modeOutputLayers {
		return sets - 1 // Each set has one more layer than the previous one.
	}
	// The bit j of references[i] tells if the layer i needs the layer j. Refer to 7.4.3.3 in the specification.
	references := make([]uint64, len(h.Layers))
	for i, l := range h.Layers {
		for j, isDirect := range l.DirectRefLayerFlag {
			if isDirect {
				references[i] |= 1<<uint(j) | references[j]
			}
		}
	}
	for i, outputs := range h.OLSOutputLayerFlag {
		included := uint64(0)
		for j, isOutput := range outputs {
			if isOutput {
				included |= 1<<uint(j) | references[j]
			}
		}
		if included == 0 {
			c.Fail("the set of layers %d has no output layer", i+1)
		}
		if bits.OnesCount64(included) > 1 {
			count++
		}
	}
	if count == 0 {
		c.Fail("no set has more than one layer")
	}
	return count
}

// codeBuffers codes the formats of the pictures and the models of the buffers for the sets that have more than one layer.
//
// Parameters:
//   - c: the coder.
//   - sets: the number of these sets.
func (h *RawVPS) codeBuffers(c *cbs.Coder, sets int) {
	last := len(h.DPBParams) - 1
	c.UE("vps_num_dpb_params_minus1", &last, 0, sets-1)
	c.FlagIf(h.MaxSublayersMinus1 > 0, "vps_sublayer_dpb_params_present_flag", &h.SublayerDPBParamsPresentFlag, false)
	for i := range cbs.Sized(c, &h.DPBParams, last+1) {
		d := &h.DPBParams[i]
		h.codeMaxTid(c, "vps_dpb_max_tid", &d.MaxTid, i)
		codeDPB(c, &d.Params, d.MaxTid, h.SublayerDPBParamsPresentFlag)
	}
	for i := range cbs.Sized(c, &h.OLSDPB, sets) {
		d := &h.OLSDPB[i]
		c.UE("vps_ols_dpb_pic_width", &d.PicWidth, 0, math.MaxUint16, i)
		c.UE("vps_ols_dpb_pic_height", &d.PicHeight, 0, math.MaxUint16, i)
		c.U(2, "vps_ols_dpb_chroma_format", &d.ChromaFormat, i)
		c.UE("vps_ols_dpb_bitdepth_minus8", &d.BitdepthMinus8, 0, 8, i)
		codeIndex(c, "vps_ols_dpb_params_idx", &d.ParamsIdx, len(h.DPBParams), sets, i, func(name string, v *int, most int) {
			c.UE(name, v, 0, most, i)
		})
	}

	c.Flag("vps_timing_hrd_params_present_flag", &h.TimingHRDParamsPresentFlag)
	if !h.TimingHRDParamsPresentFlag {
		return
	}
	h.Timing.code(c)
	c.FlagIf(h.MaxSublayersMinus1 > 0, "vps_sublayer_cpb_params_present_flag", &h.SublayerCPBParamsPresentFlag, false)
	last = len(h.OLSTiming) - 1
	c.UE("vps_num_ols_timing_hrd_params_minus1", &last, 0, sets-1)
	for i := range cbs.Sized(c, &h.OLSTiming, last+1) {
		t := &h.OLSTiming[i]
		h.codeMaxTid(c, "vps_hrd_max_tid", &t.MaxTid, i)
		first := t.MaxTid
		if h.SublayerCPBParamsPresentFlag {
			first = 0
		}
		codeHRD(c, &t.Params, first, h.MaxSublayersMinus1, &h.Timing)
	}
	for i := range cbs.Sized(c, &h.OLSTimingHRDIdx, sets) {
		codeIndex(c, "vps_ols_timing_hrd_idx", &h.OLSTimingHRDIdx[i], len(h.OLSTiming), sets, i, func(name string, v *int, most int) {
			c.UE(name, v, 0, most, i)
		})
	}
}
