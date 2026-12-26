// Images of Windows Media Video 9 that move
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1dec.c and libavcodec/vc1dsp.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// one is the number 1 in the fixed-point format of this file, which has 16 bits after the point.
const one = 1 << 16

// sprites makes the output of the decoders for images. They zoom and move one or two pictures, and mix them.
type sprites struct {
	width, height int // The size of the pictures.
	output        struct{ width, height int }
	isDouble      bool // The output has the last two pictures.
}

// newSprites prepares the output.
//
// Parameters:
//   - width, height: the size of the pictures.
//   - outputWidth, outputHeight: the size of the output.
func newSprites(width, height, outputWidth, outputHeight int) (*sprites, error) {
	const most = 1 << 14
	if max(width, height, outputWidth, outputHeight) > most {
		return nil, errSize
	}
	if (width|height)&1 != 0 {
		return nil, picture.Unsupported("odd size of a sprite")
	}
	s := &sprites{width: width, height: height}
	s.output.width, s.output.height = outputWidth, outputHeight
	return s, nil
}

// check returns an error if there is no picture for the output.
//
// Parameters:
//   - p: the last picture.
func (s *sprites) check(p *shown) error {
	if p == nil {
		return picture.Invalid("image without a picture")
	}
	return nil
}

// placement tells how to show a picture. All numbers have the fixed-point format.
type placement struct {
	scaleX, scaleY int // The distance between two pixels of the output in the picture.
	x, y           int // The position of the first pixel of the output in the picture.
	alpha          int // The part of the output that is from the second picture.
}

// readFixed reads a number in the fixed-point format.
//
// Parameters:
//   - r: the bitstream.
func readFixed(r *bitio.Reader) int { return (int(r.Bits(30)) - 1<<29) << 1 }

// readPlacement reads a [placement]. The decoder does not use the rotation, as FFmpeg.
//
// Parameters:
//   - r: the bitstream.
func readPlacement(r *bitio.Reader) placement {
	p := placement{scaleX: one, scaleY: one, alpha: one}
	kind := r.Bits(2)
	if kind > 0 {
		p.scaleX = readFixed(r)
	}
	if kind == 3 {
		r.Skip(30)
	}
	p.x = readFixed(r)
	switch kind {
	case 1:
		p.scaleY = p.scaleX
	case 2:
		p.scaleY = readFixed(r)
	case 3:
		r.Skip(30)
		p.scaleY = readFixed(r)
	}
	p.y = readFixed(r)
	if r.Flag() {
		p.alpha = readFixed(r)
	}
	return p
}

// skipEffect reads the effect. The decoder does not show effects, as FFmpeg.
//
// Parameters:
//   - r: the bitstream.
func skipEffect(r *bitio.Reader) error {
	const most = 10
	r.Skip(2)
	if r.Bits(30) != 0 {
		switch count := int(r.Bits(4)); count {
		case 7, 14:
			for range count / 7 {
				readPlacement(r)
			}
		default:
			r.Skip(30 * count)
		}
		count := int(r.Bits(16))
		if count > most {
			return picture.Invalid("number of effect parameters")
		}
		r.Skip(30 * count)
	}
	r.Skip(1)
	return nil
}

// layer is a picture in the output.
type layer struct {
	placement
	picture *shown
	widths  [3]int    // The number of pixels in a row of each plane, with the full last macroblock.
	heights [3]int    // The number of rows of each plane.
	rows    [2][]byte // The last rows after the zoom.
	at      [2]int    // The row in each part of the memory, or -1.
}

// limit changes the placement such that all pixels are in the picture.
//
// Parameters:
//   - s: the sizes.
func (l *layer) limit(s *sprites) {
	l.x = max(0, min(l.x, (s.width-1)<<16))
	if l.scaleX != one || s.width<<16-s.output.width<<16 != l.x {
		l.scaleX = max(0, min(l.scaleX, (s.width<<16-l.x-1)/s.output.width))
	}
	l.y = max(0, min(l.y, (s.height-1)<<16))
	l.scaleY = max(0, min(l.scaleY, (s.height<<16-l.y)/s.output.height))
}

// zoom writes a row of the picture after the zoom into one of the two memories, if it is not there.
//
// Parameters:
//   - slot: the memory.
//   - plane: the index of the plane.
//   - y: the row.
//   - width: the number of pixels.
func (l *layer) zoom(slot, plane, y, width int) {
	if l.at[slot] == y {
		return
	}
	l.at[slot] = y
	source, out := l.source(plane, y), l.rows[slot][:width]
	position := l.x
	for i := range out {
		at, part := position>>16, position&0xFFFF
		v := int(source[at])
		if part != 0 && at+1 < len(source) {
			v += (int(source[at+1]) - v) * part >> 16
		}
		out[i] = byte(v)
		position += l.scaleX
	}
}

