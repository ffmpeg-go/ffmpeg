// access to the red, green and blue values of a picture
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

// Ported to Go from libavfilter/drawutils.c in FFmpeg 9.1.

package picture

import (
	"unsafe"

	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// value is the type of a component in a picture.
type value interface{ uint8 | uint16 | float32 }

// rgbRow has the values of one row of an RGB picture. The value of the pixel x is at the index x*step. Thus a filter
// needs only one function for packed and planar formats.
type rgbRow[T value] struct {
	r, g, b, a []T // The slice a is nil if the format has no alpha.
	step       int
}

// eachRGBRow calls a function for each row of an RGB picture.
//
// Parameters:
//   - frame: the picture. Its values must have the type T.
//   - f: the function.
func eachRGBRow[T value](frame *avutil.Frame, f func(row rgbRow[T])) {
	d := frame.PixelFormat.Descriptor()
	size := int(unsafe.Sizeof(T(0)))
	for y := range frame.Height {
		var values [4][]T
		for i, c := range d.Component[:d.Components] {
			row := frame.Data[c.Plane][y*frame.Linesize[c.Plane]:][:frame.Width*c.Step]
			values[i] = avutil.View[T](row)[c.Offset/size:]
		}
		f(rgbRow[T]{values[0], values[1], values[2], values[3], d.Component[0].Step / size})
	}
}
