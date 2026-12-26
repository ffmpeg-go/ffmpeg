// Information about the blocks of a compressed picture.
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

// Ported to Go from libavutil/motion_vector.h, libavutil/video_enc_params.h, libavutil/video_enc_params.c and libavfilter/qp_table.c in
// FFmpeg 9.1.

package avutil

import (
	"errors"
	"fmt"
	"strings"
)

// MotionVectors tells from which position of a different picture each block comes.
type MotionVectors struct{ Vectors []MotionVector }

// MotionVector is the movement of one block.
type MotionVector struct {
	Future        bool // The block comes from a future picture, not from a past picture.
	Width, Height int
	// These are the centers of the block in the other picture and in this picture. They can be outside the pictures.
	FromX, FromY, ToX, ToY int
}

// FrameDataName implements [FrameData].
func (*MotionVectors) FrameDataName() string { return "Motion vectors" }

// DependsOnChannels implements [FrameData].
func (*MotionVectors) DependsOnChannels() bool { return false }

// DependsOnSize implements [SizeDependent].
func (*MotionVectors) DependsOnSize() bool { return true }

// Describe implements [FrameDescriber].
func (m *MotionVectors) Describe(*Frame, DescribeOptions) string {
	return fmt.Sprintf("(%d bytes)", 40*len(m.Vectors)) // FFmpeg shows only the size of its structures.
}

// QuantizerType selects the scale of the quantizers in [EncodingParameters]. The numbers are the numbers of FFmpeg.
type QuantizerType int

// These are the values of [QuantizerType].
const (
	QuantizerVP9 QuantizerType = iota
	QuantizerH264
	QuantizerMPEG2
)

// EncodingParameters contains the parameters that an encoder used for a picture.
type EncodingParameters struct {
	Type      QuantizerType
	Quantizer int // The quantizer of the picture.
	// PlaneOffsets contains the difference of the quantizer of each plane, for the coefficients with and without a frequency.
	PlaneOffsets [4][2]int
	Blocks       []BlockParameters // The blocks. The list is empty if all blocks have the same quantizer.
}

// BlockParameters contains the parameters of one block.
type BlockParameters struct {
	Left, Top, Width, Height int
	Offset                   int // The difference from the quantizer of the picture.
}

// FrameDataName implements [FrameData].
func (*EncodingParameters) FrameDataName() string { return "Video encoding parameters" }

// DependsOnChannels implements [FrameData].
func (*EncodingParameters) DependsOnChannels() bool { return false }

// Describe implements [FrameDescriber].
func (p *EncodingParameters) Describe(*Frame, DescribeOptions) string {
	var text strings.Builder
	fmt.Fprintf(&text, "type %d; ", p.Type)
	if p.Quantizer != 0 {
		fmt.Fprintf(&text, "qp=%d; ", p.Quantizer)
	}
	for i, offsets := range p.PlaneOffsets {
		for j, offset := range offsets {
			if offset != 0 {
				fmt.Fprintf(&text, "delta_qp[%d][%d]=%d; ", i, j, offset)
			}
		}
	}
	if len(p.Blocks) > 0 {
		fmt.Fprintf(&text, "%d blocks; ", len(p.Blocks))
	}
	return text.String()
}

// Quantizers returns the quantizer of each block with 16x16 pixels. An error shows that the codec uses blocks of a different size, or
// quantizers with an unknown scale.
//
// Parameters:
//   - width, height: the size of the picture.
func (p *EncodingParameters) Quantizers(width, height int) ([]int8, error) {
	count := (width + 15) / 16 * ((height + 15) / 16)
	if p.Type != QuantizerMPEG2 && p.Type != QuantizerH264 || len(p.Blocks) != 0 && len(p.Blocks) != count {
		return nil, errors.New("the codec does not have a quantizer for each block of 16x16 pixels")
	}
	result := make([]int8, count)
	for i := range result {
		result[i] = int8(p.Quantizer)
	}
	for i, block := range p.Blocks {
		result[i] += int8(block.Offset)
	}
	return result, nil
}
