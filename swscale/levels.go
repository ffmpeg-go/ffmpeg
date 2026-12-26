// Conversion of YUV to RGB with a formula
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/output.c in FFmpeg 9.1.

package swscale

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// levelFormula calculates the same levels as the tables of [yuvToRGB], for formats that have one byte for each color. Vectors
// can calculate faster than they can read tables.
//
// The index of a luma value in a table is the sum of the luma and the offset for the chroma. The level is
// (start + index*scale) >> 16, limited to a byte.
type levelFormula struct {
	start, scale              int32
	red, greenU, greenV, blue vectorChroma
	redAt, greenAt, blueAt    uint32 // The position of the byte in a pixel, in bits.
	unused                    uint32 // The bits that are one in all pixels.
	size                      int    // The number of bytes in a pixel.
}

// chromaFormula calculates the offset for a chroma value: base + chroma*scale >> 16.
type chromaFormula struct{ base, scale int64 }

// vectorChroma is [chromaFormula] with values that are sufficiently small for vectors.
type vectorChroma struct{ base, scale int32 }

// newLevelFormula makes a formula. It returns nil if the numbers are too large for vectors.
//
// Parameters:
//   - scale, offset: refer to [yuvToRGB.fillTables].
//   - red, greenU, greenV, blue: the offsets of the colors.
func newLevelFormula(scale, offset int64, red, greenU, greenV, blue chromaFormula) *levelFormula {
	start := firstLevel(scale, offset) + 0x8000
	l := &levelFormula{start: int32(start), scale: int32(scale)}
	fits := max(start, -start)+max(scale, -scale)*lumaEntries <= math.MaxInt32
	for i, to := range []*vectorChroma{&l.red, &l.greenU, &l.greenV, &l.blue} {
		from := [...]chromaFormula{red, greenU, greenV, blue}[i]
		fits = fits && max(from.scale, -from.scale) < math.MaxInt32>>8
		*to = vectorChroma{int32(from.base), int32(from.scale)}
	}
	if !fits {
		return nil
	}
	return l
}

// setLayout sets the positions of the colors. It returns false if the format does not have one byte for each color.
//
// Parameters:
//   - f: the output format.
//   - opaque: refer to [yuvToRGB.fillTables].
func (l *levelFormula) setLayout(f format, opaque bool) bool {
	bpp := f.BitsPerPixel()
	if bpp != 24 && bpp != 32 || f.PaddedBitsPerPixel() != bpp || f.has(avutil.PixelPlanar) || f.depth() != 8 {
		return false
	}
	l.size = bpp / 8
	at := func(i int) uint32 { return uint32(8 * f.Component[i].Offset) }
	l.redAt, l.greenAt, l.blueAt = at(0), at(1), at(2)
	if bpp == 32 && opaque {
		l.unused = 255 << at(3)
	}
	return true
}

// levelRow writes pixels with one byte for each color.
//
// Parameters:
//   - dst: the output.
//   - y: the luma values. The other parameters have one value for two pixels.
//   - u, v: the chroma values.
//   - c: the conversion. It has a formula.
type levelRow[T uint8 | int32] func(dst []byte, y, u, v []T, c *yuvToRGB)

// The functions for the values of a picture, and for the values after the vertical scaling.
var (
	levelBytes  = kernel.New(levelRow[uint8](levelsPlain[uint8]))
	levelValues = kernel.New(levelRow[int32](levelsPlain[int32]))
)

// levelsPlain is [levelRow] with the tables.
//
// Parameters: refer to levelRow.
func levelsPlain[T uint8 | int32](dst []byte, y, u, v []T, c *yuvToRGB) {
	size := c.formula.size
	for x := 0; x < len(y); x += 2 {
		red, green, blue := c.pick(int32(u[x/2]), int32(v[x/2]))
		for i, luma := range y[x:min(x+2, len(y))] {
			at, luma := size*(x+i), int32(luma)
			if size == 3 {
				pixel := dst[at : at+3 : at+3]
				pixel[c.formula.redAt/8] = byte(c.red[red+luma])
				pixel[c.formula.greenAt/8] = byte(c.green[green+luma])
				pixel[c.formula.blueAt/8] = byte(c.blue[blue+luma])
				continue
			}
			binary.LittleEndian.PutUint32(dst[at:], c.red[red+luma]+c.green[green+luma]+c.blue[blue+luma])
		}
	}
}
