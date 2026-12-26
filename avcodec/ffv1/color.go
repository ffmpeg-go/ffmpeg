// Color transform and lists of values for FFV1
// Copyright (c) 2003-2016 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ffv1dec.c, libavcodec/ffv1dec_template.c and libavcodec/ffv1.c in FFmpeg 9.1.

package ffv1

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/rangecoder"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// depths returns the number of bits of the samples for each plane of a slice with a color transform. The offset is the value for a
// difference of zero between two colors.
func (s *slice) depths() (depths [mostPlanes]int, offset int32) {
	bitsFor := func(values int) int { return bits.Len(uint(values - 1)) }
	var counts [mostPlanes]int // The numbers of values.
	for i := range counts {
		if s.mapping != 0 {
			counts[i] = max(len(s.maps[i]), 1)
		} else if counts[i] = 1 << s.depth; s.depth == 0 {
			counts[i] = 1 << 8
		}
		depths[i] = bitsFor(counts[i])
	}
	if s.isRaw {
		return depths, 0
	}
	depths[0] = bitsFor(max(counts[0], counts[1], counts[2]))
	depths[1], depths[2] = bitsFor(counts[0]+counts[1]), bitsFor(counts[0]+counts[2])
	if s.colors == colorBayer {
		depths[3] = bitsFor(counts[0] + counts[3])
	}
	if s.version < minor(4, 8) { // These versions have an unnecessary bit.
		depths[0]++
		if s.hasAlpha {
			depths[3]++
		}
	}
	return depths, int32(counts[0])
}

// colorReader reads the rows of all planes of a slice with a color transform. The first row is green.
type colorReader[T sample] struct {
	*slice
	readers []*lineReader[T]
	rows    [mostPlanes][]T
	offset  int32
}

// newColorReader returns a reader.
//
// Parameters:
//   - s: the slice.
//   - width: the number of columns of a plane.
//   - contexts: the number of the contexts of each plane.
func newColorReader[T sample](s *slice, width int, contexts ...int) *colorReader[T] {
	s.runIndex = 0
	depths, offset := s.depths()
	c := &colorReader[T]{slice: s, offset: offset}
	for i, n := range contexts {
		c.readers = append(c.readers, newLineReader[T](s, n, width, depths[i]))
	}
	return c
}

// read reads one row of each plane. The result is false if there is no more data.
func (c *colorReader[T]) read() bool {
	for i, r := range c.readers {
		if !r.read() {
			return false
		}
		c.rows[i] = r.row(r.width)
	}
	return true
}

// restore calculates green, blue and red.
//
// Parameters:
//   - luma, blue, red: the samples from the stream.
func (c *colorReader[T]) restore(luma, blue, red T) (g, b, r int32) {
	g, b, r = int32(luma), int32(blue), int32(red)
	if !c.isRaw {
		b -= c.offset
		r -= c.offset
		g -= (b*c.blue + r*c.red) >> 2
		b += g
		r += g
	}
	return g, b, r
}

// decodeRGB decodes a slice with red, green and blue samples.
//
// Parameters:
//   - s: the slice.
//   - f: gets the samples.
func decodeRGB[T sample](s *slice, f *avutil.Frame) {
	contexts := []int{0, 1, 1}
	if s.hasAlpha {
		contexts = append(contexts, 2)
	}
	c := newColorReader[T](s, s.width, contexts...)
	for y := range s.height {
		if !c.read() {
			return
		}
		switch y += s.y; {
		case s.depth <= 8:
			c.writePacked(picture.Row(f, 0, y)[4*s.x:])
		case s.depth == 32:
			writePlanes[T, uint32](c, f, y)
		default:
			writePlanes[T, uint16](c, f, y)
		}
	}
}

// writePacked writes a row with 8 bits for each sample.
//
// Parameters:
//   - dst: gets the samples.
func (c *colorReader[T]) writePacked(dst []byte) {
	luma, blue, red, alpha := c.rows[0], c.rows[1], c.rows[2], c.rows[3]
	for x := range luma {
		g, b, r := c.restore(luma[x], blue[x], red[x])
		pixel := uint32(b) + uint32(g)<<8 + uint32(r)<<16
		if alpha != nil {
			pixel += uint32(alpha[x]) << 24
		}
		binary.LittleEndian.PutUint32(dst[4*x:], pixel)
	}
}

// writePlanes writes a row of a format with a plane for each color.
//
// Parameters:
//   - c: has the samples.
//   - f: the frame.
//   - y: the number of the row in the frame.
func writePlanes[T sample, V uint16 | uint32](c *colorReader[T], f *avutil.Frame, y int) {
	var dst [mostPlanes][]V
	for i := range c.readers {
		dst[i] = avutil.View[V](picture.Row(f, i, y))[c.x:][:c.width]
	}
	luma, blue, red, alpha := c.rows[0], c.rows[1], c.rows[2], c.rows[3]
	if c.depth < 16 && alpha == nil {
		dst[0], dst[1] = dst[1], dst[0] // The streams with these formats have blue and green in the opposite sequence.
	}
	for x := range luma {
		g, b, r := c.restore(luma[x], blue[x], red[x])
		if c.mapping != 0 {
			g, b, r = int32(c.mapped(0, g)), int32(c.mapped(1, b)), int32(c.mapped(2, r))
		}
		dst[0][x], dst[1][x], dst[2][x] = V(g), V(b), V(r)
	}
	for x, v := range alpha {
		a := int32(v)
		if c.mapping != 0 {
			a = int32(c.mapped(3, a))
		}
		dst[3][x] = V(a)
	}
}

