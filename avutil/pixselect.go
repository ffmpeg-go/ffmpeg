// selection of a pixel format
// Copyright (c) 2009 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/pixdesc.c in FFmpeg 9.1.

package avutil

import (
	"math"
	"strings"
)

// colorType is the type of the colors in a pixel format.
type colorType int

const (
	colorNone colorType = iota
	colorRGB
	colorGray
	colorYUV
	colorYUVFull // The formats with names such as "yuvj420p".
	colorXYZ
)

// colorType returns the type of the colors.
func (d *PixelDescriptor) colorType() colorType {
	switch {
	case d.Flags&PixelPalette != 0:
		return colorRGB
	case d.Components == 1 || d.Components == 2:
		return colorGray
	case strings.HasPrefix(d.Name, "yuvj"):
		return colorYUVFull
	case d.Flags&PixelRGB != 0:
		return colorRGB
	case d.Flags&PixelXYZ != 0:
		return colorXYZ
	case d.Components == 0:
		return colorNone
	}
	return colorYUV
}

// HasAlpha tells if the format has an alpha component or a palette, which has alpha values.
func (d *PixelDescriptor) HasAlpha() bool { return d.Flags&PixelAlpha != 0 }

// PaddedBitsPerPixel returns the mean number of bits for one pixel, with padding bits.
func (d *PixelDescriptor) PaddedBitsPerPixel() int {
	var steps [4]int
	subsampling := d.ChromaShiftX + d.ChromaShiftY
	for c, component := range d.Component[:d.Components] {
		steps[component.Plane] = component.Step
		if c != 1 && c != 2 {
			steps[component.Plane] <<= subsampling
		}
	}
	bits := steps[0] + steps[1] + steps[2] + steps[3]
	if d.Flags&PixelBitstream == 0 {
		bits *= 8
	}
	return bits >> subsampling
}

// BestPixelFormat returns the format that keeps the most information of a source.
//
// Parameters:
//   - candidates: the permitted formats. If two are equally good, the smaller or the first one is the result.
//   - src: the format of the source.
//   - alpha: false if the alpha values of the source are not important.
func BestPixelFormat(candidates []PixelFormat, src PixelFormat, alpha bool) PixelFormat {
	best := PixelNone
	bestScore := 0
	for _, f := range candidates {
		score := pixelFormatScore(f, src, alpha)
		if best != PixelNone {
			if score < bestScore {
				continue
			}
			if score == bestScore {
				a, b := best.Descriptor(), f.Descriptor()
				if x, y := a.PaddedBitsPerPixel(), b.PaddedBitsPerPixel(); y > x || y == x && b.Components >= a.Components {
					continue
				}
			}
		}
		best, bestScore = f, score
	}
	return best
}

// pixelFormatScore returns a number that is larger if a conversion loses less information.
//
// Parameters: refer to [BestPixelFormat].
func pixelFormatScore(dst, src PixelFormat, alpha bool) int {
	s, d := src.Descriptor(), dst.Descriptor()
	if (s.Flags|d.Flags)&PixelHardware != 0 {
		if dst == src {
			return -1
		}
		return -2
	}
	if dst == src {
		return math.MaxInt32
	}
	if s.Components == 0 || d.Components == 0 {
		return -3
	}
	score := math.MaxInt32 - 1

	palette := dst == PixelFormatPAL8
	components := min(s.Components, d.Components)
	if palette {
		components = min(s.Components, 4)
	}
	for c := range components {
		depth := d.Component[c].Depth - 1
		if palette {
			depth = 7 / components
		}
		switch difference := s.Component[c].Depth - 1 - depth; {
		case difference > 0:
			score -= 65536 >> depth
		case difference < 0:
			score += difference // Prefer a depth that is not too large.
		}
	}
	score -= chromaPenalty(d, s)

	from, to := s.colorType(), d.colorType()
	compatible := from == to || to == colorRGB && from == colorGray ||
		to == colorYUVFull && (from == colorYUV || from == colorGray)
	if !compatible {
		score -= components * 65536 >> min(d.Component[0].Depth-1, s.Component[0].Depth-1)
	}
	if to == colorGray && from != colorGray {
		score -= 2 * 65536
	}
	losesAlpha := s.HasAlpha() && alpha
	if losesAlpha && !d.HasAlpha() {
		score -= 65536
	}
	if palette && (from != colorGray || losesAlpha) {
		score -= 65536
	}
	return score
}

// chromaPenalty returns the part of the score for a different chroma subsampling.
//
// Parameters:
//   - d, s: the formats of the result and of the source.
func chromaPenalty(d, s *PixelDescriptor) int {
	penalty := 0
	for _, shift := range [][2]int{{d.ChromaShiftX, s.ChromaShiftX}, {d.ChromaShiftY, s.ChromaShiftY}} {
		if shift[0] > shift[1] {
			penalty += 256 << shift[0]
		} else if shift[0] < shift[1] {
			penalty += 1 << (shift[1] - shift[0])
		}
	}
	// Prefer 4:2:0 to 4:2:2 and to 4:1:1, because more decoders support it.
	if d.ChromaShiftX == 1 && d.ChromaShiftY == 1 {
		if s.ChromaShiftX == 0 && s.ChromaShiftY == 0 {
			penalty -= 512
		}
		if s.ChromaShiftX == 2 && s.ChromaShiftY == 2 {
			penalty -= 4
		}
	}
	return penalty
}

// IsYUV tells if the format has luma and chroma. The color space and the color range are important only for these
// formats.
func (d *PixelDescriptor) IsYUV() bool {
	return d.Components >= 3 && d.Flags&(PixelRGB|PixelPalette|PixelXYZ|PixelFloat) == 0
}

// ForcedFullRange tells if the name of the format shows that the values use the full range, such as "yuvj420p".
func (d *PixelDescriptor) ForcedFullRange() bool { return strings.HasPrefix(d.Name, "yuvj") }
