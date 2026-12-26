// lookup tables for the values of a picture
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

// Ported to Go from libavfilter/vf_lut.c in FFmpeg 9.1.

package picture

import (
	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// These are the names of the planar formats that several filters support. A format with more than 8 bits has the byte
// order of the machine.
const (
	yuvFormats8 = "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuva420p yuva422p yuva444p " +
		"yuvj444p yuvj422p yuvj420p yuvj440p "
	yuvFormats16 = "yuv444p9 yuv422p9 yuv420p9 yuv444p10 yuv422p10 yuv420p10 yuv440p10 yuv444p12 yuv422p12 yuv420p12 yuv440p12 " +
		"yuv444p14 yuv422p14 yuv420p14 yuv444p16 yuv422p16 yuv420p16 "
	// yuvAlphaFormats16 are the formats with transparency.
	yuvAlphaFormats16 = "yuva420p9 yuva422p9 yuva444p9 yuva420p10 yuva422p10 yuva444p10 yuva422p12 yuva444p12 " +
		"yuva420p16 yuva422p16 yuva444p16 "
	grayFormats = "gray gray9 gray10 gray12 gray14 gray16 "
)

// formatFilter is the common part of the filters that support a fixed list of pixel formats.
type formatFilter struct {
	context *avfilter.Context
	formats string // The names of the formats, with spaces between them.
}

// Negotiate implements [avfilter.Negotiator].
func (f *formatFilter) Negotiate() error {
	f.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(f.formats)...)})
	return nil
}

// edit changes the pixels of a frame and sends the frame to the output.
//
// Parameters:
//   - c: the filter.
//   - frame: the frame. The function makes a copy if something else also uses it.
//   - change: the function that writes to the frame.
func edit(c *avfilter.Context, frame *avutil.Frame, change func(frame *avutil.Frame)) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	change(frame)
	return c.Outputs[0].Push(frame)
}

// planeSize returns the width and the height of a plane in pixels.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
func planeSize(frame *avutil.Frame, plane int) (width, height int) {
	d := frame.PixelFormat.Descriptor()
	width = frame.Width
	if plane == 1 || plane == 2 {
		width = (width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX
	}
	return width, d.PlaneHeight(plane, frame.Height)
}

// planeRow returns the values in a row of a plane that has only one component.
//
// Parameters:
//   - frame: the picture.
//   - plane: the index of the plane.
//   - y: the index of the row.
//   - width: the number of values.
func planeRow[T value | uint32](frame *avutil.Frame, plane, y, width int) []T {
	return avutil.View[T](frame.Data[plane][y*frame.Linesize[plane]:])[:width]
}

// table has the new value for each value of a component. Only one of the fields has a value.
type table struct {
	bytes []uint8  // For values with 8 bits.
	words []uint16 // For values with more bits. It has 65536 elements, also if the values have fewer bits.
}

// newTable makes a table.
//
// Parameters:
//   - depth: the number of bits in a value.
//   - f: returns the new value. The table keeps only the low bits of the result.
func newTable(depth int, f func(v int) int) *table {
	t := &table{}
	if depth <= 8 {
		t.bytes = make([]uint8, 1<<8)
	} else {
		t.words = make([]uint16, 1<<16)
	}
	t.fill(f)
	return t
}

// fill changes all values of a table.
//
// Parameters:
//   - f: refer to [newTable].
func (t *table) fill(f func(v int) int) {
	for i := range t.bytes {
		t.bytes[i] = uint8(f(i))
	}
	for i := range t.words {
		t.words[i] = uint16(f(i))
	}
}

// apply changes the values in a row.
//
// Parameters:
//   - row: the row. It starts with the first value.
//   - step: the number of bytes from one value to the next.
func (t *table) apply(row []byte, step int) {
	if t.bytes != nil {
		lookUp(row, t.bytes, step)
	} else {
		lookUp(avutil.View[uint16](row), t.words, step/2)
	}
}

// lookUp replaces values with the values in a table.
//
// Parameters:
//   - row: the values.
//   - table: the new values. It must have an element for each value of the type.
//   - step: the distance between two values.
func lookUp[T uint8 | uint16](row, table []T, step int) {
	table = table[:1<<8]
	if len(row) > 0 && int(^T(0)) > 1<<8 {
		table = table[:1<<16]
	}
	if step == 1 {
		for i, v := range row {
			row[i] = table[v]
		}
		return
	}
	for i := 0; i < len(row); i += step {
		row[i] = table[row[i]]
	}
}

// applyTables changes the values of a picture.
//
// Parameters:
//   - frame: the picture.
//   - tables: the table for each component in the pixel format. If it is nil, the component does not change.
func applyTables(frame *avutil.Frame, tables [4]*table) {
	d := frame.PixelFormat.Descriptor()
	for i, component := range d.Component[:d.Components] {
		if tables[i] == nil {
			continue
		}
		p := component.Plane
		width, height := planeSize(frame, p)
		for y := range height {
			tables[i].apply(frame.Data[p][y*frame.Linesize[p]:][component.Offset:width*component.Step], component.Step)
		}
	}
}
