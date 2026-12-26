// Headers of MPEG-2 video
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

// Ported to Go from libavcodec/cbs_mpeg2.c, cbs_mpeg2.h and cbs_mpeg2_syntax_template.c in FFmpeg 9.1.

package mpegvideo

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/h2645"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	cbs.Register(avcodec.MPEG2Video, func() cbs.Codec { return new(syntax) })
}

// These are the types of units. They are the last bytes of the start codes.
const (
	UnitPicture     = codePicture & 0xFF
	UnitFirstSlice  = codeFirstSlice & 0xFF
	UnitLastSlice   = codeLastSlice & 0xFF
	UnitUserData    = 0xB2
	UnitSequence    = codeSequence & 0xFF
	UnitExtension   = codeExtension & 0xFF
	UnitSequenceEnd = codeSequenceEnd & 0xFF
	UnitGroup       = 0xB8
)

// These types of extensions are only important for this file. The file parser.go contains the other types.
const (
	extensionQuantMatrix    = 3
	extensionPictureDisplay = 7
)

const (
	unknownColor   = 2    // The code for primaries, transfer characteristics and matrix coefficients that are not known.
	mostSliceRows  = 2800 // If a picture is higher, the headers of the slices have more bits for the position.
	matrixSize     = 64
	mostPanOffsets = 3
)

// syntax is a [cbs.Codec] for MPEG-2 video.
type syntax struct {
	verticalSize  int
	isProgressive bool
	panOffsets    int // The number of offsets in a picture display extension.
}

// Reset implements [cbs.Codec].
func (s *syntax) Reset() { *s = syntax{} }

// Split implements [cbs.Codec]. A unit starts with the last byte of its start code.
func (s *syntax) Split(data []byte, _ bool) (units []cbs.Unit, err error) {
	const noCode = 0xFFFFFFFF
	start, code := avcodec.NextCode(data, noCode)
	if code>>8 != 1 {
		return nil, fmt.Errorf("the packet has no start code: %w", avutil.ErrInvalidData)
	}
	for code>>8 == 1 {
		size, next := avcodec.NextCode(data[start:], noCode)
		end := start + size
		if next>>8 == 1 {
			end -= 4
		}
		units = append(units, cbs.Unit{Type: int(code & 0xFF), Data: data[start-1 : end : end]})
		start, code = start+size, next
	}
	return units, nil
}

// Join implements [cbs.Codec].
func (s *syntax) Join(units []cbs.Unit) (data []byte, err error) {
	for _, u := range units {
		data = append(append(data, 0, 0, 1), u.Data...)
	}
	return data, nil
}

// header contains the elements of a unit that is not a slice.
type header interface {
	// code codes the elements after the first byte.
	//
	// Parameters:
	//   - c: the coder.
	//   - s: the state of the stream.
	code(c *cbs.Coder, s *syntax)
	// names returns the title of the header and the name of the first element.
	names() (title, code string)
}

// newHeader makes the header for a unit. The result is nil if the program does not know the type.
//
// Parameters:
//   - kind: the type of the unit.
func newHeader(kind int) header {
	switch kind {
	case UnitPicture:
		return new(RawPictureHeader)
	case UnitUserData:
		return new(RawUserData)
	case UnitSequence:
		return new(RawSequenceHeader)
	case UnitExtension:
		return new(RawExtension)
	case UnitGroup:
		return new(RawGroupHeader)
	case UnitSequenceEnd:
		return new(RawSequenceEnd)
	}
	return nil
}

// Read implements [cbs.Codec].
func (s *syntax) Read(c *cbs.Coder, u *cbs.Unit) {
	if u.Type >= UnitFirstSlice && u.Type <= UnitLastSlice {
		slice := new(RawSlice)
		u.Content = slice
		slice.code(c, s)
		slice.SliceData.CodeAny(c, u.Data)
		return
	}
	h := newHeader(u.Type)
	if h == nil {
		c.Stop(cbs.ErrSkip)
	}
	u.Content = h
	codeHeader(c, s, h, u.Type)
}

