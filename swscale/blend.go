// blending of transparent pictures
// Copyright (C) 2015 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/alphablend.c in FFmpeg 9.1.

package swscale

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// withoutAlpha returns the little-endian format that has the same colors and no alpha.
func (f format) withoutAlpha() (avutil.PixelFormat, bool) {
	switch f.PixelFormat {
	case avutil.PixelFormatARGB, avutil.PixelFormatRGBA:
		return avutil.PixelFormatRGB24, true
	case avutil.PixelFormatABGR, avutil.PixelFormatBGRA:
		return avutil.PixelFormatBGR24, true
	case avutil.PixelFormatYA8:
		return avutil.PixelFormatGRAY8, true
	}
	if !blendFormats[f.PixelFormat] {
		return avutil.PixelNone, false
	}
	names := strings.NewReplacer("yuva", "yuv", "gbrap", "gbrp", "rgba64", "rgb48", "bgra64", "bgr48", "ya16", "gray16")
	opaque, err := avutil.ParsePixelFormat(names.Replace(describe(f.little()).Name))
	return opaque, err == nil
}

// blendFormats has the formats that the function [blendStep] can use, without the packed formats with 8 bits.
var blendFormats = formatSet(`yuva420p yuva422p yuva444p gbrap gbrap10+ gbrap12+ gbrap14+ gbrap16+ rgba64+ bgra64+ ya16+
	yuva420p9+ yuva422p9+ yuva444p9+ yuva420p10+ yuva422p10+ yuva444p10+ yuva420p16+ yuva422p16+ yuva444p16+`)

// blender puts a picture on a background of one or two gray colors.
type blender struct {
	src, dst format
	targets  [2]uint32 // The colors of the squares of the background.
}

// blendStep makes a step that removes the alpha of a picture.
//
// Parameters:
//   - src, dst: the formats.
//   - mode: the type of the background.
func blendStep(src, dst format, mode AlphaBlend) step {
	b := &blender{src: src, dst: dst}
	if mode == AlphaCheckerboard {
		half := uint32(1) << (src.depth() - 1)
		b.targets = [2]uint32{half / 2, 3 * half / 2}
	}
	return &simpleStep{1 << src.ChromaShiftY, b.convert}
}

// convert blends some rows. Refer to [step].
func (b *blender) convert(dst, src *picture, y, height int) {
	colors := b.src.Components - 1
	alpha := make([]int32, src.width)
	next := make([]int32, src.width)
	values := make([]int32, src.width)
	from := b.src.layoutOf(colors)
	for i := range colors {
		shiftX, shiftY := b.src.planeShifts(i)
		in, out := b.src.layoutOf(i), b.dst.storeOf(i)
		row := values[:ceilShift(src.width, shiftX)]
		for line := y >> shiftY; line < ceilShift(y+height, shiftY); line++ {
			first := line << shiftY
			load(alpha, src.row(from.plane, first), from)
			if shiftX|shiftY != 0 {
				second := []int32(nil)
				if shiftY != 0 && first+1 < src.height {
					second = next
					load(second, src.row(from.plane, first+1), from)
				}
				joinAlpha(alpha, second, len(row))
			}
			load(row, src.row(in.plane, line), in)
			b.blend(row, alpha, line, i > 0 && !b.src.isRGB())
			out.write(dst.row(out.plane, line), row, 0)
		}
	}
}

// joinAlpha calculates the mean alpha for each chroma sample.
//
// Parameters:
//   - alpha: the alpha of the first row. The function writes the result here.
//   - second: the alpha of the second row, or nil.
//   - width: the number of chroma samples.
func joinAlpha(alpha, second []int32, width int) {
	for x := range width {
		a, b := 2*x, min(2*x+1, len(alpha)-1)
		if second != nil {
			alpha[x] = (alpha[a] + alpha[b] + second[a] + second[b] + 2) >> 2
		} else {
			alpha[x] = (alpha[a] + alpha[b]) >> 1
		}
	}
}

// blend blends the values of one component.
//
// Parameters:
//   - values: the values.
//   - alpha: the alpha for each value.
//   - y: the index of the row.
//   - chroma: true if the background of the component is the value without color.
func (b *blender) blend(values, alpha []int32, y int, chroma bool) {
	depth := b.src.depth()
	limit, half := uint32(1)<<depth-1, uint32(1)<<(depth-1)
	for x, v := range values {
		target := half
		if !chroma {
			target = b.targets[(x^y)>>5&1]
		}
		a := uint32(alpha[x])
		sum := uint32(v)*a + target*(limit-a) + half
		values[x] = int32(min((sum+sum>>depth)>>depth, limit))
	}
}
