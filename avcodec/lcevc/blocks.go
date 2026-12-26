// Blocks of LCEVC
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

// Ported to Go from libavcodec/cbs_lcevc.h and cbs_lcevc_syntax_template.c in FFmpeg 9.1.

package lcevc

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
)

// RawSequenceConfig contains the profile, the level and the visible part of the pictures.
type RawSequenceConfig struct {
	ProfileIDC            int
	LevelIDC              int
	SublevelIDC           int
	ConformanceWindowFlag bool
	ReservedZeros5bit     int
	ExtendedProfileIDC    int
	ExtendedLevelIDC      int
	ReservedZeros1bit     int
	ConfWinLeftOffset     int
	ConfWinRightOffset    int
	ConfWinTopOffset      int
	ConfWinBottomOffset   int
}

func (h *RawSequenceConfig) code(c *cbs.Coder, _ *syntax, _ int) {
	const extended = 15 // The profile or the level is in more elements.
	c.Heading("Sequence Config")
	c.U(4, "profile_idc", &h.ProfileIDC)
	c.U(4, "level_idc", &h.LevelIDC)
	c.U(2, "sublevel_idc", &h.SublevelIDC)
	c.Flag("conformance_window_flag", &h.ConformanceWindowFlag)
	c.U(5, "reserved_zeros_5bit", &h.ReservedZeros5bit)
	if h.ProfileIDC == extended || h.LevelIDC == extended {
		// FFmpeg uses the names of the first elements also for these elements.
		c.U(3, "profile_idc", &h.ExtendedProfileIDC)
		c.U(4, "level_idc", &h.ExtendedLevelIDC)
		c.U(1, "reserved_zeros_1bit", &h.ReservedZeros1bit)
	}
	if h.ConformanceWindowFlag {
		codeMultiByte(c, "conf_win_left_offset", &h.ConfWinLeftOffset)
		codeMultiByte(c, "conf_win_right_offset", &h.ConfWinRightOffset)
		codeMultiByte(c, "conf_win_top_offset", &h.ConfWinTopOffset)
		codeMultiByte(c, "conf_win_bottom_offset", &h.ConfWinBottomOffset)
	}
}

// RawGlobalConfig contains the format of the pictures and the tools of the encoder.
type RawGlobalConfig struct {
	ProcessedPlanesTypeFlag                bool
	ResolutionType                         int
	TransformType                          int
	ChromaSamplingType                     int
	BaseDepthType                          int
	EnhancementDepthType                   int
	TemporalStepWidthModifierSignalledFlag bool
	PredictedResidualModeFlag              bool
	TemporalTileIntraSignallingEnabledFlag bool
	TemporalEnabledFlag                    bool
	UpsampleType                           int
	Level1FilteringSignalledFlag           bool
	ScalingModeLevel1                      int
	ScalingModeLevel2                      int
	TileDimensionsType                     int
	UserDataEnabled                        int
	Level1DepthFlag                        bool
	ChromaStepWidthFlag                    bool

	PlanesType                           int
	ReservedZeros4bit                    int
	TemporalStepWidthModifier            int
	UpsamplerCoeff                       [4]int
	Level1FilteringFirstCoefficient      int
	Level1FilteringSecondCoefficient     int
	CustomTileWidth                      int
	CustomTileHeight                     int
	ReservedZeros5bit                    int
	CompressionTypeEntropyEnabledPerTile bool
	CompressionTypeSizePerTile           int
	CustomResolutionWidth                int
	CustomResolutionHeight               int
	ChromaStepWidthMultiplier            int
}

func (h *RawGlobalConfig) code(c *cbs.Coder, s *syntax, _ int) {
	c.Heading("Global Config")
	c.Flag("processed_planes_type_flag", &h.ProcessedPlanesTypeFlag)
	c.U(6, "resolution_type", &h.ResolutionType)
	c.U(1, "transform_type", &h.TransformType)
	c.U(2, "chroma_sampling_type", &h.ChromaSamplingType)
	c.U(2, "base_depth_type", &h.BaseDepthType)
	c.U(2, "enhancement_depth_type", &h.EnhancementDepthType)
	c.Flag("temporal_step_width_modifier_signalled_flag", &h.TemporalStepWidthModifierSignalledFlag)
	c.Flag("predicted_residual_mode_flag", &h.PredictedResidualModeFlag)
	c.Flag("temporal_tile_intra_signalling_enabled_flag", &h.TemporalTileIntraSignallingEnabledFlag)
	c.Flag("temporal_enabled_flag", &h.TemporalEnabledFlag)
	c.U(3, "upsample_type", &h.UpsampleType)
	c.Flag("level1_filtering_signalled_flag", &h.Level1FilteringSignalledFlag)
	c.U(2, "scaling_mode_level1", &h.ScalingModeLevel1)
	c.U(2, "scaling_mode_level2", &h.ScalingModeLevel2)
	c.U(2, "tile_dimensions_type", &h.TileDimensionsType)
	c.U(2, "user_data_enabled", &h.UserDataEnabled)
	c.Flag("level1_depth_flag", &h.Level1DepthFlag)
	c.Flag("chroma_step_width_flag", &h.ChromaStepWidthFlag)
	h.codeCustom(c)
	s.global = h
}

