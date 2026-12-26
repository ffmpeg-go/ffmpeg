// perceptual colors for the palette filters
// Copyright (c) 2020 Björn Ottosson
// Copyright (c) 2022 Clément Bœsch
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

// Ported to Go from libavfilter/palette.c and libavfilter/palette.h in FFmpeg 9.1.

package picture

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// oklab is a color in the OkLab space: the lightness and two color axes. In this space, equal distances look equal. All
// calculations use integers, thus the results are the same on all machines.
//
// Refer to https://bottosson.github.io/posts/oklab.
type oklab [3]int32

// linearLimit is the largest value of a linear color component.
const linearLimit = 1<<16 - 1

// sRGBCurves returns the linear value for each sRGB value, and the sRGB value for 512 linear values.
var sRGBCurves = sync.OnceValues(func() (toLinear [256]int64, fromLinear [512]int32) {
	for i := range toLinear {
		v := float64(i) / 255
		if v < 0.04045 {
			v /= 12.92
		} else {
			v = libm.Pow((v+0.055)/1.055, 2.4)
		}
		toLinear[i] = int64(math.Round(v * linearLimit))
	}
	for i := range fromLinear {
		v := float64(i) / float64(len(fromLinear)-1)
		if v < 0.0031308 {
			v *= 12.92
		} else {
			v = float64(1.055*libm.Pow(v, 1/2.4)) - 0.055
		}
		fromLinear[i] = int32(math.Round(v * 255))
	}
	return toLinear, fromLinear
})

// divideRound divides two integers and rounds the result to the nearest integer.
//
// Parameters:
//   - a, b: the numbers. The number b must be positive.
func divideRound(a, b int64) int64 {
	if a < 0 {
		return (a - b/2) / b
	}
	return (a + b/2) / b
}

// cubeRoot returns the cube root of a number from 0 to 1. The value [linearLimit] is 1.
//
// Parameters:
//   - x: the number.
func cubeRoot(x int64) int64 {
	const unit, unit2 = linearLimit, linearLimit * linearLimit
	if x <= 0 || x >= unit {
		return min(max(x, 0), unit)
	}
	// A polynomial gives the first result. Two iterations of the method of Halley make it better.
	u := x*(x*(x-144107)/unit+132114)/unit + 14379
	for range 2 {
		cube := u * u * u
		divisor := x + (2*cube+unit2/2)/unit2
		u = (u*(2*x+(cube+unit2/2)/unit2) + divisor/2) / divisor
	}
	return u
}

// toOKLab converts an sRGB color.
//
// Parameters:
//   - color: the color with 8 bits for each component. Red has the most significant position.
func toOKLab(color uint32) oklab {
	linear, _ := sRGBCurves()
	r, g, b := linear[color>>16&255], linear[color>>8&255], linear[color&255]
	l := cubeRoot((27015*r + 35149*g + 3372*b + linearLimit/2) / linearLimit)
	m := cubeRoot((13887*r + 44610*g + 7038*b + linearLimit/2) / linearLimit)
	s := cubeRoot((5787*r + 18462*g + 41286*b + linearLimit/2) / linearLimit)
	return oklab{
		int32(divideRound(13792*l+52010*m-267*s, linearLimit)),
		int32(divideRound(129628*l-159158*m+29530*s, linearLimit)),
		int32(divideRound(1698*l+51299*m-52997*s, linearLimit)),
	}
}

// sRGB converts the color to sRGB. Refer to [toOKLab] for the format.
func (c oklab) sRGB() uint32 {
	cube := func(a, b int64) int64 {
		v := int64(c[0]) + divideRound(a*int64(c[1]), linearLimit) + divideRound(b*int64(c[2]), linearLimit)
		return v * v * v / (linearLimit * linearLimit)
	}
	l, m, s := cube(25974, 14143), cube(-6918, -4185), cube(-5864, -84638)
	component := func(a, b, c int64) uint32 { return fromLinear((a*l + b*m + c*s + linearLimit/2) / linearLimit) }
	return component(267169, -216771, 15137)<<16 | component(-83127, 171030, -22368)<<8 | component(-275, -46099, 111909)
}

// fromLinear converts a linear color component to sRGB with 8 bits.
//
// Parameters:
//   - v: the component. The value [linearLimit] is 1.
func fromLinear(v int64) uint32 {
	_, curve := sRGBCurves()
	if v <= 0 || v >= linearLimit {
		return uint32(min(max(v, 0), 255))
	}
	position := int32(v) * int32(len(curve)-1)
	index, part := position/linearLimit, position%linearLimit
	low, high := curve[index], curve[index+1]
	return uint32((part*(high-low)+linearLimit/2)/linearLimit + low)
}

// colorMap keeps a number for each color. It is a hash table in one slice, which is faster than a map for colors.
type colorMap struct {
	slots []colorSlot // The length is zero or a power of two.
	used  int
}

// colorSlot is a position in a [colorMap]. If the number is zero, the position is empty.
type colorSlot struct{ color, number uint32 }

// find returns the number of a color. If the color is new, the number is zero, and the caller must change it. The pointer
// is correct until the next call.
//
// Parameters:
//   - color: the color.
func (c *colorMap) find(color uint32) *uint32 {
	if 2*c.used >= len(c.slots) {
		c.grow()
	}
	slot := c.slot(color)
	if slot.number == 0 {
		slot.color = color
		c.used++
	}
	return &slot.number
}

// slot returns the position of a color, or the empty position for it.
//
// Parameters:
//   - color: the color.
func (c *colorMap) slot(color uint32) *colorSlot {
	mask := uint32(len(c.slots) - 1)
	for at := hashColor(color) & mask; ; at = (at + 1) & mask {
		if slot := &c.slots[at]; slot.number == 0 || slot.color == color {
			return slot
		}
	}
}

// grow makes the table larger.
func (c *colorMap) grow() {
	old := c.slots
	c.slots = make([]colorSlot, max(4*len(old), 1<<12))
	for _, slot := range old {
		if slot.number != 0 {
			*c.slot(slot.color) = slot
		}
	}
}

// hashColor is the hash function lowbias32 of Chris Wellons.
//
// Parameters:
//   - color: the color.
func hashColor(color uint32) uint32 {
	color ^= color >> 16
	color *= 0x7feb352d
	color ^= color >> 15
	color *= 0x846ca68b
	return color ^ color>>16
}
