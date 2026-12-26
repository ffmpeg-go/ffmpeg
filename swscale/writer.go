// output of pixel formats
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

// Ported to Go from libswscale/output.c and libswscale/vscale.c in FFmpeg 9.1.

package swscale

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// rows holds the input of the vertical scaling for one output row.
type rows[T line] struct {
	index        int   // The output row.
	y, u, v, a   [][]T // The input rows. The alpha rows are nil if the scaler has no alpha.
	luma, chroma []int16
	deep         bool // The source has more than 8 bits, so an output of 8 bits needs a dither pattern.
}

// verticalMode is a method of the vertical scaling. FFmpeg has different rounding for the three methods.
type verticalMode int

const (
	modeAny    verticalMode = iota // Any number of rows.
	modeSingle                     // One luma row, and one or two chroma rows.
	modePair                       // Two luma rows and two chroma rows.
)

// mode returns the method that FFmpeg uses for packed formats.
func (r *rows[T]) mode() verticalMode {
	isBlend := func(f []int16) bool { return len(f) == 2 && int(f[0])+int(f[1]) == 4096 && uint16(f[1]) <= 4096 }
	switch {
	case len(r.luma) == 1 && (len(r.chroma) == 1 || isBlend(r.chroma)):
		return modeSingle
	case isBlend(r.luma) && isBlend(r.chroma):
		return modePair
	}
	return modeAny
}

// usesFirstChroma tells if only the first chroma row has a coefficient that is not zero.
func (r *rows[T]) usesFirstChroma() bool {
	return len(r.chroma) == 1 || len(r.chroma) == 2 && r.chroma[1] == 0
}

// scratch is the memory that one worker uses to write rows.
type scratch struct {
	values [4][]int32
	errors [3][]int32 // The errors that go to the next row.
}

// newScratch allocates the memory.
//
// Parameters:
//   - width: the width of the output.
func newScratch(width int) *scratch {
	s := &scratch{}
	for i := range s.values {
		s.values[i] = make([]int32, width+16)
	}
	for i := range s.errors {
		s.errors[i] = make([]int32, width+4)
	}
	return s
}

// clearErrors removes the errors of the previous picture.
func (s *scratch) clearErrors() {
	for _, e := range s.errors {
		clear(e)
	}
}

// writer does the vertical scaling and writes a row of the output format.
type writer[T line] interface {
	// write writes the row r.index.
	write(dst *picture, r *rows[T], s *scratch)
}

// mix calculates the vertical scaling: the sum of the rows, multiplied by their coefficients.
//
// Parameters:
//   - dst: the output.
//   - lines: the input rows.
//   - filter: the coefficient for each row.
//   - bias: the values to add before the shift. They repeat after 8 samples.
//   - shift: the shift to the right.
func mix[T line](dst []int32, lines [][]T, filter []int16, bias *[8]int32, shift int) {
	if words, ok := any(lines).([][]int16); ok {
		mixWords.Best(dst, words, filter, bias, shift)
		return
	}
	mixPlain(dst, lines, filter, bias, shift)
}

// mixWords is the version of [mix] for the most frequent type.
var mixWords = kernel.New(mixPlain[int16])

// mixPlain is [mix] without vectors.
//
// Parameters: refer to [mix].
func mixPlain[T line](dst []int32, lines [][]T, filter []int16, bias *[8]int32, shift int) {
	switch len(filter) {
	case 1:
		a, c := lines[0][:len(dst)], int32(filter[0])
		for i := range dst {
			dst[i] = (int32(a[i])*c + bias[i&7]) >> shift
		}
	case 2:
		a, b, c, d := lines[0][:len(dst)], lines[1][:len(dst)], int32(filter[0]), int32(filter[1])
		for i := range dst {
			dst[i] = (int32(a[i])*c + int32(b[i])*d + bias[i&7]) >> shift
		}
	default:
		for i := range dst {
			dst[i] = bias[i&7]
		}
		for j, c := range filter {
			for i, v := range lines[j][:len(dst)] {
				dst[i] += int32(v) * int32(c)
			}
		}
		for i := range dst {
			dst[i] >>= shift
		}
	}
}

