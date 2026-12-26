// WBMP (Wireless Application Protocol Bitmap) image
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

// Ported to Go from libavcodec/wbmpdec.c in FFmpeg 9.1.

package still

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// readWBMP reads a WBMP file. Refer to [picture.Function].
func readWBMP(b *picture.Base, data []byte) (*avutil.Frame, error) {
	r := bitio.NewBytes(data)
	if wbmpNumber(&r) != 0 {
		return nil, picture.Invalid("type of the file")
	}
	r.Skip(1)
	width, height := wbmpNumber(&r), wbmpNumber(&r)
	if err := b.SetSize(int(int32(width)), int(int32(height))); err != nil {
		return nil, err
	}
	b.Stream.PixelFormat = avutil.PixelFormatMONOBLACK
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	for y := range f.Height {
		r.Read(picture.Row(f, 0, y)[:(f.Width+7)/8])
	}
	return f, nil
}

// wbmpNumber reads a number that has 7 bits in each byte. The largest bit of a byte tells if more bytes follow.
//
// Parameters:
//   - r: the file.
func wbmpNumber(r *bitio.Bytes) (number uint32) {
	for {
		v := r.Byte()
		number = number<<7 | uint32(v&0x7F)
		if v&0x80 == 0 {
			return number
		}
	}
}
