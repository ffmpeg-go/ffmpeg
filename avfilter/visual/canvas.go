// operations on pictures with a luma plane and two chroma planes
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

// Ported to Go from libavfilter/avf_showspectrum.c;avf_showcwt.c in FFmpeg 9.1.

package visual

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// lumaPixels has the pixel formats of the filters that show the spectrum over the time.
var lumaPixels = []avutil.PixelFormat{avutil.PixelFormatYUV444P, avutil.PixelFormatYUVJ444P, avutil.PixelFormatYUVA444P}

// newCanvas returns a black picture with one of the formats in lumaPixels. If the picture has an alpha plane, it is fully
// transparent.
func (p *pictureOutput) newCanvas() (*avutil.Frame, error) {
	picture, err := p.newPicture(0)
	if err != nil {
		return nil, err
	}
	picture.Color.Range = avutil.RangeFull
	erase(picture, 0, 0, picture.Width, picture.Height)
	return picture, nil
}

// erase makes a rectangle black and transparent.
//
// Parameters:
//   - picture: the picture.
//   - left, top, width, height: the rectangle. The part out of the picture is ignored.
func erase(picture *avutil.Frame, left, top, width, height int) {
	for p := range picture.Data {
		value := byte(0)
		if p == 1 || p == 2 {
			value = 128
		}
		fill(picture, p, left, top, width, height, value)
	}
}

// fill sets all pixels of a rectangle to one value.
//
// Parameters:
//   - picture: the picture.
//   - p: the plane.
//   - left, top, width, height: the rectangle. The part out of the picture is ignored.
//   - value: the value.
func fill(picture *avutil.Frame, p, left, top, width, height int, value byte) {
	right := min(left+width, picture.Width)
	left = min(max(left, 0), right)
	for y := max(top, 0); y < min(top+height, picture.Height); y++ {
		line := picture.Data[p][y*picture.Linesize[p]:][left:right]
		for x := range line {
			line[x] = value
		}
	}
}

// scroll moves a rectangle one pixel. The rectangle keeps its first or its last line.
//
// Parameters:
//   - picture: the picture.
//   - left, top, width, height: the rectangle.
//   - vertical: the pixels move up or down. If it is false, they move to the left or to the right.
//   - direction: the pixels move to the start of the picture (1) or to the end (-1).
func scroll(picture *avutil.Frame, left, top, width, height int, vertical bool, direction int) {
	for p, data := range picture.Data {
		stride := picture.Linesize[p]
		start := top*stride + left
		if !vertical {
			for y := range height {
				line := data[start+y*stride:][:width]
				if direction > 0 {
					copy(line, line[1:])
				} else {
					copy(line[1:], line)
				}
			}
			continue
		}
		if direction < 0 {
			start += (height - 1) * stride
		}
		for range height - 1 {
			copy(data[start:][:width], data[start+direction*stride:])
			start += direction * stride
		}
	}
}

// roundByte converts a number to the nearest integer from 0 to 255.
//
// Parameters:
//   - v: the number.
func roundByte(v float32) uint8 { return uint8(math.RoundToEven(float64(min(max(v, 0), 255)))) }
