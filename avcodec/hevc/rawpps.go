// Syntax of the picture parameter sets of HEVC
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

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// mostDefaultReferences is the largest value of the elements for the number of reference pictures.
const mostDefaultReferences = 14

// RawPPS contains a picture parameter set.
type RawPPS struct {
	RawNALUnitHeader

	PicParameterSetID, SeqParameterSetID int

	DependentSliceSegmentsEnabledFlag bool
	OutputFlagPresentFlag             bool
	NumExtraSliceHeaderBits           int
	SignDataHidingEnabledFlag         bool
	CABACInitPresentFlag              bool

	NumRefIdxDefaultActiveMinus1 [2]int
	InitQPMinus26                int
	ConstrainedIntraPredFlag     bool
	TransformSkipEnabledFlag     bool
	CuQPDeltaEnabledFlag         bool
	DiffCuQPDeltaDepth           int

	CbQPOffset, CrQPOffset               int
	SliceChromaQPOffsetsPresentFlag      bool
	WeightedPredFlag, WeightedBipredFlag bool

	TransquantBypassEnabledFlag  bool
	TilesEnabledFlag             bool
	EntropyCodingSyncEnabledFlag bool
	Tiles                        RawTiles

	LoopFilterAcrossSlicesEnabledFlag   bool
	DeblockingFilterControlPresentFlag  bool
	DeblockingFilterOverrideEnabledFlag bool
	Deblocking                          RawDeblocking

	ScalingListDataPresentFlag             bool
	ScalingList                            RawScalingList
	ListsModificationPresentFlag           bool
	Log2ParallelMergeLevelMinus2           int
	SliceSegmentHeaderExtensionPresentFlag bool

	ExtensionPresentFlag    bool
	RangeExtensionFlag      bool
	MultilayerExtensionFlag bool
	ThreeDExtensionFlag     bool
	SCCExtensionFlag        bool
	Extension4bits          int
	ExtensionData           h2645.ExtensionData

	RangeExtension      RawPPSRangeExtension
	MultilayerExtension RawPPSMultilayerExtension
	SCCExtension        RawPPSSCCExtension
}

// RawTiles contains the positions of the tiles. The program can decode each tile independently.
type RawTiles struct {
	NumColumnsMinus1, NumRowsMinus1 int
	UniformSpacingFlag              bool
	ColumnWidthMinus1               [mostTileCols]int
	RowHeightMinus1                 [mostTileRows]int
	LoopFilterAcrossTilesFlag       bool
}

