// Parameters of a VVC sequence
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

// RawSPS is a sequence parameter set.
type RawSPS struct {
	RawNALUnitHeader
	SeqParameterSetID, VideoParameterSetID int
	MaxSublayersMinus1                     int
	ChromaFormatIDC                        int
	Log2CTUSizeMinus5                      int
	PTLDPBHRDParamsPresentFlag             bool
	ProfileTierLevel                       RawProfileTierLevel
	GDREnabledFlag                         bool
	RefPicResamplingEnabledFlag            bool
	ResChangeInCLVSAllowedFlag             bool
	PicWidthMaxInLumaSamples               int
	PicHeightMaxInLumaSamples              int
	ConformanceWindow                      h2645.RawWindow
	RawSubpictures

	BitdepthMinus8               int
	EntropyCodingSyncEnabledFlag bool
	EntryPointOffsetsPresentFlag bool
	Log2MaxPicOrderCntLsbMinus4  int
	POCMsbCycleFlag              bool
	POCMsbCycleLenMinus1         int
	NumExtraPHBytes              int
	ExtraPHBitPresentFlag        [16]bool
	NumExtraSHBytes              int
	ExtraSHBitPresentFlag        [16]bool
	SublayerDPBParamsFlag        bool
	DPBParams                    [mostSublayers]RawDPB

	RawBlocks
	QPTables []RawQPTable
	RawPictureTools
	RawPredictionTools
	RawResidualTools

	VirtualBoundariesEnabledFlag bool
	VirtualBoundariesPresentFlag bool
	Boundaries                   RawBoundaries

	TimingHRDParamsPresentFlag   bool
	Timing                       RawTiming
	SublayerCPBParamsPresentFlag bool
	HRD                          [mostSublayers]RawHRD

	FieldSeqFlag             bool
	VUIParametersPresentFlag bool
	VUIPayloadSizeMinus1     int
	VUI                      RawVUI

	ExtensionFlag                       bool
	RangeExtensionFlag                  bool
	Extension7bits                      int
	ExtendedPrecisionFlag               bool
	TSResidualCodingRicePresentInSHFlag bool
	RRCRiceExtensionFlag                bool
	PersistentRiceAdaptationEnabledFlag bool
	ReverseLastSigCoeffEnabledFlag      bool
	ExtensionData                       h2645.ExtensionData
}

// hasChroma tells if the pictures have chroma samples.
func (h *RawSPS) hasChroma() bool { return h.ChromaFormatIDC != 0 }

// chromaStep returns the number of luma samples for each chroma sample in each direction.
func (h *RawSPS) chromaStep() (x, y int) {
	switch h.ChromaFormatIDC {
	case 1:
		return 2, 2
	case 2:
		return 2, 1
	}
	return 1, 1
}

// ctbLog2 returns the logarithm of the size of the largest blocks.
func (h *RawSPS) ctbLog2() int { return h.Log2CTUSizeMinus5 + 5 }

// minCbLog2 returns the logarithm of the size of the smallest coding blocks.
func (h *RawSPS) minCbLog2() int { return h.Log2MinLumaCodingBlockSizeMinus2 + 2 }

// pocBits returns the number of low bits of the position of a picture in the output order.
func (h *RawSPS) pocBits() int { return h.Log2MaxPicOrderCntLsbMinus4 + 4 }

