// Syntax of the sequence header of AV1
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

// Ported to Go from libavcodec/cbs_av1_syntax_template.c in FFmpeg 9.1.

package av1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// obuHeader codes the header of a unit.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) obuHeader(c *cbs.Coder, h *RawOBUHeader) {
	c.Heading("OBU header")

	c.Range(1, "obu_forbidden_bit", &h.ForbiddenBit, 0, 0)

	c.Range(4, "obu_type", &h.Type, 0, int(Padding))
	c.Flag("obu_extension_flag", &h.ExtensionFlag)
	c.Flag("obu_has_size_field", &h.HasSizeField)

	c.Range(1, "obu_reserved_1bit", &h.Reserved1bit, 0, 0)

	if h.ExtensionFlag {
		c.U(3, "temporal_id", &h.TemporalID)
		c.U(2, "spatial_id", &h.SpatialID)
		c.Range(3, "extension_header_reserved_3bits", &h.ExtensionHeaderReserved3bits, 0, 0)
	} else {
		c.Infer("temporal_id", &h.TemporalID, 0)
		c.Infer("spatial_id", &h.SpatialID, 0)
	}

	s.temporal = h.TemporalID
	s.spatial = h.SpatialID
}

// trailingBits codes the end of a unit: a one, and zeros until the start of a byte.
//
// Parameters:
//   - c: the coder.
//   - count: the number of bits.
func (s *syntax) trailingBits(c *cbs.Coder, count int) {
	c.Fixed(1, "trailing_one_bit", 1)
	for range count - 1 {
		c.Fixed(1, "trailing_zero_bit", 0)
	}
}

// byteAlignment codes zeros until the start of a byte.
//
// Parameters:
//   - c: the coder.
func (s *syntax) byteAlignment(c *cbs.Coder) {
	for !c.Aligned() {
		c.Fixed(1, "zero_bit", 0)
	}
}

// colorConfig codes the format of the samples and the colors.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
//   - profile: the profile.
func (s *syntax) colorConfig(c *cbs.Coder, h *RawColorConfig, profile int) {
	c.Flag("high_bitdepth", &h.HighBitdepth)

	if profile == profileProfessional && h.HighBitdepth {
		c.Flag("twelve_bit", &h.TwelveBit)
	}
	s.bitDepth = h.bitDepth()

	if profile == profileHigh {
		c.Infer("mono_chrome", &h.MonoChrome, false)
	} else {
		c.Flag("mono_chrome", &h.MonoChrome)
	}
	if s.planes = 3; h.MonoChrome {
		s.planes = 1
	}

	c.Flag("color_description_present_flag", &h.ColorDescriptionPresentFlag)
	if h.ColorDescriptionPresentFlag {
		c.U(8, "color_primaries", &h.ColorPrimaries)
		c.U(8, "transfer_characteristics", &h.TransferCharacteristics)
		c.U(8, "matrix_coefficients", &h.MatrixCoefficients)
	} else {
		c.Infer("color_primaries", &h.ColorPrimaries, unspecifiedColor)
		c.Infer("transfer_characteristics", &h.TransferCharacteristics, unspecifiedColor)
		c.Infer("matrix_coefficients", &h.MatrixCoefficients, unspecifiedColor)
	}

	if h.MonoChrome {
		c.Flag("color_range", &h.ColorRange)

		c.Infer("subsampling_x", &h.SubsamplingX, true)
		c.Infer("subsampling_y", &h.SubsamplingY, true)
		c.Infer("chroma_sample_position", &h.ChromaSamplePosition, cspUnknown)
		c.Infer("separate_uv_delta_q", &h.SeparateUVDeltaQ, false)
	} else if h.isSRGB() {
		c.Infer("color_range", &h.ColorRange, true)
		c.Infer("subsampling_x", &h.SubsamplingX, false)
		c.Infer("subsampling_y", &h.SubsamplingY, false)
		c.Flag("separate_uv_delta_q", &h.SeparateUVDeltaQ)
	} else {
		c.Flag("color_range", &h.ColorRange)

		if profile == profileMain {
			c.Infer("subsampling_x", &h.SubsamplingX, true)
			c.Infer("subsampling_y", &h.SubsamplingY, true)
		} else if profile == profileHigh {
			c.Infer("subsampling_x", &h.SubsamplingX, false)
			c.Infer("subsampling_y", &h.SubsamplingY, false)
		} else {
			if s.bitDepth == 12 {
				c.Flag("subsampling_x", &h.SubsamplingX)
				if h.SubsamplingX {
					c.Flag("subsampling_y", &h.SubsamplingY)
				} else {
					c.Infer("subsampling_y", &h.SubsamplingY, false)
				}
			} else {
				c.Infer("subsampling_x", &h.SubsamplingX, true)
				c.Infer("subsampling_y", &h.SubsamplingY, false)
			}
		}
		if h.SubsamplingX && h.SubsamplingY {
			c.Range(2, "chroma_sample_position", &h.ChromaSamplePosition, cspUnknown, cspColocated)
		}

		c.Flag("separate_uv_delta_q", &h.SeparateUVDeltaQ)
	}
}

