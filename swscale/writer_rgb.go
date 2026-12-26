// output of RGB formats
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

	"github.com/avsuite-go/ffmpeg/avutil"
)

// rgbBase has the parts that all writers of RGB use.
type rgbBase struct {
	format
	colors *yuvToRGB
	stores [4]store // Red, green, blue and alpha.
}

// newRGBBase makes the common part of a writer.
//
// Parameters:
//   - f: the output format.
//   - colors: the conversion from YUV.
func newRGBBase(f format, colors *yuvToRGB) rgbBase {
	b := rgbBase{format: f, colors: colors}
	for i := range f.Components {
		b.stores[i] = f.storeOf(i)
	}
	return b
}

// row returns the memory for a component of an output row.
//
// Parameters:
//   - dst: the output.
//   - i: the index of the component.
//   - y: the row.
func (b *rgbBase) row(dst *picture, i, y int) []byte { return dst.row(b.stores[i].plane, y) }

// fillAlpha makes a row opaque.
//
// Parameters:
//   - dst: the output.
//   - y: the row.
//   - s: the memory of the worker.
func (b *rgbBase) fillAlpha(dst *picture, y int, s *scratch) {
	b.stores[3].fill(b.row(dst, 3, y), dst.width, s.values[3])
}

// tableWriter writes RGB with tables. Two pixels share one chroma sample.
type tableWriter[T line] struct {
	rgbBase
	put func(row []byte, x int, red, green, blue []uint32, y [2]int32, dither *[3][8]uint8)
	// dither returns the values to add to the luma of the red, green and blue tables.
	dither func(y int) [3][8]uint8
}

func (w *tableWriter[T]) write(dst *picture, r *rows[T], s *scratch) {
	mode := r.mode()
	round, shift := roundings(8)
	chromaRound := round
	if mode == modePair {
		round, chromaRound = 0, 0
	}
	half := (dst.width + 1) / 2
	y, u, v := s.values[0][:2*half], s.values[1][:half], s.values[2][:half]
	mix(y, r.y, r.luma, constant(round), shift)
	mix(u, r.u, r.chroma, constant(chromaRound), shift)
	mix(v, r.v, r.chroma, constant(chromaRound), shift)
	row := dst.row(0, r.index)[:(dst.width*w.PaddedBitsPerPixel()+7)/8]
	if w.colors.formula != nil {
		levelValues.Best(row, y[:dst.width], u, v, w.colors)
	} else {
		w.pairs(row, r.index, y, u, v)
	}
	if !w.has(avutil.PixelAlpha) || r.a == nil {
		return
	}
	a := s.values[3][:dst.width]
	if mode == modeSingle && r.usesFirstChroma() {
		for i, v := range r.a[0][:len(a)] {
			a[i] = (int32(v)*255 + 1<<14) >> 15
		}
	} else {
		mix(a, r.a, r.luma, constant(round), shift)
	}
	w.stores[3].write(row, a, 0)
}

// pairs writes a row with the function put.
//
// Parameters:
//   - row: the output.
//   - index: the index of the row.
//   - y, u, v: the values. The chroma values are for two pixels.
func (w *tableWriter[T]) pairs(row []byte, index int, y, u, v []int32) {
	c := w.colors
	var dither [3][8]uint8
	if w.dither != nil {
		dither = w.dither(index)
	}
	for i := range u {
		red, green, blue := c.pick(u[i], v[i])
		w.put(row, 2*i, c.red[red-tableMargin:], c.green[green-tableMargin:], c.blue[blue-tableMargin:],
			[2]int32{y[2*i], y[2*i+1]}, &dither)
	}
}

// tableMargin is the largest distance of a luma value below zero.
const tableMargin = 256