// directReferences returns the number of layers that the layer of the sequence can use as a reference.
//
// Parameters:
//   - c: the coder. It stops if the video parameter set does not have the layer of the sequence.
//   - sets: the parameter sets of the stream.
func (h *RawSPS) directReferences(c *cbs.Coder, sets *rawSets) (count int) {
	for _, l := range sets.findVPS(c, h.VideoParameterSetID).Layers {
		if l.LayerID != h.NuhLayerID {
			continue
		}
		for _, isDirect := range l.DirectRefLayerFlag {
			if isDirect {
				count++
			}
		}
		return count
	}
	c.Fail("the video parameter set does not have the layer %d", h.NuhLayerID)
	return 0
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sets: the parameter sets of the stream.
func (h *RawSPS) code(c *cbs.Coder, sets *rawSets) {
	c.Heading("Sequence Parameter Set")
	h.RawNALUnitHeader.code(c, unitSPS)
	c.U(4, "sps_seq_parameter_set_id", &h.SeqParameterSetID)
	c.U(4, "sps_video_parameter_set_id", &h.VideoParameterSetID)
	if h.VideoParameterSetID == 0 && sets.vps[0] == nil {
		// The stream has only one layer.
		sets.vps[0] = &RawVPS{Layers: []RawLayer{{LayerID: h.NuhLayerID, IndependentLayerFlag: true}}}
	}
	c.Range(3, "sps_max_sublayers_minus1", &h.MaxSublayersMinus1, 0, mostSublayers-1)
	c.U(2, "sps_chroma_format_idc", &h.ChromaFormatIDC)
	c.U(2, "sps_log2_ctu_size_minus5", &h.Log2CTUSizeMinus5)
	c.Flag("sps_ptl_dpb_hrd_params_present_flag", &h.PTLDPBHRDParamsPresentFlag)
	if h.PTLDPBHRDParamsPresentFlag {
		h.ProfileTierLevel.code(c, true, h.MaxSublayersMinus1)
	}
	c.Flag("sps_gdr_enabled_flag", &h.GDREnabledFlag)
	c.Flag("sps_ref_pic_resampling_enabled_flag", &h.RefPicResamplingEnabledFlag)
	c.FlagIf(h.RefPicResamplingEnabledFlag, "sps_res_change_in_clvs_allowed_flag", &h.ResChangeInCLVSAllowedFlag, false)
	c.UE("sps_pic_width_max_in_luma_samples", &h.PicWidthMaxInLumaSamples, 1, mostSide)
	c.UE("sps_pic_height_max_in_luma_samples", &h.PicHeightMaxInLumaSamples, 1, mostSide)
	h.codeWindow(c)
	h.RawSubpictures.code(c, h)

	c.UE("sps_bitdepth_minus8", &h.BitdepthMinus8, 0, 8)
	c.Flag("sps_entropy_coding_sync_enabled_flag", &h.EntropyCodingSyncEnabledFlag)
	c.Flag("sps_entry_point_offsets_present_flag", &h.EntryPointOffsetsPresentFlag)
	c.Range(4, "sps_log2_max_pic_order_cnt_lsb_minus4", &h.Log2MaxPicOrderCntLsbMinus4, 0, 12)
	c.Flag("sps_poc_msb_cycle_flag", &h.POCMsbCycleFlag)
	if h.POCMsbCycleFlag {
		c.UE("sps_poc_msb_cycle_len_minus1", &h.POCMsbCycleLenMinus1, 0, 31-h.pocBits())
	}
	c.Range(2, "sps_num_extra_ph_bytes", &h.NumExtraPHBytes, 0, 2)
	for i := range h.NumExtraPHBytes * 8 {
		c.Flag("sps_extra_ph_bit_present_flag", &h.ExtraPHBitPresentFlag[i], i)
	}
	c.Range(2, "sps_num_extra_sh_bytes", &h.NumExtraSHBytes, 0, 2)
	for i := range h.NumExtraSHBytes * 8 {
		c.Flag("sps_extra_sh_bit_present_flag", &h.ExtraSHBitPresentFlag[i], i)
	}
	if h.PTLDPBHRDParamsPresentFlag {
		c.FlagIf(h.MaxSublayersMinus1 > 0, "sps_sublayer_dpb_params_flag", &h.SublayerDPBParamsFlag, false)
		codeDPB(c, &h.DPBParams, h.MaxSublayersMinus1, h.SublayerDPBParamsFlag)
	}

	h.RawBlocks.code(c, h)
	h.codeQPTables(c)
	h.RawPictureTools.code(c, h, sets)
	h.RawPredictionTools.code(c, h)
	h.RawResidualTools.code(c, h)

	c.Flag("sps_virtual_boundaries_enabled_flag", &h.VirtualBoundariesEnabledFlag)
	if h.VirtualBoundariesEnabledFlag {
		c.Flag("sps_virtual_boundaries_present_flag", &h.VirtualBoundariesPresentFlag)
		if h.VirtualBoundariesPresentFlag {
			h.denySizeChange(c, "sps_virtual_boundaries_present_flag")
			h.Boundaries.code(c, spsBoundaries, h.PicWidthMaxInLumaSamples, h.PicHeightMaxInLumaSamples)
		}
	} else {
		c.Infer("sps_virtual_boundaries_present_flag", &h.VirtualBoundariesPresentFlag, false)
	}
	if h.PTLDPBHRDParamsPresentFlag {
		c.Flag("sps_timing_hrd_params_present_flag", &h.TimingHRDParamsPresentFlag)
		if h.TimingHRDParamsPresentFlag {
			h.codeTiming(c)
		}
	}
	c.Flag("sps_field_seq_flag", &h.FieldSeqFlag)
	h.codeVUI(c)
	h.codeExtensions(c)
	h2645.TrailingBits(c)
}

// denySizeChange stops if the pictures of the sequence can have different sizes.
//
// Parameters:
//   - c: the coder.
//   - name: the name of the element that does not permit different sizes.
func (h *RawSPS) denySizeChange(c *cbs.Coder, name string) {
	if h.ResChangeInCLVSAllowedFlag {
		c.Fail("%s is 1, but the pictures can have different sizes", name)
	}
}

// codeWindow codes the visible part of the picture.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeWindow(c *cbs.Coder) {
	w := &h.ConformanceWindow
	c.Flag("sps_conformance_window_flag", &w.Flag)
	if !w.Flag {
		c.Infer("sps_conf_win", w, h2645.RawWindow{})
		return
	}
	stepX, stepY := h.chromaStep()
	mostX := (h.PicWidthMaxInLumaSamples - 1) / stepX
	mostY := (h.PicHeightMaxInLumaSamples - 1) / stepY
	c.UE("sps_conf_win_left_offset", &w.LeftOffset, 0, mostX)
	c.UE("sps_conf_win_right_offset", &w.RightOffset, 0, mostX-w.LeftOffset)
	c.UE("sps_conf_win_top_offset", &w.TopOffset, 0, mostY)
	c.UE("sps_conf_win_bottom_offset", &w.BottomOffset, 0, mostY-w.TopOffset)
}

