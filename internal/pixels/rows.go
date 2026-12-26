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

package pixels

import "github.com/avsuite-go/ffmpeg/avutil"

// RowSet is a number of rows in a plane. They can be all rows, or the rows of one field.
type RowSet struct {
	Data          []byte
	Stride        int // The number of bytes from one row to the next.
	Width, Height int // The number of bytes in a row, and the number of rows.
}

// PlaneRows returns the rows of each plane. The pixel format must not be a format of a device.
//
// Parameters:
//   - frame: the picture.
func PlaneRows(frame *avutil.Frame) []RowSet {
	d := frame.PixelFormat.Descriptor()
	widths, _ := avutil.ImageLinesizes(frame.PixelFormat, frame.Width)
	planes := make([]RowSet, d.Planes())
	for i := range planes {
		planes[i] = RowSet{frame.Data[i], frame.Linesize[i], widths[i], d.PlaneHeight(i, frame.Height)}
	}
	return planes
}

// Row returns the bytes of a row.
//
// Parameters:
//   - y: the index of the row.
func (r RowSet) Row(y int) []byte { return r.Data[y*r.Stride:][:r.Width] }

// Field returns the rows of one field.
//
// Parameters:
//   - bottom: selects the field that starts in the second row.
func (r RowSet) Field(bottom bool) RowSet {
	field := RowSet{r.Data, 2 * r.Stride, r.Width, (r.Height + 1) / 2}
	if bottom {
		field.Height = r.Height / 2
		field.Data = r.Data[min(r.Stride, len(r.Data)):]
	}
	return field
}

// CopyFrom copies rows. If the numbers of rows are different, it copies the smaller number.
//
// Parameters:
//   - src: the source. Its rows have the same width.
func (r RowSet) CopyFrom(src RowSet) {
	for y := range min(r.Height, src.Height) {
		copy(r.Row(y), src.Row(y))
	}
}
