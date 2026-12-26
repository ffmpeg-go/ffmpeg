// input of pixel formats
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

// Ported to Go from libswscale/input.c in FFmpeg 9.1.

package swscale

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// picture is the memory of an image. The strides are not negative.
type picture struct {
	format
	width, height int
	data          [4][]byte
	stride        [4]int
}

// row returns the memory from the start of a row.
//
// Parameters:
//   - plane: the index of the plane.
//   - y: the row of the plane.
func (p *picture) row(plane, y int) []byte { return p.data[plane][y*p.stride[plane]:] }

// layout is the position of a component in the memory.
type layout struct {
	plane, step, offset int
	shift               int    // The number of bits below the value.
	mask                uint32 // The bits of the value after the shift.
	bytes               int    // The size of the word that contains the value.
	big                 bool   // The word is big-endian.
}

// layoutOf returns the position of a component.
//
// Parameters:
//   - i: the index of the component.
func (f format) layoutOf(i int) layout {
	c := f.Component[i]
	l := layout{c.Plane, c.Step, c.Offset, c.Shift, uint32(1)<<c.Depth - 1, 2, f.isBigEndian()}
	switch {
	case c.Shift+c.Depth <= 8:
		l.bytes = 1
		if l.big {
			l.offset++
		}
	case c.Depth > 16:
		l.bytes, l.mask = 4, math.MaxUint32
	case f.has(avutil.PixelPlanar):
		l.mask = math.MaxUint16 // FFmpeg does not remove bits that are not valid.
	}
	return l
}

// integer is the type of a sample before the horizontal scaling, or of a color.
type integer interface{ uint8 | uint16 | int32 }

// load reads one component of a row.
//
// Parameters:
//   - dst: the values.
//   - src: the row.
//   - l: the position of the component.
func load[T integer](dst []T, src []byte, l layout) {
	step := l.step
	src = src[l.offset:]
	if words, ok := any(dst).([]uint16); ok && l.bytes == 2 && step == 2 && !l.big {
		loadWords(words, src, l.shift, l.mask)
		return
	}
	switch {
	case l.bytes == 1 && l.shift == 0 && l.mask == 0xFF:
		for i := range dst {
			dst[i] = T(src[i*step])
		}
	case l.bytes == 1:
		for i := range dst {
			dst[i] = T(uint32(src[i*step]) >> l.shift & l.mask)
		}
	case l.bytes == 2 && l.big:
		for i := range dst {
			dst[i] = T(uint32(binary.BigEndian.Uint16(src[i*step:])) >> l.shift & l.mask)
		}
	case l.bytes == 2:
		for i := range dst {
			dst[i] = T(uint32(binary.LittleEndian.Uint16(src[i*step:])) >> l.shift & l.mask)
		}
	}
}

// loadWords reads a row of little-endian words.
//
// Parameters:
//   - dst, src: the output and the row.
//   - shift, mask: refer to [layout].
func loadWords(dst []uint16, src []byte, shift int, mask uint32) {
	src = src[:2*len(dst)]
	mask &= math.MaxUint16 >> shift // Thus no sample gets bits of the subsequent one.
	wide := uint64(mask) * 0x0001000100010001
	for len(dst) >= 4 { // One 64-bit number has four samples.
		v := binary.LittleEndian.Uint64(src) >> shift & wide
		dst[0], dst[1], dst[2], dst[3] = uint16(v), uint16(v>>16), uint16(v>>32), uint16(v>>48)
		dst, src = dst[4:], src[8:]
	}
	for i := range dst {
		dst[i] = uint16(uint32(binary.LittleEndian.Uint16(src[2*i:])) >> shift & mask)
	}
}

// loadFloat reads one component that has floating-point values. The value 1 becomes 65535.
//
// Parameters:
//   - dst: the values.
//   - src: the row.
//   - l: the position of the component.
func loadFloat[T integer](dst []T, src []byte, l layout) {
	var order binary.ByteOrder = binary.LittleEndian
	if l.big {
		order = binary.BigEndian
	}
	src = src[l.offset:]
	for i := range dst {
		var v float32
		if l.bytes == 4 {
			v = math.Float32frombits(order.Uint32(src[i*l.step:]))
		} else {
			v = halfToFloat(order.Uint16(src[i*l.step:]))
		}
		dst[i] = T(floatToWord(v))
	}
}

