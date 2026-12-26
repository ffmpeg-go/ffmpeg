// Descriptions of the information about video frames
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_showinfo.c in FFmpeg 9.1.

package avcodec

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// float returns the value of a number in side data.
func (r SideRational) float() float64 { return r.Rational().Float() }

// Describe implements [avutil.FrameDescriber].
func (s FrameStereo3D) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	text := "type - " + s.Type.String()
	if s.Flags&1 != 0 {
		text += " (inverted)"
	}
	text += fmt.Sprintf(", view - %s, primary_eye - %s", s.View, s.PrimaryEye)
	if s.Baseline != 0 {
		text += fmt.Sprintf(", baseline: %d", s.Baseline)
	}
	if r := s.DisparityAdjustment; r.Num != 0 && r.Den != 0 {
		text += fmt.Sprintf(", horizontal_disparity_adjustment: %0.4f", r.float())
	}
	if r := s.FieldOfView; r.Num != 0 && r.Den != 0 {
		text += fmt.Sprintf(", horizontal_field_of_view: %0.3f", r.float())
	}
	return text
}

// Describe implements [avutil.FrameDescriber].
func (m FrameDisplayMatrix) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	return avutil.Format("rotation of %.2f degrees", m.Rotation())
}

// Describe implements [avutil.FrameDescriber].
func (a FrameAmbientViewing) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	return avutil.Format("ambient_illuminance=%f, ambient_light_x=%f, ambient_light_y=%f",
		a.Illuminance.float(), a.X.float(), a.Y.float())
}

// Describe implements [avutil.FrameDescriber].
func (d FrameMasteringDisplay) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	red, green, blue, white := d.Primaries[0], d.Primaries[1], d.Primaries[2], d.WhitePoint
	return avutil.Format("has_primaries:%d has_luminance:%d r(%5.4f,%5.4f) g(%5.4f,%5.4f) b(%5.4f %5.4f) wp(%5.4f, %5.4f) "+
		"min_luminance=%f, max_luminance=%f", d.HasPrimaries, d.HasLuminance,
		red[0].float(), red[1].float(), green[0].float(), green[1].float(), blue[0].float(), blue[1].float(),
		white[0].float(), white[1].float(), d.MinLuminance.float(), d.MaxLuminance.float())
}

// Describe implements [avutil.FrameDescriber].
func (g FrameGainMap) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	text := avutil.Format("version=%d, nb_channels=%d, use_base_color_space=%d, base_hdr_headroom=%f, alternate_hdr_headroom=%f, channels={ ",
		g.Version, g.ChannelCount, g.BaseColors, g.BaseRoom.float(), g.AlternateRoom.float())
	for _, c := range g.Channels[:g.ChannelCount] {
		text += avutil.Format("{ gain_map_min=%f, gain_map_max=%f, gamma=%f, base_offset=%f, alternate_offset=%f } ",
			c.Min.float(), c.Max.float(), c.Gamma.float(), c.BaseOffset.float(), c.AlternateOffset.float())
	}
	return text + "}"
}

// Describe implements [avutil.FrameDescriber].
func (c FrameContentLight) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	return fmt.Sprintf("MaxCLL=%d, MaxFALL=%d", c.Max, c.MaxAverage)
}

// Describe implements [avutil.FrameDescriber].
func (a FrameActiveFormat) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	return fmt.Sprintf("value of %d", a.Format)
}

// describeSize is the description of data for which FFmpeg shows only the size.
//
// Parameters:
//   - data: the data.
func describeSize(data string) string { return fmt.Sprintf("(%d bytes)", len(data)) }

// Describe implements [avutil.FrameDescriber].
func (c FrameCaptions) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	return describeSize(c.Data)
}

// Describe implements [avutil.FrameDescriber].
func (e FrameEnhancement) Describe(*avutil.Frame, avutil.DescribeOptions) string {
	return describeSize(e.Data)
}

// Describe implements [avutil.FrameDescriber].
func (u FrameUserData) Describe(_ *avutil.Frame, o avutil.DescribeOptions) string {
	const size = 16 // The size of the identifier.
	if len(u.Data) < size {
		return fmt.Sprintf("invalid data (%d < UUID(%d-bytes))", len(u.Data), size)
	}
	id := u.Data[:size]
	var text strings.Builder
	fmt.Fprintf(&text, "UUID=%x-%x-%x-%x-%x\nUser Data=", id[:4], id[4:6], id[6:8], id[8:10], id[10:])
	for _, c := range []byte(u.Data[size:]) {
		switch {
		case !o.Characters:
			fmt.Fprintf(&text, "%02x", c)
		case c >= ' ' && c <= '~':
			text.WriteByte(c)
		default:
			fmt.Fprintf(&text, "\\x%02x", c)
		}
	}
	return text.String() + "\n"
}

// Describe implements [avutil.FrameDescriber].
func (t FrameTimecodes) Describe(_ *avutil.Frame, o avutil.DescribeOptions) string {
	texts := make([]string, t.Count)
	for i := range texts {
		texts[i] = "timecode - " + t.Codes[i].Text(o.Rate)
	}
	return strings.Join(texts, ", ")
}

// Describe implements [avutil.FrameDescriber]. FFmpeg shows only the size.
func (FramePanScan) Describe(*avutil.Frame, avutil.DescribeOptions) string { return "(24 bytes)" }

// String returns the time with hours, minutes, seconds and frames.
func (t FrameGroupTimecode) String() string {
	const isDrop = 1 << 24 // The count of the frames skips some numbers to agree with the clock.
	separator := ':'
	if t.Code&isDrop != 0 {
		separator = ';'
	}
	return fmt.Sprintf("%02d:%02d:%02d%c%02d", t.Code>>19&0x1F, t.Code>>13&0x3F, t.Code>>6&0x3F, separator, t.Code&0x3F)
}

// Describe implements [avutil.FrameDescriber].
func (t FrameGroupTimecode) Describe(*avutil.Frame, avutil.DescribeOptions) string { return t.String() }
