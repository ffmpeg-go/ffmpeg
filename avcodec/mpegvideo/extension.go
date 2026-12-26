// Extensions in the headers of MPEG-2 video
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

// Ported to Go from libavcodec/cbs_mpeg2.h and cbs_mpeg2_syntax_template.c in FFmpeg 9.1.

package mpegvideo

import (
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// RawExtension is an extension of a header.
type RawExtension struct {
	Identifier int
	Content    extension
}

// extension contains the elements of one type of extension.
type extension interface {
	// code codes the elements.
	//
	// Parameters:
	//   - c: the coder.
	//   - s: the state of the stream.
	code(c *cbs.Coder, s *syntax)
}

func (h *RawExtension) names() (title, code string) { return "Extension Data", "extension_start_code" }

func (h *RawExtension) code(c *cbs.Coder, s *syntax) {
	c.U(4, "extension_start_code_identifier", &h.Identifier)
	if c.Reading() {
		if h.Content = newExtension(h.Identifier); h.Content == nil {
			c.Stop(avutil.ErrUnsupported)
		}
	}
	h.Content.code(c, s)
}

// newExtension makes the elements for an extension. The result is nil if the program does not know the type.
//
// Parameters:
//   - identifier: the type.
func newExtension(identifier int) extension {
	switch identifier {
	case extensionSequence:
		return new(RawSequenceExtension)
	case extensionDisplay:
		return new(RawSequenceDisplay)
	case extensionQuantMatrix:
		return new(RawQuantMatrices)
	case extensionPictureDisplay:
		return new(RawPictureDisplay)
	case extensionPicture:
		return new(RawPictureCoding)
	}
	return nil
}

// RawSequenceExtension contains more elements of a [RawSequenceHeader].
type RawSequenceExtension struct {
	ProfileAndLevelIndication int
	ProgressiveSequence       bool
	ChromaFormat              int
	HorizontalSizeExtension   int
	VerticalSizeExtension     int
	BitRateExtension          int
	VBVBufferSizeExtension    int
	LowDelay                  bool
	FrameRateExtensionN       int
	FrameRateExtensionD       int
}

func (h *RawSequenceExtension) code(c *cbs.Coder, s *syntax) {
	c.Heading("Sequence Extension")
	c.U(8, "profile_and_level_indication", &h.ProfileAndLevelIndication)
	c.Flag("progressive_sequence", &h.ProgressiveSequence)
	c.U(2, "chroma_format", &h.ChromaFormat)
	c.U(2, "horizontal_size_extension", &h.HorizontalSizeExtension)
	c.U(2, "vertical_size_extension", &h.VerticalSizeExtension)
	s.verticalSize = s.verticalSize&0xFFF | h.VerticalSizeExtension<<12
	s.isProgressive = h.ProgressiveSequence
	c.U(12, "bit_rate_extension", &h.BitRateExtension)
	codeMarker(c)
	c.U(8, "vbv_buffer_size_extension", &h.VBVBufferSizeExtension)
	c.Flag("low_delay", &h.LowDelay)
	c.U(2, "frame_rate_extension_n", &h.FrameRateExtensionN)
	c.U(5, "frame_rate_extension_d", &h.FrameRateExtensionD)
}

// RawSequenceDisplay contains the colors and the visible part of the pictures.
type RawSequenceDisplay struct {
	VideoFormat             int
	ColourDescription       bool
	ColourPrimaries         int
	TransferCharacteristics int
	MatrixCoefficients      int
	DisplayHorizontalSize   int
	DisplayVerticalSize     int
}

func (h *RawSequenceDisplay) code(c *cbs.Coder, _ *syntax) {
	c.Heading("Sequence Display Extension")
	c.U(3, "video_format", &h.VideoFormat)
	c.Flag("colour_description", &h.ColourDescription)
	color := func(name string, v *int) {
		switch {
		case !h.ColourDescription:
			c.Assume(v, unknownColor)
		case c.Writing():
			codeNonzero(c, 8, name, v)
		default:
			if c.U(8, name, v); *v == 0 { // Some streams have this incorrect value.
				*v = unknownColor
			}
		}
	}
	color("colour_primaries", &h.ColourPrimaries)
	color("transfer_characteristics", &h.TransferCharacteristics)
	color("matrix_coefficients", &h.MatrixCoefficients)
	c.U(14, "display_horizontal_size", &h.DisplayHorizontalSize)
	codeMarker(c)
	c.U(14, "display_vertical_size", &h.DisplayVerticalSize)
}

// RawQuantMatrices contains new weights for the quantizer.
type RawQuantMatrices struct{ Intra, NonIntra, ChromaIntra, ChromaNonIntra Matrix }

func (h *RawQuantMatrices) code(c *cbs.Coder, _ *syntax) {
	c.Heading("Quant Matrix Extension")
	h.Intra.code(c, "load_intra_quantiser_matrix", "intra_quantiser_matrix")
	h.NonIntra.code(c, "load_non_intra_quantiser_matrix", "non_intra_quantiser_matrix")
	// FFmpeg uses the name of the first matrix also for this matrix.
	h.ChromaIntra.code(c, "load_chroma_intra_quantiser_matrix", "intra_quantiser_matrix")
	h.ChromaNonIntra.code(c, "load_chroma_non_intra_quantiser_matrix", "chroma_non_intra_quantiser_matrix")
}

// RawPictureDisplay contains the position of the visible part of the picture. The number of positions agrees with the number of
// times that a player shows a field or frame.
type RawPictureDisplay struct {
	FrameCentreHorizontalOffset [mostPanOffsets]int
	FrameCentreVerticalOffset   [mostPanOffsets]int
}

func (h *RawPictureDisplay) code(c *cbs.Coder, s *syntax) {
	c.Heading("Picture Display Extension")
	for i := range s.panOffsets {
		c.S(16, "frame_centre_horizontal_offset", &h.FrameCentreHorizontalOffset[i], i)
		codeMarker(c)
		c.S(16, "frame_centre_vertical_offset", &h.FrameCentreVerticalOffset[i], i)
		codeMarker(c)
	}
}

// RawPictureCoding contains more elements of a [RawPictureHeader].
type RawPictureCoding struct {
	FCode                    [2][2]int
	IntraDCPrecision         int
	PictureStructure         int
	TopFieldFirst            bool
	FramePredFrameDCT        bool
	ConcealmentMotionVectors bool
	QScaleType               bool
	IntraVLCFormat           bool
	AlternateScan            bool
	RepeatFirstField         bool
	Chroma420Type            bool
	ProgressiveFrame         bool
	CompositeDisplayFlag     bool
	VAxis                    bool
	FieldSequence            int
	SubCarrier               bool
	BurstAmplitude           int
	SubCarrierPhase          int
}

// The names of the elements of RawPictureCoding.FCode.
var codeNames = [2][2]string{{"f_code[0][0]", "f_code[0][1]"}, {"f_code[1][0]", "f_code[1][1]"}}

func (h *RawPictureCoding) code(c *cbs.Coder, s *syntax) {
	c.Heading("Picture Coding Extension")
	for i := range h.FCode {
		for j := range h.FCode[i] {
			codeNonzero(c, 4, codeNames[i][j], &h.FCode[i][j])
		}
	}
	c.U(2, "intra_dc_precision", &h.IntraDCPrecision)
	c.U(2, "picture_structure", &h.PictureStructure)
	c.Flag("top_field_first", &h.TopFieldFirst)
	c.Flag("frame_pred_frame_dct", &h.FramePredFrameDCT)
	c.Flag("concealment_motion_vectors", &h.ConcealmentMotionVectors)
	c.Flag("q_scale_type", &h.QScaleType)
	c.Flag("intra_vlc_format", &h.IntraVLCFormat)
	c.Flag("alternate_scan", &h.AlternateScan)
	c.Flag("repeat_first_field", &h.RepeatFirstField)
	c.Flag("chroma_420_type", &h.Chroma420Type)
	c.Flag("progressive_frame", &h.ProgressiveFrame)
	s.panOffsets = h.countOffsets(s.isProgressive)

	c.Flag("composite_display_flag", &h.CompositeDisplayFlag)
	if h.CompositeDisplayFlag {
		c.Flag("v_axis", &h.VAxis)
		c.U(3, "field_sequence", &h.FieldSequence)
		c.Flag("sub_carrier", &h.SubCarrier)
		c.U(7, "burst_amplitude", &h.BurstAmplitude)
		c.U(8, "sub_carrier_phase", &h.SubCarrierPhase)
	}
}

// countOffsets returns the number of positions in a [RawPictureDisplay].
//
// Parameters:
//   - isProgressive: true if the sequence has only complete frames.
func (h *RawPictureCoding) countOffsets(isProgressive bool) int {
	const topField, bottomField = 1, 2
	switch {
	case isProgressive && !h.RepeatFirstField:
		return 1
	case isProgressive && !h.TopFieldFirst:
		return 2
	case isProgressive:
		return 3
	case h.PictureStructure == topField || h.PictureStructure == bottomField:
		return 1
	case !h.RepeatFirstField:
		return 2
	}
	return 3
}