// floatToWord multiplies a value by 65535 and rounds it. The limits are 0 and 65535.
func floatToWord(v float32) uint16 {
	v *= 65535
	if !(v > 0) {
		return 0
	}
	return uint16(math.RoundToEven(float64(min(v, 65535))))
}

// halfToFloat converts a floating-point number of 16 bits.
//
// Parameters:
//   - h: the bits of the number.
func halfToFloat(h uint16) float32 {
	sign, exponent, fraction := uint32(h>>15)<<31, uint32(h>>10&31), uint32(h&1023)
	switch exponent {
	case 0:
		v := float32(fraction) * (1.0 / (1 << 24))
		return math.Float32frombits(math.Float32bits(v) | sign)
	case 31:
		return math.Float32frombits(sign | 255<<23 | fraction<<13)
	}
	return math.Float32frombits(sign | (exponent+112)<<23 | fraction<<13)
}

// paletteColor is a color of a palette, in the scale of the samples from an RGB format.
type paletteColor struct{ y, u, v, a uint16 }

// newPalette calculates the YUV colors for all values of a byte.
//
// Parameters:
//   - f: the format.
//   - colors: the palette of a PAL8 picture. It contains 256 words in the order of the machine.
//   - c: the conversion from RGB to YUV.
func newPalette(f format, colors []byte, c *rgbToYUV) *[256]paletteColor {
	table := &[256]paletteColor{}
	for i := range table {
		r, g, b, a := paletteEntry(f.PixelFormat, colors, i)
		y, u, v := c.pack(int32(r), int32(g), int32(b))
		table[i] = paletteColor{uint16(y) << 6, uint16(u) << 6, uint16(v) << 6, uint16(a)<<6 | uint16(a)>>2}
	}
	return table
}

// paletteEntry returns the color for a value of a byte.
//
// Parameters:
//   - f: the format.
//   - colors: the palette of a PAL8 picture.
//   - i: the value.
func paletteEntry(f avutil.PixelFormat, colors []byte, i int) (r, g, b, a uint8) {
	swap := false
	switch f {
	case avutil.PixelFormatPAL8:
		p := binary.LittleEndian.Uint32(colors[4*i:])
		return uint8(p >> 16), uint8(p >> 8), uint8(p), uint8(p >> 24)
	case avutil.PixelFormatRGB8:
		return uint8(i>>5) * 36, uint8(i>>2&7) * 36, uint8(i&3) * 85, 255
	case avutil.PixelFormatBGR8:
		return uint8(i&7) * 36, uint8(i>>3&7) * 36, uint8(i>>6) * 85, 255
	case avutil.PixelFormatRGB4BYTE, avutil.PixelFormatBGR4BYTE:
		swap = f == avutil.PixelFormatBGR4BYTE
	default:
		return uint8(i), uint8(i), uint8(i), 255
	}
	r, g, b = uint8(i>>3)*255, uint8(i>>1&3)*85, uint8(i&1)*255
	if swap {
		r, b = b, r
	}
	return r, g, b, 255
}

// sample is the type of the samples before the horizontal scaling: uint8 for sources with 8 bits or less, and
// uint16 for all other sources.
type sample interface{ uint8 | uint16 }

// reader gives the rows of the source as luma, chroma and alpha.
//
// The methods return the samples of one row. The samples can be in the picture or in the buffer.
type reader[S sample] interface {
	// luma reads the row y.
	luma(p *picture, y int, buffer []S) []S
	// alpha reads the alpha of the row y.
	alpha(p *picture, y int, buffer []S) []S
	// chroma reads U and V. The row y is in units of the chroma of the scaler.
	chroma(p *picture, y int, u, v []S) ([]S, []S)
}

// componentReader reads formats that contain the samples of luma, chroma and alpha.
type componentReader[S sample] struct {
	y, u, v, a layout
	dropped    int // The base-2 logarithm of the number of chroma rows for each row that the scaler reads.
	float      bool
}