// timingInfo codes the unit of time.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) timingInfo(c *cbs.Coder, h *RawTimingInfo) {
	c.Range(32, "num_units_in_display_tick", &h.NumUnitsInDisplayTick, 1, 1<<32-1)
	c.Range(32, "time_scale", &h.TimeScale, 1, 1<<32-1)

	c.Flag("equal_picture_interval", &h.EqualPictureInterval)
	if h.EqualPictureInterval {
		uvlc(c, "num_ticks_per_picture_minus_1", &h.NumTicksPerPictureMinus1)
	}
}

// decoderModelInfo codes the sizes of the elements about the buffer of the decoder.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) decoderModelInfo(c *cbs.Coder, h *RawDecoderModelInfo) {
	c.U(5, "buffer_delay_length_minus_1", &h.BufferDelayLengthMinus1)
	c.Range(32, "num_units_in_decoding_tick", &h.NumUnitsInDecodingTick, 1, 1<<32-1)
	c.U(5, "buffer_removal_time_length_minus_1", &h.BufferRemovalTimeLengthMinus1)
	c.U(5, "frame_presentation_time_length_minus_1", &h.FramePresentationTimeLengthMinus1)
}

// sequenceHeaderOBU codes a sequence header.
//
// Parameters:
//   - c: the coder.
//   - h: the elements.
func (s *syntax) sequenceHeaderOBU(c *cbs.Coder, h *RawSequenceHeader) {
	c.Heading("Sequence Header")
	s.hasFrameHeader = false

	c.Range(3, "seq_profile", &h.SeqProfile, profileMain, profileProfessional)
	c.Flag("still_picture", &h.StillPicture)
	c.Flag("reduced_still_picture_header", &h.ReducedStillPictureHeader)

	if h.ReducedStillPictureHeader {
		c.Infer("timing_info_present_flag", &h.TimingInfoPresentFlag, false)
		c.Infer("decoder_model_info_present_flag", &h.DecoderModelInfoPresentFlag, false)
		c.Infer("initial_display_delay_present_flag", &h.InitialDisplayDelayPresentFlag, false)
		c.Infer("operating_points_cnt_minus_1", &h.OperatingPointsCntMinus1, 0)
		c.Infer("operating_point_idc[0]", &h.OperatingPointIDC[0], 0)

		c.U(5, "seq_level_idx[0]", &h.SeqLevelIdx[0])

		c.Infer("seq_tier[0]", &h.SeqTier[0], false)
		c.Infer("decoder_model_present_for_this_op[0]", &h.DecoderModelPresentForThisOp[0], false)
		c.Infer("initial_display_delay_present_for_this_op[0]", &h.InitialDisplayDelayPresentForThisOp[0], false)
	} else {
		c.Flag("timing_info_present_flag", &h.TimingInfoPresentFlag)
		if h.TimingInfoPresentFlag {
			s.timingInfo(c, &h.TimingInfo)

			c.Flag("decoder_model_info_present_flag", &h.DecoderModelInfoPresentFlag)
			if h.DecoderModelInfoPresentFlag {
				s.decoderModelInfo(c, &h.DecoderModelInfo)
			}
		} else {
			c.Infer("decoder_model_info_present_flag", &h.DecoderModelInfoPresentFlag, false)
		}

		c.Flag("initial_display_delay_present_flag", &h.InitialDisplayDelayPresentFlag)

		c.U(5, "operating_points_cnt_minus_1", &h.OperatingPointsCntMinus1)
		for i := range h.OperatingPointsCntMinus1 + 1 {
			c.U(12, "operating_point_idc", &h.OperatingPointIDC[i], i)
			c.U(5, "seq_level_idx", &h.SeqLevelIdx[i], i)

			if h.SeqLevelIdx[i] > 7 {
				c.Flag("seq_tier", &h.SeqTier[i], i)
			} else {
				c.Infer("seq_tier", &h.SeqTier[i], false)
			}

			if h.DecoderModelInfoPresentFlag {
				c.Flag("decoder_model_present_for_this_op", &h.DecoderModelPresentForThisOp[i], i)
				if h.DecoderModelPresentForThisOp[i] {
					n := h.DecoderModelInfo.BufferDelayLengthMinus1 + 1
					c.U(n, "decoder_buffer_delay", &h.DecoderBufferDelay[i], i)
					c.U(n, "encoder_buffer_delay", &h.EncoderBufferDelay[i], i)
					c.Flag("low_delay_mode_flag", &h.LowDelayModeFlag[i], i)
				}
			} else {
				c.Infer("decoder_model_present_for_this_op", &h.DecoderModelPresentForThisOp[i], false)
			}

			if h.InitialDisplayDelayPresentFlag {
				c.Flag("initial_display_delay_present_for_this_op", &h.InitialDisplayDelayPresentForThisOp[i], i)
				if h.InitialDisplayDelayPresentForThisOp[i] {
					c.U(4, "initial_display_delay_minus_1", &h.InitialDisplayDelayMinus1[i], i)
				}
			}
		}
	}

	c.U(4, "frame_width_bits_minus_1", &h.FrameWidthBitsMinus1)
	c.U(4, "frame_height_bits_minus_1", &h.FrameHeightBitsMinus1)

	c.U(h.FrameWidthBitsMinus1+1, "max_frame_width_minus_1", &h.MaxFrameWidthMinus1)
	c.U(h.FrameHeightBitsMinus1+1, "max_frame_height_minus_1", &h.MaxFrameHeightMinus1)

	if h.ReducedStillPictureHeader {
		c.Infer("frame_id_numbers_present_flag", &h.FrameIDNumbersPresentFlag, false)
	} else {
		c.Flag("frame_id_numbers_present_flag", &h.FrameIDNumbersPresentFlag)
	}
	if h.FrameIDNumbersPresentFlag {
		c.U(4, "delta_frame_id_length_minus_2", &h.DeltaFrameIDLengthMinus2)
		c.U(3, "additional_frame_id_length_minus_1", &h.AdditionalFrameIDLengthMinus1)
	}

	c.Flag("use_128x128_superblock", &h.Use128x128Superblock)
	c.Flag("enable_filter_intra", &h.EnableFilterIntra)
	c.Flag("enable_intra_edge_filter", &h.EnableIntraEdgeFilter)

	if h.ReducedStillPictureHeader {
		c.Infer("enable_interintra_compound", &h.EnableInterintraCompound, false)
		c.Infer("enable_masked_compound", &h.EnableMaskedCompound, false)
		c.Infer("enable_warped_motion", &h.EnableWarpedMotion, false)
		c.Infer("enable_dual_filter", &h.EnableDualFilter, false)
		c.Infer("enable_order_hint", &h.EnableOrderHint, false)
		c.Infer("enable_jnt_comp", &h.EnableJntComp, false)
		c.Infer("enable_ref_frame_mvs", &h.EnableRefFrameMVs, false)

		c.Infer("seq_force_screen_content_tools", &h.SeqForceScreenContentTools, selectScreenContentTools)
		c.Infer("seq_force_integer_mv", &h.SeqForceIntegerMV, selectIntegerMV)
	} else {
		c.Flag("enable_interintra_compound", &h.EnableInterintraCompound)
		c.Flag("enable_masked_compound", &h.EnableMaskedCompound)
		c.Flag("enable_warped_motion", &h.EnableWarpedMotion)
		c.Flag("enable_dual_filter", &h.EnableDualFilter)

		c.Flag("enable_order_hint", &h.EnableOrderHint)
		if h.EnableOrderHint {
			c.Flag("enable_jnt_comp", &h.EnableJntComp)
			c.Flag("enable_ref_frame_mvs", &h.EnableRefFrameMVs)
		} else {
			c.Infer("enable_jnt_comp", &h.EnableJntComp, false)
			c.Infer("enable_ref_frame_mvs", &h.EnableRefFrameMVs, false)
		}

		c.Flag("seq_choose_screen_content_tools", &h.SeqChooseScreenContentTools)
		if h.SeqChooseScreenContentTools {
			c.Infer("seq_force_screen_content_tools", &h.SeqForceScreenContentTools, selectScreenContentTools)
		} else {
			c.U(1, "seq_force_screen_content_tools", &h.SeqForceScreenContentTools)
		}
		if h.SeqForceScreenContentTools > 0 {
			c.Flag("seq_choose_integer_mv", &h.SeqChooseIntegerMV)
			if h.SeqChooseIntegerMV {
				c.Infer("seq_force_integer_mv", &h.SeqForceIntegerMV, selectIntegerMV)
			} else {
				c.U(1, "seq_force_integer_mv", &h.SeqForceIntegerMV)
			}
		} else {
			c.Infer("seq_force_integer_mv", &h.SeqForceIntegerMV, selectIntegerMV)
		}

		if h.EnableOrderHint {
			c.U(3, "order_hint_bits_minus_1", &h.OrderHintBitsMinus1)
		}
	}

	c.Flag("enable_superres", &h.EnableSuperres)
	c.Flag("enable_cdef", &h.EnableCDEF)
	c.Flag("enable_restoration", &h.EnableRestoration)

	s.colorConfig(c, &h.ColorConfig, h.SeqProfile)

	c.Flag("film_grain_params_present", &h.FilmGrainParamsPresent)
}

// temporalDelimiterOBU codes a temporal delimiter, which has no elements.
//
// Parameters:
//   - c: the coder.
func (s *syntax) temporalDelimiterOBU(c *cbs.Coder) {
	c.Heading("Temporal Delimiter")

	s.hasFrameHeader = false
}