// RawSubpictures contains the parts of a picture that a program can take out of the stream.
type RawSubpictures struct {
	SubpicInfoPresentFlag                  bool
	IndependentSubpicsFlag                 bool
	SubpicSameSizeFlag                     bool
	Subpics                                []RawSubpicture // There is always a minimum of one.
	SubpicIDLenMinus1                      int
	SubpicIDMappingExplicitlySignalledFlag bool
	SubpicIDMappingPresentFlag             bool
}

// RawSubpicture is a part of the picture. The unit of the position and of the size is a block of the largest size.
type RawSubpicture struct {
	CTUTopLeftX, CTUTopLeftY          int
	WidthMinus1, HeightMinus1         int
	TreatedAsPicFlag                  bool
	LoopFilterAcrossSubpicEnabledFlag bool
	ID                                int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawSubpictures) code(c *cbs.Coder, sps *RawSPS) {
	full := RawSubpicture{
		WidthMinus1:  ceilShift(sps.PicWidthMaxInLumaSamples, sps.ctbLog2()) - 1,
		HeightMinus1: ceilShift(sps.PicHeightMaxInLumaSamples, sps.ctbLog2()) - 1,
	}
	c.Flag("sps_subpic_info_present_flag", &h.SubpicInfoPresentFlag)
	if !h.SubpicInfoPresentFlag {
		c.Infer("sps_independent_subpics_flag", &h.IndependentSubpicsFlag, true)
		c.Infer("sps_subpic_same_size_flag", &h.SubpicSameSizeFlag, false)
		c.Infer("sps_subpic_id_mapping_explicitly_signalled_flag", &h.SubpicIDMappingExplicitlySignalledFlag, false)
		c.Infer("sps_subpic", &cbs.Sized(c, &h.Subpics, 1)[0], full)
		return
	}
	sps.denySizeChange(c, "sps_subpic_info_present_flag")
	last := len(h.Subpics) - 1
	c.UE("sps_num_subpics_minus1", &last, 0, mostSlices-1)
	subpics := cbs.Sized(c, &h.Subpics, last+1)
	if last > 0 {
		c.Flag("sps_independent_subpics_flag", &h.IndependentSubpicsFlag)
		c.Flag("sps_subpic_same_size_flag", &h.SubpicSameSizeFlag)
		for i := range subpics {
			if i > 0 && h.SubpicSameSizeFlag {
				h.inferSize(c, i, full)
			} else {
				h.codeSize(c, sps, i, full)
			}
			p := &subpics[i]
			c.FlagIf(!h.IndependentSubpicsFlag, "sps_subpic_treated_as_pic_flag", &p.TreatedAsPicFlag, true, i)
			c.FlagIf(!h.IndependentSubpicsFlag, "sps_loop_filter_across_subpic_enabled_flag",
				&p.LoopFilterAcrossSubpicEnabledFlag, i == 0, i)
		}
	} else {
		full.ID = subpics[0].ID
		c.Infer("sps_subpic", &subpics[0], full)
	}

	c.UE("sps_subpic_id_len_minus1", &h.SubpicIDLenMinus1, 0, 15)
	if 1<<uint(h.SubpicIDLenMinus1+1) < len(subpics) {
		c.Fail("sps_subpic_id_len_minus1 is %d, but there are %d subpictures", h.SubpicIDLenMinus1, len(subpics))
	}
	c.Flag("sps_subpic_id_mapping_explicitly_signalled_flag", &h.SubpicIDMappingExplicitlySignalledFlag)
	if !h.SubpicIDMappingExplicitlySignalledFlag {
		return
	}
	c.Flag("sps_subpic_id_mapping_present_flag", &h.SubpicIDMappingPresentFlag)
	if h.SubpicIDMappingPresentFlag {
		for i := range subpics {
			c.U(h.SubpicIDLenMinus1+1, "sps_subpic_id", &subpics[i].ID, i)
		}
	}
}

// codeSize codes the position and the size of a subpicture.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
//   - i: the number of the subpicture.
//   - full: the full picture.
func (h *RawSubpictures) codeSize(c *cbs.Coder, sps *RawSPS, i int, full RawSubpicture) {
	p := &h.Subpics[i]
	size := 1 << uint(sps.ctbLog2())
	isWide, isHigh := sps.PicWidthMaxInLumaSamples > size, sps.PicHeightMaxInLumaSamples > size
	widthBits, heightBits := ceilLog2(full.WidthMinus1+1), ceilLog2(full.HeightMinus1+1)

	minWidth, minHeight := 0, 0
	if i > 0 {
		// Each subpicture must have a visible part.
		stepX, stepY := sps.chromaStep()
		w := &sps.ConformanceWindow
		inBlocks := func(samples int) int { return ceilShift(samples, sps.ctbLog2()) }
		minWidth = max(inBlocks(w.LeftOffset*stepX)-p.CTUTopLeftX, 0)
		minHeight = max(inBlocks(w.TopOffset*stepY)-p.CTUTopLeftY, 0)
		right := inBlocks(sps.PicWidthMaxInLumaSamples - w.RightOffset*stepX)
		bottom := inBlocks(sps.PicHeightMaxInLumaSamples - w.BottomOffset*stepY)
		codeBlocks(c, isWide, widthBits, "sps_subpic_ctu_top_left_x", &p.CTUTopLeftX, 0, right-1, 0, i)
		codeBlocks(c, isHigh, heightBits, "sps_subpic_ctu_top_left_y", &p.CTUTopLeftY, 0, bottom-1, 0, i)
	}

	// The last subpicture always goes to the end of the picture.
	isLast := i == len(h.Subpics)-1
	mostWidth, mostHeight := full.WidthMinus1-p.CTUTopLeftX, full.HeightMinus1-p.CTUTopLeftY
	codeBlocks(c, isWide && !isLast, widthBits, "sps_subpic_width_minus1", &p.WidthMinus1, minWidth, mostWidth, mostWidth, i)
	codeBlocks(c, isHigh && !isLast, heightBits, "sps_subpic_height_minus1", &p.HeightMinus1, minHeight, mostHeight, mostHeight, i)
}

