// QOI image format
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

// Ported to Go from libavcodec/qoidec.c and libavcodec/qoi.h in FFmpeg 9.1.

package still

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// readQOI reads a QOI file. Refer to [picture.Function].
func readQOI(b *picture.Base, data []byte) (*avutil.Frame, error) {
	const smallest = 20
	if len(data) < smallest {
		return nil, picture.Invalid("size of the file")
	}
	r := bitio.NewBytes(data)
	r.Skip(4)
	width, height := int(int32(r.Big32())), int(int32(r.Big32()))
	channels, space := int(r.Byte()), r.Byte()
	if space > 1 {
		return nil, picture.Invalid("color space")
	}
	if space == 1 {
		b.Stream.Color.Transfer = avutil.TransferLinear
	}
	if err := b.SetSize(width, height); err != nil {
		return nil, err
	}
	switch channels {
	case 3:
		b.Stream.PixelFormat = avutil.PixelFormatRGB24
	case 4:
		b.Stream.PixelFormat = avutil.PixelFormatRGBA
	default:
		return nil, picture.Invalid("number of channels")
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	d := qoi{source: r, pixel: [4]byte{3: 255}}
	for y := range height {
		row := picture.Row(f, 0, y)[:width*channels]
		for ; len(row) > 0; row = row[channels:] {
			if d.run > 0 {
				d.run--
			} else if !d.next() {
				return f, nil // The other pixels stay black.
			}
			copy(row[:channels], d.pixel[:])
		}
	}
	return f, nil
}

// qoi reads the pixels of a QOI file.
type qoi struct {
	source bitio.Bytes
	pixel  [4]byte     // The current pixel.
	recent [64][4]byte // The pixels before it. The position depends on the color.
	run    int         // The number of times to repeat the pixel.
}

// next reads the next pixel. The result is false at the end of the data.
func (d *qoi) next() bool {
	const end = 4 // The file ends with more bytes, which are not pixels.
	if d.source.Left() <= end {
		return false
	}
	p := &d.pixel
	switch command := d.source.Byte(); {
	case command == 0xFE:
		d.source.Read(p[:3])
	case command == 0xFF:
		d.source.Read(p[:])
	case command < 0x40:
		*p = d.recent[command]
	case command < 0x80: // A small difference.
		p[0] += command>>4&3 - 2
		p[1] += command>>2&3 - 2
		p[2] += command&3 - 2
	case command < 0xC0: // The difference of red and blue depends on the difference of green.
		green, others := command&0x3F-32, d.source.Byte()
		p[0] += green - 8 + others>>4
		p[1] += green
		p[2] += green - 8 + others&0xF
	default:
		d.run = int(command & 0x3F)
	}
	d.recent[(int(p[0])*3+int(p[1])*5+int(p[2])*7+int(p[3])*11)%64] = *p
	return true
}
