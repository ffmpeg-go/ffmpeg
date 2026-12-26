// Parameters of a VVC picture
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
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// RawPPS is a picture parameter set.
type RawPPS struct {
	RawNALUnitHeader
	PicParameterSetID, SeqParameterSetID          int
	MixedNALUTypesInPicFlag                       bool
	PicWidthInLumaSamples, PicHeightInLumaSamples int
	ConformanceWindow                             h2645.RawWindow
	ScalingWindow                                 h2645.RawWindow // The part that applies if the sizes of two pictures are different.
	OutputFlagPresentFlag                         bool
	NoPicPartitionFlag                            bool // The picture has one tile and one slice.
	SubpicIDMappingPresentFlag                    bool
	SubpicIDLenMinus1                             int
	SubpicID                                      []int
	RawTiles

	CABACInitPresentFlag          bool
	NumRefIdxDefaultActiveMinus1  [2]int
	RPL1IdxPresentFlag            bool
	WeightedPredFlag              bool
	WeightedBipredFlag            bool
	RefWraparoundEnabledFlag      bool
	PicWidthMinusWraparoundOffset int

	InitQPMinus26        int
	CUQPDeltaEnabledFlag bool
	RawChromaOffsets
	DeblockingFilterControlPresentFlag  bool
	DeblockingFilterOverrideEnabledFlag bool
	DeblockingFilterDisabledFlag        bool
	DbfInfoInPHFlag                     bool
	Deblocking                          RawDeblocking

	// These flags tell which elements are in the header of the picture. If not, they are in the headers of the slices.
	RPLInfoInPHFlag, SAOInfoInPHFlag, ALFInfoInPHFlag, WPInfoInPHFlag, QPDeltaInfoInPHFlag bool

	PictureHeaderExtensionPresentFlag bool
	SliceHeaderExtensionPresentFlag   bool
	ExtensionFlag                     bool
	ExtensionData                     h2645.ExtensionData

	subpicIDs []int // The identifier of each subpicture.
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
func (h *RawPPS) code(c *cbs.Coder, sets *rawSets) {
	c.Heading("Picture Parameter Set")
	h.RawNALUnitHeader.code(c, unitPPS)
	c.U(6, "pps_pic_parameter_set_id", &h.PicParameterSetID)
	c.U(4, "pps_seq_parameter_set_id", &h.SeqParameterSetID)
	sps := sets.findSPS(c, h.SeqParameterSetID)

	c.Flag("pps_mixed_nalu_types_in_pic_flag", &h.MixedNALUTypesInPicFlag)
	h.codeSize(c, sps)
	c.Flag("pps_output_flag_present_flag", &h.OutputFlagPresentFlag)
	c.Flag("pps_no_pic_partition_flag", &h.NoPicPartitionFlag)
	h.codeSubpictures(c, sps)
	width := ceilShift(h.PicWidthInLumaSamples, sps.ctbLog2())
	height := ceilShift(h.PicHeightInLumaSamples, sps.ctbLog2())
	if h.NoPicPartitionFlag {
		h.RawTiles = RawTiles{columnWidths: []int{width}, rowHeights: []int{height}}
	} else {
		h.RawTiles.code(c, sps, width, height)
	}

	c.Flag("pps_cabac_init_present_flag", &h.CABACInitPresentFlag)
	for i := range h.NumRefIdxDefaultActiveMinus1 {
		c.UE("pps_num_ref_idx_default_active_minus1", &h.NumRefIdxDefaultActiveMinus1[i], 0, 14, i)
	}
	c.Flag("pps_rpl1_idx_present_flag", &h.RPL1IdxPresentFlag)
	c.Flag("pps_weighted_pred_flag", &h.WeightedPredFlag)
	c.Flag("pps_weighted_bipred_flag", &h.WeightedBipredFlag)
	c.Flag("pps_ref_wraparound_enabled_flag", &h.RefWraparoundEnabledFlag)
	if h.RefWraparoundEnabledFlag {
		most := h.PicWidthInLumaSamples>>uint(sps.minCbLog2()) - 1<<uint(sps.ctbLog2()-sps.minCbLog2()) - 2
		if most < 0 {
			most = cbs.MaxUE // FFmpeg calculates the limit as an unsigned number.
		}
		c.UE("pps_pic_width_minus_wraparound_offset", &h.PicWidthMinusWraparoundOffset, 0, most)
	}

	c.SE("pps_init_qp_minus26", &h.InitQPMinus26, -26-6*sps.BitdepthMinus8, 37)
	c.Flag("pps_cu_qp_delta_enabled_flag", &h.CUQPDeltaEnabledFlag)
	h.RawChromaOffsets.code(c)
	h.codeDeblocking(c)

	if !h.NoPicPartitionFlag {
		c.Flag("pps_rpl_info_in_ph_flag", &h.RPLInfoInPHFlag)
		c.Flag("pps_sao_info_in_ph_flag", &h.SAOInfoInPHFlag)
		c.Flag("pps_alf_info_in_ph_flag", &h.ALFInfoInPHFlag)
		if (h.WeightedPredFlag || h.WeightedBipredFlag) && h.RPLInfoInPHFlag {
			c.Flag("pps_wp_info_in_ph_flag", &h.WPInfoInPHFlag)
		}
		c.Flag("pps_qp_delta_info_in_ph_flag", &h.QPDeltaInfoInPHFlag)
	}
	c.Flag("pps_picture_header_extension_present_flag", &h.PictureHeaderExtensionPresentFlag)
	c.Flag("pps_slice_header_extension_present_flag", &h.SliceHeaderExtensionPresentFlag)
	extension(c, "pps_extension_flag", &h.ExtensionFlag, &h.ExtensionData)
	h2645.TrailingBits(c)
}

// codeSize codes the size of the picture, and its visible part.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawPPS) codeSize(c *cbs.Coder, sps *RawSPS) {
	c.UE("pps_pic_width_in_luma_samples", &h.PicWidthInLumaSamples, 1, sps.PicWidthMaxInLumaSamples)
	c.UE("pps_pic_height_in_luma_samples", &h.PicHeightInLumaSamples, 1, sps.PicHeightMaxInLumaSamples)
	width, height := h.PicWidthInLumaSamples, h.PicHeightInLumaSamples
	smallest := 1 << uint(sps.minCbLog2())
	if step := max(smallest, 8); width%step != 0 || height%step != 0 {
		c.Fail("the size %dx%d of the picture is not a multiple of %d", width, height, step)
	}
	isLargest := width == sps.PicWidthMaxInLumaSamples && height == sps.PicHeightMaxInLumaSamples
	if !isLargest && !sps.ResChangeInCLVSAllowedFlag {
		c.Fail("the size %dx%d of the picture is not the size of the sequence", width, height)
	}
	if sps.RefWraparoundEnabledFlag && 1<<uint(sps.ctbLog2()-sps.minCbLog2())+1 > width/smallest-1 {
		c.Fail("the width %d of the picture is too small for a panorama", width)
	}

	stepX, stepY := sps.chromaStep()
	w := &h.ConformanceWindow
	c.Flag("pps_conformance_window_flag", &w.Flag)
	switch {
	case w.Flag && isLargest:
		c.Fail("only the sequence can have the visible part of a picture with this size")
	case w.Flag:
		c.UE("pps_conf_win_left_offset", &w.LeftOffset, 0, width)
		c.UE("pps_conf_win_right_offset", &w.RightOffset, 0, width)
		c.UE("pps_conf_win_top_offset", &w.TopOffset, 0, height)
		c.UE("pps_conf_win_bottom_offset", &w.BottomOffset, 0, height)
		if stepX*(w.LeftOffset+w.RightOffset) >= width || stepY*(w.TopOffset+w.BottomOffset) >= height {
			c.Fail("the picture has no visible part")
		}
	default:
		usual := h2645.RawWindow{}
		if isLargest {
			usual = sps.ConformanceWindow
			usual.Flag = false
		}
		c.Infer("pps_conf_win", w, usual)
	}

	s := &h.ScalingWindow
	c.Flag("pps_scaling_window_explicit_signalling_flag", &s.Flag)
	if !s.Flag {
		usual := *w
		usual.Flag = false
		c.Infer("pps_scaling_win", s, usual)
		return
	}
	if !sps.RefPicResamplingEnabledFlag {
		c.Fail("the picture has a part for a change of the size, but the sequence does not permit a change")
	}
	c.SE("pps_scaling_win_left_offset", &s.LeftOffset, -width*15/stepX, width/stepX)
	c.SE("pps_scaling_win_right_offset", &s.RightOffset, -width*15/stepX, width/stepX)
	c.SE("pps_scaling_win_top_offset", &s.TopOffset, -height*15/stepY, height/stepY)
	c.SE("pps_scaling_win_bottom_offset", &s.BottomOffset, -height*15/stepY, height/stepY)
}