// newTableWriter makes a writer with tables.
//
// Parameters:
//   - f: the output format.
//   - colors: the conversion from YUV.
func newTableWriter[T line](f format, colors *yuvToRGB) *tableWriter[T] {
	w := &tableWriter[T]{rgbBase: newRGBBase(f, colors)}
	// swap makes a row of a pattern that starts with the second value.
	swap := func(row *[8]uint8) (swapped [8]uint8) {
		for i := range swapped {
			swapped[i] = row[i^1]
		}
		return swapped
	}
	depth := f.Component[1].Depth
	switch bpp := f.BitsPerPixel(); bpp {
	case 32, 30:
		w.put = putWord32
	case 24:
		w.put = putBytes24
		if f.isBGRInt() {
			w.put = putBytes24Reversed
		}
	case 16, 15:
		w.put = putWord16
		w.dither = func(y int) [3][8]uint8 {
			green := *dither2x2x4.row(y)
			if depth == 5 {
				green = swap(dither2x2x8.row(y))
			}
			return [3][8]uint8{*dither2x2x8.row(y), green, *dither2x2x8.row(y ^ 1)}
		}
	case 12:
		w.put = putWord16
		w.dither = func(y int) [3][8]uint8 {
			row := *dither4x4x16.row(y)
			opposite := *dither4x4x16.row(y ^ 3)
			for i := range row { // Only the first two values of each row are in use.
				row[i], opposite[i] = row[i&1], opposite[i&1]
			}
			return [3][8]uint8{row, swap(&row), opposite}
		}
	case 8:
		w.put = putByte
		w.dither = func(y int) [3][8]uint8 {
			return [3][8]uint8{*dither8x8x32.row(y), *dither8x8x32.row(y), *dither8x8x73.row(y)}
		}
	default:
		w.put = putByte
		if f.has(avutil.PixelBitstream) {
			w.put = putNibbles
		}
		w.dither = func(y int) [3][8]uint8 {
			return [3][8]uint8{*dither8x8x220.row(y), *dither8x8x73.row(y), *dither8x8x220.row(y)}
		}
	}
	return w
}

// The put functions write the pixels x and x+1. The tables start tableMargin entries before the luma value 0.
//
// Parameters:
//   - row: the output row.
//   - x: the position of the first pixel. It is even.
//   - red, green, blue: the tables.
//   - y: the luma of the two pixels.
//   - dither: the values to add to the luma for each table.

func putWord32(row []byte, x int, red, green, blue []uint32, y [2]int32, _ *[3][8]uint8) {
	for i, v := range y {
		if at := 4 * (x + i); at+4 <= len(row) {
			v += tableMargin
			binary.LittleEndian.PutUint32(row[at:], red[v]+green[v]+blue[v])
		}
	}
}

func putBytes24(row []byte, x int, red, green, blue []uint32, y [2]int32, _ *[3][8]uint8) {
	for i, v := range y {
		if at := 3 * (x + i); at+3 <= len(row) {
			v += tableMargin
			row[at], row[at+1], row[at+2] = byte(red[v]), byte(green[v]), byte(blue[v])
		}
	}
}

func putBytes24Reversed(row []byte, x int, red, green, blue []uint32, y [2]int32, _ *[3][8]uint8) {
	putBytes24(row, x, blue, green, red, y, nil)
}

// ditheredPixel returns the pixel at a position.
//
// Parameters:
//   - x: the position.
//   - red, green, blue: the tables.
//   - y: the luma.
//   - dither: the values to add to the luma for each table.
func ditheredPixel(x int, red, green, blue []uint32, y int32, dither *[3][8]uint8) uint32 {
	x &= 7
	y += tableMargin
	return red[y+int32(dither[0][x])] + green[y+int32(dither[1][x])] + blue[y+int32(dither[2][x])]
}

func putWord16(row []byte, x int, red, green, blue []uint32, y [2]int32, dither *[3][8]uint8) {
	for i, v := range y {
		if at := 2 * (x + i); at+2 <= len(row) {
			binary.LittleEndian.PutUint16(row[at:], uint16(ditheredPixel(x+i, red, green, blue, v, dither)))
		}
	}
}

func putByte(row []byte, x int, red, green, blue []uint32, y [2]int32, dither *[3][8]uint8) {
	for i, v := range y {
		if x+i < len(row) {
			row[x+i] = byte(ditheredPixel(x+i, red, green, blue, v, dither))
		}
	}
}

func putNibbles(row []byte, x int, red, green, blue []uint32, y [2]int32, dither *[3][8]uint8) {
	row[x/2] = byte(ditheredPixel(x, red, green, blue, y[0], dither) + ditheredPixel(x+1, red, green, blue, y[1], dither)<<4)
}

// fullWriter calculates the colors of each pixel with 30 bits. It writes formats with a maximum of 14 bits.
type fullWriter[T line] struct {
	rgbBase
	shift int // The number of bits below the bits of the output.
	round int32
	// put writes formats that do not have whole bytes or words. If it is nil, the function store writes the colors.
	put func(row []byte, y int, colors [3][]int32, s *scratch)
}

