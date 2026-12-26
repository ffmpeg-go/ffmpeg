// SGI image decoder
// Todd Kirby <doubleshot@pacbell.net>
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

// Ported to Go from libavcodec/sgidec.c and libavcodec/sgi.h in FFmpeg 9.1.

package still

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	sgiHeaderSize = 512
	sgiSignature  = 474
)

// sgiFormats gives the pixel format for each number of components, with 8 bits and with 16 bits.
var sgiFormats = map[int][2]avutil.PixelFormat{
	1: {avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16BE},
	3: {avutil.PixelFormatGBRP, avutil.PixelFormatGBRP16BE},
	4: {avutil.PixelFormatGBRAP, avutil.PixelFormatGBRAP16BE},
}

// readSGI reads an SGI file. Refer to [picture.Function].
func readSGI(b *picture.Base, data []byte) (*avutil.Frame, error) {
	if len(data) < sgiHeaderSize {
		return nil, picture.Invalid("size of the header")
	}
	r := bitio.NewBytes(data)
	if r.Big16() != sgiSignature {
		return nil, picture.Invalid("signature")
	}
	compressed, size, dimensions := r.Byte() != 0, int(r.Byte()), r.Big16()
	width, height, components := int(r.Big16()), int(r.Big16()), int(r.Big16())
	if size != 1 && size != 2 {
		return nil, picture.Invalid("size of a sample")
	}
	if dimensions != 2 && dimensions != 3 {
		return nil, picture.Invalid("number of dimensions")
	}
	formats, found := sgiFormats[components]
	if !found {
		return nil, picture.Invalid("number of components")
	}
	b.Stream.PixelFormat = formats[size-1]
	if err := b.SetSize(width, height); err != nil {
		return nil, err
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}

	r.Seek(sgiHeaderSize)
	table := r // The positions of the compressed rows.
	if compressed && r.Left() < components*height*8 || !compressed && r.Left() < components*height*width*size {
		return nil, picture.Invalid("size of the image")
	}
	for component := range components {
		plane := component
		if components > 1 {
			plane = [4]int{2, 0, 1, 3}[component] // The file has the order red, green, blue.
		}
		for y := height - 1; y >= 0; y-- {
			row := picture.Row(f, plane, y)[:width*size]
			if !compressed {
				r.Read(row)
				continue
			}
			r.Seek(int(table.Big32()))
			if !expandSGI(&r, row, size) {
				return nil, picture.Invalid("size of a row")
			}
		}
	}
	return f, nil
}

// expandSGI decompresses one row of one component. The result is false if the data does not fill the row.
//
// Parameters:
//   - r: the file at the position of the row.
//   - row: the destination.
//   - size: the number of bytes in a sample.
func expandSGI(r *bitio.Bytes, row []byte, size int) bool {
	for len(row) > 0 {
		if r.Left() < size {
			return false
		}
		command := r.Byte()
		if size == 2 {
			command = r.Byte() // The first byte has no meaning.
		}
		count := int(command&0x7F) * size
		if count == 0 || count > len(row) {
			return false
		}
		if command&0x80 != 0 {
			r.Read(row[:count]) // The other samples stay zero at the end of the data.
		} else if sample := r.Next(size); len(sample) == size {
			picture.Repeat(row[:count], sample)
		}
		row = row[count:]
	}
	return true
}
