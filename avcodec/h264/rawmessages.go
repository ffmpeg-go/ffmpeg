// Syntax of the messages of H.264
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

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
)

// mostPeriod is the largest number of pictures for the repetition period of a message.
const mostPeriod = 16384

// RawSEI contains the messages of a unit.
type RawSEI struct {
	RawNALUnitHeader
	h2645.MessageList
}

// payloads returns the syntax of the messages.
func (s *syntax) payloads() h2645.Payloads {
	return h2645.Payloads{
		h2645.MessageBufferingPeriod:    h2645.PayloadOf(func(c *cbs.Coder, h *RawBufferingPeriod) { h.code(c, &s.sets) }),
		h2645.MessagePictureTiming:      h2645.PayloadOf(func(c *cbs.Coder, h *RawPictureTiming) { h.code(c, &s.sets) }),
		h2645.MessagePanScan:            h2645.PayloadOf(func(c *cbs.Coder, h *RawPanScan) { h.code(c) }),
		h2645.MessageRecoveryPoint:      h2645.PayloadOf(func(c *cbs.Coder, h *RawRecoveryPoint) { h.code(c) }),
		h2645.MessageFramePacking:       h2645.PayloadOf(func(c *cbs.Coder, h *RawFramePacking) { h.code(c) }),
		h2645.MessageDisplayOrientation: h2645.PayloadOf(func(c *cbs.Coder, h *RawDisplayOrientation) { h.code(c) }),
		h2645.MessageFilmGrain: h2645.PayloadOf(func(c *cbs.Coder, h *h2645.RawFilmGrain) {
			h.CodeH264(c, func() h2645.GrainFormat { return s.sets.likelySPS(c).grainFormat() })
		}),
	}
}

// RawDelays contains the first times of a buffering period, for each buffer of a model.
type RawDelays struct{ InitialCPBRemovalDelay, InitialCPBRemovalDelayOffset [mostBuffers]int }

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - hrd: the parameters of the model.
func (h *RawDelays) code(c *cbs.Coder, hrd *RawHRD) {
	size := hrd.InitialCPBRemovalDelayLengthMinus1 + 1
	for i := range hrd.CPBCntMinus1 + 1 {
		c.Range(size, "initial_cpb_removal_delay", &h.InitialCPBRemovalDelay[i], 1, 1<<uint(size)-1, i)
		c.U(size, "initial_cpb_removal_delay_offset", &h.InitialCPBRemovalDelayOffset[i], i)
	}
}

// RawBufferingPeriod tells how a model of a decoder starts.
type RawBufferingPeriod struct {
	SeqParameterSetID int
	NAL, VCL          RawDelays
}

// code codes the elements. After it, the parameter set is active.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawBufferingPeriod) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Buffering Period")
	c.UE("seq_parameter_set_id", &h.SeqParameterSetID, 0, mostSPS-1)
	s.activeSPS = s.findSPS(c, h.SeqParameterSetID)
	if vui := &s.activeSPS.VUI; vui.NALHRDParametersPresentFlag {
		h.NAL.code(c, &vui.NALHRDParameters)
	}
	if vui := &s.activeSPS.VUI; vui.VCLHRDParametersPresentFlag {
		h.VCL.code(c, &vui.VCLHRDParameters)
	}
}