// newFullWriter makes a writer that calculates the colors of each pixel.
//
// Parameters:
//   - f: the output format.
//   - colors: the conversion from YUV.
//   - dither: the method for formats with a small number of colors.
func newFullWriter[T line](f format, colors *yuvToRGB, dither Dither) *fullWriter[T] {
	w := &fullWriter[T]{rgbBase: newRGBBase(f, colors), shift: 30 - f.depth(), round: 1 << 21}
	switch {
	case f.isPlanar():
		w.round = 1 << (w.shift - 1)
	case f.BitsPerPixel() == 30:
		w.put = w.putWord30
	case f.BitsPerPixel() <= 8:
		w.put = newLowColor(f, dither).put
	}
	return w
}

func (w *fullWriter[T]) write(dst *picture, r *rows[T], s *scratch) {
	round := int32(1 << 9)
	chromaRound := round
	if !w.isPlanar() {
		if mode := r.mode(); mode == modePair {
			round, chromaRound = 0, 0
		} else if mode == modeSingle && len(r.chroma) == 2 {
			chromaRound = 0
		}
	}
	width := dst.width
	y, u, v := s.values[0][:width], s.values[1][:width], s.values[2][:width]
	mix(y, r.y, r.luma, constant(round), 10)
	mix(u, r.u, r.chroma, constant(chromaRound-128<<19), 10)
	mix(v, r.v, r.chroma, constant(chromaRound-128<<19), 10)
	c := w.colors
	for i := range y {
		luma := (y[i]-c.yOffset)*c.yScale + w.round
		red := luma + v[i]*c.redFromV
		green := luma + v[i]*c.greenFromV + u[i]*c.greenFromU
		blue := luma + u[i]*c.blueFromU
		if uint32(red|green|blue)&0xC0000000 != 0 {
			red, green, blue = clipBits(red, 30), clipBits(green, 30), clipBits(blue, 30)
		}
		y[i], u[i], v[i] = red, green, blue
	}
	if w.put != nil {
		w.put(dst.row(0, r.index), r.index, [3][]int32{y, u, v}, s)
		return
	}
	for i, values := range [3][]int32{y, u, v} {
		w.stores[i].write(w.row(dst, i, r.index), values, w.shift)
	}
	if !w.has(avutil.PixelAlpha) {
		return
	}
	if r.a == nil {
		w.fillAlpha(dst, r.index, s)
		return
	}
	a := s.values[3][:width]
	mix(a, r.a, r.luma, constant(1<<18), w.shift-3)
	w.stores[3].write(w.row(dst, 3, r.index), a, 0)
}

// putWord30 writes formats that have three colors of 10 bits in a 32-bit word.
//
// Parameters:
//   - row: the output row.
//   - colors: the colors with 30 bits.
func (w *fullWriter[T]) putWord30(row []byte, _ int, colors [3][]int32, _ *scratch) {
	red := 8*w.Component[0].Offset + w.Component[0].Shift
	blue := 20 - red
	for i := range colors[0] {
		word := 3<<30 | uint32(colors[0][i]>>20)<<red | uint32(colors[1][i]>>20)<<10 | uint32(colors[2][i]>>20)<<blue
		binary.LittleEndian.PutUint32(row[4*i:], word)
	}
}

// lowColor writes formats that have 8 or 4 bits for each pixel.
type lowColor struct {
	depths [3]int   // The number of bits of red, green and blue.
	left   [3]int   // The position of the bits.
	steps  [3]int32 // The distance between two levels in a color of 8 bits.
	dither Dither
}

// newLowColor makes a writer for a small number of colors.
//
// Parameters:
//   - f: the output format.
//   - dither: the method.
func newLowColor(f format, dither Dither) *lowColor {
	l := &lowColor{dither: dither, steps: [3]int32{36, 36, 85}}
	if f.BitsPerPixel() == 4 {
		l.steps = [3]int32{255, 85, 255}
	}
	for i := range l.depths {
		l.depths[i], l.left[i] = f.Component[i].Depth, f.Component[i].Shift
	}
	return l
}

// put writes a row.
//
// Parameters:
//   - row: the output row.
//   - y: the index of the row.
//   - colors: the colors with 30 bits.
//   - s: the memory of the worker, with the errors of the previous row.
func (l *lowColor) put(row []byte, y int, colors [3][]int32, s *scratch) {
	row = row[:len(colors[0])]
	clear(row)
	for c, values := range colors {
		depth := l.depths[c]
		switch l.dither {
		case DitherNone:
			for i, v := range values {
				row[i] |= byte(min(v>>(30-depth), 1<<depth-1)) << l.left[c]
			}
		case DitherAdd, DitherXor:
			l.putPattern(row, y, c, values)
		default:
			errors, last := s.errors[c], int32(0)
			for i, v := range values {
				v = v>>22 + (7*last+errors[i]+5*errors[i+1]+3*errors[i+2])>>4
				errors[i] = last
				level := clipBits(v>>(8-depth), depth)
				last = v - level*l.steps[c]
				row[i] |= byte(level) << l.left[c]
			}
			errors[len(values)] = last
		}
	}
}