// decodeBayer decodes a slice with the samples of an image sensor. The rows of the sensor have red and green, or green and blue.
//
// Parameters:
//   - f: gets the samples.
func (s *slice) decodeBayer(f *avutil.Frame) {
	c := newColorReader[int32](s, s.width/2, 0, 2, 1, 1)
	for y := 0; y+1 < s.height; y += 2 {
		if !c.read() {
			return
		}
		upper := avutil.View[uint16](picture.Row(f, 0, s.y+y))[s.x:]
		lower := avutil.View[uint16](picture.Row(f, 0, s.y+y+1))[s.x:]
		for x, luma := range c.rows[0] {
			green, b, r := c.restore(luma, c.rows[2][x], c.rows[3][x])
			nextGreen := c.rows[1][x]
			if !s.isRaw {
				// The first plane has the mean value of the two green samples, and the second plane has their difference.
				difference := nextGreen - c.offset
				nextGreen = green - difference>>1
				green = nextGreen + difference
			}
			upper[2*x], upper[2*x+1] = uint16(r), uint16(green)
			lower[2*x], lower[2*x+1] = uint16(nextGreen), uint16(b)
		}
	}
}

// mapReader reads a list of the values that the samples use.
type mapReader struct {
	coder       *rangecoder.Decoder
	multipliers []int64
	states      rangecoder.States
}

// multiplier returns the distance between two values.
//
// Parameters:
//   - value: the first of the two values.
func (m *mapReader) multiplier(value int64) int64 {
	const mask = 1<<30 - 1
	p := &m.multipliers[value*int64(len(m.multipliers)-1)>>32]
	if *p < 0 {
		*p = int64(m.coder.Number(&m.states, false) & mask)
	}
	return *p
}

// readMaps reads the lists of values for all planes.
func (s *slice) readMaps() error {
	planes := 1
	if s.hasChroma {
		planes = 3
	}
	if s.hasAlpha {
		planes++
	}
	for i := range planes {
		width, height := s.width, s.height
		if s.hasChroma && (i == 1 || i == 2) {
			width, height = -(-width >> s.shiftX), -(-height >> s.shiftY)
		}
		if err := s.readMap(&s.maps[i], width*height); err != nil {
			return err
		}
	}
	return nil
}

// readMap reads the list of values for a plane.
//
// Parameters:
//   - list: the list, which the function replaces.
//   - samples: the number of samples in the plane.
func (s *slice) readMap(list *[]uint32, samples int) error {
	const mostMultipliers = 4096
	last := int64(1)<<s.depth - 1
	// The usual sequence of floating-point numbers is descending for negative numbers. A slice can have the ascending sequence.
	sign, flip := int64(1)<<(s.depth-1), int64(0)
	if s.mapping == 2 {
		flip = last >> 1
	}
	samples = int(min(int64(samples), last+1))

	first := rangecoder.NewStates()
	count := s.coder.Number(&first, false)
	if count < 0 || count > mostMultipliers {
		return picture.Invalid("list of values")
	}
	m := mapReader{coder: s.coder, multipliers: make([]int64, count+1), states: rangecoder.NewStates()}
	for i := range m.multipliers {
		m.multipliers[i] = -1
	}
	m.multipliers[count] = 1

	*list = (*list)[:0]
	// The list has runs of values that the samples do not use, and runs of values that they use.
	var runs, corrections [2]rangecoder.States
	for i := range runs {
		runs[i].Reset()
		corrections[i].Reset()
	}
	multiplier := int64(1)
	isUsed := 0
	for value := int64(0); value <= last; {
		run := uint32(s.coder.Number(&runs[isUsed], false))
		used := run
		if isUsed == 0 {
			value += int64(run * uint32(multiplier))
			used = 1
		}
		for ; used > 0; used-- {
			if multiplier > 1 {
				correction := int64(s.coder.Number(&corrections[isUsed], true))
				if correction <= -multiplier || correction > multiplier/2 {
					return picture.Invalid("list of values")
				}
				value += multiplier - 1 + correction
			}
			if value-1 >= last {
				break
			}
			if len(*list) >= samples {
				return picture.Invalid("list of values")
			}
			v := value
			if v&sign == 0 {
				v ^= flip
			}
			*list = append(*list, uint32(v))
			value++
			multiplier = m.multiplier(value)
		}
		if isUsed != 0 {
			value += multiplier
		}
		if run == 0 {
			isUsed ^= 1
		}
	}
	if len(*list) == 0 {
		return picture.Invalid("list of values")
	}
	return nil
}
