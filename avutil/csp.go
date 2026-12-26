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

import "math/big"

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

// Chromaticity is a color without its brightness, as the coordinates x and y of the CIE 1931 color space.
type Chromaticity struct{ X, Y Rational }

// XZ returns the parts X and Z of the color in the CIE XYZ color space, with a brightness Y of 1.
func (c Chromaticity) XZ() (x, z float64) {
	unit := float64(c.X.Den) * float64(c.Y.Num)
	x = float64(c.X.Num) * float64(c.Y.Den) / unit
	z = (float64(float64(c.X.Den)*float64(c.Y.Den)) - float64(float64(c.X.Num)*float64(c.Y.Den)) - float64(float64(c.Y.Num)*float64(c.X.Den))) / unit
	return x, z
}

// Gamut contains the colors of red, green, blue and white.
type Gamut struct{ Red, Green, Blue, White Chromaticity }

// These are the white points of the color primaries.
var (
	whiteD65 = chromaticity(3127, 3290)
	whiteC   = chromaticity(3100, 3160)
	whiteDCI = chromaticity(3140, 3510)
	whiteE   = Chromaticity{Rational{1, 3}, Rational{1, 3}}
)

// chromaticity makes a color.
//
// Parameters:
//   - x, y: the coordinates, multiplied by 10000.
func chromaticity(x, y int) Chromaticity {
	return Chromaticity{Rational{x, 10000}, Rational{y, 10000}}
}

// gamut makes a gamut.
//
// Parameters:
//   - white: the white point.
//   - v: the coordinates x and y of red, green and blue, multiplied by 10000.
func gamut(white Chromaticity, v ...int) Gamut {
	return Gamut{chromaticity(v[0], v[1]), chromaticity(v[2], v[3]), chromaticity(v[4], v[5]), white}
}

// gamuts gives the colors of each value of [ColorPrimaries].
var gamuts = map[ColorPrimaries]Gamut{
	PrimariesBT709:     gamut(whiteD65, 6400, 3300, 3000, 6000, 1500, 600),
	PrimariesBT470M:    gamut(whiteC, 6700, 3300, 2100, 7100, 1400, 800),
	PrimariesBT470BG:   gamut(whiteD65, 6400, 3300, 2900, 6000, 1500, 600),
	PrimariesSMPTE170M: gamut(whiteD65, 6300, 3400, 3100, 5950, 1550, 700),
	PrimariesSMPTE240M: gamut(whiteD65, 6300, 3400, 3100, 5950, 1550, 700),
	PrimariesSMPTE428:  gamut(whiteE, 7350, 2650, 2740, 7180, 1670, 90),
	PrimariesSMPTE431:  gamut(whiteDCI, 6800, 3200, 2650, 6900, 1500, 600),
	PrimariesSMPTE432:  gamut(whiteD65, 6800, 3200, 2650, 6900, 1500, 600),
	PrimariesFilm:      gamut(whiteC, 6810, 3190, 2430, 6920, 1450, 490),
	PrimariesBT2020:    gamut(whiteD65, 7080, 2920, 1700, 7970, 1310, 460),
	PrimariesEBU3213:   gamut(whiteD65, 6300, 3400, 2950, 6050, 1550, 770),
	PrimariesVGamut:    gamut(whiteD65, 7300, 2800, 1650, 8400, 1000, -300),
}

// Gamut returns the colors of the primaries.
//
// The result ok is false if the primaries are not known.
func (v ColorPrimaries) Gamut() (g Gamut, ok bool) {
	g, ok = gamuts[v]
	return g, ok
}

// near tells if the sum of the differences between the coordinates of all colors is less than 1/1000.
//
// Parameters:
//   - other: the other gamut.
func (g Gamut) near(other Gamut) bool {
	sum, difference := new(big.Rat), new(big.Rat)
	add := func(a, b Rational) {
		difference.Sub(big.NewRat(int64(a.Num), int64(a.Den)), big.NewRat(int64(b.Num), int64(b.Den)))
		sum.Add(sum, difference.Abs(difference))
	}
	for _, pair := range [][2]Chromaticity{{g.Red, other.Red}, {g.Green, other.Green}, {g.Blue, other.Blue}, {g.White, other.White}} {
		add(pair[0].X, pair[1].X)
		add(pair[0].Y, pair[1].Y)
	}
	return sum.Cmp(big.NewRat(1, 1000)) < 0
}

// Primaries returns the color primaries that are almost the same as a gamut, or [PrimariesUnspecified].
func (g Gamut) Primaries() ColorPrimaries {
	for p := PrimariesBT709; p <= PrimariesEBU3213; p++ {
		if known, ok := p.Gamut(); ok && g.near(known) {
			return p
		}
	}
	return PrimariesUnspecified
}

// DisplayGamma returns the exponent that is approximately the function of a display for a transfer function. The result is
// zero if it is not known.
func (v ColorTransfer) DisplayGamma() float64 {
	switch v {
	case TransferBT709, TransferSMPTE170M, TransferSMPTE240M, TransferBT1361ECG, TransferBT202010, TransferBT202012,
		TransferGamma22, TransferIEC6196621, TransferVLog:
		return 2.2
	case TransferGamma28:
		return 2.8
	case TransferLinear:
		return 1
	case TransferSMPTE428:
		return 2.6
	}
	return 0
}
