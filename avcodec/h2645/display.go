// Usability information of H.264 and HEVC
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

// Ported to Go from libavcodec/cbs_h264_syntax_template.c, libavcodec/cbs_h265_syntax_template.c,
// libavcodec/bsf/h264_metadata.c and libavcodec/bsf/h265_metadata.c in FFmpeg 9.1.

package h2645

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// RawDisplay contains the first part of the usability information (VUI) of a sequence: the shape of the pixels, the colors,
// and the positions of the chroma samples.
type RawDisplay struct {
	AspectRatioInfoPresentFlag bool
	AspectRatioIDC             int
	SARWidth, SARHeight        int

	OverscanInfoPresentFlag, OverscanAppropriateFlag bool

	VideoSignalTypePresentFlag                                   bool
	VideoFormat                                                  int
	VideoFullRangeFlag                                           bool
	ColourDescriptionPresentFlag                                 bool
	ColourPrimaries, TransferCharacteristics, MatrixCoefficients int

	ChromaLocInfoPresentFlag                                    bool
	ChromaSampleLocTypeTopField, ChromaSampleLocTypeBottomField int
}

const (
	customAspect      = 255 // The code for a shape of the pixels that has its own numbers.
	unknownColor      = 2
	unspecifiedFormat = 5
)

// Code codes the elements.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplay) Code(c *cbs.Coder) {
	c.Flag("aspect_ratio_info_present_flag", &h.AspectRatioInfoPresentFlag)
	if h.AspectRatioInfoPresentFlag {
		c.U(8, "aspect_ratio_idc", &h.AspectRatioIDC)
		if h.AspectRatioIDC == customAspect {
			c.U(16, "sar_width", &h.SARWidth)
			c.U(16, "sar_height", &h.SARHeight)
		}
	} else {
		c.Infer("aspect_ratio_idc", &h.AspectRatioIDC, 0)
	}

	c.Flag("overscan_info_present_flag", &h.OverscanInfoPresentFlag)
	if h.OverscanInfoPresentFlag {
		c.Flag("overscan_appropriate_flag", &h.OverscanAppropriateFlag)
	}

	c.Flag("video_signal_type_present_flag", &h.VideoSignalTypePresentFlag)
	if h.VideoSignalTypePresentFlag {
		c.U(3, "video_format", &h.VideoFormat)
		c.Flag("video_full_range_flag", &h.VideoFullRangeFlag)
		c.Flag("colour_description_present_flag", &h.ColourDescriptionPresentFlag)
		if h.ColourDescriptionPresentFlag {
			c.U(8, "colour_primaries", &h.ColourPrimaries)
			c.U(8, "transfer_characteristics", &h.TransferCharacteristics)
			c.U(8, "matrix_coefficients", &h.MatrixCoefficients)
		} else {
			h.inferColors(c)
		}
	} else {
		h.inferSignal(c)
	}

	c.Flag("chroma_loc_info_present_flag", &h.ChromaLocInfoPresentFlag)
	if h.ChromaLocInfoPresentFlag {
		c.UE("chroma_sample_loc_type_top_field", &h.ChromaSampleLocTypeTopField, 0, 5)
		c.UE("chroma_sample_loc_type_bottom_field", &h.ChromaSampleLocTypeBottomField, 0, 5)
	} else {
		h.inferChromaLocation(c)
	}
}

// Infer gives the elements the values for a sequence without usability information.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplay) Infer(c *cbs.Coder) {
	c.Infer("aspect_ratio_idc", &h.AspectRatioIDC, 0)
	h.inferSignal(c)
	h.inferChromaLocation(c)
}

// inferSignal gives the elements for the format of the video their usual values.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplay) inferSignal(c *cbs.Coder) {
	c.Infer("video_format", &h.VideoFormat, unspecifiedFormat)
	c.Infer("video_full_range_flag", &h.VideoFullRangeFlag, false)
	h.inferColors(c)
}

// inferColors gives the elements for the colors their usual values.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplay) inferColors(c *cbs.Coder) {
	c.Infer("colour_primaries", &h.ColourPrimaries, unknownColor)
	c.Infer("transfer_characteristics", &h.TransferCharacteristics, unknownColor)
	c.Infer("matrix_coefficients", &h.MatrixCoefficients, unknownColor)
}

// inferChromaLocation gives the elements for the positions of the chroma samples their usual values.
//
// Parameters:
//   - c: the coder.
func (h *RawDisplay) inferChromaLocation(c *cbs.Coder) {
	c.Infer("chroma_sample_loc_type_top_field", &h.ChromaSampleLocTypeTopField, 0)
	c.Infer("chroma_sample_loc_type_bottom_field", &h.ChromaSampleLocTypeBottomField, 0)
}

// Change contains the options that the filters h264_metadata and hevc_metadata have in common. They change a sequence
// parameter set. A negative number keeps the value of the stream.
type Change struct {
	aspect                      avutil.Rational
	videoFormat, fullRange      int
	primaries, transfer, matrix int
	chromaLocation              int
	tickRate                    avutil.Rational

	Left, Right, Top, Bottom int // The numbers of samples that are not visible at each side.
}