// upsamplerNames contains the names of the elements of RawGlobalConfig.UpsamplerCoeff.
var upsamplerNames = [...]string{"upsampler_coeff1", "upsampler_coeff2", "upsampler_coeff3", "upsampler_coeff4"}

// codeCustom codes the elements that depend on the first elements.
//
// Parameters:
//   - c: the coder.
func (h *RawGlobalConfig) codeCustom(c *cbs.Coder) {
	const customUpsampling, customTiles, usualMultiplier = 4, 3, 64
	if h.ProcessedPlanesTypeFlag {
		c.U(4, "planes_type", &h.PlanesType)
		c.U(4, "reserved_zeros_4bit", &h.ReservedZeros4bit)
	} else {
		c.Infer("planes_type", &h.PlanesType, 0)
	}
	if h.TemporalStepWidthModifierSignalledFlag {
		c.U(8, "temporal_step_width_modifier", &h.TemporalStepWidthModifier)
	}
	if h.UpsampleType == customUpsampling {
		for i, name := range upsamplerNames {
			c.U(16, name, &h.UpsamplerCoeff[i])
		}
	}
	if h.Level1FilteringSignalledFlag {
		c.U(4, "level1_filtering_first_coefficient", &h.Level1FilteringFirstCoefficient)
		c.U(4, "level1_filtering_second_coefficient", &h.Level1FilteringSecondCoefficient)
	}
	if h.TileDimensionsType > 0 {
		if h.TileDimensionsType == customTiles {
			c.U(16, "custom_tile_width", &h.CustomTileWidth)
			c.U(16, "custom_tile_height", &h.CustomTileHeight)
		}
		c.U(5, "reserved_zeros_5bit", &h.ReservedZeros5bit)
		c.Flag("compression_type_entropy_enabled_per_tile_flag", &h.CompressionTypeEntropyEnabledPerTile)
		c.U(2, "compression_type_size_per_tile", &h.CompressionTypeSizePerTile)
	}
	if h.ResolutionType == customSize {
		c.U(16, "custom_resolution_width", &h.CustomResolutionWidth)
		c.U(16, "custom_resolution_height", &h.CustomResolutionHeight)
	}
	if h.ChromaStepWidthFlag {
		c.U(8, "chroma_step_width_multiplier", &h.ChromaStepWidthMultiplier)
	} else {
		c.Infer("chroma_step_width_multiplier", &h.ChromaStepWidthMultiplier, usualMultiplier)
	}
}

const mostLayers = 16

// layers returns the number of coefficients in a transform block.
func (h *RawGlobalConfig) layers() int {
	if h.TransformType != 0 {
		return mostLayers
	}
	return 4
}

// RawPictureConfig contains the parameters of a picture.
type RawPictureConfig struct {
	NoEnhancementBitFlag          bool
	QuantMatrixMode               int
	DequantOffsetSignalledFlag    bool
	PictureTypeBitFlag            bool
	TemporalRefreshBitFlag        bool
	StepWidthSublayer1EnabledFlag bool
	StepWidthSublayer2            int
	DitheringControlFlag          bool
	ReservedZeros4bit             int
	TemporalSignallingPresentFlag bool
	FieldTypeBitFlag              bool
	ReservedZeros7bit             int
	StepWidthSublayer1            int
	Level1FilteringEnabledFlag    bool
	QMCoefficient0                [mostLayers]int
	QMCoefficient1                [mostLayers]int
	DequantOffsetModeFlag         bool
	DequantOffset                 int
	DitheringType                 int
	ReservedZero                  int
	DitheringStrength             int
	ReservedZeros5bit             int
}

