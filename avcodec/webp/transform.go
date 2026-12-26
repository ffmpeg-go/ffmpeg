// This file has the inverse transforms of lossless WebP pictures.
// Copyright (c) 2013 Aneesh Dogra <aneesh@sugarlabs.org>
// Copyright (c) 2013 Justin Ruggles <justin.ruggles@gmail.com>
// Copyright (c) 2020 Pexeso Inc.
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

// Ported to Go from libavcodec/webp.c in FFmpeg 9.1.

package webp

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// transform is a change of the pixels that makes the picture smaller.
type transform interface {
	// undo gives the pixels their initial values.
	undo(p *image) error
}

// transformKind is the number of a transform in the data.
type transformKind uint8

const (
	transformPredictor transformKind = iota
	transformColors
	transformGreen
	transformPalette
)

// readTransform reads the data of a transform.
//
// Parameters:
//   - kind: the transform.
//   - width: the number of columns. A small palette makes it smaller.
//   - height: the number of rows.
func (l *lossless) readTransform(kind transformKind, width *int, height int) (transform, error) {
	switch kind {
	case transformPredictor:
		t, err := l.readTiles(*width, height)
		return predictor{t, *width}, err
	case transformColors:
		t, err := l.readTiles(*width, height)
		return colors{t}, err
	case transformGreen:
		return green{}, nil
	}
	count, shift := int(l.r.Bits(8))+1, 0
	switch {
	case count <= 2:
		shift = 3
	case count <= 4:
		shift = 2
	case count <= 16:
		shift = 1
	}
	t := palette{width: *width, shift: shift}
	table := image{count, 1, t.colors[:count]}
	if err := l.readImage(&table, false); err != nil {
		return nil, err
	}
	for i := 1; i < count; i++ {
		t.colors[i] = add(t.colors[i], t.colors[i-1])
	}
	*width = (*width + 1<<shift - 1) >> shift
	return &t, nil
}

// These masks select a part of each byte of a pixel.
const (
	highBits = 0x80808080
	lowBits  = 0x7f7f7f7f
)

// add adds each byte of two pixels.
//
// Parameters:
//   - a, b: the pixels.
func add(a, b uint32) uint32 { return a&lowBits + b&lowBits ^ (a^b)&highBits }

// average calculates the mean value of each byte of two pixels.
//
// Parameters:
//   - a, b: the pixels.
func average(a, b uint32) uint32 { return a&b + (a^b)>>1&lowBits }

// green adds the green value to the red and blue values.
type green struct{}

// undo implements [transform].
func (green) undo(p *image) error {
	for i, v := range p.pixels {
		p.pixels[i] = add(v, v>>greenShift&0xFF*(1<<redShift|1<<blueShift))
	}
	return nil
}

// colors adds a part of the green value to the red and blue values, and a part of the red value to the blue value. The pixel for a
// block has the factors: blue is for the red value, green is for the blue value, and red is for the red part in the blue value.
type colors struct{ tiles }

// undo implements [transform].
func (t colors) undo(p *image) error {
	size := 1 << t.shift
	for y := range p.height {
		row, factors := p.row(y), t.row(y>>t.shift)
		for i, f := range factors {
			toRed, toBlue, fromRed := int32(int8(f>>blueShift)), int32(int8(f>>greenShift)), int32(int8(f>>redShift))
			line := row[i*size : min((i+1)*size, len(row))]
			for x, v := range line {
				g := int32(int8(v >> greenShift))
				red := uint8(v>>redShift) + uint8(g*toRed>>5)
				blue := uint8(v>>blueShift) + uint8(g*toBlue>>5) + uint8(int32(int8(red))*fromRed>>5)
				line[x] = v&^(0xFF<<redShift|0xFF<<blueShift) | uint32(red)<<redShift | uint32(blue)<<blueShift
			}
		}
	}
	return nil
}

// palette replaces the green value by a color. The colors after the end are transparent.
type palette struct {
	colors [256]uint32
	width  int // The number of columns after the transform.
	shift  int // A green value has the data for 1 << shift pixels.
}

// undo implements [transform].
func (t *palette) undo(p *image) error {
	source := *p
	p.width, p.pixels = t.width, p.pixels[:t.width*p.height]
	if t.shift == 0 {
		for i, v := range p.pixels {
			p.pixels[i] = t.colors[uint8(v>>greenShift)]
		}
		return nil
	}
	// The two pictures have the same memory. From the end to the start, no pixel changes before its use.
	size := 8 >> t.shift
	mask := uint32(1)<<size - 1
	for y := p.height - 1; y >= 0; y-- {
		packed, row := source.row(y), p.row(y)
		for x := len(row) - 1; x >= 0; x-- {
			values := packed[x>>t.shift] >> greenShift
			row[x] = t.colors[values>>(x&(1<<t.shift-1)*size)&mask]
		}
	}
	return nil
}

// predictor adds a prediction from the adjacent pixels. The green value for a block is the type of the prediction.
type predictor struct {
	tiles
	width int // The number of columns of the picture.
}

