// Messages of HEVC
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

// mostSegments is the largest number of slice segments in a picture.
const mostSegments = 600

// RawSEI contains the messages of a unit.
type RawSEI struct {
	RawNALUnitHeader
	h2645.MessageList
}

// payloads returns the syntax of the messages.
func (s *syntax) payloads() h2645.Payloads {
	return h2645.Payloads{
		h2645.MessageBufferingPeriod: h2645.MarkedPayloadOf(func(c *cbs.Coder, h *RawBufferingPeriod, marked bool) bool {
			return h.code(c, &s.sets, marked)
		}),
		h2645.MessagePictureTiming: h2645.PayloadOf(func(c *cbs.Coder, h *RawPictureTiming) { h.code(c, s.sets.currentSPS(c)) }),
		h2645.MessagePanScan:       h2645.PayloadOf(func(c *cbs.Coder, h *RawPanScan) { h.code(c) }),
		h2645.MessageRecoveryPoint: h2645.PayloadOf(func(c *cbs.Coder, h *RawRecoveryPoint) { h.code(c) }),
		h2645.MessageFilmGrain: h2645.PayloadOf(func(c *cbs.Coder, h *h2645.RawFilmGrain) {
			h.CodeHEVC(c, func() h2645.GrainFormat { return s.sets.currentSPS(c).grainFormat() })
		}),
		h2645.MessageDisplayOrientation:  h2645.PayloadOf(func(c *cbs.Coder, h *RawDisplayOrientation) { h.code(c) }),
		h2645.MessageActiveParameterSets: h2645.PayloadOf(func(c *cbs.Coder, h *RawActiveParameterSets) { h.code(c, &s.sets) }),
		h2645.MessagePictureHash: h2645.PayloadOf(func(c *cbs.Coder, h *RawPictureHash) {
			c.Heading("Decoded Picture Hash")
			h.code(c, s.sets.currentSPS(c))
		}),
		h2645.MessageTimeCode:                  h2645.PayloadOf(func(c *cbs.Coder, h *RawTimeCode) { h.code(c) }),
		h2645.MessageAlphaChannel:              h2645.PayloadOf(func(c *cbs.Coder, h *RawAlphaChannel) { h.code(c) }),
		h2645.MessageThreeDimensionalReference: h2645.PayloadOf(func(c *cbs.Coder, h *RawReferenceDisplays) { h.code(c) }),
	}
}

// RawDelays contains the first times of a buffering period for one buffer of a model.
type RawDelays struct{ InitialCPBRemovalDelay, InitialCPBRemovalOffset, InitialAltCPBRemovalDelay, InitialAltCPBRemovalOffset int }

var (
	nalDelayNames = [4]string{
		"nal_initial_cpb_removal_delay", "nal_initial_cpb_removal_offset", "nal_initial_alt_cpb_removal_delay",
		"nal_initial_alt_cpb_removal_offset",
	}
	vclDelayNames = [4]string{
		"vcl_initial_cpb_removal_delay", "vcl_initial_cpb_removal_offset", "vcl_initial_alt_cpb_removal_delay",
		"vcl_initial_alt_cpb_removal_offset",
	}
)

// RawBufferingPeriod tells how a model of a decoder starts.
type RawBufferingPeriod struct {
	SeqParameterSetID              int
	IrapCPBParamsPresentFlag       bool
	CPBDelayOffset, DPBDelayOffset int
	ConcatenationFlag              bool
	AuCPBRemovalDelayDeltaMinus1   int
	NAL, VCL                       []RawDelays
	UseAltCPBParamsFlag            bool
}

