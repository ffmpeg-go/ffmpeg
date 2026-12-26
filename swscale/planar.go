// conversions between planar formats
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

// Ported to Go from libswscale/swscale_unscaled.c in FFmpeg 9.1.

package swscale

import "github.com/avsuite-go/ffmpeg/avutil"

// planeConversion tells how to make one plane of the output.
type planeConversion int

const (
	planeCopy   planeConversion = iota // The samples do not change, but the order of the bytes can change.
	planeFill                          // The source has no such plane.
	planeDeepen                        // The output has more bits, or the same number of bits in a different position.
	planeReduce                        // The output has a smaller number of bits.
)

// planeMove is the conversion of one plane.
type planeMove struct {
	kind           planeConversion
	plane          int
	perPixel       int    // The number of samples for each position in the plane.
	value          uint16 // The value for planeFill.
	from, to       layout
	depth          int  // The number of bits in the output.
	shift          int  // The difference between the numbers of bits.
	repeat         bool // A sample with more bits gets a copy of its high bits. If not, it gets zeros.
	shiftX, shiftY int
}

// planarStep converts between formats that have the same planes and subsampling.
type planarStep struct {
	moves  []planeMove
	dither bool
	align  int
}

// planarFor makes a [planarStep] if the formats permit it. If not, it returns nil.
//
// Parameters:
//   - src, dst: the formats.
//   - full: true if the luma of the source uses the full range.
//   - dither: the method for an output with a smaller number of bits.
func planarFor(src, dst format, full bool, dither Dither) step {
	plainGray := func(f format) bool { return f.isGray() && !f.has(avutil.PixelAlpha) }
	usesAlpha := src.PixelFormat == avutil.PixelFormatYUVA420P && dst.PixelFormat == avutil.PixelFormatYUV420P ||
		src.PixelFormat == avutil.PixelFormatYUV420P && dst.PixelFormat == avutil.PixelFormatYUVA420P
	sameType := src.isFloat() == dst.isFloat() && (!src.isFloat() || src.depth() == dst.depth())
	samePlanes := src.isPlanarYUV() && dst.isPlanarYUV() && src.ChromaShiftX == dst.ChromaShiftX &&
		src.ChromaShiftY == dst.ChromaShiftY && src.isSemiPlanar() == dst.isSemiPlanar() && src.swapsChroma() == dst.swapsChroma()
	if !usesAlpha && !(sameType && (samePlanes || src.isPlanarYUV() && plainGray(dst) ||
		plainGray(src) && dst.isPlanarYUV() || plainGray(src) && plainGray(dst))) {
		return nil
	}
	s := &planarStep{dither: dither != DitherNone, align: 1 << dst.ChromaShiftY}
	if s.dither {
		s.align *= 8
	}
	for plane := range dst.Planes() {
		s.moves = append(s.moves, newPlaneMove(src, dst, plane, full))
	}
	return s
}

// newPlaneMove selects the conversion of a plane.
//
// Parameters:
//   - src, dst: the formats.
//   - plane: the index of the plane.
//   - full: true if the luma of the source uses the full range.
func newPlaneMove(src, dst format, plane int, full bool) planeMove {
	m := planeMove{plane: plane, perPixel: 1, to: dst.layoutOf(plane), depth: dst.Component[plane].Depth}
	m.shiftX, m.shiftY = dst.planeShifts(plane)
	if plane == 1 && dst.isSemiPlanar() {
		m.perPixel = 2
	}
	m.to.offset, m.to.step = 0, m.to.bytes // The two components of a chroma plane get the same conversion.
	isAlpha := plane == 3
	if plane >= src.Planes() || plane == 1 && src.Components < 3 || isAlpha && src.Components <= 3 {
		m.kind = planeFill
		m.value = 1 << (m.depth - 1)
		if isAlpha {
			m.value = 1<<m.depth - 1
		}
		m.to.shift = 0 // FFmpeg does not move the value to its position.
		return m
	}
	m.from = src.layoutOf(plane)
	m.from.offset, m.from.step = 0, m.from.bytes
	depth := src.Component[plane].Depth
	m.shift = m.depth - depth
	switch {
	case m.shift < 0:
		m.kind = planeReduce
		m.shift = -m.shift
	case m.shift > 0 || m.from.shift != m.to.shift:
		m.kind = planeDeepen
	}
	m.repeat = isAlpha || plane == 0 && full
	return m
}

func (s *planarStep) start(*picture) {}
func (s *planarStep) alignment() int { return s.align }
func (s *planarStep) serial() bool   { return false }

func (s *planarStep) run(_ int, dst, src *picture, y, height int) {
	buffer := make([]uint16, 2*dst.width+2)
	for i := range s.moves {
		m := &s.moves[i]
		width := ceilShift(dst.width, m.shiftX) * m.perPixel
		values := buffer[:width]
		for x := range values {
			values[x] = m.value
		}
		for line := y >> m.shiftY; line < ceilShift(y+height, m.shiftY); line++ {
			out := dst.row(m.plane, line)
			if m.kind == planeFill && m.to.bytes == 1 {
				out = out[:width]
				for x := range out {
					out[x] = byte(m.value)
				}
				continue
			}
			if m.kind == planeCopy {
				copyWords(out, src.row(m.plane, line), m.to.step, m.from.step, m.to.bytes, width, m.from.big != m.to.big)
				continue
			}
			if m.kind != planeFill {
				load(values, src.row(m.plane, line), m.from)
			}
			switch {
			case m.kind == planeDeepen && m.repeat:
				changeDepth(values, m.shift, m.depth-2*m.shift)
			case m.kind == planeDeepen:
				changeDepth(values, m.shift, noBits)
			case m.kind == planeReduce:
				m.reduce(values, line, s.dither)
			}
			merge(out, values, m.to, false)
		}
	}
}

// reduce removes bits.
//
// Parameters:
//   - values: the values.
//   - y: the index of the row.
//   - dither: true to add a pattern. If it is false, the function rounds the values.
func (m *planeMove) reduce(values []uint16, y int, dither bool) {
	pattern := [8]uint8{}
	for i := range pattern {
		pattern[i] = 1 << (m.shift - 1)
	}
	if dither {
		pattern = *reductionPatterns[m.shift-1].row(y)
	}
	if dither && m.repeat {
		// Decrease the large values first, so that the full range of the source becomes the full range of the output.
		for i, v := range values {
			v := uint32(v)
			values[i] = uint16((v - v>>m.depth + uint32(pattern[i&7])) >> m.shift)
		}
		return
	}
	for i, v := range values {
		v := (uint32(v) + uint32(pattern[i&7])) >> m.shift
		values[i] = uint16(v - v>>m.depth)
	}
}