// opaque is a black pixel that hides the pixels below it.
const opaque = 0xFF

// undo implements [transform].
func (t predictor) undo(p *image) error {
	addRun(p.row(0), opaque)
	for y := 1; y < p.height; y++ {
		// The pixel above and to the right of the last one is the first pixel of the current row.
		row, above := p.row(y), p.pixels[(y-1)*p.width:][:p.width+1]
		row[0] = add(row[0], above[0])
		modes := t.row(y >> t.shift)
		for i, mode := range modes {
			start, end := max(i<<t.shift, 1), min((i+1)<<t.shift, p.width)
			if start >= end {
				continue
			}
			if !predict(uint8(mode>>greenShift), row[:end], above, start) {
				return picture.Invalid("type of a prediction")
			}
		}
	}
	return nil
}

// addRun adds to each pixel the previous one.
//
// Parameters:
//   - row: the pixels.
//   - last: the pixel before the first one.
func addRun(row []uint32, last uint32) {
	for x, v := range row {
		last = add(v, last)
		row[x] = last
	}
}

// predict adds the predictions to a part of a row. The result is false if the type does not exist.
//
// Parameters:
//   - mode: the type of the prediction.
//   - row: the pixels up to the end of the part.
//   - above: the row above, and one more pixel.
//   - start: the position of the first pixel, which is not zero.
func predict(mode uint8, row, above []uint32, start int) bool {
	above = above[:len(row)+1]
	left := row[start-1]
	switch mode {
	case 0:
		for x := start; x < len(row); x++ {
			row[x] = add(row[x], opaque)
		}
	case 1:
		addRun(row[start:], left)
	case 2:
		for x := start; x < len(row); x++ {
			row[x] = add(row[x], above[x])
		}
	case 3:
		for x := start; x < len(row); x++ {
			row[x] = add(row[x], above[x+1])
		}
	case 4:
		for x := start; x < len(row); x++ {
			row[x] = add(row[x], above[x-1])
		}
	case 5:
		for x := start; x < len(row); x++ {
			left = add(row[x], average(above[x], average(left, above[x+1])))
			row[x] = left
		}
	case 6:
		for x := start; x < len(row); x++ {
			left = add(row[x], average(left, above[x-1]))
			row[x] = left
		}
	case 7:
		for x := start; x < len(row); x++ {
			left = add(row[x], average(left, above[x]))
			row[x] = left
		}
	case 8:
		for x := start; x < len(row); x++ {
			row[x] = add(row[x], average(above[x-1], above[x]))
		}
	case 9:
		for x := start; x < len(row); x++ {
			row[x] = add(row[x], average(above[x], above[x+1]))
		}
	case 10:
		for x := start; x < len(row); x++ {
			left = add(row[x], average(average(left, above[x-1]), average(above[x], above[x+1])))
			row[x] = left
		}
	case 11:
		for x := start; x < len(row); x++ {
			left = add(row[x], nearest(left, above[x], above[x-1]))
			row[x] = left
		}
	case 12:
		for x := start; x < len(row); x++ {
			left = add(row[x], gradient(left, above[x], above[x-1]))
			row[x] = left
		}
	case 13:
		for x := start; x < len(row); x++ {
			left = add(row[x], halfGradient(average(left, above[x]), above[x-1]))
			row[x] = left
		}
	default:
		return false
	}
	return true
}

// distance calculates the sum of the differences between the bytes of two pixels.
//
// Parameters:
//   - a, b: the pixels.
func distance(a, b uint32) (sum int32) {
	for shift := 0; shift < 32; shift += 8 {
		d := int32(uint8(a>>shift)) - int32(uint8(b>>shift))
		sum += max(d, -d)
	}
	return sum
}

// nearest returns the pixel to the left or the pixel above. The other one is more similar to the pixel in the corner.
//
// Parameters:
//   - left, above, corner: the adjacent pixels.
func nearest(left, above, corner uint32) uint32 {
	if distance(left, corner) <= distance(above, corner) {
		return above
	}
	return left
}

// gradient continues the gradient of three pixels.
//
// Parameters:
//   - left, above, corner: the adjacent pixels.
func gradient(left, above, corner uint32) (v uint32) {
	for shift := 0; shift < 32; shift += 8 {
		sum := int(uint8(left>>shift)) + int(uint8(above>>shift)) - int(uint8(corner>>shift))
		v |= uint32(pixels.ClipUint8(sum)) << shift
	}
	return v
}

// halfGradient continues one half of the gradient from the pixel in the corner.
//
// Parameters:
//   - mean: the mean value of the pixels to the left and above.
//   - corner: the pixel in the corner.
func halfGradient(mean, corner uint32) (v uint32) {
	for shift := 0; shift < 32; shift += 8 {
		m := int(uint8(mean >> shift))
		v |= uint32(pixels.ClipUint8(m+(m-int(uint8(corner>>shift)))/2)) << shift
	}
	return v
}
