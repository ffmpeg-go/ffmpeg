// PC Paintbrush PCX (.pcx) image decoder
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

// Ported to Go from libavcodec/pcx.c in FFmpeg 9.1.

package still

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	pcxHeaderSize  = 128
	pcxPalette     = 16  // The position of the palette with 16 colors.
	pcxPaletteSize = 769 // The number of bytes of the palette with 256 colors, with the byte before it.
)

// readPCX reads a PCX file. Refer to [picture.Function].
func readPCX(b *picture.Base, data []byte) (*avutil.Frame, error) {
	if len(data) < pcxHeaderSize {
		return nil, picture.Invalid("size of the header")
	}
	r := bitio.NewBytes(data)
	if r.Byte() != 0x0A || r.Byte() > 5 {
		return nil, picture.Invalid("signature")
	}
	compressed, bits := r.Byte() != 0, int(r.Byte())
	left, top, right, bottom := int(r.Little16()), int(r.Little16()), int(r.Little16()), int(r.Little16())
	b.Stream.SampleAspect = avutil.Rational{Num: int(r.Little16()), Den: int(r.Little16())}
	if right < left || bottom < top {
		return nil, picture.Invalid("size of the image")
	}
	width, height := right-left+1, bottom-top+1
	r.Skip(49)
	planes, stride := int(r.Byte()), int(r.Little16())
	size := planes * stride // The number of bytes in a row of all planes.
	if size < (width*bits*planes+7)/8 || !compressed && size > r.Left()/height {
		return nil, picture.Invalid("size of a row")
	}
	switch {
	case planes == 3 && bits == 8:
		b.Stream.PixelFormat = avutil.PixelFormatRGB24
	case planes == 1 && (bits == 1 || bits == 2 || bits == 4 || bits == 8), bits == 1 && planes >= 2 && planes <= 4:
		b.Stream.PixelFormat = avutil.PixelFormatPAL8
	default:
		return nil, picture.Invalid("number of bits")
	}
	r.Skip(60)
	if err := b.SetSize(width, height); err != nil {
		return nil, err
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}

	large := planes == 1 && bits == 8 // The palette has 256 colors and is at the end of the file.
	if large && len(data) < pcxPaletteSize {
		return nil, nil
	}
	row := make([]byte, size)
	for y := range height {
		if r.Left() < 1 {
			return nil, picture.Invalid("size of the image")
		}
		expandPCX(&r, row, compressed)
		dst := picture.Row(f, 0, y)
		switch {
		case planes == 3 && bits == 8:
			for x := range width {
				dst[3*x], dst[3*x+1], dst[3*x+2] = row[x], row[x+stride], row[x+2*stride]
			}
		case large:
			copy(dst[:width], row)
		case planes == 1:
			picture.Unpack(dst[:width], row, bits)
		default: // Each plane has one bit of the number of the color.
			for x := range width {
				color := byte(0)
				for plane := planes - 1; plane >= 0; plane-- {
					color = color<<1 | row[plane*stride+x>>3]>>(7-x&7)&1
				}
				dst[x] = color
			}
		}
	}

	palette := []uint32(nil)
	if planes*bits < 24 {
		palette = picture.Palette(f)
	}
	switch {
	case large:
		r.Seek(len(data) - pcxPaletteSize)
		if r.Byte() != 12 {
			return nil, nil
		}
	case bits*planes == 1:
		palette[0], palette[1] = picture.Opaque, 0xFFFFFFFF
		return f, nil
	case bits < 8:
		r.Seek(pcxPalette)
		palette = palette[:16]
	}
	for i := range min(len(palette), r.Left()/3) {
		palette[i] = picture.Opaque | r.Big24()
	}
	return f, nil
}

// expandPCX reads one row. The bytes after the end of the data are zero.
//
// Parameters:
//   - r: the file at the position of the row.
//   - row: the destination.
//   - compressed: the row has runs of equal bytes. A run cannot continue in the next row.
func expandPCX(r *bitio.Bytes, row []byte, compressed bool) {
	if !compressed {
		clear(row[r.Read(row):])
		return
	}
	n, src, at := 0, r.Rest(), 0
	for n < len(row) && at < len(src) {
		value := src[at]
		at++
		if value < 0xC0 || at == len(src) {
			row[n] = value
			n++
			continue
		}
		run := row[n:min(n+int(value&0x3F), len(row))]
		value = src[at]
		at++
		for x := range run {
			run[x] = value
		}
		n += len(run)
	}
	r.Skip(at)
	clear(row[n:])
}
