// Syntax of the messages of H.264 and HEVC that are almost equal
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

// Ported to Go from libavcodec/cbs_h264_syntax_template.c and libavcodec/cbs_h265_syntax_template.c in FFmpeg 9.1.

package h2645

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
)

// RawPanScan contains the parts of the picture for a display with a different shape.
type RawPanScan struct {
	ID         int
	CancelFlag bool
	CntMinus1  int
	Rects      [3]RawPanScanRect
}

// RawPanScanRect contains the position of one part of the picture.
type RawPanScanRect struct{ LeftOffset, RightOffset, TopOffset, BottomOffset int }

// Code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - last: codes the last element. It is different in each codec.
func (h *RawPanScan) Code(c *cbs.Coder, last func()) {
	c.Heading("Pan-Scan Rectangle")
	c.UE("pan_scan_rect_id", &h.ID, 0, cbs.MaxUE)
	c.Flag("pan_scan_rect_cancel_flag", &h.CancelFlag)
	if h.CancelFlag {
		return
	}
	c.UE("pan_scan_cnt_minus1", &h.CntMinus1, 0, 2)
	for i := range h.CntMinus1 + 1 {
		rect := &h.Rects[i]
		c.SE("pan_scan_rect_left_offset", &rect.LeftOffset, -math.MaxInt32, math.MaxInt32, i)
		c.SE("pan_scan_rect_right_offset", &rect.RightOffset, -math.MaxInt32, math.MaxInt32, i)
		c.SE("pan_scan_rect_top_offset", &rect.TopOffset, -math.MaxInt32, math.MaxInt32, i)
		c.SE("pan_scan_rect_bottom_offset", &rect.BottomOffset, -math.MaxInt32, math.MaxInt32, i)
	}
	last()
}

// RawRotation contains the rotation of the picture that a player must do.
type RawRotation struct {
	CancelFlag            bool
	HorFlip, VerFlip      bool
	AnticlockwiseRotation int // The unit is 1/65536 of a turn.
}

// Code codes the elements.
//
// Parameters:
//   - c, last: refer to [RawPanScan.Code].
func (h *RawRotation) Code(c *cbs.Coder, last func()) {
	c.Heading("Display Orientation")
	c.Flag("display_orientation_cancel_flag", &h.CancelFlag)
	if h.CancelFlag {
		return
	}
	c.Flag("hor_flip", &h.HorFlip)
	c.Flag("ver_flip", &h.VerFlip)
	c.U(16, "anticlockwise_rotation", &h.AnticlockwiseRotation)
	last()
}
