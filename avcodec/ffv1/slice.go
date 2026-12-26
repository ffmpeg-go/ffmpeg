// Slices of FFV1 pictures
// Copyright (c) 2003-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ffv1dec.c and libavcodec/ffv1.c in FFmpeg 9.1.

package ffv1

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/rangecoder"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// mostPlanes is the largest number of planes in a picture.
const mostPlanes = 4

// slice decodes a part of the picture. The contexts stay the same for the next frame.
type slice struct {
	*header
	x, y, width, height int
	planes              [mostPlanes]planeState

	coder     *rangecoder.Decoder
	bits      bitio.Reader
	isRice    bool
	isRaw     bool // The slice has all bits of the samples.
	runIndex  int
	red, blue int32 // The factors for red and blue in the luma samples.
	mapping   int   // If it is not zero, the slice has a list of the values that the samples use.
	maps      [mostPlanes][]uint32

	isDamaged    bool
	hasAspect    bool
	aspect       avutil.Rational
	fields       int32 // The sequence of the fields. Refer to [slice.setFrame].
	resetsStates bool
}

// edge returns the first row or column of a slice.
//
// Parameters:
//   - size: the size of the picture.
//   - i: the number of the slice.
//   - count: the number of slices.
//   - shift: the base-2 logarithm of the chroma subsampling.
func (h *header) edge(size, i, count, shift int) int {
	if h.version <= minor(4, 2) {
		return size * i / count
	}
	unit := 1 << shift
	if h.colors == colorBayer {
		unit = max(unit, 2)
	}
	aligned := (size + unit - 1) / unit * unit
	if edge := (2*aligned*i + count*unit) / (2 * count * unit) * unit; edge != aligned {
		return edge
	}
	return size
}

// readPosition reads the position and the size of the slice.
//
// Parameters:
//   - r: the bitstream.
//   - states: the states.
//   - width, height: the size of the picture.
func (s *slice) readPosition(r *rangecoder.Decoder, states *rangecoder.States, width, height int) error {
	var v [4]int
	for i := range v {
		v[i] = int(r.Number(states, false))
	}
	x, y, columns, rows := v[0], v[1], v[2]+1, v[3]+1
	if x < 0 || y < 0 || columns <= 0 || rows <= 0 || x > s.columns-columns || y > s.rows-rows {
		return picture.Invalid("position of a slice")
	}
	s.x, s.y = s.edge(width, x, s.columns, s.shiftX), s.edge(height, y, s.rows, s.shiftY)
	s.width = s.edge(width, x+columns, s.columns, s.shiftX) - s.x
	s.height = s.edge(height, y+rows, s.rows, s.shiftY) - s.y
	return nil
}

// readTables reads the number of a context table for each plane.
//
// Parameters:
//   - r: the bitstream.
//   - states: the states.
func (s *slice) readTables(r *rangecoder.Decoder, states *rangecoder.States) error {
	for i := range s.contextPlanes() {
		table := int(r.Number(states, false))
		if table < 0 || table >= len(s.tables) {
			return picture.Invalid("number of a context table")
		}
		s.planes[i].setTable(table, s.tables[table].count)
	}
	return nil
}

// readHeader reads the header that a slice has since version 3.
//
// Parameters:
//   - f: the frame.
func (s *slice) readHeader(f *avutil.Frame) error {
	const (
		widest       = 1 << 23 // The largest width for Golomb-Rice codes.
		mostFactor   = 4
		modeRaw      = 1
		mostMappings = 2
	)
	r, states := s.coder, rangecoder.NewStates()
	if err := s.readPosition(r, &states, f.Width, f.Height); err != nil {
		return err
	}
	if s.header.coder == coderRice && s.width >= widest {
		return picture.Invalid("width of a slice")
	}
	if err := s.readTables(r, &states); err != nil {
		return err
	}
	s.fields = r.Number(&states, false)
	s.aspect.Num, s.aspect.Den = int(r.Number(&states, false)), int(r.Number(&states, false))
	s.hasAspect = true
	if s.major() > 3 {
		s.resetsStates = r.Bit(&states[0])
		s.isRaw = r.Number(&states, false) == modeRaw
		if !s.isRaw && s.colors != colorYUV {
			s.blue, s.red = r.Number(&states, false), r.Number(&states, false)
			if s.blue < 0 || s.red < 0 || int(s.blue)+int(s.red) > mostFactor {
				return picture.Invalid("factors of the color model")
			}
		}
		if s.version >= minor(4, 4) {
			s.mapping = int(r.Number(&states, false))
			if s.mapping < 0 || s.mapping > mostMappings || s.mapping != 0 && !s.isFloat {
				s.mapping = 0
				return picture.Unsupported("this list of values")
			}
		}
	}
	if s.depth == 32 && s.mapping == 0 {
		return picture.Invalid("list of values")
	}
	return nil
}