func (h *RawPictureConfig) code(c *cbs.Coder, s *syntax, unit int) {
	c.Heading("Picture Config")
	if s.global == nil {
		c.Fail("the picture has no global configuration")
	}
	c.Flag("no_enhancement_bit_flag", &h.NoEnhancementBitFlag)
	if !h.NoEnhancementBitFlag {
		c.U(3, "quant_matrix_mode", &h.QuantMatrixMode)
		c.Flag("dequant_offset_signalled_flag", &h.DequantOffsetSignalledFlag)
		c.Flag("picture_type_bit_flag", &h.PictureTypeBitFlag)
		c.Flag("temporal_refresh_bit_flag", &h.TemporalRefreshBitFlag)
		c.Flag("step_width_sublayer1_enabled_flag", &h.StepWidthSublayer1EnabledFlag)
		c.U(15, "step_width_sublayer2", &h.StepWidthSublayer2)
		c.Flag("dithering_control_flag", &h.DitheringControlFlag)
		c.Infer("temporal_signalling_present_flag", &h.TemporalSignallingPresentFlag,
			s.global.TemporalEnabledFlag && !h.TemporalRefreshBitFlag)
	} else {
		c.U(4, "reserved_zeros_4bit", &h.ReservedZeros4bit)
		c.Flag("picture_type_bit_flag", &h.PictureTypeBitFlag)
		c.Flag("temporal_refresh_bit_flag", &h.TemporalRefreshBitFlag)
		c.Infer("dithering_control_flag", &h.DitheringControlFlag, unit != nal.LCEVCKeySlice && s.hasDithering)
		c.Flag("temporal_signalling_present_flag", &h.TemporalSignallingPresentFlag)
	}
	s.hasDithering = h.DitheringControlFlag
	h.codeQuantizer(c, s.global.layers())
	s.picture = h
}

// codeQuantizer codes the elements that depend on the first elements.
//
// Parameters:
//   - c: the coder.
//   - layers: the number of coefficients in a transform block.
func (h *RawPictureConfig) codeQuantizer(c *cbs.Coder, layers int) {
	if h.PictureTypeBitFlag {
		c.Flag("field_type_bit_flag", &h.FieldTypeBitFlag)
		c.U(7, "reserved_zeros_7bit", &h.ReservedZeros7bit)
	}
	if h.StepWidthSublayer1EnabledFlag {
		c.U(15, "step_width_sublayer1", &h.StepWidthSublayer1)
		c.Flag("level1_filtering_enabled_flag", &h.Level1FilteringEnabledFlag)
	}
	if mode := h.QuantMatrixMode; mode == 2 || mode == 3 || mode == 5 {
		for i := range layers {
			c.U(8, "qm_coefficient_0", &h.QMCoefficient0[i], i)
		}
	}
	if mode := h.QuantMatrixMode; mode == 4 || mode == 5 {
		for i := range layers {
			c.U(8, "qm_coefficient_1", &h.QMCoefficient1[i], i)
		}
	}
	if h.DequantOffsetSignalledFlag {
		c.Flag("dequant_offset_mode_flag", &h.DequantOffsetModeFlag)
		c.U(7, "dequant_offset", &h.DequantOffset)
	}
	if h.DitheringControlFlag {
		c.U(2, "dithering_type", &h.DitheringType)
		c.U(1, "reserverd_zero", &h.ReservedZero) // FFmpeg has this name with the error.
		if h.DitheringType != 0 {
			c.U(5, "dithering_strength", &h.DitheringStrength)
		} else {
			c.U(5, "reserved_zeros_5bit", &h.ReservedZeros5bit)
		}
	}
}

const mostPlanes = 3

// Surface tells how a part of the data is compressed.
type Surface struct{ EntropyEnabledFlag, RLEOnlyFlag bool }

// RawEncodedData contains the compressed data of a picture.
type RawEncodedData struct {
	Surfaces         [mostPlanes][2][mostLayers]Surface // The second number is the level minus 1.
	TemporalSurfaces [mostPlanes]Surface
	Data             []byte
}

func (h *RawEncodedData) code(c *cbs.Coder, s *syntax, _ int) {
	c.Heading("Encoded Data")
	if s.global == nil || s.picture == nil {
		c.Fail("the data have no configuration")
	}
	planes := 1
	if s.global.PlanesType != 0 {
		planes = mostPlanes
	}
	for i := range planes {
		if !s.picture.NoEnhancementBitFlag {
			for j := range h.Surfaces[i] {
				for k := range s.global.layers() {
					c.Flag("surfaces_entropy_enabled_flag", &h.Surfaces[i][j][k].EntropyEnabledFlag, i, j+1, k)
					c.Flag("surfaces_rle_only_flag", &h.Surfaces[i][j][k].RLEOnlyFlag, i, j+1, k)
				}
			}
		}
		if s.picture.TemporalSignallingPresentFlag {
			c.Flag("temporal_surfaces_entropy_enabled_flag", &h.TemporalSurfaces[i].EntropyEnabledFlag, i)
			c.Flag("temporal_surfaces_rle_only_flag", &h.TemporalSurfaces[i].RLEOnlyFlag, i)
		}
	}
	for !c.Aligned() {
		c.Fixed(1, "alignment_bit_equal_to_zero", 0)
	}
	if hasData := true; !h2645.MoreData(c, &hasData) {
		c.Fail("the block has no data")
	}
	c.Raw("data", &h.Data, c.Left()/8)
}