// codeBlocks codes a number of blocks.
//
// Parameters:
//   - c: the coder.
//   - present: true if the data have the element.
//   - size: the number of bits.
//   - name, v, low, high, i: the name, the element, the limits and the index.
//   - usual: the value if the data do not have the element.
func codeBlocks(c *cbs.Coder, present bool, size int, name string, v *int, low, high, usual, i int) {
	if present {
		c.Range(size, name, v, low, high, i)
	} else {
		c.Infer(name, v, usual)
	}
}

// inferSize calculates the position of a subpicture if all of them have the same size.
//
// Parameters:
//   - c: the coder.
//   - i: the number of the subpicture.
//   - full: the full picture.
func (h *RawSubpictures) inferSize(c *cbs.Coder, i int, full RawSubpicture) {
	first, p := &h.Subpics[0], &h.Subpics[i]
	width, height := first.WidthMinus1+1, first.HeightMinus1+1
	columns, rows := (full.WidthMinus1+1)/width, (full.HeightMinus1+1)/height
	if columns*width != full.WidthMinus1+1 || rows*height != full.HeightMinus1+1 || columns*rows != len(h.Subpics) {
		c.Fail("the subpictures do not have the size of the picture")
	}
	c.Infer("sps_subpic_ctu_top_left_x", &p.CTUTopLeftX, i%columns*width)
	c.Infer("sps_subpic_ctu_top_left_y", &p.CTUTopLeftY, i/columns*height)
	c.Infer("sps_subpic_width_minus1", &p.WidthMinus1, first.WidthMinus1)
	c.Infer("sps_subpic_height_minus1", &p.HeightMinus1, first.HeightMinus1)
}

// RawBlocks tells how the encoder divides the picture into blocks, and which transforms it uses.
type RawBlocks struct {
	Log2MinLumaCodingBlockSizeMinus2        int
	PartitionConstraintsOverrideEnabledFlag bool
	IntraLuma                               RawPartition
	QTBTTDualTreeIntraFlag                  bool // The chroma has its own division in slices with intra prediction.
	IntraChroma                             RawPartition
	Inter                                   RawPartition
	MaxLumaTransformSize64Flag              bool
	TransformSkipEnabledFlag                bool
	Log2TransformSkipMaxSizeMinus2          int
	BDPCMEnabledFlag                        bool
	MTSEnabledFlag                          bool
	ExplicitMTSIntraEnabledFlag             bool
	ExplicitMTSInterEnabledFlag             bool
	LFNSTEnabledFlag                        bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawBlocks) code(c *cbs.Coder, sps *RawSPS) {
	largest := sps.ctbLog2()
	c.UE("sps_log2_min_luma_coding_block_size_minus2", &h.Log2MinLumaCodingBlockSizeMinus2, 0, min(4, largest-2))
	c.Flag("sps_partition_constraints_override_enabled_flag", &h.PartitionConstraintsOverrideEnabledFlag)
	h.IntraLuma.code(c, &spsPartition.intraLuma, sps, largest, RawPartition{})
	c.FlagIf(sps.hasChroma(), "sps_qtbtt_dual_tree_intra_flag", &h.QTBTTDualTreeIntraFlag, false)
	if h.QTBTTDualTreeIntraFlag {
		h.IntraChroma.code(c, &spsPartition.intraChroma, sps, min(mostTransform, largest), RawPartition{})
	} else {
		c.Infer("sps_log2_diff_min_qt_min_cb_intra_slice_chroma", &h.IntraChroma, RawPartition{})
	}
	h.Inter.code(c, &spsPartition.inter, sps, largest, RawPartition{})
	c.FlagIf(largest > 5, "sps_max_luma_transform_size_64_flag", &h.MaxLumaTransformSize64Flag, false)
	c.Flag("sps_transform_skip_enabled_flag", &h.TransformSkipEnabledFlag)
	if h.TransformSkipEnabledFlag {
		c.UE("sps_log2_transform_skip_max_size_minus2", &h.Log2TransformSkipMaxSizeMinus2, 0, 3)
		c.Flag("sps_bdpcm_enabled_flag", &h.BDPCMEnabledFlag)
	}
	c.Flag("sps_mts_enabled_flag", &h.MTSEnabledFlag)
	c.FlagIf(h.MTSEnabledFlag, "sps_explicit_mts_intra_enabled_flag", &h.ExplicitMTSIntraEnabledFlag, false)
	c.FlagIf(h.MTSEnabledFlag, "sps_explicit_mts_inter_enabled_flag", &h.ExplicitMTSInterEnabledFlag, false)
	c.Flag("sps_lfnst_enabled_flag", &h.LFNSTEnabledFlag)
}

