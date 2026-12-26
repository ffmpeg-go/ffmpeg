// Sun Rasterfile (.sun/.ras/im{1,8,24}/.sunras) image decoder
// Copyright (c) 2007, 2008 Ivo van Poorten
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

// Ported to Go from libavcodec/sunrast.c and libavcodec/sunrast.h in FFmpeg 9.1.

package still

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	sunSignature  = 0x59A66A95
	sunHeaderSize = 32
	sunRun        = 0x80 // The byte that starts a run.

	// These are the types of a file.
	sunCompressed   = 2
	sunRGB          = 3
	sunExperimental = 0xFFFF
)

// sunFormat returns the pixel format of a file, or [avutil.PixelNone].
//
// Parameters:
//   - bits: the number of bits in a pixel.
//   - kind: the type of the file.
//   - hasPalette: the file has a palette.
func sunFormat(bits int, kind uint32, hasPalette bool) avutil.PixelFormat {
	switch {
	case (bits == 1 || bits == 4 || bits == 8) && hasPalette:
		return avutil.PixelFormatPAL8
	case bits == 1:
		return avutil.PixelFormatMONOWHITE
	case bits == 8:
		return avutil.PixelFormatGRAY8
	case bits == 24 && kind == sunRGB:
		return avutil.PixelFormatRGB24
	case bits == 24:
		return avutil.PixelFormatBGR24
	case bits == 32 && kind == sunRGB:
		return avutil.PixelFormat0RGB
	case bits == 32:
		return avutil.PixelFormat0BGR
	}
	return avutil.PixelNone
}

// readSun reads a Sun Rasterfile. Refer to [picture.Function].
func readSun(b *picture.Base, data []byte) (*avutil.Frame, error) {
	r := bitio.NewBytes(data)
	if len(data) < sunHeaderSize || r.Big32() != sunSignature {
		return nil, picture.Invalid("signature")
	}
	width, height, bits := int(int32(r.Big32())), int(int32(r.Big32())), int(r.Big32())
	r.Skip(4) // The size of the image.
	kind, paletteKind, paletteSize := r.Big32(), r.Big32(), int(r.Big32())
	switch {
	case kind == sunExperimental || paletteKind == 2 || kind == 4 || kind == 5:
		return nil, picture.Unsupported("type of the file")
	case kind > 5 || paletteKind > 2:
		return nil, picture.Invalid("type of the file")
	case paletteSize > 768:
		return nil, picture.Invalid("size of the palette")
	}
	if b.Stream.PixelFormat = sunFormat(bits, kind, paletteSize > 0); b.Stream.PixelFormat == avutil.PixelNone {
		return nil, picture.Invalid("number of bits")
	}
	if err := b.SetSize(width, height); err != nil {
		return nil, err
	}
	size := (bits*width + 7) >> 3
	if r.Left() < paletteSize+size*height*3/256 {
		return nil, picture.Invalid("size of the image")
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	colors := r.Next(paletteSize)
	if f.PixelFormat == avutil.PixelFormatPAL8 {
		count := len(colors) / 3
		if len(colors)%3 != 0 {
			return nil, picture.Invalid("size of the palette")
		}
		palette := picture.Palette(f)
		for i := range count {
			palette[i] = picture.Opaque | uint32(colors[i])<<16 | uint32(colors[count+i])<<8 | uint32(colors[2*count+i])
		}
	}

	next := uncompressedSun
	if kind == sunCompressed {
		next = new(sunExpander).row
	}
	packed := f.PixelFormat == avutil.PixelFormatPAL8 && bits < 8
	row := make([]byte, size+size&1) // The size of a row is a multiple of 2 in the file.
	for y := range height {
		clear(row)
		if !next(&r, row) {
			break
		}
		if dst := picture.Row(f, 0, y); packed {
			picture.Unpack(dst[:width], row, bits)
		} else {
			copy(dst, row[:size])
		}
	}
	return f, nil
}

// uncompressedSun reads a row that is not compressed. The result is false if there are not as many bytes.
//
// Parameters:
//   - r: the file at the position of the row.
//   - row: the destination.
func uncompressedSun(r *bitio.Bytes, row []byte) bool {
	if r.Left() < len(row) {
		return false
	}
	r.Read(row)
	return true
}

// sunExpander decompresses the rows. A run can continue in the next row.
type sunExpander struct {
	run   int // The number of bytes that remain in the run.
	value byte
}

// row reads the next row. The result is false at the end of the data.
//
// Parameters:
//   - r: the file at the position of the row.
//   - row: the destination.
func (e *sunExpander) row(r *bitio.Bytes, row []byte) bool {
	for i := range row {
		if e.run == 0 {
			if r.Left() == 0 {
				return i > 0
			}
			if e.run, e.value = 1, r.Byte(); e.value == sunRun {
				if e.run = int(r.Byte()) + 1; e.run != 1 {
					e.value = r.Byte()
				}
			}
		}
		row[i] = e.value
		e.run--
	}
	return true
}