// ChangeOptions contains the names of the options of a [Change].
var ChangeOptions = []string{
	"sample_aspect_ratio", "video_format", "video_full_range_flag", "colour_primaries", "transfer_characteristics",
	"matrix_coefficients", "chroma_sample_loc_type", "tick_rate", "crop_left", "crop_right", "crop_top", "crop_bottom",
}

// NewChange reads the options of a [Change].
//
// Parameters:
//   - options: the options.
//   - mostSamples: the largest width and height of a picture.
func NewChange(options *avutil.Options, mostSamples int) Change {
	number := func(name string, most int) int { return options.Int(name, -1, -1, most) }
	return Change{
		aspect:         avutil.Option(options, "sample_aspect_ratio", avutil.Rational{}, avutil.ParseRational),
		videoFormat:    number("video_format", 7),
		fullRange:      number("video_full_range_flag", 1),
		primaries:      number("colour_primaries", 255),
		transfer:       number("transfer_characteristics", 255),
		matrix:         number("matrix_coefficients", 255),
		chromaLocation: number("chroma_sample_loc_type", 5),
		tickRate:       avutil.Option(options, "tick_rate", avutil.Rational{}, avutil.ParseRational),
		Left:           number("crop_left", mostSamples),
		Right:          number("crop_right", mostSamples),
		Top:            number("crop_top", mostSamples),
		Bottom:         number("crop_bottom", mostSamples),
	}
}

// Set changes an element if the option for it is not negative.
//
// Parameters:
//   - target: the element.
//   - value: the value of the option.
func Set(target *int, value int) (changed bool) {
	if value >= 0 {
		*target = value
	}
	return value >= 0
}

// Display changes the usability information. The result tells if there was a change. Then the sequence must have this
// information.
//
// Parameters:
//   - h: the information.
func (o *Change) Display(h *RawDisplay) (changed bool) {
	if o.aspect.Num != 0 && o.aspect.Den != 0 {
		aspect, _ := avutil.Reduce(int64(o.aspect.Num), int64(o.aspect.Den), math.MaxUint16)
		if h.AspectRatioIDC = nal.AspectCode(aspect); h.AspectRatioIDC <= 0 {
			h.AspectRatioIDC, h.SARWidth, h.SARHeight = customAspect, aspect.Num, aspect.Den
		}
		h.AspectRatioInfoPresentFlag, changed = true, true
	}
	hasColors := Set(&h.ColourPrimaries, o.primaries)
	hasColors = Set(&h.TransferCharacteristics, o.transfer) || hasColors
	hasColors = Set(&h.MatrixCoefficients, o.matrix) || hasColors
	h.ColourDescriptionPresentFlag = h.ColourDescriptionPresentFlag || hasColors
	if o.fullRange >= 0 {
		h.VideoFullRangeFlag = o.fullRange > 0
	}
	if Set(&h.VideoFormat, o.videoFormat) || o.fullRange >= 0 || hasColors {
		h.VideoSignalTypePresentFlag, changed = true, true
	}
	if Set(&h.ChromaSampleLocTypeTopField, o.chromaLocation) {
		h.ChromaSampleLocTypeBottomField = o.chromaLocation
		h.ChromaLocInfoPresentFlag, changed = true, true
	}
	return changed
}

// Ticks changes the unit of time. The result tells if there was a change.
//
// Parameters:
//   - present: the flag for the unit of time.
//   - scale: the number of ticks in each second.
//   - units: the length of a tick.
func (o *Change) Ticks(present *bool, scale, units *int) (changed bool) {
	if o.tickRate.Num == 0 || o.tickRate.Den == 0 {
		return false
	}
	rate, _ := avutil.Reduce(int64(o.tickRate.Num), int64(o.tickRate.Den), math.MaxUint32)
	*present, *scale, *units = true, rate.Num, rate.Den
	return true
}

// RawWindow contains the visible part of the picture. The unit of the numbers is one or two samples.
type RawWindow struct {
	Flag                                             bool
	LeftOffset, RightOffset, TopOffset, BottomOffset int
}

// Window changes the visible part of the picture.
//
// Parameters:
//   - h: the visible part.
//   - unitX, unitY: the number of samples for each unit.
func (o *Change) Window(h *RawWindow, unitX, unitY int) error {
	for _, side := range []struct {
		name        string
		value, unit int
		target      *int
	}{
		{"left", o.Left, unitX, &h.LeftOffset}, {"right", o.Right, unitX, &h.RightOffset},
		{"top", o.Top, unitY, &h.TopOffset}, {"bottom", o.Bottom, unitY, &h.BottomOffset},
	} {
		if side.value < 0 {
			continue
		}
		if side.value%side.unit != 0 {
			return fmt.Errorf("crop_%s is %d, but it must be a multiple of %d", side.name, side.value, side.unit)
		}
		*side.target = side.value / side.unit
		h.Flag = true
	}
	return nil
}
