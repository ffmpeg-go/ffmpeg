// Copyright (c) 2011 Konstantin Shishkov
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

// Ported to Go from libavcodec/utvideodec.c and libavcodec/utvideodsp.c in FFmpeg 9.1.

package utvideo

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// component is one plane of a frame.
type component struct {
	plane         int
	width, height int
	step          int      // The distance from a row to the row for its prediction.
	unit          int      // The number of the first row of a slice is a multiple of this number.
	data          [][]byte // The samples of each slice.
	controls      [][]byte // The number of bits for each group of samples. It is only for the packed family.
	only          int      // The value of all differences, or -1.
	bytes         *losslessvideo.Table[uint8]
	numbers       *losslessvideo.Table[uint16]
}

// read finds the slices and makes the table for the codes.
//
// Parameters:
//   - src: the data that starts with this plane.
//   - slices: the number of slices.
//   - isPro: true for codes with 10 bits. Their lengths are after the slices and not before them.
func (c *component) read(src *bitio.Bytes, slices int, isPro bool) error {
	const endSize = 4 // The number of bytes for the position of the end of a slice.
	symbols, after := 256, 0
	if isPro {
		symbols, after = 1024, 1024
	}
	if src.Left() < symbols+slices*endSize {
		return picture.Invalid("size of a plane")
	}
	var lengths []byte
	if !isPro {
		lengths = src.Next(symbols)
	}
	ends := bitio.NewBytes(src.Next(slices * endSize))
	data := src.Rest()
	c.data = c.data[:0]
	start := 0
	for range slices {
		end := int(ends.Little32())
		if end < start || end > len(data)-after {
			return picture.Invalid("size of a slice")
		}
		c.data = append(c.data, data[start:end])
		start = end
	}
	src.Skip(start)
	if isPro {
		lengths = src.Next(symbols)
	}
	return c.readCodes(lengths, isPro)
}

// readCodes makes the table for the codes.
//
// Parameters:
//   - lengths: the length of the code for each symbol.
//   - isPro: refer to [component.read].
func (c *component) readCodes(lengths []byte, isPro bool) error {
	const unused = 255 // The symbol has no code.
	used := make([]byte, len(lengths))
	hasCodes := false
	for i, n := range lengths {
		if n == 0 {
			c.only = i
			return nil
		}
		if n > 32 && n != unused {
			return picture.Invalid("length of a Huffman code")
		}
		if n != unused {
			used[i], hasCodes = n, true
		}
	}
	c.only = -1
	if !hasCodes {
		return picture.Invalid("Huffman codes")
	}
	codes, err := losslessvideo.NewCodes(used, true)
	if err != nil {
		return err
	}
	if isPro {
		c.numbers = losslessvideo.NewTable[uint16](codes)
	} else {
		c.bytes = losslessvideo.NewTable[uint8](codes)
	}
	return nil
}

// start returns the number of the first row of a slice.
//
// Parameters:
//   - slice: the number of the slice.
//   - slices: the number of slices.
func (c *component) start(slice, slices int) int { return c.height * slice / slices &^ (c.unit - 1) }

// decodeSlice decodes one slice of a plane.
//
// Parameters:
//   - d: the decoder.
//   - c: the plane.
//   - table: the codes.
//   - f: the frame.
//   - slice: the number of the slice.
//   - buffer: memory for this slice.
func decodeSlice[T losslessvideo.Sample](d *decoder, c *component, table *losslessvideo.Table[T], f *avutil.Frame, slice int, buffer *[]byte) error {
	start := c.start(slice, d.slices)
	height := c.start(slice+1, d.slices) - start
	row := func(y int) []T { return avutil.View[T](picture.Row(f, c.plane, start+y))[:c.width] }
	switch {
	case d.family == familyPacked:
		// The groups do not start at the start of a row.
		*buffer = append((*buffer)[:0], make([]byte, (c.width*height+groupSize-1)&^(groupSize-1))...)
		if !unpack(*buffer, c.data[slice], c.controls[slice]) {
			return picture.Invalid("groups of samples")
		}
		for y := range height {
			copy(row(y), avutil.View[T]((*buffer)[y*c.width:][:c.width]))
		}
	case c.only >= 0:
		for y := range height {
			row := row(y)
			for x := range row {
				row[x] = T(c.only)
			}
		}
	default:
		if len(c.data[slice]) == 0 {
			return picture.Invalid("size of a slice")
		}
		*buffer = losslessvideo.SwapWords(*buffer, c.data[slice])
		r := bitio.NewReader(*buffer)
		margin := 5
		if d.family == familyPro {
			margin = 3
		}
		for y := range height {
			if !table.ReadRow(&r, row(y), margin) {
				return picture.Invalid("Huffman code")
			}
		}
	}
	predict(d.predictor, c.step, height, d.family == familyPro, row)
	return nil
}