// codeSubpictures codes the identifiers of the subpictures.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawPPS) codeSubpictures(c *cbs.Coder, sps *RawSPS) {
	c.Flag("pps_subpic_id_mapping_present_flag", &h.SubpicIDMappingPresentFlag)
	if h.SubpicIDMappingPresentFlag {
		last, needed := len(h.SubpicID)-1, len(sps.Subpics)-1
		if h.NoPicPartitionFlag {
			if last = 0; c.Writing() {
				last = len(h.SubpicID) - 1
			}
			c.Infer("pps_num_subpics_minus1", &last, 0)
		} else {
			c.UE("pps_num_subpics_minus1", &last, needed, needed)
		}
		c.UE("pps_subpic_id_len_minus1", &h.SubpicIDLenMinus1, sps.SubpicIDLenMinus1, sps.SubpicIDLenMinus1)
		for i := range cbs.Sized(c, &h.SubpicID, last+1) {
			c.U(sps.SubpicIDLenMinus1+1, "pps_subpic_id", &h.SubpicID[i], i)
		}
	}

	h.subpicIDs = make([]int, len(sps.Subpics))
	for i := range h.subpicIDs {
		switch {
		case !sps.SubpicIDMappingExplicitlySignalledFlag:
			h.subpicIDs[i] = i
		case !h.SubpicIDMappingPresentFlag:
			h.subpicIDs[i] = sps.Subpics[i].ID
		case i < len(h.SubpicID):
			h.subpicIDs[i] = h.SubpicID[i]
		}
	}
}