// RawQPTable gives the quantizer of the chroma for each quantizer of the luma.
type RawQPTable struct {
	StartMinus26 int
	Points       []RawQPPoint
}

// RawQPPoint is a point of the table. It is relative to the previous point.
type RawQPPoint struct{ DeltaInValMinus1, DeltaDiffVal int }

// codeQPTables codes the tables for the quantizer of the chroma.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeQPTables(c *cbs.Coder) {
	c.FlagIf(h.hasChroma(), "sps_joint_cbcr_enabled_flag", &h.JointCbCrEnabledFlag, false)
	c.FlagIf(h.hasChroma(), "sps_same_qp_table_for_chroma_flag", &h.SameQPTableForChromaFlag, false)
	count := 2
	switch {
	case !h.hasChroma():
		count = 0
	case h.SameQPTableForChromaFlag:
		count = 1
	case h.JointCbCrEnabledFlag:
		count = 3
	}
	for i := range cbs.Sized(c, &h.QPTables, count) {
		t := &h.QPTables[i]
		c.SE("sps_qp_table_start_minus26", &t.StartMinus26, -26-6*h.BitdepthMinus8, 36, i)
		last := len(t.Points) - 1
		c.UE("sps_num_points_in_qp_table_minus1", &last, 0, 36-t.StartMinus26, i)
		for j := range cbs.Sized(c, &t.Points, last+1) {
			c.UE("sps_delta_qp_in_val_minus1", &t.Points[j].DeltaInValMinus1, 0, 255, i, j)
			c.UE("sps_delta_qp_diff_val", &t.Points[j].DeltaDiffVal, 0, 255, i, j)
		}
	}
}