// predict adds the prediction to the differences of a slice. The first row in the memory of a field continues the prediction
// of the other field.
//
// Parameters:
//   - predictor: the prediction.
//   - step: the distance from a row to the row for its prediction.
//   - height: the number of rows.
//   - isPro: true for samples with 10 bits. These have only the left prediction.
//   - row: returns a row of the slice.
func predict[T losslessvideo.Sample](predictor, step, height int, isPro bool, row func(y int) []T) {
	depth := 8
	if isPro {
		depth = 10
	}
	mask := T(1)<<depth - 1
	left := mask/2 + 1
	if predictor == predictLeft {
		for y := range height {
			left = losslessvideo.AddLeft(row(y), row(y), left, mask)
		}
		return
	}
	if isPro || predictor == predictNone {
		return
	}
	height = height / step * step
	for y := range min(step, height) {
		left = losslessvideo.AddLeft(row(y), row(y), left, mask)
	}
	var n losslessvideo.Neighbors[T]
	for y := step; y < height; y++ {
		if predictor == predictMedian {
			losslessvideo.AddMedian(row(y), row(y-step), row(y), &n, mask, int(mask))
			continue
		}
		if y%step == 0 {
			left = 0
		}
		left = losslessvideo.AddGradient(row(y), row(y-step), row(y), left, mask)
	}
}

// groupSize is the number of samples that have the same number of bits.
const groupSize = 8

// unpack decodes groups of samples.
//
// Parameters:
//   - dst: gets the samples. Its size is a multiple of the size of a group.
//   - data: the samples. A sample of a group with n bits is a number from 0 to 2^n - 1, and half of the range is the zero.
//   - controls: three bits for each group. Zero shows that all samples are zero. For other values, a sample has one bit more.
func unpack(dst, data, controls []byte) bool {
	r := bitio.NewLittleReader(controls)
	const controlBits = 3
	if len(dst)/groupSize*controlBits > r.Left() {
		return false
	}
	for ; len(dst) > 0; dst = dst[groupSize:] {
		size := int(r.Bits(controlBits))
		if size == 0 {
			clear(dst[:groupSize])
			continue
		}
		if size++; len(data) < size {
			return false
		}
		var b [groupSize]byte
		copy(b[:], data[:size]) // Eight samples with n bits have n bytes.
		data = data[size:]
		v := binary.LittleEndian.Uint64(b[:])
		zero := byte(1) << (size - 1)
		for i := range groupSize {
			dst[i] = byte(v)&(zero<<1-1) - zero
			v >>= size
		}
	}
	return true
}

// restoreRGB makes the blue and the red samples from their differences.
//
// Parameters:
//   - f: the frame.
func (d *decoder) restoreRGB(f *avutil.Frame) {
	const green, blue, red = 0, 1, 2
	for y := range f.Height {
		for _, plane := range []int{blue, red} {
			difference, base := picture.Row(f, plane, y), picture.Row(f, green, y)
			if d.family == familyPro {
				losslessvideo.AddCenteredRow(avutil.View[uint16](difference)[:f.Width], avutil.View[uint16](base), 1<<10-1)
			} else {
				losslessvideo.AddCenteredRow(difference[:f.Width], base, 0xff)
			}
		}
	}
}