// mixBytes does the work of [mix] and [packBytes]. The parameters are the output and the other parameters of mix.
var mixBytes = kernel.New(mixBytesPlain)

// mixBytesPlain is [mixBytes] without vectors.
//
// Parameters: refer to mixBytes.
func mixBytesPlain(dst []byte, lines [][]int16, filter []int16, bias *[8]int32, shift int) {
	for x := range dst {
		sum := bias[x&7]
		for i, c := range filter {
			sum += int32(lines[i][x]) * int32(c)
		}
		dst[x] = uint8(clipByte(sum >> shift))
	}
}

// constant returns a bias that is equal for all samples.
func constant(v int32) *[8]int32 { return &[8]int32{v, v, v, v, v, v, v, v} }

// store describes how to write a component.
type store struct {
	layout
	depth int // The number of bits in a value.
	float bool
}

// storeOf returns how to write a component of a format.
//
// Parameters:
//   - i: the index of the component.
func (f format) storeOf(i int) store {
	return store{f.layoutOf(i), min(f.Component[i].Depth, 16), f.isFloat()}
}

// write limits the values to the number of bits and writes them.
//
// Parameters:
//   - dst: the row.
//   - values: the values.
//   - shift: a shift to the right.
func (s *store) write(dst []byte, values []int32, shift int) {
	dst = dst[s.offset:]
	switch {
	case s.float:
		for i, v := range values {
			f := math.Float32bits(float32(clipBits(v>>shift, 16)) * (1.0 / 65535))
			if s.big {
				binary.BigEndian.PutUint32(dst[i*s.step:], f)
			} else {
				binary.LittleEndian.PutUint32(dst[i*s.step:], f)
			}
		}
	case s.bytes == 1 && s.step == 1:
		packBytes.Best(dst[:len(values)], values, shift)
	case s.bytes == 1:
		for i, v := range values {
			dst[i*s.step] = uint8(clipByte(v >> shift))
		}
	case s.big:
		for i, v := range values {
			binary.BigEndian.PutUint16(dst[i*s.step:], uint16(clipBits(v>>shift, s.depth)<<s.shift))
		}
	case s.step == 2 && s.shift == 0:
		packWords.Best(dst[:2*len(values)], values, shift, 1<<s.depth-1)
	default:
		for i, v := range values {
			binary.LittleEndian.PutUint16(dst[i*s.step:], uint16(clipBits(v>>shift, s.depth)<<s.shift))
		}
	}
}

// packBytes converts values to bytes. The parameters are the output, the values and a shift to the right.
var packBytes = kernel.New(packPlain)

// packPlain is [packBytes] without vectors.
//
// Parameters: refer to [packBytes].
func packPlain(dst []byte, values []int32, shift int) {
	for i, v := range values {
		dst[i] = uint8(clipByte(v >> shift))
	}
}

// packWords converts values to little-endian words. The parameters are the output, the values, a shift to the right and the
// largest result.
var packWords = kernel.New(packWordsPlain)

// packWordsPlain is [packWords] without vectors.
//
// Parameters: refer to [packWords].
func packWordsPlain(dst []byte, values []int32, shift, most int) {
	for i, v := range values {
		binary.LittleEndian.PutUint16(dst[2*i:], uint16(min(max(v>>shift, 0), int32(most))))
	}
}

// fill writes the largest value. It makes a pixel opaque.
//
// Parameters:
//   - dst: the row.
//   - width: the number of pixels.
//   - buffer: memory for a small number of values.
func (s *store) fill(dst []byte, width int, buffer []int32) {
	buffer = buffer[:width]
	for i := range buffer {
		buffer[i] = 1<<s.depth - 1
	}
	s.write(dst, buffer, 0)
}