// newComponentReader makes a reader.
//
// Parameters:
//   - f: the format.
//   - shift: the base-2 logarithm of the number of luma rows for each chroma row of the scaler.
func newComponentReader[S sample](f format, shift int) *componentReader[S] {
	r := &componentReader[S]{y: f.layoutOf(0), a: f.layoutOf(f.Components - 1), float: f.isFloat()}
	if f.Components >= 3 {
		r.u, r.v = f.layoutOf(1), f.layoutOf(2)
		_, planeShift := f.planeShifts(r.u.plane)
		r.dropped = shift - planeShift
	}
	return r
}

// read returns one component.
//
// Parameters:
//   - p: the picture.
//   - y: the row of the plane.
//   - l: the position of the component.
//   - buffer: the memory for the result.
func (r *componentReader[S]) read(p *picture, y int, l layout, buffer []S) []S {
	src := p.row(l.plane, y)
	if direct, ok := any(src).([]S); ok && l.step == 1 && l.shift == 0 {
		return direct[:len(buffer)]
	}
	if r.float {
		loadFloat(buffer, src, l)
	} else {
		load(buffer, src, l)
	}
	return buffer
}

func (r *componentReader[S]) luma(p *picture, y int, buffer []S) []S {
	return r.read(p, y, r.y, buffer)
}

func (r *componentReader[S]) alpha(p *picture, y int, buffer []S) []S {
	return r.read(p, y, r.a, buffer)
}

func (r *componentReader[S]) chroma(p *picture, y int, u, v []S) ([]S, []S) {
	y <<= r.dropped
	return r.read(p, y, r.u, u), r.read(p, y, r.v, v)
}

// packed411Reader reads the format UYYVYY411.
type packed411Reader[S sample] struct{ componentReader[S] }

func (*packed411Reader[S]) luma(p *picture, y int, buffer []S) []S {
	src := p.row(0, y)
	for i := range buffer {
		buffer[i] = S(src[3*(i>>1)+1+i&1])
	}
	return buffer
}

func (r *packed411Reader[S]) chroma(p *picture, y int, u, v []S) ([]S, []S) {
	src := p.row(0, y<<r.dropped)
	for i := range u {
		u[i], v[i] = S(src[6*i]), S(src[6*i+3])
	}
	return u, v
}

// monoReader reads pictures that have one bit for each pixel.
type monoReader[S sample] struct {
	componentReader[S]
	invert byte // The bits to change: 255 if the value 1 is black.
}

func (r *monoReader[S]) luma(p *picture, y int, buffer []S) []S {
	src := p.row(0, y)
	for i := range buffer {
		buffer[i] = S(uint16((src[i>>3]^r.invert)>>(7-i&7)&1) * 16383 & uint16(^S(0)))
	}
	return buffer
}

// paletteReader reads pictures that have a table of colors.
type paletteReader[S sample] struct {
	matrix  *rgbToYUV
	dropped int
	table   *[256]paletteColor
}

// prepare calculates the table for a picture.
//
// Parameters:
//   - p: the picture.
func (r *paletteReader[S]) prepare(p *picture) { r.table = newPalette(p.format, p.data[1], r.matrix) }

func (r *paletteReader[S]) luma(p *picture, y int, buffer []S) []S {
	for i, v := range p.row(0, y)[:len(buffer)] {
		buffer[i] = S(r.table[v].y)
	}
	return buffer
}

func (r *paletteReader[S]) alpha(p *picture, y int, buffer []S) []S {
	for i, v := range p.row(0, y)[:len(buffer)] {
		buffer[i] = S(r.table[v].a)
	}
	return buffer
}

func (r *paletteReader[S]) chroma(p *picture, y int, u, v []S) ([]S, []S) {
	for i, value := range p.row(0, y<<r.dropped)[:len(u)] {
		u[i], v[i] = S(r.table[value].u), S(r.table[value].v)
	}
	return u, v
}

// rgbReader reads RGB and converts it to YUV.
type rgbReader[S sample] struct {
	matrix  *rgbToYUV
	colors  [3]layout
	a       layout
	depth   int    // The number of bits in a value after the shift to the left.
	left    [3]int // The shift to the left that gives each color the same number of bits.
	aLeft   int    // The shift to the left for alpha.
	aBytes  bool   // Alpha has 8 bits in a packed format.
	half    bool   // Each chroma sample is for two pixels.
	dropped int
	isFloat bool
	packed  *packedRGB // Nil if a picture does not have one byte for each color in one plane.
}