// code codes the elements. After it, the parameter set is active.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
//   - marked: refer to [h2645.MarkedPayloadOf]. The result has the same meaning.
func (h *RawBufferingPeriod) code(c *cbs.Coder, s *rawSets, marked bool) bool {
	c.Heading("Buffering Period")
	c.UE("bp_seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	vui := &s.findSPS(c, h.SeqParameterSetID).VUI
	hrd := &vui.HRDParameters
	if !vui.HRDParametersPresentFlag || !hrd.isPresent() {
		c.Fail("the sequence parameter set has no model of a decoder")
	}

	delaySize := hrd.AuCPBRemovalDelayLengthMinus1 + 1
	c.FlagIf(!hrd.SubPicHRDParamsPresentFlag, "irap_cpb_params_present_flag", &h.IrapCPBParamsPresentFlag, false)
	if h.IrapCPBParamsPresentFlag {
		c.U(delaySize, "cpb_delay_offset", &h.CPBDelayOffset)
		c.U(hrd.DPBOutputDelayLengthMinus1+1, "dpb_delay_offset", &h.DPBDelayOffset)
	} else {
		c.Infer("cpb_delay_offset", &h.CPBDelayOffset, 0)
		c.Infer("dpb_delay_offset", &h.DPBDelayOffset, 0)
	}
	c.Flag("concatenation_flag", &h.ConcatenationFlag)
	c.U(delaySize, "au_cpb_removal_delay_delta_minus1", &h.AuCPBRemovalDelayDeltaMinus1)
	hasAlternative := hrd.SubPicHRDParamsPresentFlag || h.IrapCPBParamsPresentFlag
	if hrd.NALHRDParametersPresentFlag {
		codeDelays(c, &h.NAL, &nalDelayNames, hrd, hasAlternative)
	}
	if hrd.VCLHRDParametersPresentFlag {
		codeDelays(c, &h.VCL, &vclDelayNames, hrd, hasAlternative)
	}

	// The last flag is present only if the message has more bits. The end marker then shows that the flag is not a part of
	// the marker.
	hasFlag := h.UseAltCPBParamsFlag || marked
	if c.Reading() {
		hasFlag = h2645.HasExtension(c)
	}
	c.FlagIf(hasFlag, "use_alt_cpb_params_flag", &h.UseAltCPBParamsFlag, false)
	return hasFlag && c.Writing()
}

// codeDelays codes the times for the buffers of a model.
//
// Parameters:
//   - c: the coder.
//   - delays: the times.
//   - names: the names of the elements.
//   - hrd: the parameters of the model.
//   - hasAlternative: true if there are also different times, for a stream without some pictures.
func codeDelays(c *cbs.Coder, delays *[]RawDelays, names *[4]string, hrd *RawHRD, hasAlternative bool) {
	size := hrd.InitialCPBRemovalDelayLengthMinus1 + 1
	for i := range cbs.Sized(c, delays, hrd.SubLayers[0].CPBCntMinus1+1) {
		h := &(*delays)[i]
		c.U(size, names[0], &h.InitialCPBRemovalDelay, i)
		c.U(size, names[1], &h.InitialCPBRemovalOffset, i)
		if hasAlternative {
			c.U(size, names[2], &h.InitialAltCPBRemovalDelay, i)
			c.U(size, names[3], &h.InitialAltCPBRemovalOffset, i)
		}
	}
}

// RawPictureTiming contains the time and the structure of a picture.
type RawPictureTiming struct {
	PicStruct, SourceScanType int
	DuplicateFlag             bool

	AuCPBRemovalDelayMinus1 int
	PicDPBOutputDelay       int
	PicDPBOutputDuDelay     int

	NumDecodingUnitsMinus1                 int
	DuCommonCPBRemovalDelayFlag            bool
	DuCommonCPBRemovalDelayIncrementMinus1 int
	DecodingUnits                          []RawDecodingUnit
}

// RawDecodingUnit contains the time of a part of a picture.
type RawDecodingUnit struct{ NumNALUsInDuMinus1, DuCPBRemovalDelayIncrementMinus1 int }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set.
func (h *RawPictureTiming) code(c *cbs.Coder, sps *RawSPS) {
	c.Heading("Picture Timing")
	// The profile usually tells if the source has fields. Then the type of the source has only one permitted value.
	first, last, usual := 0, 2, 2
	if profile := &sps.ProfileTierLevel; !profile.InterlacedSourceFlag || !profile.ProgressiveSourceFlag {
		switch {
		case profile.InterlacedSourceFlag:
			usual = 0
		case profile.ProgressiveSourceFlag:
			usual = 1
		}
		first, last = usual, usual
	}
	if sps.VUI.FrameFieldInfoPresentFlag {
		c.Range(4, "pic_struct", &h.PicStruct, 0, 12)
		c.Range(2, "source_scan_type", &h.SourceScanType, first, last)
		c.Flag("duplicate_flag", &h.DuplicateFlag)
	} else {
		c.Infer("pic_struct", &h.PicStruct, 0)
		c.Infer("source_scan_type", &h.SourceScanType, usual)
		c.Infer("duplicate_flag", &h.DuplicateFlag, false)
	}

	hrd := &sps.VUI.HRDParameters
	if !sps.VUI.HRDParametersPresentFlag || !hrd.isPresent() {
		return
	}
	c.U(hrd.AuCPBRemovalDelayLengthMinus1+1, "au_cpb_removal_delay_minus1", &h.AuCPBRemovalDelayMinus1)
	c.U(hrd.DPBOutputDelayLengthMinus1+1, "pic_dpb_output_delay", &h.PicDPBOutputDelay)
	if hrd.SubPicHRDParamsPresentFlag {
		c.U(hrd.DPBOutputDelayDuLengthMinus1+1, "pic_dpb_output_du_delay", &h.PicDPBOutputDuDelay)
		if hrd.SubPicCPBParamsInPicTimingSEIFlag {
			h.codeUnits(c, sps, hrd.DuCPBRemovalDelayIncrementLengthMinus1+1)
		}
	}
}

// codeUnits codes the times of the parts of the picture.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set.
//   - size: the number of bits in a time.
func (h *RawPictureTiming) codeUnits(c *cbs.Coder, sps *RawSPS, size int) {
	width, height := sps.blocks()
	last := mostSegments - 1
	if width*height > 0 {
		last = min(last, width*height-1)
	}
	c.UE("num_decoding_units_minus1", &h.NumDecodingUnitsMinus1, 0, last)
	c.Flag("du_common_cpb_removal_delay_flag", &h.DuCommonCPBRemovalDelayFlag)
	if h.DuCommonCPBRemovalDelayFlag {
		c.U(size, "du_common_cpb_removal_delay_increment_minus1", &h.DuCommonCPBRemovalDelayIncrementMinus1)
	}
	for i := range cbs.Sized(c, &h.DecodingUnits, h.NumDecodingUnitsMinus1+1) {
		unit := &h.DecodingUnits[i]
		c.UE("num_nalus_in_du_minus1", &unit.NumNALUsInDuMinus1, 0, mostSegments, i)
		if !h.DuCommonCPBRemovalDelayFlag && i < h.NumDecodingUnitsMinus1 {
			c.U(size, "du_cpb_removal_delay_increment_minus1", &unit.DuCPBRemovalDelayIncrementMinus1, i)
		}
	}
}

// RawPanScan contains the parts of the picture for a display with a different shape.
type RawPanScan struct {
	h2645.RawPanScan
	PersistenceFlag bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawPanScan) code(c *cbs.Coder) {
	h.RawPanScan.Code(c, func() { c.Flag("pan_scan_rect_persistence_flag", &h.PersistenceFlag) })
}

// RawRecoveryPoint tells after which picture a decoder that starts here shows correct pictures.
type RawRecoveryPoint struct {
	RecoveryPOCCnt                 int
	ExactMatchFlag, BrokenLinkFlag bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawRecoveryPoint) code(c *cbs.Coder) {
	c.Heading("Recovery Point")
	c.SE("recovery_poc_cnt", &h.RecoveryPOCCnt, math.MinInt16, math.MaxInt16)
	c.Flag("exact_match_flag", &h.ExactMatchFlag)
	c.Flag("broken_link_flag", &h.BrokenLinkFlag)
}

// RawDisplayOrientation contains the rotation of the picture that a player must do.
type RawDisplayOrientation struct {
	h2645.RawRotation
	PersistenceFlag bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplayOrientation) code(c *cbs.Coder) {
	h.RawRotation.Code(c, func() { c.Flag("display_orientation_persistence_flag", &h.PersistenceFlag) })
}

// RawActiveParameterSets contains the numbers of the parameter sets of the next pictures.
type RawActiveParameterSets struct {
	ActiveVideoParameterSetID int
	SelfContainedCVSFlag      bool
	NoParameterSetUpdateFlag  bool
	NumSPSIDsMinus1           int
	ActiveSeqParameterSetID   [mostSPS]int
	LayerSPSIdx               [mostLayerCount]int
}

// code codes the elements. After it, the sets are active.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawActiveParameterSets) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Active Parameter Sets")
	c.U(4, "active_video_parameter_set_id", &h.ActiveVideoParameterSetID)
	vps := s.findVPS(c, h.ActiveVideoParameterSetID)
	c.Flag("self_contained_cvs_flag", &h.SelfContainedCVSFlag)
	c.Flag("no_parameter_set_update_flag", &h.NoParameterSetUpdateFlag)
	c.UE("num_sps_ids_minus1", &h.NumSPSIDsMinus1, 0, mostSPS-1)
	for i := range h.NumSPSIDsMinus1 + 1 {
		c.UE("active_seq_parameter_set_id", &h.ActiveSeqParameterSetID[i], 0, mostSPS-1, i)
	}
	first := 0
	if vps.BaseLayerInternalFlag {
		first = 1
	}
	for i := first; i <= vps.MaxLayersMinus1; i++ {
		c.UE("layer_sps_idx", &h.LayerSPSIdx[i], 0, h.NumSPSIDsMinus1, i)
	}
	if first == 0 {
		s.activeSPS = s.sps[h.ActiveSeqParameterSetID[h.LayerSPSIdx[0]]]
	}
}

