// conversion between RGB, YUV and XYZ colors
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

// Ported to Go from libswscale/utils.c and libswscale/yuv2rgb.c in FFmpeg 9.1.

package swscale

import (
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// matrix holds the coefficients that convert YUV to RGB, multiplied by 65536: red from V, blue from U, green from U
// and green from V. The coefficients include the change from the limited to the full range.
type matrix [4]int64

// defaultMatrix is the matrix of ITU-R BT.601.
var defaultMatrix = matrix{104597, 132201, 25675, 53279}

// matrices has the matrices that are different from the default.
var matrices = map[avutil.ColorSpace]matrix{
	avutil.SpaceBT709:     {117489, 138438, 13975, 34925},
	avutil.SpaceFCC:       {104448, 132798, 24759, 53109},
	avutil.SpaceSMPTE240M: {117579, 136230, 16907, 35559},
	avutil.SpaceBT2020NCL: {110013, 140363, 12277, 42626},
	avutil.SpaceBT2020CL:  {110013, 140363, 12277, 42626},
}

// matrixFor returns the matrix of a color space.
//
// Parameters:
//   - space: the color space.
func matrixFor(space avutil.ColorSpace) matrix {
	if m, ok := matrices[space]; ok {
		return m
	}
	return defaultMatrix
}

// clipByte limits a value to the range of a byte.
func clipByte[T int | int32 | int64](v T) T { return min(max(v, 0), 255) }

// clipBits limits a value to an unsigned integer with a number of bits.
//
// Parameters:
//   - v: the value.
//   - count: the number of bits.
func clipBits(v int32, count int) int32 { return min(max(v, 0), int32(1)<<count-1) }

// rgbToYUVShift is the number of fraction bits in the coefficients of [rgbToYUV].
const rgbToYUVShift = 15

// rgbToYUV holds the coefficients of red, green and blue for Y, U and V.
type rgbToYUV struct{ y, u, v [3]int32 }

// newRGBToYUV calculates the coefficients that convert RGB to YUV with a limited range.
//
// Parameters:
//   - m: the matrix for the opposite direction.
func newRGBToYUV(m matrix) *rgbToYUV {
	if m == defaultMatrix {
		fixed := func(v float64) int32 { return int32(float64(v*(1<<rgbToYUVShift)) + 0.5) }
		return &rgbToYUV{
			y: [3]int32{fixed(0.299 * 219 / 255), fixed(0.587 * 219 / 255), fixed(0.114 * 219 / 255)},
			u: [3]int32{-fixed(0.169 * 224 / 255), -fixed(0.331 * 224 / 255), fixed(0.500 * 224 / 255)},
			v: [3]int32{fixed(0.500 * 224 / 255), -fixed(0.419 * 224 / 255), -fixed(0.081 * 224 / 255)},
		}
	}
	const one = 65536
	vr, ub, ug, vg := m[0], m[1], -m[2], -m[3]
	w := roundedDivide(one*one*ug, ub)
	v := roundedDivide(one*one*vg, vr)
	z := one*one - w - v
	cy := roundedDivide(one*255/219*z, one)
	cu := roundedDivide(ub*z, one)
	cv := roundedDivide(vr*z, one)
	fixed := func(a, b int64) int32 { return int32(roundedDivide(a<<rgbToYUVShift, b)) }
	return &rgbToYUV{
		y: [3]int32{-fixed(v, cy), fixed(one*one, cy), -fixed(w, cy)},
		u: [3]int32{fixed(v, cu), -fixed(one*one, cu), fixed(z+w, cu)},
		v: [3]int32{fixed(v+z, cv), -fixed(one*one, cv), fixed(w, cv)},
	}
}

// pack converts an RGB color to Y, U and V values of 8 bits.
//
// Parameters:
//   - r, g, b: the color, with values of 8 bits.
func (c *rgbToYUV) pack(r, g, b int32) (y, u, v uint8) {
	convert := func(k *[3]int32, offset int32) uint8 {
		return uint8(clipByte((k[0]*r + k[1]*g + k[2]*b + offset<<(rgbToYUVShift-1)) >> rgbToYUVShift))
	}
	return convert(&c.y, 33), convert(&c.u, 257), convert(&c.v, 257)
}

// adjustment changes the colors when YUV becomes RGB.
type adjustment struct {
	brightness           int64
	contrast, saturation int64 // 65536 is for no change.
}

// noAdjustment keeps the colors.
var noAdjustment = adjustment{0, 1 << 16, 1 << 16}

const (
	lumaHeadroom   = 512 // The number of luma values below 0 and above 255 in the color tables.
	chromaHeadroom = 512 // The number of chroma values below 0 and above 255 in the color tables.
	lumaEntries    = 1024 + 2*lumaHeadroom
	chromaEntries  = 256 + 2*chromaHeadroom
)

// yuvToRGB converts YUV to RGB. The coefficients are for all formats. The tables are for the formats that
// have a small number of bits for each color.
type yuvToRGB struct {
	yOffset, yScale                                       int32
	redFromV, greenFromV, greenFromU, blueFromU           int32
	red, green, blue                                      []uint32 // A pixel with one color, from the luma and an offset.
	redOffsets, greenOffsetsU, greenOffsetsV, blueOffsets [chromaEntries]int32
	formula                                               *levelFormula // Nil if only the tables have the levels.
}

// scaleToInt16 returns the high part of a coefficient, limited to 16 bits.
func scaleToInt16(v int64) int32 {
	r := (v + 1<<15) >> 16
	switch {
	case r < -0x7FFF:
		return -0x8000
	case r > 0x7FFF:
		return 0x7FFF
	}
	return int32(r)
}

// newYUVToRGB calculates the coefficients, and the tables if the output format uses them.
//
// Parameters:
//   - m: the matrix.
//   - full: true if the input uses the full range.
//   - a: the changes to the colors.
//   - f: the output format.
//   - opaque: true if the input has no alpha.
func newYUVToRGB(m matrix, full bool, a adjustment, f format, opaque bool) *yuvToRGB {
	c := &yuvToRGB{}
	crv, cbu, cgu, cgv := m[0], m[1], -m[2], -m[3]
	cy, oy := int64(1<<16), int64(0)
	if full {
		for _, k := range []*int64{&crv, &cbu, &cgu, &cgv} {
			*k = *k * 224 / 255
		}
	} else {
		cy, oy = cy*255/219, 16<<16
	}
	cy = cy * a.contrast >> 16
	for _, k := range []*int64{&crv, &cbu, &cgu, &cgv} {
		*k = *k * a.contrast * a.saturation >> 32
	}
	oy -= 256 * a.brightness
	c.yScale, c.yOffset = scaleToInt16(cy<<13), scaleToInt16(oy<<9)
	c.redFromV, c.greenFromV = scaleToInt16(crv<<13), scaleToInt16(cgv<<13)
	c.greenFromU, c.blueFromU = scaleToInt16(cgu<<13), scaleToInt16(cbu<<13)

	origin := int64(326 + lumaHeadroom)
	if full {
		origin = 384 + lumaHeadroom
	}
	offsets := func(table *[chromaEntries]int32, k, origin int64) chromaFormula {
		k = (k<<16 + 0x8000) / max(cy, 1)
		for i := range table {
			table[i] = int32(origin - k>>9 + clipByte(int64(i-chromaHeadroom))*k>>16)
		}
		return chromaFormula{origin - k>>9, k}
	}
	formula := newLevelFormula(cy, oy, offsets(&c.redOffsets, crv, origin), offsets(&c.greenOffsetsU, cgu, origin),
		offsets(&c.greenOffsetsV, cgv, 0), offsets(&c.blueOffsets, cbu, origin))
	c.fillTables(cy, oy, f, opaque)
	if formula != nil && formula.setLayout(f, opaque) {
		c.formula = formula
	}
	return c
}

// fillTables calculates the pixel for each luma value and color.
//
// Parameters:
//   - scale: the luma scale, multiplied by 65536.
//   - offset: the luma offset, multiplied by 65536.
//   - f: the output format.
//   - opaque: true if the tables must set the alpha bits.
func (c *yuvToRGB) fillTables(scale, offset int64, f format, opaque bool) {
	depth := 8 // The number of bits in a level.
	// put stores a color from the level, with a delay for the dither of formats with a small number of levels.
	put := func(table *[]uint32, delay, base int, value func(level uint32) uint32) {
		*table = make([]uint32, lumaEntries)
		level := firstLevel(scale, offset)
		for i := delay; i < lumaEntries; i++ {
			(*table)[i] = value(uint32(clipBits(int32((level+0x8000)>>(24-depth)), depth))) << base
			level += scale
		}
	}
	high := func(count int) func(uint32) uint32 {
		return func(level uint32) uint32 { return level >> (8 - count) }
	}
	eighths := func(level uint32) uint32 { return (level + 18) / 36 }
	quarters := func(level uint32) uint32 { return (level + 43) / 85 }
	// order gives the base of red and of blue. The red bits are above the blue bits, or the opposite.
	order := func(redHigh, blueHigh int) (int, int) {
		if f.isRGBInt() {
			return redHigh, 0
		}
		return 0, blueHigh
	}
	switch bpp := f.BitsPerPixel(); bpp {
	case 1:
		put(&c.green, 110, 0, high(1))
	case 4:
		red, blue := order(3, 3)
		put(&c.red, 110, red, high(1))
		put(&c.green, 37, 1, quarters)
		put(&c.blue, 110, blue, high(1))
	case 8:
		green := 3
		if f.isRGBInt() {
			green = 2
		}
		red, blue := order(5, 6)
		put(&c.red, 16, red, eighths)
		put(&c.green, 16, green, eighths)
		put(&c.blue, 37, blue, quarters)
	case 12, 15, 16:
		size := min(bpp/3, 5)
		red, blue := order(bpp-size, bpp-size)
		put(&c.red, 0, red, high(size))
		put(&c.green, 0, size, high(bpp-2*size))
		put(&c.blue, 0, blue, high(size))
	case 24, 48:
		put(&c.red, 0, 0, high(8))
		c.green, c.blue = c.red, c.red
	case 30, 32:
		position := func(i int) int { return 8*f.Component[i].Offset + f.Component[i].Shift }
		if bpp == 30 {
			depth = 10
		}
		same := func(level uint32) uint32 { return level }
		put(&c.red, 0, position(0), same)
		put(&c.green, 0, position(1), same)
		put(&c.blue, 0, position(2), same)
		if opaque {
			alpha := uint32(3 << 30)
			if bpp == 32 {
				alpha = 255 << position(3)
			}
			for i := range c.red {
				c.red[i] += alpha
			}
		}
	}
	if f.isBigEndian() && f.BitsPerPixel() <= 16 {
		for _, table := range [][]uint32{c.red, c.green, c.blue} {
			for i, v := range table {
				table[i] = uint32(bits.ReverseBytes16(uint16(v)))
			}
		}
	}
}

// firstLevel returns the level of the first entry of the color tables, multiplied by 65536.
//
// Parameters: refer to [yuvToRGB.fillTables].
func firstLevel(scale, offset int64) int64 { return -(384 << 16) - lumaHeadroom*scale - offset }

// pick returns the positions of the luma value 0 in the tables of red, green and blue for a chroma value.
//
// Parameters:
//   - u, v: the chroma value.
func (c *yuvToRGB) pick(u, v int32) (red, green, blue int32) {
	u += chromaHeadroom
	v += chromaHeadroom
	return c.redOffsets[v], c.greenOffsetsU[u] + c.greenOffsetsV[v], c.blueOffsets[u]
}

// gammaTable calculates a table for a power function.
//
// Parameters:
//   - size: the number of entries.
//   - power: the power.
//   - scale: the largest result.
//   - round: the function that makes an integer.
func gammaTable(size int, power, scale float64, round func(float64) float64) []uint16 {
	table := make([]uint16, size)
	for i := range table {
		table[i] = uint16(round(math.Pow(float64(i)/float64(size-1), power) * scale))
	}
	return table
}

// xyzTransform converts between RGB and XYZ. The values have 12 bits, in the high bits of 16-bit words.
type xyzTransform struct {
	in     []uint16 // Makes the input values linear.
	matrix [3][3]int32
	out    []uint16 // Adds the gamma of the output.
}

const (
	xyzGamma = 2.6
	rgbGamma = 2.2
)

var xyzToRGB = sync.OnceValue(func() *xyzTransform {
	return &xyzTransform{
		gammaTable(4096, xyzGamma, 65535, math.RoundToEven),
		[3][3]int32{{13270, -6295, -2041}, {-3969, 7682, 170}, {228, -835, 4329}},
		gammaTable(65536, 1/rgbGamma, 4095, math.RoundToEven),
	}
})

var rgbToXYZ = sync.OnceValue(func() *xyzTransform {
	return &xyzTransform{
		gammaTable(4096, rgbGamma, 65535, math.RoundToEven),
		[3][3]int32{{1689, 1464, 739}, {871, 2929, 296}, {79, 488, 3891}},
		gammaTable(65536, 1/xyzGamma, 4095, math.RoundToEven),
	}
})

// convert converts one line.
//
// Parameters:
//   - dst: the output.
//   - src: the input. It can be the same memory as the output.
//   - width: the number of pixels.
//   - big: true if the words are big-endian.
func (t *xyzTransform) convert(dst, src []byte, width int, big bool) {
	for i := range width {
		var in [3]int32
		for j := range in {
			in[j] = int32(t.in[word(src[6*i+2*j:], big)>>4])
		}
		for j, m := range t.matrix {
			v := clipBits((m[0]*in[0]+m[1]*in[1]+m[2]*in[2])>>12, 16)
			putWord(dst[6*i+2*j:], t.out[v]<<4, big)
		}
	}
}

// word reads a 16-bit word.
//
// Parameters:
//   - b: the memory.
//   - big: true if the word is big-endian.
func word(b []byte, big bool) uint16 {
	if big {
		return uint16(b[0])<<8 | uint16(b[1])
	}
	return uint16(b[1])<<8 | uint16(b[0])
}

// putWord writes a 16-bit word.
//
// Parameters:
//   - b: the memory.
//   - v: the word.
//   - big: true if the word is big-endian.
func putWord(b []byte, v uint16, big bool) {
	if big {
		v = bits.ReverseBytes16(v)
	}
	b[0], b[1] = byte(v), byte(v>>8)
}