// decode decodes the slice. The function sets a field if the slice is damaged.
//
// Parameters:
//   - f: gets the samples.
func (s *slice) decode(f *avutil.Frame) {
	s.red, s.blue, s.mapping = 1, 1, 0
	s.hasAspect, s.fields = false, 0
	isRice := s.header.coder == coderRice
	if s.major() > 2 {
		s.setTransitions()
		if s.readHeader(f) != nil {
			s.x, s.y, s.width, s.height = 0, 0, 0, 0
			s.isDamaged = true
			return
		}
	}
	for i := range s.contextPlanes() {
		s.planes[i].allocate(isRice)
	}
	s.setTransitions()
	if f.Key || s.resetsStates {
		for i := range s.contextPlanes() {
			p := &s.planes[i]
			p.reset(isRice, s.tables[p.table].initial)
		}
	} else if s.isDamaged {
		return
	}
	if s.mapping != 0 && s.readMaps() != nil {
		s.isDamaged = true
		return
	}
	end := uint8(rangecoder.Middle + 1) // The state for the last decision.
	if s.isRice = isRice && !s.isRaw; s.isRice {
		if s.version >= minor(3, 2) {
			s.coder.Bit(&end)
		}
		start := 0
		if s.major() > 2 || s.x == 0 && s.y == 0 {
			start = s.coder.Position() - 1
		}
		data := s.coder.Data()
		s.bits = bitio.NewReader(data[min(start, len(data)):])
	}
	s.decodePlanes(f)
	if !s.isRice && s.major() > 2 {
		s.coder.Bit(&end)
		if s.coder.Position()+s.trailerSize()-1 != len(s.coder.Data()) {
			s.isDamaged = true
		}
	}
}

// setTransitions gives the arithmetic coder the transitions from the stream.
func (s *slice) setTransitions() {
	if s.header.coder == coderCustom {
		s.coder.SetTransitions(&s.transitions)
	}
}

// isAtEnd tells if there is no more data.
func (s *slice) isAtEnd() bool {
	if s.isRice {
		return s.bits.Left() < 1
	}
	return s.coder.IsAtEnd()
}

// setFrame gives a frame the properties from the header of the slice.
//
// Parameters:
//   - f: the frame.
//   - stream: the shape of a pixel in the properties of the stream.
func (s *slice) setFrame(f *avutil.Frame, stream avutil.Rational) {
	if !s.hasAspect {
		return
	}
	switch s.fields {
	case 1, 2:
		f.Interlaced, f.TopFieldFirst = true, s.fields == 1
	case 3:
		f.Interlaced = false
	}
	if f.SampleAspect = stream; s.aspect.Num != 0 && avutil.CheckAspect(f.Width, f.Height, s.aspect) == nil {
		f.SampleAspect = s.aspect
	}
}

// decodePlanes decodes the samples. If there is not sufficient data, the last rows stay empty.
//
// Parameters:
//   - f: gets the samples.
func (s *slice) decodePlanes(f *avutil.Frame) {
	switch {
	case s.colors == colorBayer:
		s.decodeBayer(f)
	case s.colors == colorRGB && s.depth >= 16:
		decodeRGB[int32](s, f)
	case s.colors == colorRGB:
		decodeRGB[int16](s, f)
	case !s.hasChroma && s.hasAlpha:
		s.decodePlane(f, plane{width: s.width, height: s.height, x: 2 * s.x, y: s.y, step: 2})
		s.decodePlane(f, plane{width: s.width, height: s.height, x: 2*s.x + 1, y: s.y, step: 2, contexts: 1, mapping: 1})
	default:
		s.decodePlane(f, plane{width: s.width, height: s.height, x: s.x, y: s.y, step: 1})
		if s.hasChroma {
			chroma := plane{
				width: -(-s.width >> s.shiftX), height: -(-s.height >> s.shiftY), x: s.x >> s.shiftX, y: s.y >> s.shiftY, step: 1, contexts: 1,
			}
			for i := 1; i <= 2; i++ {
				chroma.index, chroma.mapping = i, i
				s.decodePlane(f, chroma)
			}
		}
		if s.hasAlpha {
			s.decodePlane(f, plane{index: 3, width: s.width, height: s.height, x: s.x, y: s.y, step: 1, contexts: 2, mapping: 3})
		}
	}
}

// plane is the part of a plane that a slice has.
type plane struct {
	index         int // The number of the plane in the frame.
	width, height int
	x, y          int // The position of the first value.
	step          int // The distance between two values.
	contexts      int // The number of the contexts.
	mapping       int // The number of the list of values.
}

// decodePlane decodes the samples of a plane.
//
// Parameters:
//   - f: gets the samples.
//   - p: the plane.
func (s *slice) decodePlane(f *avutil.Frame, p plane) {
	depth, isWide := s.sampleDepth(), s.depth > 8
	if s.mapping != 0 && isWide {
		depth = bits.Len(uint(len(s.maps[p.mapping]) - 1))
	}
	// If there is no pixel format with the number of bits, the pictures have the next larger one.
	shift := max(f.PixelFormat.Descriptor().Component[0].Depth-depth, 0)
	s.runIndex = 0
	r := newLineReader[int16](s, p.contexts, p.width, depth)
	for y := range p.height {
		if !r.read() {
			return
		}
		dst := picture.Row(f, p.index, p.y+y)
		row := r.row(p.width)
		switch {
		case !isWide:
			dst = dst[p.x:]
			for x, v := range row {
				dst[x*p.step] = byte(v)
			}
		case s.mapping != 0:
			values := avutil.View[uint16](dst)[p.x:]
			for x, v := range row {
				values[x*p.step] = uint16(s.mapped(p.mapping, int32(v)))
			}
		default:
			values := avutil.View[uint16](dst)[p.x:]
			for x, v := range row {
				values[x*p.step] = uint16(v)<<shift | uint16(v)>>(depth-shift)
			}
		}
	}
}

// mapped returns the value of a sample from the list in the slice. The value is zero if the sample is not in the list.
//
// Parameters:
//   - plane: the number of the list.
//   - v: the sample.
func (s *slice) mapped(plane int, v int32) uint32 {
	list := s.maps[plane]
	if i := int(v) & (1<<bits.Len(uint(len(list)-1)) - 1); i < len(list) {
		return list[i]
	}
	return 0
}