// componentWriter writes formats that have separate values for luma, chroma and alpha.
type componentWriter[T line] struct {
	format
	stores  [4]store // Y, U, V and A.
	chroma  bool
	alpha   bool // The format has alpha, or unused bits that FFmpeg sets.
	methods bool // The vertical scaling can use the methods for one and two rows.
}

// newComponentWriter makes a writer.
//
// Parameters:
//   - f: the output format.
func newComponentWriter[T line](f format) *componentWriter[T] {
	w := &componentWriter[T]{format: f, chroma: f.Components >= 3, alpha: f.has(avutil.PixelAlpha)}
	w.stores[0] = f.storeOf(0)
	if w.chroma {
		w.stores[1], w.stores[2] = f.storeOf(1), f.storeOf(2)
	}
	if w.alpha {
		w.stores[3] = f.storeOf(f.Components - 1)
	}
	if !f.has(avutil.PixelPlanar) && f.Components >= 2 {
		w.methods = f.depth() == 8 || f.PixelFormat == avutil.PixelFormatYA16LE || f.PixelFormat == avutil.PixelFormatYA16BE
		if unused := f.Component[3]; f.Components == 3 && unused.Depth > 0 {
			w.alpha, w.stores[3] = true, f.storeOf(3)
		}
	}
	return w
}

// roundings returns the bias and the shift for a component with a constant bias.
//
// Parameters:
//   - depth: the number of bits in the output.
func roundings(depth int) (bias int32, shift int) {
	if depth == 16 {
		return 1 << 14, 15
	}
	return 1 << (26 - depth), 27 - depth
}

func (w *componentWriter[T]) write(dst *picture, r *rows[T], s *scratch) {
	mode, chromaRows, chromaFilter := modeAny, [2][][]T{r.u, r.v}, r.chroma
	if w.methods {
		mode = r.mode()
		if mode == modeSingle && len(r.chroma) == 2 {
			// FFmpeg uses one row, or the average of the two rows.
			if r.chroma[1] < 2048 {
				chromaRows, chromaFilter = [2][][]T{r.u[:1], r.v[:1]}, []int16{4096}
			} else {
				chromaFilter = []int16{2048, 2048}
			}
		}
	}
	width := dst.width
	if !w.has(avutil.PixelPlanar) {
		width = ceilShift(width, w.ChromaShiftX) << w.ChromaShiftX
	}
	w.component(dst, 0, r.index, width, r.y, r.luma, mode, r, s)
	if w.chroma {
		y, shiftX, shiftY := r.index, w.ChromaShiftX, w.ChromaShiftY
		if y&(1<<shiftY-1) == 0 {
			for i, lines := range chromaRows {
				w.component(dst, i+1, y>>shiftY, ceilShift(width, shiftX), lines, chromaFilter, mode, r, s)
			}
		}
	}
	if w.alpha {
		if r.a == nil || w.Components == 3 {
			w.stores[3].fill(dst.row(w.stores[3].plane, r.index), width, s.values[3])
		} else {
			w.component(dst, 3, r.index, width, r.a, r.luma, mode, r, s)
		}
	}
}

// component calculates and writes one component.
//
// Parameters:
//   - dst: the output.
//   - i: the index of the component in the order Y, U, V, A.
//   - y: the row of the plane.
//   - width: the number of values.
//   - lines, filter: the input rows and their coefficients.
//   - mode: the method.
//   - r: the output row.
//   - s: the memory of the worker.
func (w *componentWriter[T]) component(dst *picture, i, y, width int, lines [][]T, filter []int16, mode verticalMode, r *rows[T], s *scratch) {
	to := &w.stores[i]
	values := s.values[i][:width]
	round, shift := roundings(to.depth)
	if mode == modePair {
		round = 0
	}
	bias := constant(round)
	switch {
	case isWide[T]():
		if w.methods {
			round = w.grayRounding(i, mode)
		}
		mix(values, lines, filter, constant(round-1<<30), shift)
		for j := range values {
			values[j] += 1 << 15
		}
		if w.methods && i == 3 && mode == modeSingle {
			for j, v := range values {
				if v&0x100 == 0 { // FFmpeg does not limit these values.
					values[j] = v & 0xFFFF
				}
			}
		}
		to.write(dst.row(to.plane, y), values, 0)
		return
	case to.depth == 8 && r.deep && w.has(avutil.PixelPlanar) || w.Components == 1 && to.depth == 8 && r.deep:
		offset := 0
		if i == 2 {
			offset = 3
		}
		for j := range bias {
			bias[j] = int32(dither8x8x128.row(y)[(j+offset)&7]) << 12
		}
	}
	row := dst.row(to.plane, y)
	if words, ok := any(lines).([][]int16); ok && to.bytes == 1 && to.step == 1 {
		mixBytes.Best(row[to.offset:][:width], words, filter, bias, shift)
		return
	}
	mix(values, lines, filter, bias, shift)
	to.write(row, values, 0)
}