// newRGBReader makes a reader for RGB.
//
// Parameters:
//   - f: the format.
//   - matrix: the conversion to YUV.
//   - half: true if each chroma sample is for two pixels.
//   - shift: the base-2 logarithm of the number of luma rows for each chroma row of the scaler.
func newRGBReader[S sample](f format, matrix *rgbToYUV, half bool, shift int) *rgbReader[S] {
	r := &rgbReader[S]{matrix: matrix, depth: f.depth(), half: half, dropped: shift, isFloat: f.isFloat()}
	if f.depth() < 8 {
		r.depth = 8
	}
	if r.isFloat {
		r.depth = 16
	}
	for i := range r.colors {
		r.colors[i] = f.layoutOf(i)
		r.left[i] = r.depth - f.Component[i].Depth
	}
	if r.depth == 8 && f.depth() == 8 && !f.isPlanar() && !r.isFloat {
		r.packed = &packedRGB{r.colors[0].step, [3]int{r.colors[0].offset, r.colors[1].offset, r.colors[2].offset}}
	}
	if f.has(avutil.PixelAlpha) {
		r.a = f.layoutOf(3)
		r.aBytes = r.depth == 8 && !f.isPlanar()
		r.aLeft = max(14-r.depth, 0)
	}
	return r
}

// maximumChunk is the number of pixels that the reader converts at one time.
const maximumChunk = 256

// component reads a part of one color.
//
// Parameters:
//   - dst: the values.
//   - src: the picture.
//   - x, y: the position of the first pixel.
//   - i: the index of the color.
func (r *rgbReader[S]) component(dst []int32, src *picture, x, y, i int) {
	l := r.colors[i]
	row := src.row(l.plane, y)[x*l.step:]
	if r.isFloat {
		loadFloat(dst, row, l)
		return
	}
	load(dst, row, l)
	if left := r.left[i]; left != 0 {
		for j := range dst {
			dst[j] <<= left
		}
	}
}

// shift returns the shift to the right for the sum of the colors, minus 1.
func (r *rgbReader[S]) shift() int {
	if r.depth < 16 {
		return r.depth
	}
	return 14
}

func (r *rgbReader[S]) luma(p *picture, y int, buffer []S) []S {
	var colors [3][maximumChunk]int32
	k := r.matrix.y
	shift := r.shift()
	round := int32(16)<<(rgbToYUVShift+r.depth-8) + int32(1)<<shift
	if words, ok := any(buffer).([]uint16); ok && r.packed != nil {
		sumColors.Best(words, p.row(0, y), r.packed, colorSum{k, round, rgbToYUVShift + shift - 14, false})
		return buffer
	}
	for x := 0; x < len(buffer); x += maximumChunk {
		dst := buffer[x:min(x+maximumChunk, len(buffer))]
		for i := range colors {
			r.component(colors[i][:len(dst)], p, x, y, i)
		}
		for i := range dst {
			dst[i] = S((k[0]*colors[0][i] + k[1]*colors[1][i] + k[2]*colors[2][i] + round) >> (rgbToYUVShift + shift - 14))
		}
	}
	return buffer
}

func (r *rgbReader[S]) alpha(p *picture, y int, buffer []S) []S {
	src := p.row(r.a.plane, y)
	if r.isFloat {
		loadFloat(buffer, src, r.a)
		return buffer
	}
	load(buffer, src, r.a)
	switch {
	case r.aBytes:
		for i, v := range buffer {
			buffer[i] = v<<6 | v>>2
		}
	case r.aLeft > 0:
		for i, v := range buffer {
			buffer[i] = v << r.aLeft
		}
	}
	return buffer
}

