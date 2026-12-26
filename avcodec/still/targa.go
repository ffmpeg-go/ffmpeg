// Targa (.tga) image decoder
// Copyright (c) 2006 Konstantin Shishkov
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

// Ported to Go from libavcodec/targa.c in FFmpeg 9.1.

package still

import (
	"encoding/binary"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	targaNoData     = 0
	targaGray       = 3
	targaCompressed = 8 // A bit in the type of the picture.

	// These are bits in the descriptor of the picture.
	targaRightToLeft = 0x10
	targaTopToBottom = 0x20
	targaTwoWay      = 0x40
	targaFourWay     = 0x80
)

// targaRows gives the rows of a picture in the order of the file.
type targaRows struct {
	frame      *avutil.Frame
	interleave int // The distance between two rows of the file: 1, 2 or 4.
	bottomUp   bool
	y          int // The number of the current row in the file. It is negative after the last row.
}

// row returns the memory of the current row.
func (r *targaRows) row() []byte {
	if r.bottomUp {
		return picture.Row(r.frame, 0, r.frame.Height-1-r.y)
	}
	return picture.Row(r.frame, 0, r.y)
}

// next goes to the next row. The result is false after the last one.
func (r *targaRows) next() bool {
	if r.y += r.interleave; r.y < r.frame.Height {
		return true
	}
	r.y = (r.y + 1) & (r.interleave - 1)
	return r.y != 0 && r.y < r.frame.Height
}

// readTarga reads a Targa file. Refer to [picture.Function].
func readTarga(b *picture.Base, data []byte) (*avutil.Frame, error) {
	r := bitio.NewBytes(data)
	identifier, hasPalette, kind := int(r.Byte()), r.Byte() != 0, r.Byte()
	first, colors, colorBits := int(r.Little16()), int(r.Little16()), r.Byte()
	r.Skip(4) // The position on the screen.
	width, height := int(r.Little16()), int(r.Little16())
	bits, flags := int(r.Byte()), r.Byte()
	if !hasPalette {
		first, colors, colorBits = 0, 0, 0
	}
	if r.Left() < identifier+2*colors {
		return nil, picture.Invalid("size of the header")
	}
	r.Skip(identifier)

	switch bits {
	case 8:
		b.Stream.PixelFormat = avutil.PixelFormatPAL8
		if kind&^targaCompressed == targaGray {
			b.Stream.PixelFormat = avutil.PixelFormatGRAY8
		}
	case 15, 16:
		b.Stream.PixelFormat = avutil.PixelFormatRGB555LE
	case 24:
		b.Stream.PixelFormat = avutil.PixelFormatBGR24
	case 32:
		b.Stream.PixelFormat = avutil.PixelFormatBGRA
	default:
		return nil, picture.Invalid("number of bits")
	}
	if colors != 0 && colors+first > 256 {
		return nil, picture.Invalid("number of colors")
	}
	if err := b.SetSize(width, height); err != nil {
		return nil, err
	}
	if kind&^targaCompressed == targaNoData {
		return nil, nil
	}
	size := (bits + 1) >> 3 // The number of bytes in a pixel.
	compressed := kind&targaCompressed != 0
	if !compressed && r.Left() < width*size*height {
		return nil, picture.Invalid("size of the image")
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	if colors != 0 {
		if err := readTargaPalette(&r, f, first, colors, int(colorBits)); err != nil {
			return nil, err
		}
	}

	rows := targaRows{frame: f, interleave: 1, bottomUp: flags&targaTopToBottom == 0}
	if flags&targaTwoWay != 0 {
		rows.interleave = 2
	} else if flags&targaFourWay != 0 {
		rows.interleave = 4
	}
	if compressed {
		if err := expandTarga(&r, &rows, size); err != nil {
			return nil, err
		}
	} else {
		if r.Left() < width*size*height {
			return nil, picture.Invalid("size of the image")
		}
		for more := true; more; more = rows.next() {
			r.Read(rows.row()[:width*size])
		}
	}
	if flags&targaRightToLeft != 0 && bits != 15 { // FFmpeg does not turn pictures with 15 bits.
		for y := range height {
			mirror(picture.Row(f, 0, y)[:width*size], size)
		}
	}
	return f, nil
}

// readTargaPalette reads the colors.
//
// Parameters:
//   - r: the file at the position of the palette.
//   - f: the frame.
//   - first: the number of the first color.
//   - colors: the number of colors.
//   - bits: the number of bits in a color.
func readTargaPalette(r *bitio.Bytes, f *avutil.Frame, first, colors, bits int) error {
	size, found := map[int]int{32: 4, 24: 3, 16: 2, 15: 2}[bits]
	if !found {
		return picture.Invalid("number of bits in a color")
	}
	if f.PixelFormat != avutil.PixelFormatPAL8 {
		r.Skip(colors * size)
		return nil
	}
	if r.Left() < colors*size {
		return picture.Invalid("size of the palette")
	}
	palette := picture.Palette(f)[first:][:colors]
	for i := range palette {
		switch size {
		case 4:
			palette[i] = r.Little32()
		case 3:
			palette[i] = picture.Opaque | r.Little24()
		case 2:
			v := uint32(r.Little16())
			v = v&0x7C00<<9 | v&0x03E0<<6 | v&0x001F<<3
			palette[i] = picture.Opaque | v | v&0xE0E0E0>>5
		}
	}
	return nil
}

// expandTarga decompresses the pixels. A run can continue in the next row.
//
// Parameters:
//   - r: the file at the position of the pixels.
//   - rows: the rows of the frame.
//   - size: the number of bytes in a pixel.
func expandTarga(r *bitio.Bytes, rows *targaRows, size int) error {
	left := rows.row()[:rows.frame.Width*size]
	for {
		if r.Left() <= 0 {
			return picture.Invalid("size of the image")
		}
		command := r.Byte()
		count, repeat := int(command&0x7F+1)*size, command&0x80 != 0
		var pixel []byte
		if repeat {
			if pixel = r.Next(size); len(pixel) < size {
				return picture.Invalid("size of the image")
			}
		}
		for count > 0 {
			part := left[:min(count, len(left))]
			if repeat {
				picture.Repeat(part, pixel)
			} else if r.Read(part) < len(part) {
				return picture.Invalid("size of the image")
			}
			count -= len(part)
			if left = left[len(part):]; len(left) > 0 {
				continue
			}
			if !rows.next() {
				if count > 0 {
					return picture.Invalid("size of a run")
				}
				return nil
			}
			left = rows.row()[:rows.frame.Width*size]
		}
	}
}

// mirror changes the order of the pixels in a row.
//
// Parameters:
//   - row: the row.
//   - size: the number of bytes in a pixel.
func mirror(row []byte, size int) {
	switch size {
	case 1:
		slices.Reverse(row)
	case 2:
		slices.Reverse(avutil.View[uint16](row))
	case 4:
		slices.Reverse(avutil.View[uint32](row))
	case 3:
		for a, b := 0, len(row)-3; a < b; a, b = a+3, b-3 {
			left := uint32(binary.LittleEndian.Uint16(row[a:])) | uint32(row[a+2])<<16
			copy(row[a:a+3], row[b:b+3])
			row[b], row[b+1], row[b+2] = byte(left), byte(left>>8), byte(left>>16)
		}
	}
}