// RawPictureTools contains the filters after the decoder, and the lists of reference pictures.
type RawPictureTools struct {
	JointCbCrEnabledFlag            bool
	SameQPTableForChromaFlag        bool
	SAOEnabledFlag                  bool
	ALFEnabledFlag                  bool
	CCALFEnabledFlag                bool
	LMCSEnabledFlag                 bool
	WeightedPredFlag                bool
	WeightedBipredFlag              bool
	LongTermRefPicsFlag             bool
	InterLayerPredictionEnabledFlag bool
	IDRRPLPresentFlag               bool
	RPL1SameAsRPL0Flag              bool
	RefPicLists                     [2][]RawRefPicList
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
//   - sets: the parameter sets of the stream.
func (h *RawPictureTools) code(c *cbs.Coder, sps *RawSPS, sets *rawSets) {
	c.Flag("sps_sao_enabled_flag", &h.SAOEnabledFlag)
	c.Flag("sps_alf_enabled_flag", &h.ALFEnabledFlag)
	c.FlagIf(h.ALFEnabledFlag && sps.hasChroma(), "sps_ccalf_enabled_flag", &h.CCALFEnabledFlag, false)
	c.Flag("sps_lmcs_enabled_flag", &h.LMCSEnabledFlag)
	c.Flag("sps_weighted_pred_flag", &h.WeightedPredFlag)
	c.Flag("sps_weighted_bipred_flag", &h.WeightedBipredFlag)
	c.Flag("sps_long_term_ref_pics_flag", &h.LongTermRefPicsFlag)
	c.FlagIf(sps.VideoParameterSetID > 0, "sps_inter_layer_prediction_enabled_flag", &h.InterLayerPredictionEnabledFlag, false)
	c.Flag("sps_idr_rpl_present_flag", &h.IDRRPLPresentFlag)
	c.Flag("sps_rpl1_same_as_rpl0_flag", &h.RPL1SameAsRPL0Flag)
	for i := range h.RefPicLists {
		if i == 1 && h.RPL1SameAsRPL0Flag {
			h.RefPicLists[1] = h.RefPicLists[0]
			break
		}
		count := len(h.RefPicLists[i])
		c.UE("sps_num_ref_pic_lists", &count, 0, mostRefLists, i)
		for j := range cbs.Sized(c, &h.RefPicLists[i], count) {
			h.RefPicLists[i][j].code(c, sets, sps, true)
		}
	}
}

// RawPredictionTools contains the tools for the prediction.
type RawPredictionTools struct {
	RefWraparoundEnabledFlag          bool
	TemporalMVPEnabledFlag            bool
	SbTMVPEnabledFlag                 bool
	AMVREnabledFlag                   bool
	BDOFEnabledFlag                   bool
	BDOFControlPresentInPHFlag        bool
	SMVDEnabledFlag                   bool
	DMVREnabledFlag                   bool
	DMVRControlPresentInPHFlag        bool
	MMVDEnabledFlag                   bool
	MMVDFullpelOnlyEnabledFlag        bool
	SixMinusMaxNumMergeCand           int
	SBTEnabledFlag                    bool
	AffineEnabledFlag                 bool
	FiveMinusMaxNumSubblockMergeCand  int
	SixParamAffineEnabledFlag         bool
	AffineAMVREnabledFlag             bool
	AffinePROFEnabledFlag             bool
	PROFControlPresentInPHFlag        bool
	BCWEnabledFlag                    bool
	CIIPEnabledFlag                   bool
	GPMEnabledFlag                    bool
	MaxNumMergeCandMinusMaxNumGPMCand int
	Log2ParallelMergeLevelMinus2      int
	ISPEnabledFlag                    bool
	MRLEnabledFlag                    bool
	MIPEnabledFlag                    bool
	CCLMEnabledFlag                   bool
	ChromaHorizontalCollocatedFlag    bool
	ChromaVerticalCollocatedFlag      bool
	PaletteEnabledFlag                bool
	ACTEnabledFlag                    bool
	MinQPPrimeTS                      int
	IBCEnabledFlag                    bool
	SixMinusMaxNumIBCMergeCand        int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawPredictionTools) code(c *cbs.Coder, sps *RawSPS) {
	c.Flag("sps_ref_wraparound_enabled_flag", &h.RefWraparoundEnabledFlag)
	c.Flag("sps_temporal_mvp_enabled_flag", &h.TemporalMVPEnabledFlag)
	c.FlagIf(h.TemporalMVPEnabledFlag, "sps_sbtmvp_enabled_flag", &h.SbTMVPEnabledFlag, false)
	c.Flag("sps_amvr_enabled_flag", &h.AMVREnabledFlag)
	c.Flag("sps_bdof_enabled_flag", &h.BDOFEnabledFlag)
	c.FlagIf(h.BDOFEnabledFlag, "sps_bdof_control_present_in_ph_flag", &h.BDOFControlPresentInPHFlag, false)
	c.Flag("sps_smvd_enabled_flag", &h.SMVDEnabledFlag)
	c.Flag("sps_dmvr_enabled_flag", &h.DMVREnabledFlag)
	c.FlagIf(h.DMVREnabledFlag, "sps_dmvr_control_present_in_ph_flag", &h.DMVRControlPresentInPHFlag, false)
	c.Flag("sps_mmvd_enabled_flag", &h.MMVDEnabledFlag)
	c.FlagIf(h.MMVDEnabledFlag, "sps_mmvd_fullpel_only_enabled_flag", &h.MMVDFullpelOnlyEnabledFlag, false)
	c.UE("sps_six_minus_max_num_merge_cand", &h.SixMinusMaxNumMergeCand, 0, 5)
	c.Flag("sps_sbt_enabled_flag", &h.SBTEnabledFlag)
	h.codeAffine(c)
	c.Flag("sps_bcw_enabled_flag", &h.BCWEnabledFlag)
	c.Flag("sps_ciip_enabled_flag", &h.CIIPEnabledFlag)
	candidates := 6 - h.SixMinusMaxNumMergeCand
	c.FlagIf(candidates >= 2, "sps_gpm_enabled_flag", &h.GPMEnabledFlag, false)
	if h.GPMEnabledFlag && candidates >= 3 {
		c.UE("sps_max_num_merge_cand_minus_max_num_gpm_cand", &h.MaxNumMergeCandMinusMaxNumGPMCand, 0, candidates-2)
	}
	c.UE("sps_log2_parallel_merge_level_minus2", &h.Log2ParallelMergeLevelMinus2, 0, sps.ctbLog2()-2)

	c.Flag("sps_isp_enabled_flag", &h.ISPEnabledFlag)
	c.Flag("sps_mrl_enabled_flag", &h.MRLEnabledFlag)
	c.Flag("sps_mip_enabled_flag", &h.MIPEnabledFlag)
	c.FlagIf(sps.hasChroma(), "sps_cclm_enabled_flag", &h.CCLMEnabledFlag, false)
	hasPosition := sps.ChromaFormatIDC == 1
	c.FlagIf(hasPosition, "sps_chroma_horizontal_collocated_flag", &h.ChromaHorizontalCollocatedFlag, true)
	c.FlagIf(hasPosition, "sps_chroma_vertical_collocated_flag", &h.ChromaVerticalCollocatedFlag, true)
	c.Flag("sps_palette_enabled_flag", &h.PaletteEnabledFlag)
	c.FlagIf(sps.ChromaFormatIDC == 3 && !sps.MaxLumaTransformSize64Flag, "sps_act_enabled_flag", &h.ACTEnabledFlag, false)
	if sps.TransformSkipEnabledFlag || h.PaletteEnabledFlag {
		c.UE("sps_min_qp_prime_ts", &h.MinQPPrimeTS, 0, 8)
	}
	c.Flag("sps_ibc_enabled_flag", &h.IBCEnabledFlag)
	if h.IBCEnabledFlag {
		c.UE("sps_six_minus_max_num_ibc_merge_cand", &h.SixMinusMaxNumIBCMergeCand, 0, 5)
	}
}

// codeAffine codes the tools for a motion that is not a translation.
//
// Parameters:
//   - c: the coder.
func (h *RawPredictionTools) codeAffine(c *cbs.Coder) {
	c.Flag("sps_affine_enabled_flag", &h.AffineEnabledFlag)
	if h.AffineEnabledFlag {
		most := 5
		if h.SbTMVPEnabledFlag {
			most = 4
		}
		c.UE("sps_five_minus_max_num_subblock_merge_cand", &h.FiveMinusMaxNumSubblockMergeCand, 0, most)
	}
	c.FlagIf(h.AffineEnabledFlag, "sps_6param_affine_enabled_flag", &h.SixParamAffineEnabledFlag, false)
	c.FlagIf(h.AffineEnabledFlag && h.AMVREnabledFlag, "sps_affine_amvr_enabled_flag", &h.AffineAMVREnabledFlag, false)
	c.FlagIf(h.AffineEnabledFlag, "sps_affine_prof_enabled_flag", &h.AffinePROFEnabledFlag, false)
	c.FlagIf(h.AffinePROFEnabledFlag, "sps_prof_control_present_in_ph_flag", &h.PROFControlPresentInPHFlag, false)
}

// RawResidualTools contains the tools for the quantization.
type RawResidualTools struct {
	LADFEnabledFlag                                    bool
	LADFLowestIntervalQPOffset                         int
	LADFIntervals                                      []RawLADFInterval
	ExplicitScalingListEnabledFlag                     bool
	ScalingMatrixForLFNSTDisabledFlag                  bool
	ScalingMatrixForAlternativeColourSpaceDisabledFlag bool
	ScalingMatrixDesignatedColourSpaceFlag             bool
	DepQuantEnabledFlag                                bool
	SignDataHidingEnabledFlag                          bool
}

// RawLADFInterval is a range of the luma that has its own strength of the filter at the edges of the blocks.
type RawLADFInterval struct{ QPOffset, DeltaThresholdMinus1 int }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the sequence.
func (h *RawResidualTools) code(c *cbs.Coder, sps *RawSPS) {
	c.Flag("sps_ladf_enabled_flag", &h.LADFEnabledFlag)
	if h.LADFEnabledFlag {
		more := len(h.LADFIntervals) - 1
		c.U(2, "sps_num_ladf_intervals_minus2", &more)
		c.SE("sps_ladf_lowest_interval_qp_offset", &h.LADFLowestIntervalQPOffset, -63, 63)
		for i := range cbs.Sized(c, &h.LADFIntervals, more+1) {
			interval := &h.LADFIntervals[i]
			c.SE("sps_ladf_qp_offset", &interval.QPOffset, -63, 63, i)
			c.UE("sps_ladf_delta_threshold_minus1", &interval.DeltaThresholdMinus1, 0, 2<<uint(8+sps.BitdepthMinus8)-3, i)
		}
	}
	c.Flag("sps_explicit_scaling_list_enabled_flag", &h.ExplicitScalingListEnabledFlag)
	if sps.LFNSTEnabledFlag && h.ExplicitScalingListEnabledFlag {
		c.Flag("sps_scaling_matrix_for_lfnst_disabled_flag", &h.ScalingMatrixForLFNSTDisabledFlag)
	}
	c.FlagIf(sps.ACTEnabledFlag && h.ExplicitScalingListEnabledFlag,
		"sps_scaling_matrix_for_alternative_colour_space_disabled_flag", &h.ScalingMatrixForAlternativeColourSpaceDisabledFlag, false)
	if h.ScalingMatrixForAlternativeColourSpaceDisabledFlag {
		c.Flag("sps_scaling_matrix_designated_colour_space_flag", &h.ScalingMatrixDesignatedColourSpaceFlag)
	}
	c.Flag("sps_dep_quant_enabled_flag", &h.DepQuantEnabledFlag)
	c.Flag("sps_sign_data_hiding_enabled_flag", &h.SignDataHidingEnabledFlag)
}

// codeTiming codes the unit of time and the models of the buffers.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeTiming(c *cbs.Coder) {
	h.Timing.code(c)
	c.FlagIf(h.MaxSublayersMinus1 > 0, "sps_sublayer_cpb_params_present_flag", &h.SublayerCPBParamsPresentFlag, false)
	first := h.MaxSublayersMinus1
	if h.SublayerCPBParamsPresentFlag {
		first = 0
	}
	codeHRD(c, &h.HRD, first, h.MaxSublayersMinus1, &h.Timing)
}