// RawClockTimestamp contains the time of day of a field or a frame.
type RawClockTimestamp struct {
	CtType                                 int
	NuitFieldBasedFlag                     bool
	CountingType                           int
	FullTimestampFlag, DiscontinuityFlag   bool
	CntDroppedFlag                         bool
	NFrames                                int
	SecondsFlag, MinutesFlag, HoursFlag    bool
	SecondsValue, MinutesValue, HoursValue int
	TimeOffset                             int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - offsetSize: the number of bits in the offset.
func (h *RawClockTimestamp) code(c *cbs.Coder, offsetSize int) {
	c.Range(2, "ct_type", &h.CtType, 0, 2)
	c.Flag("nuit_field_based_flag", &h.NuitFieldBasedFlag)
	c.Range(5, "counting_type", &h.CountingType, 0, 6)
	c.Flag("full_timestamp_flag", &h.FullTimestampFlag)
	c.Flag("discontinuity_flag", &h.DiscontinuityFlag)
	c.Flag("cnt_dropped_flag", &h.CntDroppedFlag)
	c.U(8, "n_frames", &h.NFrames)
	// has codes the flag for the next part of the time. A full timestamp has all parts and no flags.
	has := func(name string, flag *bool) bool {
		if !h.FullTimestampFlag {
			c.Flag(name, flag)
		}
		return h.FullTimestampFlag || *flag
	}
	if has("seconds_flag", &h.SecondsFlag) {
		c.Range(6, "seconds_value", &h.SecondsValue, 0, 59)
		if has("minutes_flag", &h.MinutesFlag) {
			c.Range(6, "minutes_value", &h.MinutesValue, 0, 59)
			if has("hours_flag", &h.HoursFlag) {
				c.Range(5, "hours_value", &h.HoursValue, 0, 23)
			}
		}
	}
	if offsetSize > 0 {
		c.S(offsetSize, "time_offset", &h.TimeOffset)
	} else {
		c.Infer("time_offset", &h.TimeOffset, 0)
	}
}

// RawPictureTiming contains the time and the structure of a picture.
type RawPictureTiming struct {
	CPBRemovalDelay, DPBOutputDelay int
	PicStruct                       int
	ClockTimestampFlag              [3]bool
	Timestamp                       [3]RawClockTimestamp
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - s: the parameter sets.
func (h *RawPictureTiming) code(c *cbs.Coder, s *rawSets) {
	c.Heading("Picture Timing")
	vui := &s.likelySPS(c).VUI
	offsetSize := 24
	if hrd := vui.hrd(); hrd != nil {
		c.U(hrd.CPBRemovalDelayLengthMinus1+1, "cpb_removal_delay", &h.CPBRemovalDelay)
		c.U(hrd.DPBOutputDelayLengthMinus1+1, "dpb_output_delay", &h.DPBOutputDelay)
		offsetSize = hrd.TimeOffsetLength
	}
	if vui.PicStructPresentFlag {
		timestamps := [...]int{
			pictureFrame: 1, pictureTopField: 1, pictureBottomField: 1, pictureTopBottom: 2, pictureBottomTop: 2,
			pictureTopBottomTop: 3, pictureBottomTopBottom: 3, pictureTwoTimes: 2, pictureThreeTimes: 3,
		}
		c.Range(4, "pic_struct", &h.PicStruct, 0, len(timestamps)-1)
		for i := range timestamps[h.PicStruct] {
			c.Flag("clock_timestamp_flag", &h.ClockTimestampFlag[i], i)
			if h.ClockTimestampFlag[i] {
				h.Timestamp[i].code(c, offsetSize)
			}
		}
	}
}

// RawPanScan contains the parts of the picture for a display with a different shape.
type RawPanScan struct {
	h2645.RawPanScan
	RepetitionPeriod int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawPanScan) code(c *cbs.Coder) {
	h.RawPanScan.Code(c, func() { c.UE("pan_scan_rect_repetition_period", &h.RepetitionPeriod, 0, mostPeriod) })
}

// RawRecoveryPoint tells after how many frames a decoder that starts here shows correct pictures.
type RawRecoveryPoint struct {
	RecoveryFrameCnt               int
	ExactMatchFlag, BrokenLinkFlag bool
	ChangingSliceGroupIDC          int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawRecoveryPoint) code(c *cbs.Coder) {
	c.Heading("Recovery Point")
	c.UE("recovery_frame_cnt", &h.RecoveryFrameCnt, 0, math.MaxUint16)
	c.Flag("exact_match_flag", &h.ExactMatchFlag)
	c.Flag("broken_link_flag", &h.BrokenLinkFlag)
	c.Range(2, "changing_slice_group_idc", &h.ChangingSliceGroupIDC, 0, 2)
}

// RawFramePacking describes a stream that has two views in each picture.
type RawFramePacking struct {
	ID                                               int
	CancelFlag                                       bool
	Type                                             int
	QuincunxSamplingFlag                             bool
	ContentInterpretationType                        int
	SpatialFlippingFlag, Frame0FlippedFlag           bool
	FieldViewsFlag, CurrentFrameIsFrame0Flag         bool
	Frame0SelfContainedFlag, Frame1SelfContainedFlag bool
	Frame0GridPositionX, Frame0GridPositionY         int
	Frame1GridPositionX, Frame1GridPositionY         int
	RepetitionPeriod                                 int
	ExtensionFlag                                    bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawFramePacking) code(c *cbs.Coder) {
	const alternatingFrames = 5
	c.Heading("Frame Packing Arrangement")
	c.UE("frame_packing_arrangement_id", &h.ID, 0, math.MaxInt32)
	c.Flag("frame_packing_arrangement_cancel_flag", &h.CancelFlag)
	if !h.CancelFlag {
		c.Range(7, "frame_packing_arrangement_type", &h.Type, 0, 7)
		c.Flag("quincunx_sampling_flag", &h.QuincunxSamplingFlag)
		c.Range(6, "content_interpretation_type", &h.ContentInterpretationType, 0, 2)
		c.Flag("spatial_flipping_flag", &h.SpatialFlippingFlag)
		c.Flag("frame0_flipped_flag", &h.Frame0FlippedFlag)
		c.Flag("field_views_flag", &h.FieldViewsFlag)
		c.Flag("current_frame_is_frame0_flag", &h.CurrentFrameIsFrame0Flag)
		c.Flag("frame0_self_contained_flag", &h.Frame0SelfContainedFlag)
		c.Flag("frame1_self_contained_flag", &h.Frame1SelfContainedFlag)
		if !h.QuincunxSamplingFlag && h.Type != alternatingFrames {
			c.U(4, "frame0_grid_position_x", &h.Frame0GridPositionX)
			c.U(4, "frame0_grid_position_y", &h.Frame0GridPositionY)
			c.U(4, "frame1_grid_position_x", &h.Frame1GridPositionX)
			c.U(4, "frame1_grid_position_y", &h.Frame1GridPositionY)
		}
		c.Fixed(8, "frame_packing_arrangement_reserved_byte", 0)
		c.UE("frame_packing_arrangement_repetition_period", &h.RepetitionPeriod, 0, mostPeriod)
	}
	c.Flag("frame_packing_arrangement_extension_flag", &h.ExtensionFlag)
}

// RawDisplayOrientation contains the rotation of the picture that a player must do.
type RawDisplayOrientation struct {
	h2645.RawRotation
	RepetitionPeriod int
	ExtensionFlag    bool
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplayOrientation) code(c *cbs.Coder) {
	h.RawRotation.Code(c, func() {
		c.UE("display_orientation_repetition_period", &h.RepetitionPeriod, 0, mostPeriod)
		c.Flag("display_orientation_extension_flag", &h.ExtensionFlag)
	})
}
