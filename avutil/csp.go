// colorspace values
// Copyright (c) 2016 Ronald S. Bultje <rsbultje@gmail.com>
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

// Ported to Go from libavutil/csp.c and libavfilter/colorspace.c in FFmpeg 9.1.

package avutil

// lumaCoefficients gives the parts of red, green and blue in the luma, multiplied by 100000.
var lumaCoefficients = map[ColorSpace][3]float64{
	SpaceFCC:       {30000, 59000, 11000},
	SpaceBT470BG:   {29900, 58700, 11400},
	SpaceSMPTE170M: {29900, 58700, 11400},
	SpaceBT709:     {21260, 71520, 7220},
	SpaceSMPTE240M: {21200, 70100, 8700},
	SpaceYCgCo:     {25000, 50000, 25000},
	SpaceRGB:       {100000, 100000, 100000},
	SpaceBT2020NCL: {26270, 67800, 5930},
	SpaceBT2020CL:  {26270, 67800, 5930},
}

// LumaCoefficients returns the parts of red, green and blue in the luma.
//
// The result ok is false if the color space has no such parts.
func (v ColorSpace) LumaCoefficients() (parts [3]float64, ok bool) {
	parts, ok = lumaCoefficients[v]
	for i := range parts {
		parts[i] /= 100000
	}
	return parts, ok
}

// FromRGB returns the matrix that converts red, green and blue to luma and chroma. The values of red, green, blue and
// luma are from 0 to 1. The values of the chroma are from -0.5 to 0.5.
//
// The result ok is false if the color space has no such matrix.
func (v ColorSpace) FromRGB() (matrix [3][3]float64, ok bool) {
	switch v {
	case SpaceYCgCo:
		return [3][3]float64{{0.25, 0.5, 0.25}, {-0.25, 0.5, -0.25}, {0.5, 0, -0.5}}, true
	case SpaceRGB:
		return [3][3]float64{{0, 1, 0}, {0, -0.5, 0.5}, {0.5, -0.5, 0}}, true
	}
	parts, ok := v.LumaCoefficients()
	if !ok {
		return matrix, false
	}
	r, g, b := parts[0], parts[1], parts[2]
	blue, red := 0.5/(b-1), 0.5/(r-1)
	return [3][3]float64{{r, g, b}, {blue * r, blue * g, 0.5}, {0.5, red * g, red * b}}, true
}