// RawVUI contains the usability information: the shape of the pixels, the colors, and the positions of the chroma samples.
type RawVUI struct {
	ProgressiveSourceFlag        bool
	InterlacedSourceFlag         bool
	NonPackedConstraintFlag      bool
	NonProjectedConstraintFlag   bool
	AspectRatioInfoPresentFlag   bool
	AspectRatioConstantFlag      bool
	AspectRatioIDC               int
	SARWidth, SARHeight          int
	OverscanInfoPresentFlag      bool
	OverscanAppropriateFlag      bool
	ColourDescriptionPresentFlag bool
	RawVUIColour
	ChromaLocInfoPresentFlag bool
	RawVUIChroma

	Extension h2645.Extension
}

// RawVUIColour contains the colors.
type RawVUIColour struct {
	ColourPrimaries, TransferCharacteristics, MatrixCoeffs int
	FullRangeFlag                                          bool
}

// RawVUIChroma contains the positions of the chroma samples.
type RawVUIChroma struct{ SampleLocTypeFrame, SampleLocTypeTopField, SampleLocTypeBottomField int }

// These are the values of the elements that a stream does not have.
var (
	usualColour = RawVUIColour{ColourPrimaries: 2, TransferCharacteristics: 2, MatrixCoeffs: 2}
	usualChroma = RawVUIChroma{SampleLocTypeFrame: 6, SampleLocTypeTopField: 6, SampleLocTypeBottomField: 6}
)