// Write implements [cbs.Codec].
func (s *syntax) Write(c *cbs.Coder, u *cbs.Unit) {
	switch h := u.Content.(type) {
	case *RawSlice:
		h.code(c, s)
		h.SliceData.CodeAny(c, nil)
	case header:
		codeHeader(c, s, h, u.Type)
	default:
		c.Fail("the unit is not correct for MPEG-2")
	}
	u.Data = c.Take()
}

// codeHeader codes a unit that is not a slice.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
//   - h: the elements.
//   - kind: the type of the unit.
func codeHeader(c *cbs.Coder, s *syntax, h header, kind int) {
	title, code := h.names()
	c.Heading(title)
	c.U(8, code, &kind)
	h.code(c, s)
}

// codeMarker codes a bit that prevents a start code in the data.
//
// Parameters:
//   - c: the coder.
func codeMarker(c *cbs.Coder) { c.Fixed(1, "marker_bit", 1) }

// codeNonzero codes an element that cannot be zero.
//
// Parameters:
//   - c: the coder.
//   - n, name, v: refer to [cbs.Coder.U].
func codeNonzero(c *cbs.Coder, n int, name string, v *int) { c.Range(n, name, v, 1, 1<<uint(n)-1) }

// Matrix contains the 64 weights of a quantizer.
type Matrix struct {
	Load    bool // If this is false, the header does not change the weights.
	Weights [matrixSize]int
}

// code codes the elements.
//
// Parameters:
//   - c: the coder.
//   - flagName, name: the names of the elements.
func (m *Matrix) code(c *cbs.Coder, flagName, name string) {
	c.Flag(flagName, &m.Load)
	if m.Load {
		for i := range m.Weights {
			c.Range(8, name, &m.Weights[i], 1, 255, i)
		}
	}
}

// RawSequenceHeader starts a sequence. The names of the elements are the same as in the specification of MPEG-2.
type RawSequenceHeader struct {
	HorizontalSizeValue       int
	VerticalSizeValue         int
	AspectRatioInformation    int
	FrameRateCode             int
	BitRateValue              int
	VBVBufferSizeValue        int
	ConstrainedParametersFlag bool
	IntraQuantiserMatrix      Matrix
	NonIntraQuantiserMatrix   Matrix
}

func (h *RawSequenceHeader) names() (title, code string) {
	return "Sequence Header", "sequence_header_code"
}

func (h *RawSequenceHeader) code(c *cbs.Coder, s *syntax) {
	codeNonzero(c, 12, "horizontal_size_value", &h.HorizontalSizeValue)
	codeNonzero(c, 12, "vertical_size_value", &h.VerticalSizeValue)
	s.verticalSize = h.VerticalSizeValue
	codeNonzero(c, 4, "aspect_ratio_information", &h.AspectRatioInformation)
	codeNonzero(c, 4, "frame_rate_code", &h.FrameRateCode)
	c.U(18, "bit_rate_value", &h.BitRateValue)
	codeMarker(c)
	c.U(10, "vbv_buffer_size_value", &h.VBVBufferSizeValue)
	c.Flag("constrained_parameters_flag", &h.ConstrainedParametersFlag)
	h.IntraQuantiserMatrix.code(c, "load_intra_quantiser_matrix", "intra_quantiser_matrix")
	h.NonIntraQuantiserMatrix.code(c, "load_non_intra_quantiser_matrix", "non_intra_quantiser_matrix")
}

// RawUserData contains data that is not a part of the specification.
type RawUserData struct{ UserData []byte }

func (h *RawUserData) names() (title, code string) { return "User Data", "user_data_start_code" }

func (h *RawUserData) code(c *cbs.Coder, _ *syntax) {
	if c.Reading() {
		h.UserData = make([]byte, c.Left()/8)
	}
	c.Bytes("user_data", h.UserData, 0)
}

// RawGroupHeader starts a group of pictures.
type RawGroupHeader struct {
	TimeCode   int
	ClosedGOP  bool
	BrokenLink bool
}

func (h *RawGroupHeader) names() (title, code string) {
	return "Group of Pictures Header", "group_start_code"
}

