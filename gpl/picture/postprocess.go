// the common part of the filters that remove the noise of a video codec
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2013 Clément Bœsch <u pkh me>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_spp.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// blockDither hides the steps that are a result of the rounding from 14 to 8 bits.
var blockDither = [8][8]uint8{
	{0, 48, 12, 60, 3, 51, 15, 63}, {32, 16, 44, 28, 35, 19, 47, 31}, {8, 56, 4, 52, 11, 59, 7, 55}, {40, 24, 36, 20, 43, 27, 39, 23},
	{2, 50, 14, 62, 1, 49, 13, 61}, {34, 18, 46, 30, 33, 17, 45, 29}, {10, 58, 6, 54, 9, 57, 5, 53}, {42, 26, 38, 22, 41, 25, 37, 21},
}

// postProcessor is the common part of the filters that remove the noise that a video codec makes. The strength of the filter comes
// from the quantizers of the codec.
type postProcessor struct {
	pixels.FormatFilter
	constant int            // The quantizer for all blocks. The value zero selects the quantizers of the codec.
	skipB    bool           // For B pictures, use the quantizers of the last different picture.
	inactive bool           // The options select no change.
	current  quantizerTable // The quantizers for this picture.
	saved    quantizerTable // The quantizers for the B pictures.
	padded   []byte         // The picture with a border.
}

// quantizerTable has the quantizers of the blocks with 16x16 pixels.
type quantizerTable struct {
	values []int8 // It is empty if the quantizers are not known.
	kind   avutil.QuantizerType
	stride int
}

// at returns the quantizer of a pixel.
//
// Parameters:
//   - x, y: the position in the luma plane.
func (q *quantizerTable) at(x, y int) int {
	v := int(uint8(q.values[y/16*q.stride+x/16]))
	if q.kind == avutil.QuantizerMPEG2 {
		v >>= 1
	}
	return v
}

// postBorder is the size of the area around the picture that has reflected pixels.
const postBorder = 8

// postPlane is a plane with a border.
type postPlane struct {
	owner         *postProcessor
	index         int // The index of the plane.
	width, height int // The size without the border, in pixels.
	pixelBytes    int
	shiftX        int // The base-2 logarithm of the number of luma pixels for each pixel in this plane.
	shiftY        int
	src           pixels.RowSet // The pixels. The first row and the first column are in the border.
	dst           pixels.RowSet // The output, without a border.
}

// quantizer returns the quantizer for a pixel.
//
// Parameters:
//   - x, y: the position. It can be outside the picture.
func (p *postPlane) quantizer(x, y int) int {
	if p.owner.constant != 0 {
		return p.owner.constant
	}
	x, y = min(max(x, 0), p.width-1), min(max(y, 0), p.height-1)
	return p.owner.current.at(x<<p.shiftX, y<<p.shiftY)
}

// process applies a filter to all planes of a frame and sends the result.
//
// Parameters:
//   - frame: the frame. The function releases it.
//   - filter: the filter for a plane.
func (p *postProcessor) process(frame *avutil.Frame, filter func(plane *postPlane)) error {
	if err := p.selectQuantizers(frame); err != nil {
		frame.Release()
		return err
	}
	if p.inactive || p.Context.Disabled || p.constant == 0 && len(p.current.values) == 0 {
		return p.Context.Outputs[0].Push(frame)
	}
	return pixels.Edit(p.Context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		for i, rows := range pixels.PlaneRows(frame) {
			plane := &postPlane{owner: p, index: i, height: rows.Height, pixelBytes: (d.Component[0].Depth + 7) / 8, dst: rows}
			plane.width = rows.Width / plane.pixelBytes
			if i > 0 {
				plane.shiftX, plane.shiftY = d.ChromaShiftX, d.ChromaShiftY
			}
			plane.src = p.addBorder(rows, plane.pixelBytes)
			filter(plane)
		}
	})
}

// selectQuantizers finds the quantizers for a frame.
//
// Parameters:
//   - frame: the frame.
func (p *postProcessor) selectQuantizers(frame *avutil.Frame) error {
	if p.constant != 0 {
		return nil
	}
	if p.skipB && frame.Picture == avutil.PictureB {
		p.current = p.saved
		return nil
	}
	p.current = quantizerTable{}
	if data, ok := avutil.FindFrameData[*avutil.EncodingParameters](frame.SideData); ok {
		values, err := data.Quantizers(frame.Width, frame.Height)
		if err != nil {
			return err
		}
		p.current = quantizerTable{values, data.Type, (frame.Width + 15) / 16}
	}
	p.saved = p.current
	return nil
}

// addBorder copies a plane to the workspace and writes the border. The border has reflected pixels.
//
// Parameters:
//   - src: the plane.
//   - pixelBytes: the number of bytes in a pixel.
func (p *postProcessor) addBorder(src pixels.RowSet, pixelBytes int) pixels.RowSet {
	border := postBorder * pixelBytes
	result := pixels.RowSet{Width: src.Width + 2*border, Height: src.Height + 2*postBorder}
	result.Stride = (result.Width + 31) &^ 15 // The blocks can start in the last column of the border.
	if size := result.Stride * (result.Height + postBorder); len(p.padded) < size {
		p.padded = make([]byte, size)
	}
	result.Data = p.padded
	for y := range src.Height {
		row := result.Row(y + postBorder)
		copy(row[border:], src.Row(y))
		for x := 0; x < border; x += pixelBytes {
			copy(row[border-pixelBytes-x:][:pixelBytes], row[border+x:])
			copy(row[border+src.Width+x:][:pixelBytes], row[border+src.Width-pixelBytes-x:])
		}
	}
	for y := range postBorder {
		copy(result.Row(postBorder-1-y), result.Row(postBorder+y))
		copy(result.Row(postBorder+src.Height+y), result.Row(postBorder+src.Height-1-y))
	}
	return result
}