// RawPictureHash contains the hash of each component of the picture.
type RawPictureHash struct {
	HashType        int
	PictureMD5      [3][16]byte
	PictureCRC      [3]int
	PictureChecksum [3]int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - sps: the parameter set.
func (h *RawPictureHash) code(c *cbs.Coder, sps *RawSPS) {
	c.Range(8, "hash_type", &h.HashType, 0, 2)
	components := 3
	if sps.ChromaFormatIDC == 0 {
		components = 1
	}
	for component := range components {
		switch h.HashType {
		case 0:
			for i, value := range h.PictureMD5[component] {
				value := int(value)
				c.U(8, "picture_md5", &value, component, i)
				h.PictureMD5[component][i] = byte(value)
			}
		case 1:
			c.U(16, "picture_crc", &h.PictureCRC[component], component)
		case 2:
			c.U(32, "picture_checksum", &h.PictureChecksum[component], component)
		}
	}
}

// RawTimeCode contains the times of day of the fields or the frames in a picture.
type RawTimeCode struct {
	NumClockTs int
	Timestamps [3]RawClockTimestamp
}

// RawClockTimestamp contains one time of day.
type RawClockTimestamp struct {
	Flag                                   bool
	UnitsFieldBasedFlag                    bool
	CountingType                           int
	FullTimestampFlag, DiscontinuityFlag   bool
	CntDroppedFlag                         bool
	NFrames                                int
	SecondsFlag, MinutesFlag, HoursFlag    bool
	SecondsValue, MinutesValue, HoursValue int
	TimeOffsetLength, TimeOffsetValue      int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawTimeCode) code(c *cbs.Coder) {
	c.Heading("Time Code")
	c.Range(2, "num_clock_ts", &h.NumClockTs, 1, 3)
	for i := range h.NumClockTs {
		t := &h.Timestamps[i]
		c.Flag("clock_timestamp_flag", &t.Flag, i)
		if t.Flag {
			t.code(c, i)
		}
	}
}

// code codes the elements after the flag.
//
// Parameters:
//   - c: the coder.
//   - i: the index of the time.
func (h *RawClockTimestamp) code(c *cbs.Coder, i int) {
	c.Flag("units_field_based_flag", &h.UnitsFieldBasedFlag, i)
	c.Range(5, "counting_type", &h.CountingType, 0, 6, i)
	c.Flag("full_timestamp_flag", &h.FullTimestampFlag, i)
	c.Flag("discontinuity_flag", &h.DiscontinuityFlag, i)
	c.Flag("cnt_dropped_flag", &h.CntDroppedFlag, i)
	c.U(9, "n_frames", &h.NFrames, i)
	// has codes the flag for the next part of the time. A full timestamp has all parts and no flags.
	has := func(name string, flag *bool) bool {
		if !h.FullTimestampFlag {
			c.Flag(name, flag, i)
		}
		return h.FullTimestampFlag || *flag
	}
	if has("seconds_flag", &h.SecondsFlag) {
		c.Range(6, "seconds_value", &h.SecondsValue, 0, 59, i)
		if has("minutes_flag", &h.MinutesFlag) {
			c.Range(6, "minutes_value", &h.MinutesValue, 0, 59, i)
			if has("hours_flag", &h.HoursFlag) {
				c.Range(5, "hours_value", &h.HoursValue, 0, 23, i)
			}
		}
	}
	c.U(5, "time_offset_length", &h.TimeOffsetLength, i)
	if h.TimeOffsetLength > 0 {
		c.S(h.TimeOffsetLength, "time_offset_value", &h.TimeOffsetValue, i)
	} else {
		c.Infer("time_offset_value", &h.TimeOffsetValue, 0)
	}
}

// RawAlphaChannel tells how to use a layer with the transparency.
type RawAlphaChannel struct {
	CancelFlag                       bool
	UseIDC                           int
	BitDepthMinus8                   int
	TransparentValue, OpaqueValue    int
	IncrFlag, ClipFlag, ClipTypeFlag bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawAlphaChannel) code(c *cbs.Coder) {
	c.Heading("Alpha Channel Information")
	c.Flag("alpha_channel_cancel_flag", &h.CancelFlag)
	if h.CancelFlag {
		c.Infer("alpha_channel_use_idc", &h.UseIDC, 2)
		c.Infer("alpha_channel_incr_flag", &h.IncrFlag, false)
		c.Infer("alpha_channel_clip_flag", &h.ClipFlag, false)
		return
	}
	c.U(3, "alpha_channel_use_idc", &h.UseIDC)
	c.U(3, "alpha_channel_bit_depth_minus8", &h.BitDepthMinus8)
	c.U(h.BitDepthMinus8+9, "alpha_transparent_value", &h.TransparentValue)
	c.U(h.BitDepthMinus8+9, "alpha_opaque_value", &h.OpaqueValue)
	c.Flag("alpha_channel_incr_flag", &h.IncrFlag)
	c.Flag("alpha_channel_clip_flag", &h.ClipFlag)
	if h.ClipFlag {
		c.Flag("alpha_channel_clip_type_flag", &h.ClipTypeFlag)
	}
}

// RawReferenceDisplays contains the displays that a stream with depth is for.
type RawReferenceDisplays struct {
	PrecRefDisplayWidth    int
	RefViewingDistanceFlag bool
	PrecRefViewingDist     int
	NumRefDisplaysMinus1   int
	Displays               [32]RawReferenceDisplay
	ExtensionFlag          bool
}

// RawReferenceDisplay contains the size of a display and the distance of the person from it.
type RawReferenceDisplay struct {
	LeftViewID, RightViewID    int
	Width, Distance            RawFloat
	AdditionalShiftPresentFlag bool
	NumSampleShiftPlus512      int
}

// RawFloat is a number that has an exponent.
type RawFloat struct{ Exponent, Mantissa int }

// code codes the number.
//
// Parameters:
//   - c: the coder.
//   - exponent, mantissa: the names of the elements.
//   - precision: selects the number of bits in the mantissa.
//   - i: the index of the display.
func (h *RawFloat) code(c *cbs.Coder, exponent, mantissa string, precision, i int) {
	c.Range(6, exponent, &h.Exponent, 0, 62, i)
	size := max(0, max(h.Exponent, 1)+precision-31)
	switch {
	case size > 32:
		c.Fail("the element %s has %d bits, but the port supports only 32", mantissa, size)
	case size > 0:
		c.U(size, mantissa, &h.Mantissa, i)
	default:
		c.Infer(mantissa, &h.Mantissa, 0)
	}
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawReferenceDisplays) code(c *cbs.Coder) {
	const mostView = 1<<15 - 1
	c.Heading("Three Dimensional Reference Displays Information")
	c.UE("prec_ref_display_width", &h.PrecRefDisplayWidth, 0, 31)
	c.Flag("ref_viewing_distance_flag", &h.RefViewingDistanceFlag)
	if h.RefViewingDistanceFlag {
		c.UE("prec_ref_viewing_dist", &h.PrecRefViewingDist, 0, 31)
	}
	c.UE("num_ref_displays_minus1", &h.NumRefDisplaysMinus1, 0, len(h.Displays)-1)
	for i := range h.NumRefDisplaysMinus1 + 1 {
		d := &h.Displays[i]
		c.UE("left_view_id", &d.LeftViewID, 0, mostView, i)
		c.UE("right_view_id", &d.RightViewID, 0, mostView, i)
		d.Width.code(c, "exponent_ref_display_width", "mantissa_ref_display_width", h.PrecRefDisplayWidth, i)
		if h.RefViewingDistanceFlag {
			d.Distance.code(c, "exponent_ref_viewing_distance", "mantissa_ref_viewing_distance", h.PrecRefViewingDist, i)
		}
		c.Flag("additional_shift_present_flag", &d.AdditionalShiftPresentFlag, i)
		if d.AdditionalShiftPresentFlag {
			c.U(10, "num_sample_shift_plus512", &d.NumSampleShiftPlus512, i)
		}
	}
	c.Flag("three_dimensional_reference_displays_extension_flag", &h.ExtensionFlag)
}