func (h *RawGroupHeader) code(c *cbs.Coder, _ *syntax) {
	c.U(25, "time_code", &h.TimeCode)
	c.Flag("closed_gop", &h.ClosedGOP)
	c.Flag("broken_link", &h.BrokenLink)
}

// RawSequenceEnd ends a sequence.
type RawSequenceEnd struct{}

func (*RawSequenceEnd) names() (title, code string) { return "Sequence End", "sequence_end_code" }

func (*RawSequenceEnd) code(*cbs.Coder, *syntax) {}

// RawPictureHeader starts a picture.
type RawPictureHeader struct {
	TemporalReference     int
	PictureCodingType     int
	VBVDelay              int
	FullPelForwardVector  bool
	ForwardFCode          int
	FullPelBackwardVector bool
	BackwardFCode         int
	ExtraInformation      []byte
}

func (h *RawPictureHeader) names() (title, code string) {
	return "Picture Header", "picture_start_code"
}

func (h *RawPictureHeader) code(c *cbs.Coder, _ *syntax) {
	const pictureP, pictureB = 2, 3
	c.U(10, "temporal_reference", &h.TemporalReference)
	codeNonzero(c, 3, "picture_coding_type", &h.PictureCodingType)
	c.U(16, "vbv_delay", &h.VBVDelay)
	if h.PictureCodingType == pictureP || h.PictureCodingType == pictureB {
		c.Flag("full_pel_forward_vector", &h.FullPelForwardVector)
		c.U(3, "forward_f_code", &h.ForwardFCode)
	}
	if h.PictureCodingType == pictureB {
		c.Flag("full_pel_backward_vector", &h.FullPelBackwardVector)
		c.U(3, "backward_f_code", &h.BackwardFCode)
	}
	codeExtra(c, "extra_bit_picture", "extra_information_picture", &h.ExtraInformation)
}

// codeExtra codes bytes that have no function. There is a bit before each byte, and a zero after the last byte.
//
// Parameters:
//   - c: the coder.
//   - bitName, name: the names of the elements.
//   - data: the bytes.
func codeExtra(c *cbs.Coder, bitName, name string, data *[]byte) {
	hasMore := func(i int) bool {
		if c.Writing() {
			return i < len(*data)
		}
		r := c.Peek()
		return r.Left() > 0 && r.Bit() == 1
	}
	for i := 0; hasMore(i); i++ {
		c.Fixed(1, bitName, 1)
		if c.Reading() {
			*data = append(*data, 0)
		}
		c.Bytes(name, (*data)[i:][:1], i)
	}
	c.Fixed(1, bitName, 0)
}

// RawSlice contains a slice.
type RawSlice struct {
	SliceVerticalPosition          int
	SliceVerticalPositionExtension int
	QuantiserScaleCode             int
	SliceExtensionFlag             bool
	IntraSlice                     bool
	SlicePictureIDEnable           bool
	SlicePictureID                 int
	ExtraInformation               []byte
	h2645.SliceData
}

// code codes the header.
//
// Parameters:
//   - c: the coder.
//   - s: the state of the stream.
func (h *RawSlice) code(c *cbs.Coder, s *syntax) {
	c.Heading("Slice Header")
	c.U(8, "slice_vertical_position", &h.SliceVerticalPosition)
	if s.verticalSize > mostSliceRows {
		c.U(3, "slice_vertical_position_extension", &h.SliceVerticalPositionExtension)
	}
	codeNonzero(c, 5, "quantiser_scale_code", &h.QuantiserScaleCode)
	if c.Reading() {
		r := c.Peek()
		h.SliceExtensionFlag = r.Left() > 0 && r.Bit() == 1
	}
	if h.SliceExtensionFlag {
		c.Flag("slice_extension_flag", &h.SliceExtensionFlag)
		c.Flag("intra_slice", &h.IntraSlice)
		c.Flag("slice_picture_id_enable", &h.SlicePictureIDEnable)
		c.U(6, "slice_picture_id", &h.SlicePictureID)
	}
	codeExtra(c, "extra_bit_slice", "extra_information_slice", &h.ExtraInformation)
}