// These are the types of additional information.
const (
	InfoMessage = 0 // Supplemental enhancement information (SEI).
	InfoDisplay = 1 // Video usability information (VUI).
)

// RawAdditionalInfo contains data that a decoder does not need. The type tells which of the other fields has a meaning.
type RawAdditionalInfo struct {
	Type    int
	Message RawMessage
	Display RawDisplay
	Data    []byte // The bytes of an unknown type.
}

func (h *RawAdditionalInfo) code(c *cbs.Coder, _ *syntax, _ int) {
	c.Heading("Additional Info")
	c.U(8, "additional_info_type", &h.Type)
	switch h.Type {
	case InfoMessage:
		h.Message.code(c)
	case InfoDisplay:
		h.Display.code(c)
	default:
		codeRest(c, "additional_info_byte", &h.Data)
	}
}

// RawMessage is a message. LCEVC has different numbers for the types that it has in common with H.264.
type RawMessage struct {
	Type    int
	Message h2645.Message
	Data    []byte // The bytes of an unknown type.
}

// messageTypes contains the types of H.264 for those of LCEVC.
var messageTypes = map[int]int{
	1: h2645.MessageMasteringDisplay, 2: h2645.MessageLightLevel,
	4: h2645.MessageUserDataRegistered, 5: h2645.MessageUserDataUnregistered,
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawMessage) code(c *cbs.Coder) {
	c.U(8, "payload_type", &h.Type)
	kind, known := messageTypes[h.Type]
	if !known {
		codeRest(c, "reserved_sei_message_payload_byte", &h.Data)
		return
	}
	h.Message.Type = kind
	h.Message.CodeContents(c, nil)
}

// RawDisplay describes how a player shows the pictures.
type RawDisplay struct {
	AspectRatioInfoPresentFlag     bool
	AspectRatioIDC                 int
	SARWidth, SARHeight            int
	OverscanInfoPresentFlag        bool
	OverscanAppropriateFlag        bool
	VideoSignalTypePresentFlag     bool
	VideoFormat                    int
	VideoFullRangeFlag             bool
	ColourDescriptionPresentFlag   bool
	ColourPrimaries                int
	TransferCharacteristics        int
	MatrixCoefficients             int
	ChromaLocInfoPresentFlag       bool
	ChromaSampleLocTypeTopField    int
	ChromaSampleLocTypeBottomField int
}

const (
	unknownColor     = 2 // The code for primaries, transfer characteristics and matrix coefficients that are not known.
	unknownFormat    = 5
	mostVideoFormat  = 5
	mostChromaSample = 5
)

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplay) code(c *cbs.Coder) {
	const customAspect = 255
	c.Heading("VUI Parameters")
	c.Flag("aspect_ratio_info_present_flag", &h.AspectRatioInfoPresentFlag)
	if h.AspectRatioInfoPresentFlag {
		c.U(8, "aspect_ratio_idc", &h.AspectRatioIDC)
		if h.AspectRatioIDC == customAspect {
			c.U(16, "sar_width", &h.SARWidth)
			c.U(16, "sar_height", &h.SARHeight)
		}
	}
	c.Flag("overscan_info_present_flag", &h.OverscanInfoPresentFlag)
	c.FlagIf(h.OverscanInfoPresentFlag, "overscan_appropriate_flag", &h.OverscanAppropriateFlag, false)

	c.Flag("video_signal_type_present_flag", &h.VideoSignalTypePresentFlag)
	if h.VideoSignalTypePresentFlag {
		c.Range(3, "video_format", &h.VideoFormat, 0, mostVideoFormat)
	} else {
		c.Infer("video_format", &h.VideoFormat, unknownFormat)
	}
	c.FlagIf(h.VideoSignalTypePresentFlag, "video_full_range_flag", &h.VideoFullRangeFlag, false)
	c.FlagIf(h.VideoSignalTypePresentFlag, "colour_description_present_flag", &h.ColourDescriptionPresentFlag, false)
	color := func(name string, v *int) {
		if h.ColourDescriptionPresentFlag {
			c.U(8, name, v)
		} else {
			c.Infer(name, v, unknownColor)
		}
	}
	color("colour_primaries", &h.ColourPrimaries)
	color("transfer_characteristics", &h.TransferCharacteristics)
	color("matrix_coefficients", &h.MatrixCoefficients)

	c.Flag("chroma_loc_info_present_flag", &h.ChromaLocInfoPresentFlag)
	if h.ChromaLocInfoPresentFlag {
		c.UE("chroma_sample_loc_type_top_field", &h.ChromaSampleLocTypeTopField, 0, mostChromaSample)
		c.UE("chroma_sample_loc_type_bottom_field", &h.ChromaSampleLocTypeBottomField, 0, mostChromaSample)
	}
}
