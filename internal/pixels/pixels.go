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

// Package pixels has the common parts of the picture filters: the lists of formats, the access to the values of a plane, and
// the steps from the input frame to the output frame. The filters in the LGPL module and in the GPL module use it.
package pixels

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Value is the type of a component in a picture.
type Value interface{ uint8 | uint16 | float32 }

// These are the names of the planar formats that several filters support. A format with more than 8 bits has the byte
// order of the machine.
const (
	YUVFormats8 = "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuva420p yuva422p yuva444p " +
		"yuvj444p yuvj422p yuvj420p yuvj440p "
	YUVFormats16 = "yuv444p9 yuv422p9 yuv420p9 yuv444p10 yuv422p10 yuv420p10 yuv440p10 yuv444p12 yuv422p12 yuv420p12 yuv440p12 " +
		"yuv444p14 yuv422p14 yuv420p14 yuv444p16 yuv422p16 yuv420p16 "
	// YUVAlphaFormats16 are the formats with transparency.
	YUVAlphaFormats16 = "yuva420p9 yuva422p9 yuva444p9 yuva420p10 yuva422p10 yuva444p10 yuva422p12 yuva444p12 " +
		"yuva420p16 yuva422p16 yuva444p16 "
	GrayFormats = "gray gray9 gray10 gray12 gray14 gray16 "
)

// FormatFilter is the common part of the filters that support a fixed list of pixel formats.
type FormatFilter struct {
	Context *avfilter.Context
	Formats string // The names of the formats, with spaces between them.
}

// NewFormatFilter returns the common part of a filter.
//
// Parameters:
//   - c: the filter.
//   - formats: the names of the formats, with spaces between them.
func NewFormatFilter(c *avfilter.Context, formats string) FormatFilter {
	return FormatFilter{c, formats}
}

// Negotiate implements [avfilter.Negotiator].
func (f *FormatFilter) Negotiate() error {
	f.Context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(f.Formats)...)})
	return nil
}

// Edit changes the pixels of a frame and sends the frame to the output.
//
// Parameters:
//   - c: the filter.
//   - frame: the frame. The function makes a copy if something else also uses it.
//   - change: the function that writes to the frame.
func Edit(c *avfilter.Context, frame *avutil.Frame, change func(frame *avutil.Frame)) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	change(frame)
	return c.Outputs[0].Push(frame)
}

// PlaneSize returns the width and the height of a plane in pixels.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
func PlaneSize(frame *avutil.Frame, plane int) (width, height int) {
	d := frame.PixelFormat.Descriptor()
	width = frame.Width
	if plane == 1 || plane == 2 {
		width = (width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX
	}
	return width, d.PlaneHeight(plane, frame.Height)
}

// PlaneRow returns the values in a row of a plane that has only one component.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
//   - y: the index of the row.
//   - width: the number of values.
func PlaneRow[T Value | uint32](frame *avutil.Frame, plane, y, width int) []T {
	return avutil.View[T](frame.Data[plane][y*frame.Linesize[plane]:])[:width]
}

// AnyFormat is the common part of the filters that support all pixel formats, but not the ones with some flags.
type AnyFormat struct {
	Context  *avfilter.Context
	Excluded avutil.PixelFlags
}

// NewAnyFormat returns the common part of a filter.
//
// Parameters:
//   - c: the filter.
//   - excluded: the flags of the formats that the filter does not support.
func NewAnyFormat(c *avfilter.Context, excluded avutil.PixelFlags) AnyFormat {
	return AnyFormat{c, excluded}
}

// Negotiate implements [avfilter.Negotiator].
func (a *AnyFormat) Negotiate() error {
	a.Context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Components > 0 && d.Flags&a.Excluded == 0
	})})
	return nil
}

// Replace sends a new picture to the output. At the start, the new picture is a copy of the input.
//
// Parameters:
//   - c: the filter.
//   - frame: the input. The function releases it.
//   - draw: writes to the new picture.
func Replace(c *avfilter.Context, frame *avutil.Frame, draw func(out *avutil.Frame)) error {
	defer frame.Release()
	out := frame.Share()
	if err := out.MakeWritable(); err != nil {
		out.Release()
		return err
	}
	draw(out)
	return c.Outputs[0].Push(out)
}

// Draw sends a new picture to the output. At the start, the new picture has the properties of the input, but not
// its pixels.
//
// Parameters:
//   - c: the filter.
//   - frame: the input. The function releases it.
//   - draw: writes all pixels of the new picture.
func Draw(c *avfilter.Context, frame *avutil.Frame, draw func(out *avutil.Frame)) error {
	defer frame.Release()
	out, err := c.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	draw(out)
	return c.Outputs[0].Push(out)
}

// ClipUint8 limits a number to the range of a value with 8 bits.
//
// Parameters:
//   - v: the number.
func ClipUint8(v int) uint8 { return uint8(min(max(v, 0), 255)) }

// ToInt32 removes the fraction of a number. As in the C version on x86, the result is the smallest integer if the number
// is too large.
//
// Parameters:
//   - v: the number.
func ToInt32(v float64) int32 {
	if !(v > math.MinInt32-1 && v < math.MaxInt32+1) {
		return math.MinInt32
	}
	return int32(v)
}
