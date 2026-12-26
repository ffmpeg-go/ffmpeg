// APNG image format
// Copyright (c) 2003 Fabrice Bellard
// Copyright (c) 2014 Benoit Fouet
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

// Ported to Go from libavcodec/pngdec.c in FFmpeg 9.1.

package png

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// disposal tells what the next image of an animation changes.
type disposal uint8

// These are the values of [disposal].
const (
	disposeNothing    disposal = iota
	disposeBackground          // The next image changes a picture in which the area of the current image is transparent.
	disposePrevious            // The next image changes the same picture as the current image.
)

// area is a rectangle in the picture.
type area struct{ x, y, width, height int }

// animation is the information in the chunk fcTL.
type animation struct {
	area     area
	disposal disposal
	blend    bool // The image goes over the previous picture. If false, it replaces a part of the picture.
}

// readControl reads the chunk fcTL.
//
// Parameters:
//   - r: the contents.
func (d *decoder) readControl(r *bitio.Bytes) error {
	const controlSize = 26
	if r.Left() != controlSize || !d.hasHeader || d.started {
		return picture.Invalid("position or size of the chunk fcTL")
	}
	number := r.Big32()
	var a area
	a.width, a.height = int(int32(r.Big32())), int(int32(r.Big32()))
	a.x, a.y = int(int32(r.Big32())), int(int32(r.Big32()))
	r.Skip(4) // The time to show the image.
	dispose, blend := disposal(r.Byte()), r.Byte()
	if number == 0 && a != (area{0, 0, d.width, d.height}) || a.width <= 0 || a.height <= 0 || a.x < 0 || a.y < 0 ||
		a.width > d.width-a.x || a.height > d.height-a.y {
		return picture.Invalid("area of an image")
	}
	if blend > 1 {
		return picture.Invalid("operation of an image")
	}
	if (number == 0 || d.previous == nil) && dispose == disposePrevious {
		dispose = disposeBackground // There is no previous picture.
	}
	opaque := false
	switch d.Stream.PixelFormat {
	case avutil.PixelFormatRGB24, avutil.PixelFormatRGB48BE, avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16BE,
		avutil.PixelFormatMONOBLACK:
		opaque = !d.hasTransparent
	}
	d.animation = animation{area: a, disposal: dispose, blend: blend != 0 && !opaque}
	return nil
}

// packed tells if the reader puts the rows of the image at the start of the rows of the frame. This is necessary if a pixel
// is smaller than a byte, because then the position of the image is not a number of bytes.
func (d *decoder) packed() bool { return d.animated && d.bits() <= 4 && !d.interlaced }

// pixelSize returns the number of bytes of a pixel in the frame.
func (d *decoder) pixelSize() int {
	if d.color == paletted {
		return 4
	}
	size := d.reader.size
	if d.expandsTransparent() {
		size += (d.depth + 7) / 8
	}
	return size
}

// compose adds the previous picture to the current image.
//
// Parameters:
//   - f: the frame with the current image.
func (d *decoder) compose(f *avutil.Frame) error {
	if d.blend && f.PixelFormat != avutil.PixelFormatRGBA && f.PixelFormat != avutil.PixelFormatYA8 {
		return picture.Unsupported("operation for this pixel format")
	}
	size, a := d.pixelSize(), d.area
	left, right, end := a.x*size, (a.x+a.width)*size, f.Width*size
	for y := range f.Height {
		row, old := picture.Row(f, 0, y)[:end], picture.Row(d.previous, 0, y)[:end]
		if y < a.y || y >= a.y+a.height {
			copy(row, old)
			continue
		}
		copy(row[:left], old)
		copy(row[right:], old[right:])
		if d.blend {
			blend(row[left:right], old[left:right], size)
		}
	}
	return nil
}

// blend puts pixels over other pixels. The last byte of a pixel is its alpha value.
//
// Parameters:
//   - row: the pixels at the front. They become the result.
//   - old: the pixels at the back.
//   - size: the number of bytes in a pixel.
func blend(row, old []byte, size int) {
	for i := 0; i+size <= len(row); i += size {
		front, back := row[i:][:size], old[i:][:size]
		a, b := uint32(front[size-1]), uint32(back[size-1])
		if a == 0xFF {
			continue
		}
		if a == 0 {
			copy(front, back)
			continue
		}
		alpha := a + divide255((0xFF-a)*b)
		for j := range size - 1 {
			x, y := uint32(front[j]), uint32(back[j])
			if b == 0xFF {
				front[j] = byte(divide255(a*x + (0xFF-a)*y))
			} else {
				front[j] = byte((0xFF*a*x + (0xFF-a)*b*y) / (0xFF * alpha))
			}
		}
		front[size-1] = byte(alpha)
	}
}

// divide255 divides a number by 255 and rounds the result.
//
// Parameters:
//   - v: the number, which is less than 65536.
func divide255(v uint32) uint32 { return (v + 128) * 257 >> 16 }

// keepPrevious keeps the picture on which the next one depends.
//
// Parameters:
//   - f: the current picture.
func (d *decoder) keepPrevious(f *avutil.Frame) error {
	switch d.disposal {
	case disposePrevious:
	case disposeBackground:
		next, err := f.Copy()
		if err != nil {
			return err
		}
		size := d.pixelSize()
		for y := range d.area.height {
			clear(picture.Row(next, 0, d.area.y+y)[d.area.x*size:][:d.area.width*size])
		}
		d.setPrevious(next)
	default:
		d.setPrevious(f.Share())
	}
	return nil
}
