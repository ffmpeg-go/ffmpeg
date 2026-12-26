// Usability information of H.264, HEVC and VVC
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

// Ported to Go from libavcodec/h2645_vui.c and h2645data.c in FFmpeg 9.1.

package nal

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Display is the first part of the usability information (VUI) in a sequence parameter set. H.264 and HEVC have it in common.
type Display struct {
	Aspect    avutil.Rational // The width of a pixel divided by its height. The numerator is zero if it is not known.
	HasSignal bool            // The range of the colors is in the stream.
	HasColor  bool            // The primaries, the transfer function and the color space are in the stream.
	Color     avutil.Color
}

const customAspect = 255 // The code for a shape of the pixels that has its own numbers.

// pixelAspects gives the shape of a pixel for each code.
var pixelAspects = [...]avutil.Rational{
	{Num: 0, Den: 1}, {Num: 1, Den: 1}, {Num: 12, Den: 11}, {Num: 10, Den: 11}, {Num: 16, Den: 11}, {Num: 40, Den: 33},
	{Num: 24, Den: 11}, {Num: 20, Den: 11}, {Num: 32, Den: 11}, {Num: 80, Den: 33}, {Num: 18, Den: 11}, {Num: 15, Den: 11},
	{Num: 64, Den: 33}, {Num: 160, Den: 99}, {Num: 4, Den: 3}, {Num: 3, Den: 2}, {Num: 2, Den: 1},
}

// AspectCode returns the code for the shape of a pixel. The result is negative if there is no code.
//
// Parameters:
//   - aspect: the width and the height without a common divisor.
func AspectCode(aspect avutil.Rational) int { return slices.Index(pixelAspects[:], aspect) }

// Aspect returns the shape of a pixel. The numerator is zero if the shape is not known.
//
// Parameters:
//   - code: the code for the shape.
//   - width, height: the numbers for the code that has its own numbers.
func Aspect(code, width, height int) avutil.Rational {
	if code < len(pixelAspects) {
		return pixelAspects[code]
	} else if code == customAspect && width != 0 && height != 0 {
		return avutil.Rational{Num: width, Den: height}
	}
	return pixelAspects[0]
}

// ReadDisplay reads the first part of the usability information.
//
// Parameters:
//   - r: the parameter set, at the start of the information.
func ReadDisplay(r *bitio.Reader) (d Display) {
	d.Aspect.Den = 1
	if r.Flag() {
		code, width, height := int(r.Bits(8)), 0, 0
		if code == customAspect {
			width, height = int(r.Bits(16)), int(r.Bits(16))
		}
		d.Aspect = Aspect(code, width, height)
	}
	if r.Flag() {
		r.Skip(1) // The edges of the picture can be invisible.
	}
	if d.HasSignal = r.Flag(); d.HasSignal {
		r.Skip(3) // The video format, such as PAL.
		if d.Color.Range = avutil.RangeLimited; r.Flag() {
			d.Color.Range = avutil.RangeFull
		}
		if d.HasColor = r.Flag(); d.HasColor {
			d.Color.Primaries = KnownColor[avutil.ColorPrimaries](r.Bits(8))
			d.Color.Transfer = KnownColor[avutil.ColorTransfer](r.Bits(8))
			d.Color.Space = KnownColor[avutil.ColorSpace](r.Bits(8))
		}
	}
	d.Color.Location = avutil.ChromaLeft
	if r.Flag() {
		d.Color.Location = avutil.ChromaUnspecified
		if position := r.UE(); position <= 5 {
			d.Color.Location = avutil.ChromaLocation(position + 1)
		}
		r.UE() // The position in the other field.
	}
	return d
}

// colorProperty is a property that uses the codes of ITU-T H.273.
type colorProperty interface {
	avutil.ColorPrimaries | avutil.ColorTransfer | avutil.ColorSpace
	String() string
}

// KnownColor converts a code of a color property. The result is zero if the code has no meaning.
//
// Parameters:
//   - code: the code of ITU-T H.273.
func KnownColor[T colorProperty](code uint32) T {
	v := avutil.FromColorCode[T](int(code))
	// A property without a name shows its number.
	if name := v.String(); name == "reserved" || name[0] >= '0' && name[0] <= '9' {
		return 0
	}
	return v
}