// putPattern writes one color with a pattern that comes from the position.
// Refer to http://pippin.gimp.org/a_dither/ for the origin of the patterns.
//
// Parameters:
//   - row: the output row.
//   - y: the index of the row.
//   - c: the index of the color.
//   - values: the color with 30 bits.
func (l *lowColor) putPattern(row []byte, y, c int, values []int32) {
	depth := l.depths[c]
	shift, offset := 22-depth, int32(96)
	if l.steps[1] == 85 {
		offset = 256
		shift = 21
		if c == 1 {
			shift = 19
		}
	}
	for i, v := range values {
		x := i + 17*c
		var noise int
		if l.dither == DitherAdd {
			noise = (x + y*236) * 119 & 0xFF
		} else {
			noise = ((x ^ y*237) * 181 & 0x1FF) / 2
		}
		row[i] |= byte(clipBits((v>>shift+int32(noise)-offset)>>8, depth)) << l.left[c]
	}
}

// deepWriter writes RGB with 16 bits or with floating-point values.
type deepWriter[T line] struct {
	rgbBase
	half bool // Two pixels share one chroma sample.
}

func (w *deepWriter[T]) write(dst *picture, r *rows[T], s *scratch) {
	width, chromaWidth, chromaShift := dst.width, dst.width, 0
	if w.half {
		chromaWidth, chromaShift = (width+1)/2, 1
	}
	y, u, v := s.values[0][:width], s.values[1][:chromaWidth], s.values[2][:chromaWidth]
	mix(y, r.y, r.luma, constant(-1<<30), 14)
	mix(u, r.u, r.chroma, constant(-128<<23), 14)
	mix(v, r.v, r.chroma, constant(-128<<23), 14)
	if !w.half && !w.isPlanar() && !r.usesFirstChroma() && r.mode() == modeSingle {
		// FFmpeg uses unsigned values here, so the chroma below the center has incorrect high bits.
		for i := range u {
			u[i], v[i] = u[i]&(1<<18-1), v[i]&(1<<18-1)
		}
	}
	c := w.colors
	wraps := !w.isPlanar()
	convert := func(values []int32, fromU, fromV int32) {
		for i := range values {
			color := v[i>>chromaShift]*fromV + u[i>>chromaShift]*fromU
			sum := int64(y[i]) + int64(color)
			if wraps {
				sum = int64(int32(sum))
			}
			values[i] = int32(sum>>14) + 1<<15
		}
	}
	for i, value := range y {
		y[i] = (value+1<<16-c.yOffset)*c.yScale + 1<<13 - 1<<29
	}
	values := s.values[3][:width]
	for i, k := range [3][2]int32{{0, c.redFromV}, {c.greenFromU, c.greenFromV}, {c.blueFromU, 0}} {
		convert(values, k[0], k[1])
		w.stores[i].write(w.row(dst, i, r.index), values, 0)
	}
	if !w.has(avutil.PixelAlpha) {
		return
	}
	if r.a == nil {
		w.fillAlpha(dst, r.index, s)
		return
	}
	mix(values, r.a, r.luma, constant(-1<<30), 1)
	for i, a := range values {
		values[i] = clipBits(a+0x20002000, 30) >> 14
	}
	w.stores[3].write(w.row(dst, 3, r.index), values, 0)
}

// newWriter selects the writer for a format.
//
// Parameters:
//   - f: the output format.
//   - colors: the conversion from YUV to RGB.
//   - full: true if each pixel of RGB has its own chroma.
//   - dither: the method for formats with a small number of colors.
func newWriter[T line](f format, colors *yuvToRGB, full bool, dither Dither) writer[T] {
	switch f.PixelFormat {
	case avutil.PixelFormatMONOWHITE:
		return monoWriter[T]{255, dither == DitherErrorDiffusion}
	case avutil.PixelFormatMONOBLACK:
		return monoWriter[T]{0, dither == DitherErrorDiffusion}
	case avutil.PixelFormatXV30LE:
		return packed30Writer[T]{0}
	case avutil.PixelFormatV30XLE:
		return packed30Writer[T]{2}
	}
	switch {
	case !f.isRGB():
		return newComponentWriter[T](f)
	case f.depth() >= 16:
		return &deepWriter[T]{newRGBBase(f, colors), !full}
	case full:
		return newFullWriter[T](f, colors, dither)
	}
	return newTableWriter[T](f, colors)
}