// RawDeblocking contains the parameters of the deblocking filter.
type RawDeblocking struct {
	DisabledFlag                 bool
	BetaOffsetDiv2, TcOffsetDiv2 int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - disabled, beta, tc: the names of the elements.
//   - usual: the usual offsets.
func (h *RawDeblocking) code(c *cbs.Coder, disabled, beta, tc string, usual RawDeblocking) {
	c.Flag(disabled, &h.DisabledFlag)
	if h.DisabledFlag {
		c.Infer(beta, &h.BetaOffsetDiv2, usual.BetaOffsetDiv2)
		c.Infer(tc, &h.TcOffsetDiv2, usual.TcOffsetDiv2)
		return
	}
	c.SE(beta, &h.BetaOffsetDiv2, -6, 6)
	c.SE(tc, &h.TcOffsetDiv2, -6, 6)
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawPPS) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Picture Parameter Set")
	h.RawNALUnitHeader.code(c, unitPPS)
	c.UE("pps_pic_parameter_set_id", &h.PicParameterSetID, 0, mostPPS-1)
	c.UE("pps_seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	sps := s.findSPS(c, h.SeqParameterSetID)
	c.Flag("dependent_slice_segments_enabled_flag", &h.DependentSliceSegmentsEnabledFlag)
	c.Flag("output_flag_present_flag", &h.OutputFlagPresentFlag)
	c.U(3, "num_extra_slice_header_bits", &h.NumExtraSliceHeaderBits)
	c.Flag("sign_data_hiding_enabled_flag", &h.SignDataHidingEnabledFlag)
	c.Flag("cabac_init_present_flag", &h.CABACInitPresentFlag)
	c.UE("num_ref_idx_l0_default_active_minus1", &h.NumRefIdxDefaultActiveMinus1[0], 0, mostDefaultReferences)
	c.UE("num_ref_idx_l1_default_active_minus1", &h.NumRefIdxDefaultActiveMinus1[1], 0, mostDefaultReferences)
	h.codeQuantizer(c, sps)

	c.Flag("weighted_pred_flag", &h.WeightedPredFlag)
	c.Flag("weighted_bipred_flag", &h.WeightedBipredFlag)
	c.Flag("transquant_bypass_enabled_flag", &h.TransquantBypassEnabledFlag)
	c.Flag("tiles_enabled_flag", &h.TilesEnabledFlag)
	c.Flag("entropy_coding_sync_enabled_flag", &h.EntropyCodingSyncEnabledFlag)
	if h.TilesEnabledFlag {
		h.Tiles.code(c, sps)
	} else {
		c.Infer("num_tile_columns_minus1", &h.Tiles.NumColumnsMinus1, 0)
		c.Infer("num_tile_rows_minus1", &h.Tiles.NumRowsMinus1, 0)
	}

	c.Flag("pps_loop_filter_across_slices_enabled_flag", &h.LoopFilterAcrossSlicesEnabledFlag)
	c.Flag("deblocking_filter_control_present_flag", &h.DeblockingFilterControlPresentFlag)
	if h.DeblockingFilterControlPresentFlag {
		c.Flag("deblocking_filter_override_enabled_flag", &h.DeblockingFilterOverrideEnabledFlag)
		h.Deblocking.code(c, "pps_deblocking_filter_disabled_flag", "pps_beta_offset_div2", "pps_tc_offset_div2", RawDeblocking{})
	} else {
		c.Infer("deblocking_filter_override_enabled_flag", &h.DeblockingFilterOverrideEnabledFlag, false)
		c.Infer("the parameters of the deblocking filter", &h.Deblocking, RawDeblocking{})
	}
	c.Flag("pps_scaling_list_data_present_flag", &h.ScalingListDataPresentFlag)
	if h.ScalingListDataPresentFlag {
		h.ScalingList.code(c)
	}
	c.Flag("lists_modification_present_flag", &h.ListsModificationPresentFlag)
	c.UE("log2_parallel_merge_level_minus2", &h.Log2ParallelMergeLevelMinus2, 0, sps.log2BlockSize()-2)
	c.Flag("slice_segment_header_extension_present_flag", &h.SliceSegmentHeaderExtensionPresentFlag)
	h.codeExtensions(c, s)
	h2645.TrailingBits(c)
}

// codeQuantizer codes the elements for the quantizer.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence parameter set.
func (h *RawPPS) codeQuantizer(c *cbs.Coder, sps *RawSPS) {
	c.SE("init_qp_minus26", &h.InitQPMinus26, -26-6*sps.BitDepthLumaMinus8, 25)
	c.Flag("constrained_intra_pred_flag", &h.ConstrainedIntraPredFlag)
	c.Flag("transform_skip_enabled_flag", &h.TransformSkipEnabledFlag)
	c.Flag("cu_qp_delta_enabled_flag", &h.CuQPDeltaEnabledFlag)
	if h.CuQPDeltaEnabledFlag {
		c.UE("diff_cu_qp_delta_depth", &h.DiffCuQPDeltaDepth, 0, sps.Log2DiffMaxMinLumaCodingBlockSize)
	} else {
		c.Infer("diff_cu_qp_delta_depth", &h.DiffCuQPDeltaDepth, 0)
	}
	c.SE("pps_cb_qp_offset", &h.CbQPOffset, -12, 12)
	c.SE("pps_cr_qp_offset", &h.CrQPOffset, -12, 12)
	c.Flag("pps_slice_chroma_qp_offsets_present_flag", &h.SliceChromaQPOffsetsPresentFlag)
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence parameter set.
func (h *RawTiles) code(c *cbs.Coder, sps *RawSPS) {
	c.UE("num_tile_columns_minus1", &h.NumColumnsMinus1, 0, mostTileCols)
	c.UE("num_tile_rows_minus1", &h.NumRowsMinus1, 0, mostTileRows)
	c.Flag("uniform_spacing_flag", &h.UniformSpacingFlag)
	if !h.UniformSpacingFlag {
		for i := range h.NumColumnsMinus1 {
			c.UE("column_width_minus1", &h.ColumnWidthMinus1[i], 0, sps.PicWidthInLumaSamples, i)
		}
		for i := range h.NumRowsMinus1 {
			c.UE("row_height_minus1", &h.RowHeightMinus1[i], 0, sps.PicHeightInLumaSamples, i)
		}
	}
	c.Flag("loop_filter_across_tiles_enabled_flag", &h.LoopFilterAcrossTilesFlag)
}

// codeExtensions codes the extensions of the set.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawPPS) codeExtensions(c *cbs.Coder, s *rawSets) {
	c.Flag("pps_extension_present_flag", &h.ExtensionPresentFlag)
	if !h.ExtensionPresentFlag {
		return
	}
	c.Flag("pps_range_extension_flag", &h.RangeExtensionFlag)
	c.Flag("pps_multilayer_extension_flag", &h.MultilayerExtensionFlag)
	c.Flag("pps_3d_extension_flag", &h.ThreeDExtensionFlag)
	c.Flag("pps_scc_extension_flag", &h.SCCExtensionFlag)
	c.U(4, "pps_extension_4bits", &h.Extension4bits)
	if s.forDecoder && s.activeSPS.ProfileTierLevel.ProfileIDC < profileRangeExtensions {
		// Old streams have other data here.
		h.RangeExtensionFlag, h.MultilayerExtensionFlag, h.ThreeDExtensionFlag, h.SCCExtensionFlag = false, false, false, false
		h.Extension4bits = 1
	}
	if h.RangeExtensionFlag {
		h.RangeExtension.code(c, s, h.TransformSkipEnabledFlag)
	}
	if h.MultilayerExtensionFlag {
		h.MultilayerExtension.code(c, s.activeVPS)
	}
	if h.ThreeDExtensionFlag {
		c.Fail("the port does not support the extension for depth")
	}
	if h.SCCExtensionFlag {
		h.SCCExtension.code(c)
	}
	if h.Extension4bits != 0 {
		h.ExtensionData.Code(c)
	}
}

// RawPPSRangeExtension contains the tools for video with a high quality.
type RawPPSRangeExtension struct {
	Log2MaxTransformSkipBlockSizeMinus2 int
	CrossComponentPredictionEnabledFlag bool
	ChromaQPOffsetListEnabledFlag       bool
	DiffCuChromaQPOffsetDepth           int
	ChromaQPOffsetListLenMinus1         int
	CbQPOffsetList, CrQPOffsetList      [6]int
	Log2SaoOffsetScaleLuma              int
	Log2SaoOffsetScaleChroma            int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
//   - hasTransformSkip: true if some blocks can have no transform.
func (h *RawPPSRangeExtension) code(c *cbs.Coder, s *rawSets, hasTransformSkip bool) {
	sps := s.activeSPS
	if hasTransformSkip {
		most := 3
		if s.forDecoder {
			most = 31
		}
		c.UE("log2_max_transform_skip_block_size_minus2", &h.Log2MaxTransformSkipBlockSizeMinus2, 0, most)
	}
	c.Flag("cross_component_prediction_enabled_flag", &h.CrossComponentPredictionEnabledFlag)
	c.Flag("chroma_qp_offset_list_enabled_flag", &h.ChromaQPOffsetListEnabledFlag)
	if h.ChromaQPOffsetListEnabledFlag {
		c.UE("diff_cu_chroma_qp_offset_depth", &h.DiffCuChromaQPOffsetDepth, 0, sps.Log2DiffMaxMinLumaCodingBlockSize)
		c.UE("chroma_qp_offset_list_len_minus1", &h.ChromaQPOffsetListLenMinus1, 0, len(h.CbQPOffsetList)-1)
		for i := range h.ChromaQPOffsetListLenMinus1 + 1 {
			c.SE("cb_qp_offset_list", &h.CbQPOffsetList[i], -12, 12, i)
			c.SE("cr_qp_offset_list", &h.CrQPOffsetList[i], -12, 12, i)
		}
	}
	c.UE("log2_sao_offset_scale_luma", &h.Log2SaoOffsetScaleLuma, 0, max(0, sps.BitDepthLumaMinus8-2))
	c.UE("log2_sao_offset_scale_chroma", &h.Log2SaoOffsetScaleChroma, 0, max(0, sps.BitDepthChromaMinus8-2))
}

// RawPPSSCCExtension contains the tools for video that a computer makes, such as text.
type RawPPSSCCExtension struct {
	CurrPicRefEnabledFlag                      bool
	ResidualAdaptiveColourTransformEnabledFlag bool
	SliceActQPOffsetsPresentFlag               bool
	ActYQPOffsetPlus5, ActCbQPOffsetPlus5      int
	ActCrQPOffsetPlus3                         int
	PalettePredictorInitializerPresentFlag     bool
	NumPalettePredictorInitializer             int
	MonochromePaletteFlag                      bool
	LumaBitDepthEntryMinus8                    int
	ChromaBitDepthEntryMinus8                  int
	PalettePredictorInitializers               RawPalette
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawPPSSCCExtension) code(c *cbs.Coder) {
	c.Flag("pps_curr_pic_ref_enabled_flag", &h.CurrPicRefEnabledFlag)
	c.Flag("residual_adaptive_colour_transform_enabled_flag", &h.ResidualAdaptiveColourTransformEnabledFlag)
	if h.ResidualAdaptiveColourTransformEnabledFlag {
		c.Flag("pps_slice_act_qp_offsets_present_flag", &h.SliceActQPOffsetsPresentFlag)
		c.SE("pps_act_y_qp_offset_plus5", &h.ActYQPOffsetPlus5, -7, 17)
		c.SE("pps_act_cb_qp_offset_plus5", &h.ActCbQPOffsetPlus5, -7, 17)
		c.SE("pps_act_cr_qp_offset_plus3", &h.ActCrQPOffsetPlus3, -9, 15)
	} else {
		c.Infer("pps_slice_act_qp_offsets_present_flag", &h.SliceActQPOffsetsPresentFlag, false)
		c.Infer("pps_act_y_qp_offset_plus5", &h.ActYQPOffsetPlus5, 0)
		c.Infer("pps_act_cb_qp_offset_plus5", &h.ActCbQPOffsetPlus5, 0)
		c.Infer("pps_act_cr_qp_offset_plus3", &h.ActCrQPOffsetPlus3, 0)
	}

	c.Flag("pps_palette_predictor_initializer_present_flag", &h.PalettePredictorInitializerPresentFlag)
	if !h.PalettePredictorInitializerPresentFlag {
		return
	}
	c.UE("pps_num_palette_predictor_initializer", &h.NumPalettePredictorInitializer, 0, 128)
	if h.NumPalettePredictorInitializer == 0 {
		return
	}
	components := 1
	c.Flag("monochrome_palette_flag", &h.MonochromePaletteFlag)
	c.UE("luma_bit_depth_entry_minus8", &h.LumaBitDepthEntryMinus8, 0, 8)
	if !h.MonochromePaletteFlag {
		components = 3
		c.UE("chroma_bit_depth_entry_minus8", &h.ChromaBitDepthEntryMinus8, 0, 8)
	}
	h.PalettePredictorInitializers.code(c, "pps_palette_predictor_initializers", h.NumPalettePredictorInitializer, components,
		h.LumaBitDepthEntryMinus8+8, h.ChromaBitDepthEntryMinus8+8)
}

// RawPPSMultilayerExtension contains the relation of the layer to other layers.
type RawPPSMultilayerExtension struct {
	POCResetInfoPresentFlag  bool
	InferScalingListFlag     bool
	ScalingListRefLayerID    int
	NumRefLocOffsets         int
	RefLocOffsets            []RawLayerOffsets
	ColourMappingEnabledFlag bool
	ColourMapping            *RawColourMapping // It is nil if ColourMappingEnabledFlag is false.
}

// RawLayerOffsets contains the position of the picture of a different layer.
type RawLayerOffsets struct {
	LayerID                                                              int
	ScaledRefLayerOffsetPresentFlag                                      bool
	ScaledRefLayer                                                       RawOffsets
	RefRegionOffsetPresentFlag                                           bool
	RefRegion                                                            RawOffsets
	ResamplePhaseSetPresentFlag                                          bool
	PhaseHorLuma, PhaseVerLuma, PhaseHorChromaPlus8, PhaseVerChromaPlus8 int
}

// RawOffsets contains the offsets of the sides of a rectangle.
type RawOffsets struct{ Left, Top, Right, Bottom int }

// code codes the offsets.
//
// Parameters:
//   - c: the coder.
//   - present: true if the unit has the offsets.
//   - names: the names of the elements.
//   - layer: the number of the layer.
func (h *RawOffsets) code(c *cbs.Coder, present bool, names *[4]string, layer int) {
	if !present {
		c.Infer("the position of the layer", h, RawOffsets{})
		return
	}
	for i, value := range [4]*int{&h.Left, &h.Top, &h.Right, &h.Bottom} {
		c.SE(names[i], value, -mostWindow, mostWindow-1, layer)
	}
}

var (
	scaledLayerNames = [4]string{
		"scaled_ref_layer_left_offset", "scaled_ref_layer_top_offset", "scaled_ref_layer_right_offset",
		"scaled_ref_layer_bottom_offset",
	}
	regionNames = [4]string{
		"ref_region_left_offset", "ref_region_top_offset", "ref_region_right_offset", "ref_region_bottom_offset",
	}
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - vps: the active video parameter set, or nil.
func (h *RawPPSMultilayerExtension) code(c *cbs.Coder, vps *RawVPS) {
	c.Flag("poc_reset_info_present_flag", &h.POCResetInfoPresentFlag)
	c.Flag("pps_infer_scaling_list_flag", &h.InferScalingListFlag)
	if h.InferScalingListFlag {
		c.U(6, "pps_scaling_list_ref_layer_id", &h.ScalingListRefLayerID)
	}
	if vps == nil {
		c.Fail("no video parameter set is active")
	}
	c.UE("num_ref_loc_offsets", &h.NumRefLocOffsets, 0, vps.MaxLayersMinus1)
	for i := range cbs.Sized(c, &h.RefLocOffsets, h.NumRefLocOffsets) {
		h.RefLocOffsets[i].code(c, i)
	}
	c.Flag("colour_mapping_enabled_flag", &h.ColourMappingEnabledFlag)
	if h.ColourMappingEnabledFlag {
		if c.Reading() {
			h.ColourMapping = new(RawColourMapping)
		}
		h.ColourMapping.code(c)
	}
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - i: the index of the layer in the list.
func (h *RawLayerOffsets) code(c *cbs.Coder, i int) {
	c.U(6, "ref_loc_offset_layer_id", &h.LayerID, i)
	c.Flag("scaled_ref_layer_offset_present_flag", &h.ScaledRefLayerOffsetPresentFlag, i)
	h.ScaledRefLayer.code(c, h.ScaledRefLayerOffsetPresentFlag, &scaledLayerNames, h.LayerID)
	c.Flag("ref_region_offset_present_flag", &h.RefRegionOffsetPresentFlag, i)
	h.RefRegion.code(c, h.RefRegionOffsetPresentFlag, &regionNames, h.LayerID)
	c.Flag("resample_phase_set_present_flag", &h.ResamplePhaseSetPresentFlag, i)
	if h.ResamplePhaseSetPresentFlag {
		c.UE("phase_hor_luma", &h.PhaseHorLuma, 0, 31, h.LayerID)
		c.UE("phase_ver_luma", &h.PhaseVerLuma, 0, 31, h.LayerID)
		c.UE("phase_hor_chroma_plus8", &h.PhaseHorChromaPlus8, 0, 63, h.LayerID)
		c.UE("phase_ver_chroma_plus8", &h.PhaseVerChromaPlus8, 0, 63, h.LayerID)
	} else {
		c.Infer("phase_hor_luma", &h.PhaseHorLuma, 0)
		c.Infer("phase_ver_luma", &h.PhaseVerLuma, 0)
		c.Infer("phase_hor_chroma_plus8", &h.PhaseHorChromaPlus8, 8)
	}
}

// RawColourMapping contains a table that converts the colors of a different layer.
type RawColourMapping struct {
	NumRefLayersMinus1                                 int
	RefLayerID                                         [62]int
	OctantDepth, YPartNumLog2                          int
	LumaBitDepthInputMinus8, ChromaBitDepthInputMinus8 int
	LumaBitDepthOutputMinus8                           int
	ChromaBitDepthOutputMinus8                         int
	ResQuantBits, DeltaFLCBitsMinus1                   int
	AdaptThresholdUDelta, AdaptThresholdVDelta         int
	SplitOctantFlag                                    bool

	// Vertices contains the corners of each part of the table. The indexes are the positions of Y, Cb and Cr, and the corner.
	Vertices [8][2][2][4]RawColourVertex
}

// RawColourVertex contains the result for one corner of a part of the table.
type RawColourVertex struct {
	CodedResFlag bool
	Coefficients [3]RawColourCoefficient
}

// RawColourCoefficient contains the difference of a coefficient from its prediction.
type RawColourCoefficient struct{ ResCoeffQ, ResCoeffR, ResCoeffS int }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawColourMapping) code(c *cbs.Coder) {
	c.UE("num_cm_ref_layers_minus1", &h.NumRefLayersMinus1, 0, len(h.RefLayerID)-1)
	for i := range h.NumRefLayersMinus1 + 1 {
		c.U(6, "cm_ref_layer_id", &h.RefLayerID[i], i)
	}
	c.Range(2, "cm_octant_depth", &h.OctantDepth, 0, 1)
	c.Range(2, "cm_y_part_num_log2", &h.YPartNumLog2, 0, 3-h.OctantDepth)
	c.UE("luma_bit_depth_cm_input_minus8", &h.LumaBitDepthInputMinus8, 0, 8)
	c.UE("chroma_bit_depth_cm_input_minus8", &h.ChromaBitDepthInputMinus8, 0, 8)
	c.UE("luma_bit_depth_cm_output_minus8", &h.LumaBitDepthOutputMinus8, 0, 8)
	c.UE("chroma_bit_depth_cm_output_minus8", &h.ChromaBitDepthOutputMinus8, 0, 8)
	c.U(2, "cm_res_quant_bits", &h.ResQuantBits)
	c.U(2, "cm_delta_flc_bits_minus1", &h.DeltaFLCBitsMinus1)
	parts := 1 << uint(h.YPartNumLog2)
	if h.OctantDepth == 0 {
		c.Infer("cm_adapt_threshold_u_delta", &h.AdaptThresholdUDelta, 0)
		c.Infer("cm_adapt_threshold_v_delta", &h.AdaptThresholdVDelta, 0)
		c.Infer("split_octant_flag", &h.SplitOctantFlag, false)
		h.codeOctant(c, 0, 0, 0, 1)
		return
	}
	c.SE("cm_adapt_threshold_u_delta", &h.AdaptThresholdUDelta, math.MinInt16, math.MaxInt16)
	c.SE("cm_adapt_threshold_v_delta", &h.AdaptThresholdVDelta, math.MinInt16, math.MaxInt16)
	c.Flag("split_octant_flag", &h.SplitOctantFlag, 0)
	if !h.SplitOctantFlag {
		h.codeOctant(c, 0, 0, 0, 2)
		return
	}
	for y := range 2 {
		for cb := range 2 {
			for cr := range 2 {
				h.codeOctant(c, y*parts, cb, cr, 1)
			}
		}
	}
}

// codeOctant codes the vertices for a range of colors.
//
// Parameters:
//   - c: the coder.
//   - y, cb, cr: the first position in the table.
//   - step: the distance between two positions of Y.
func (h *RawColourMapping) codeOctant(c *cbs.Coder, y, cb, cr, step int) {
	size := max(0, 10+h.LumaBitDepthInputMinus8-h.LumaBitDepthOutputMinus8-h.ResQuantBits-h.DeltaFLCBitsMinus1-1)
	for range 1 << uint(h.YPartNumLog2) {
		for j := range h.Vertices[y][cb][cr] {
			vertex := &h.Vertices[y][cb][cr][j]
			c.Flag("coded_res_flag", &vertex.CodedResFlag, y, cb, cr, j)
			for i := range vertex.Coefficients {
				v := &vertex.Coefficients[i]
				if !vertex.CodedResFlag {
					c.Infer("the difference of a coefficient", v, RawColourCoefficient{})
					continue
				}
				c.UE("res_coeff_q", &v.ResCoeffQ, 0, 3, y, cb, cr, j, i)
				if size > 0 {
					c.U(size, "res_coeff_r", &v.ResCoeffR, y, cb, cr, j, i)
				} else {
					c.Infer("res_coeff_r", &v.ResCoeffR, 0)
				}
				if v.ResCoeffQ|v.ResCoeffR != 0 {
					// FFmpeg shows the names of the indexes, not their values.
					c.U(1, "res_coeff_s[idx_shift_y][idx_cb][idx_cr][j][c]", &v.ResCoeffS)
				} else {
					c.Infer("res_coeff_s", &v.ResCoeffS, 0)
				}
			}
		}
		y += step
	}
}