// grayRounding returns the bias of FFmpeg for the format YA16.
//
// Parameters:
//   - i: the index of the component.
//   - mode: the method.
func (w *componentWriter[T]) grayRounding(i int, mode verticalMode) int32 {
	switch {
	case mode != modeAny:
		return 0
	case i == 0:
		return 8 << 15
	}
	return 1 << 14
}

// packed30Writer writes formats that have three values of 10 bits in a 32-bit word.
type packed30Writer[T line] struct {
	left int // The number of unused bits below the values.
}

func (w packed30Writer[T]) write(dst *picture, r *rows[T], s *scratch) {
	round, shift := roundings(10)
	y, u, v := s.values[0][:dst.width], s.values[1][:dst.width], s.values[2][:dst.width]
	mix(y, r.y, r.luma, constant(round), shift)
	mix(u, r.u, r.chroma, constant(round), shift)
	mix(v, r.v, r.chroma, constant(round), shift)
	row := dst.row(0, r.index)
	unused := uint32(3) << 30
	if w.left != 0 {
		unused = 3
	}
	for i := range y {
		word := uint32(clipBits(u[i], 10)) | uint32(clipBits(y[i], 10))<<10 | uint32(clipBits(v[i], 10))<<20
		binary.LittleEndian.PutUint32(row[4*i:], word<<w.left|unused)
	}
}

// monoWriter writes formats that have one bit for each pixel.
type monoWriter[T line] struct {
	invert  byte // The bits to change: 255 if the value 1 is black.
	diffuse bool // Give the error of a pixel to the pixels near it.
}

func (w monoWriter[T]) write(dst *picture, r *rows[T], s *scratch) {
	mode := r.mode()
	width := (dst.width + 1) &^ 1
	if mode != modeAny && !w.diffuse {
		width = (dst.width + 7) &^ 7
	}
	values := s.values[0][:width]
	round, shift := roundings(8)
	if mode == modePair {
		round = 0
	}
	mix(values, r.y, r.luma, constant(round), shift)
	if mode == modeAny {
		for i, v := range values {
			values[i] = clipByte(v)
		}
	}
	row := dst.row(0, r.index)
	dither := dither8x8x220.row(r.index)
	errors := s.errors[0]
	last, bits := int32(0), uint32(0)
	for i, v := range values {
		var bit uint32
		if w.diffuse {
			v += (7*last + errors[i] + 5*errors[i+1] + 3*errors[i+2] + 8 - 256) >> 4
			errors[i] = last
			if v >= 128 {
				bit = 1
				v -= 220
			}
			last = v
		} else if v+int32(dither[i&7]) >= 234 {
			bit = 1
		}
		bits = bits<<1 | bit
		if i&7 == 7 {
			row[i>>3] = byte(bits) ^ w.invert
		}
	}
	if w.diffuse {
		errors[width] = last
	}
	if rest := width & 7; rest != 0 {
		value := byte(bits) ^ w.invert
		if mode != modeAny { // FFmpeg does not move the last bits to the left in the other method.
			value <<= 8 - rest
		}
		row[width>>3] = value
	}
}