func (r *rgbReader[S]) chroma(p *picture, y int, u, v []S) ([]S, []S) {
	const chunk = maximumChunk / 2
	var colors [3][maximumChunk]int32
	ku, kv := r.matrix.u, r.matrix.v
	shift := r.shift()
	round := int32(128)<<(rgbToYUVShift+r.depth-8) + int32(1)<<shift
	shift += rgbToYUVShift - 14
	factor := 1
	if r.half {
		factor = 2
		if r.depth < 16 { // The sum of the two pixels has one more bit.
			round = int32(256)<<(rgbToYUVShift+r.depth-8) + int32(2)<<(shift-1)
			shift++
		}
	}
	if words, ok := any(u).([]uint16); ok && r.packed != nil {
		row := p.row(0, y<<r.dropped)
		sumColors.Best(words, row, r.packed, colorSum{ku, round, shift, r.half})
		sumColors.Best(any(v).([]uint16), row, r.packed, colorSum{kv, round, shift, r.half})
		return u, v
	}
	for x := 0; x < len(u); x += chunk {
		count := min(chunk, len(u)-x)
		for i := range colors {
			c := colors[i][:count*factor]
			r.component(c, p, x*factor, y<<r.dropped, i)
			if r.half {
				r.join(c)
			}
		}
		for i := range count {
			red, green, blue := colors[0][i], colors[1][i], colors[2][i]
			u[x+i] = S((ku[0]*red + ku[1]*green + ku[2]*blue + round) >> shift)
			v[x+i] = S((kv[0]*red + kv[1]*green + kv[2]*blue + round) >> shift)
		}
	}
	return u, v
}

// packedRGB describes a format that has one byte for each color in one plane.
type packedRGB struct {
	step    int    // The number of bytes in a pixel, 3 or 4.
	offsets [3]int // The positions of red, green and blue.
}

// colorSum describes how to calculate luma or chroma from RGB: (sum of the products + round) >> shift.
type colorSum struct {
	factors [3]int32
	round   int32
	shift   int
	half    bool // Each output sample is for two pixels. The colors of the two pixels are added.
}

// sumColors calculates luma or chroma from the pixels of a row.
var sumColors = kernel.New(sumColorsPlain)

// sumColorsPlain is the plain version of [sumColors].
//
// Parameters:
//   - dst, src: the output and the pixels.
//   - f: the format of the pixels.
//   - c: the calculation.
func sumColorsPlain(dst []uint16, src []byte, f *packedRGB, c colorSum) {
	if len(dst) == 0 {
		return
	}
	red, green, blue := src[f.offsets[0]:], src[f.offsets[1]:], src[f.offsets[2]:]
	k := &c.factors
	for i := range dst {
		at := i * f.step
		if c.half {
			at *= 2
		}
		r, g, b := int32(red[at]), int32(green[at]), int32(blue[at])
		if c.half {
			next := at + f.step
			r, g, b = r+int32(red[next]), g+int32(green[next]), b+int32(blue[next])
		}
		dst[i] = uint16((k[0]*r + k[1]*g + k[2]*b + c.round) >> c.shift)
	}
}

// join replaces each pair of pixels with one value.
//
// Parameters:
//   - c: the values of one color.
func (r *rgbReader[S]) join(c []int32) {
	round, shift := int32(0), 0
	if r.depth >= 16 {
		shift = 1
		if !r.isFloat {
			round = 1
		}
	}
	for i := range len(c) / 2 {
		c[i] = (c[2*i] + c[2*i+1] + round) >> shift
	}
}

// newReader selects the reader for a format.
//
// Parameters:
//   - f: the format.
//   - matrix: the conversion from RGB to YUV.
//   - half: true if each chroma sample is for two pixels of an RGB source.
//   - shift: the base-2 logarithm of the number of luma rows for each chroma row of the scaler.
func newReader[S sample](f format, matrix *rgbToYUV, half bool, shift int) reader[S] {
	switch {
	case f.isMono():
		invert := byte(0)
		if f.PixelFormat == avutil.PixelFormatMONOWHITE {
			invert = 255
		}
		return &monoReader[S]{invert: invert}
	case f.PixelFormat == avutil.PixelFormatUYYVYY411:
		return &packed411Reader[S]{componentReader[S]{dropped: shift}}
	case f.readsPalette() && f.PixelFormat != avutil.PixelFormatGRAY8:
		return &paletteReader[S]{matrix: matrix, dropped: shift}
	case f.isRGB():
		return newRGBReader[S](f, matrix, half, shift)
	}
	return newComponentReader[S](f, shift)
}