// source returns the pixels of a row of the picture, with the full last macroblock.
//
// Parameters:
//   - plane: the index of the plane.
//   - y: the row. After the last row, this is the last row.
func (l *layer) source(plane, y int) []byte {
	p := &l.picture.planes[plane]
	return p.Pix[min(y, l.heights[plane]-1)*p.Stride:][:l.widths[plane]]
}

// blend mixes two rows.
//
// Parameters:
//   - dst: gets the result.
//   - a, b: the rows. dst can be one of them.
//   - part: the part of b, in the fixed-point format.
func blend(dst, a, b []byte, part int) {
	a, b = a[:len(dst)], b[:len(dst)]
	for i, v := range a {
		dst[i] = byte(int(v) + (int(b[i])-int(v))*part>>16)
	}
}

// write writes a row of the output from one picture. It returns true if the row is between two rows of the picture.
//
// Parameters:
//   - dst: gets the row.
//   - plane: the index of the plane.
//   - y: the row in the output.
func (l *layer) write(dst []byte, plane, y int) bool {
	position := l.y + l.scaleY*y
	row, part := position>>16, position&0xFFFF
	var first, next []byte
	if l.scaleX == one && l.x&0xFFFF == 0 {
		first, next = l.source(plane, row)[l.x>>16:], l.source(plane, row+1)[l.x>>16:]
	} else {
		if l.at[0] != row && l.at[1] == row {
			l.at[0], l.at[1] = l.at[1], l.at[0]
			l.rows[0], l.rows[1] = l.rows[1], l.rows[0]
		}
		l.zoom(0, plane, row, len(dst))
		if part != 0 {
			l.zoom(1, plane, row+1, len(dst))
		}
		first, next = l.rows[0], l.rows[1]
	}
	if part == 0 {
		copy(dst, first)
		return false
	}
	blend(dst, first, next, part)
	return true
}

// showSprites reads the placement of the pictures from the packet, and gives the output to the user.
//
// Parameters:
//   - emit: refer to [avcodec.Decoder].
func (d *decoder) showSprites(emit func(*avutil.Frame) error) error {
	if d.lastPacket.Discard {
		return nil
	}
	s, r := d.sprites, &d.r.Reader
	pictures := []*shown{d.current}
	if s.isDouble {
		pictures = append(pictures, d.previous)
	}
	layers := make([]layer, len(pictures))
	for i := range layers {
		layers[i] = layer{placement: readPlacement(r), picture: pictures[i]}
	}
	if err := skipEffect(r); err != nil {
		return err
	}
	if d.hasUnits && r.Left() <= 0 { // The data for the version without start codes can be too short.
		return errData
	}
	if s.isDouble && d.previous == nil {
		layers = layers[:1]
	}
	f, err := d.NewFrame()
	if err != nil {
		return err
	}
	defer f.Release()
	s.draw(f, layers)
	f.PTS, f.Duration = d.times.Guess(d.lastPacket.PTS, d.lastPacket.DTS), d.lastPacket.Duration
	return emit(f)
}

// draw writes the output.
//
// Parameters:
//   - f: gets the output.
//   - layers: the pictures.
func (s *sprites) draw(f *avutil.Frame, layers []layer) {
	const mostAlpha = one - 1
	for i := range layers {
		layers[i].limit(s)
		// The rows stay in the memory from one plane to the next. Thus, the first row of a plane can be from the plane before it, as
		// in FFmpeg.
		width := (s.width + 15) &^ 15
		layers[i].widths = [3]int{width, width >> 1, width >> 1}
		layers[i].heights = [3]int{s.height, s.height >> 1, s.height >> 1}
		layers[i].at = [2]int{-1, -1}
		layers[i].rows = [2][]byte{make([]byte, s.output.width), make([]byte, s.output.width)}
	}
	second := make([]byte, s.output.width)
	for plane := range 3 {
		width, height := s.output.width, s.output.height
		if plane > 0 {
			width, height = width>>1, height>>1
		}
		for i := range layers {
			l := &layers[i]
			if plane == 1 {
				l.x, l.y = l.x>>1, l.y>>1
			}
		}
		for y := range height {
			dst := f.Data[plane][y*f.Linesize[plane]:][:width]
			isBetween := layers[0].write(dst, plane, y)
			if len(layers) == 1 {
				continue
			}
			alpha, other := max(0, min(layers[1].alpha, mostAlpha)), second[:width]
			// The sequence of the two rows changes only how the result is rounded.
			if layers[1].write(other, plane, y) && !isBetween {
				blend(dst, other, dst, mostAlpha-alpha)
			} else {
				blend(dst, dst, other, alpha)
			}
		}
	}
}