// codeVUI codes the usability information.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeVUI(c *cbs.Coder) {
	v := &h.VUI
	c.Flag("sps_vui_parameters_present_flag", &h.VUIParametersPresentFlag)
	if !h.VUIParametersPresentFlag {
		c.Infer("vui_colour", &v.RawVUIColour, usualColour)
		c.Infer("vui_chroma", &v.RawVUIChroma, usualChroma)
		return
	}
	c.UE("sps_vui_payload_size_minus1", &h.VUIPayloadSizeMinus1, 0, 1023)
	for !c.Aligned() {
		c.Fixed(1, "sps_vui_alignment_zero_bit", 0)
	}
	size := h.VUIPayloadSizeMinus1 + 1
	start := c.Position()
	v.code(c, h.ChromaFormatIDC)
	used := c.Position() - start
	if used >= 8*size {
		return
	}
	codeEnd := func() { v.Extension.Code(c, "vui_payload_bit_equal_to_one", "vui_payload_bit_equal_to_zero") }
	if c.Writing() {
		codeEnd()
		return
	}
	size -= used / 8
	if c.Left() < 8*size-used%8 {
		c.Fail("the usability information has %d bytes, but the unit is shorter", h.VUIPayloadSizeMinus1+1)
	}
	c.Within(size, codeEnd)
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - chromaFormat: the chroma format of the sequence.
func (h *RawVUI) code(c *cbs.Coder, chromaFormat int) {
	c.Flag("vui_progressive_source_flag", &h.ProgressiveSourceFlag)
	c.Flag("vui_interlaced_source_flag", &h.InterlacedSourceFlag)
	c.Flag("vui_non_packed_constraint_flag", &h.NonPackedConstraintFlag)
	c.Flag("vui_non_projected_constraint_flag", &h.NonProjectedConstraintFlag)
	c.Flag("vui_aspect_ratio_info_present_flag", &h.AspectRatioInfoPresentFlag)
	if h.AspectRatioInfoPresentFlag {
		const custom = 255
		c.Flag("vui_aspect_ratio_constant_flag", &h.AspectRatioConstantFlag)
		c.U(8, "vui_aspect_ratio_idc", &h.AspectRatioIDC)
		if h.AspectRatioIDC == custom {
			c.U(16, "vui_sar_width", &h.SARWidth)
			c.U(16, "vui_sar_height", &h.SARHeight)
		}
	}
	c.Flag("vui_overscan_info_present_flag", &h.OverscanInfoPresentFlag)
	if h.OverscanInfoPresentFlag {
		c.Flag("vui_overscan_appropriate_flag", &h.OverscanAppropriateFlag)
	}
	c.Flag("vui_colour_description_present_flag", &h.ColourDescriptionPresentFlag)
	if h.ColourDescriptionPresentFlag {
		c.U(8, "vui_colour_primaries", &h.ColourPrimaries)
		c.U(8, "vui_transfer_characteristics", &h.TransferCharacteristics)
		c.U(8, "vui_matrix_coeffs", &h.MatrixCoeffs)
		c.Flag("vui_full_range_flag", &h.FullRangeFlag)
	} else {
		c.Infer("vui_colour", &h.RawVUIColour, usualColour)
	}

	c.Flag("vui_chroma_loc_info_present_flag", &h.ChromaLocInfoPresentFlag)
	has420 := chromaFormat == 1
	switch {
	case h.ChromaLocInfoPresentFlag && !has420:
		c.Fail("the chroma format %d has no position of the samples", chromaFormat)
	case h.ChromaLocInfoPresentFlag && h.ProgressiveSourceFlag && !h.InterlacedSourceFlag:
		c.UE("vui_chroma_sample_loc_type_frame", &h.SampleLocTypeFrame, 0, 6)
	case h.ChromaLocInfoPresentFlag:
		c.UE("vui_chroma_sample_loc_type_top_field", &h.SampleLocTypeTopField, 0, 6)
		c.UE("vui_chroma_sample_loc_type_bottom_field", &h.SampleLocTypeBottomField, 0, 6)
	case has420:
		c.Infer("vui_chroma", &h.RawVUIChroma, usualChroma)
	}
}

// codeExtensions codes the elements of the second version of the specification, and the bits for subsequent versions.
//
// Parameters:
//   - c: the coder.
func (h *RawSPS) codeExtensions(c *cbs.Coder) {
	c.Flag("sps_extension_flag", &h.ExtensionFlag)
	if !h.ExtensionFlag {
		return
	}
	c.Flag("sps_range_extension_flag", &h.RangeExtensionFlag)
	c.U(7, "sps_extension_7bits", &h.Extension7bits)
	if h.RangeExtensionFlag {
		if h.BitdepthMinus8 <= 2 {
			c.Fail("the range extension needs samples with more than 10 bits")
		}
		c.Flag("sps_extended_precision_flag", &h.ExtendedPrecisionFlag)
		c.FlagIf(h.TransformSkipEnabledFlag, "sps_ts_residual_coding_rice_present_in_sh_flag",
			&h.TSResidualCodingRicePresentInSHFlag, false)
		c.Flag("sps_rrc_rice_extension_flag", &h.RRCRiceExtensionFlag)
		c.Flag("sps_persistent_rice_adaptation_enabled_flag", &h.PersistentRiceAdaptationEnabledFlag)
		c.Flag("sps_reverse_last_sig_coeff_enabled_flag", &h.ReverseLastSigCoeffEnabledFlag)
	}
	if h.Extension7bits != 0 {
		h.ExtensionData.Code(c)
	}
}