// RawChromaOffsets contains the differences between the quantizers of the luma and of the chroma.
type RawChromaOffsets struct {
	ChromaToolOffsetsPresentFlag    bool
	QPOffsets                       RawChromaOffset
	JointCbCrQPOffsetPresentFlag    bool
	SliceChromaQPOffsetsPresentFlag bool
	CUChromaQPOffsetListEnabledFlag bool
	QPOffsetList                    []RawChromaOffset // Each block can select one of these.
}

// RawChromaOffset contains the offsets for the two types of chroma, and for blocks that have them together.
type RawChromaOffset struct{ Cb, Cr, JointCbCr int }

const mostOffset = 12

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawChromaOffsets) code(c *cbs.Coder) {
	c.Flag("pps_chroma_tool_offsets_present_flag", &h.ChromaToolOffsetsPresentFlag)
	if !h.ChromaToolOffsetsPresentFlag {
		return
	}
	c.SE("pps_cb_qp_offset", &h.QPOffsets.Cb, -mostOffset, mostOffset)
	c.SE("pps_cr_qp_offset", &h.QPOffsets.Cr, -mostOffset, mostOffset)
	c.Flag("pps_joint_cbcr_qp_offset_present_flag", &h.JointCbCrQPOffsetPresentFlag)
	if h.JointCbCrQPOffsetPresentFlag {
		c.SE("pps_joint_cbcr_qp_offset_value", &h.QPOffsets.JointCbCr, -mostOffset, mostOffset)
	}
	c.Flag("pps_slice_chroma_qp_offsets_present_flag", &h.SliceChromaQPOffsetsPresentFlag)
	c.Flag("pps_cu_chroma_qp_offset_list_enabled_flag", &h.CUChromaQPOffsetListEnabledFlag)
	if !h.CUChromaQPOffsetListEnabledFlag {
		return
	}
	last := len(h.QPOffsetList) - 1
	c.UE("pps_chroma_qp_offset_list_len_minus1", &last, 0, 5)
	for i := range cbs.Sized(c, &h.QPOffsetList, last+1) {
		o := &h.QPOffsetList[i]
		c.SE("pps_cb_qp_offset_list", &o.Cb, -mostOffset, mostOffset, i)
		c.SE("pps_cr_qp_offset_list", &o.Cr, -mostOffset, mostOffset, i)
		if h.JointCbCrQPOffsetPresentFlag {
			c.SE("pps_joint_cbcr_qp_offset_list", &o.JointCbCr, -mostOffset, mostOffset, i)
		}
	}
}

// codeDeblocking codes the elements for the filter at the edges of the blocks.
//
// Parameters:
//   - c: the coder.
func (h *RawPPS) codeDeblocking(c *cbs.Coder) {
	c.Flag("pps_deblocking_filter_control_present_flag", &h.DeblockingFilterControlPresentFlag)
	if !h.DeblockingFilterControlPresentFlag {
		return
	}
	c.Flag("pps_deblocking_filter_override_enabled_flag", &h.DeblockingFilterOverrideEnabledFlag)
	c.Flag("pps_deblocking_filter_disabled_flag", &h.DeblockingFilterDisabledFlag)
	c.FlagIf(!h.NoPicPartitionFlag && h.DeblockingFilterOverrideEnabledFlag, "pps_dbf_info_in_ph_flag", &h.DbfInfoInPHFlag, false)
	if !h.DeblockingFilterDisabledFlag {
		h.Deblocking.code(c, ppsDeblocking, h.ChromaToolOffsetsPresentFlag)
	}
}
