// Samples of FFV1 pictures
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

// Ported to Go from libavcodec/ffv1.h, libavcodec/ffv1_template.c and libavcodec/ffv1dec_template.c in FFmpeg 9.1.

package ffv1

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/rangecoder"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// contextTable has the values that give the context of a sample. The first index is the number of the difference between two
// neighbors. The second index is the lowest 8 bits of the difference.
type contextTable struct {
	values [5][256]int16
	// count is the number of contexts. The contexts for opposite differences are the same.
	count   int
	initial []rangecoder.States // The states at the start of a slice, or nil for the default.
}

// isWide tells if the context also uses the samples two columns to the left and two rows above.
func (t *contextTable) isWide() bool { return t.values[3][127] != 0 || t.values[4][127] != 0 }

// riceState is the state of a context for Golomb-Rice codes.
type riceState struct {
	errors int32 // The sum of the absolute differences.
	drift  int32
	bias   int32
	count  int32
}

// newRiceState returns the state at the start of a slice.
func newRiceState() riceState { return riceState{errors: 4, count: 1} }

// read reads the difference between a sample and its prediction.
//
// Parameters:
//   - r: the bitstream.
//   - depth: the number of bits of a sample.
func (s *riceState) read(r *bitio.Reader, depth int) int32 {
	const limit = 12 // A number with at least as many zeros at the start has all bits of the sample after them.
	k := 0
	for i := s.count; i < s.errors; i += i {
		k++
	}
	k = min(k, depth)

	var code uint32
	if window := uint32(r.Peek(32)); window>>(32-limit) != 0 {
		zeros := bits.LeadingZeros32(window)
		r.Skip(zeros + 1)
		code = uint32(zeros)<<k + r.Bits(k)
	} else {
		r.Skip(limit)
		code = r.Bits(depth) + limit - 1
	}
	v := bitio.Unzigzag(code) ^ (2*s.drift+s.count)>>31
	unused := 32 - depth
	result := (v + s.bias) << unused >> unused
	s.update(v)
	return result
}

// update changes the state after a difference.
//
// Parameters:
//   - v: the difference without the bias.
func (s *riceState) update(v int32) {
	const most = 128
	s.errors += max(v, -v)
	s.drift += v
	if s.count == most {
		s.count >>= 1
		s.drift >>= 1
		s.errors = int32(uint32(s.errors) >> 1)
	}
	s.count++
	if s.drift <= -s.count {
		s.bias = max(s.bias-1, -128)
		s.drift = max(s.drift+s.count, -s.count+1)
	} else if s.drift > 0 {
		s.bias = min(s.bias+1, 127)
		s.drift = min(s.drift-s.count, 0)
	}
	s.drift = int32(int16(s.drift))
}

// planeState has the contexts of a plane. The chroma planes share the contexts.
type planeState struct {
	table  int // The number of the context table.
	count  int
	ranges []rangecoder.States
	rice   []riceState
}

// setTable changes the context table. The contexts keep their states if the new table does not have more contexts.
//
// Parameters:
//   - table: the number of the table.
//   - count: the number of contexts.
func (p *planeState) setTable(table, count int) {
	if p.count < count {
		p.ranges, p.rice = nil, nil
	}
	p.table, p.count = table, count
}

// allocate makes the states if they do not exist.
//
// Parameters:
//   - isRice: true for Golomb-Rice codes.
func (p *planeState) allocate(isRice bool) {
	if !isRice {
		if p.ranges == nil {
			p.ranges = make([]rangecoder.States, p.count)
		}
	} else if p.rice == nil {
		p.rice = make([]riceState, p.count)
		for i := range p.rice {
			p.rice[i] = newRiceState()
		}
	}
}

// reset gives all contexts the state at the start of a slice.
//
// Parameters:
//   - isRice: true for Golomb-Rice codes.
//   - initial: the states for the arithmetic coder, or nil for the default.
func (p *planeState) reset(isRice bool, initial []rangecoder.States) {
	switch {
	case isRice:
		for i := range p.rice[:p.count] {
			p.rice[i] = newRiceState()
		}
	case initial != nil:
		copy(p.ranges[:p.count], initial)
	default:
		for i := range p.ranges[:p.count] {
			p.ranges[i].Reset()
		}
	}
}

// sample is the type of the samples in the memory of a slice. The samples of most pictures wrap at 16 bits.
type sample interface{ int16 | int32 }

// These are the numbers of samples in a row before the first column, and in addition to the width.
const (
	margin = 3
	extra  = 6
)

// lines has the last two rows of a plane.
type lines[T sample] struct{ current, previous []T }

// newLines makes empty rows.
//
// Parameters:
//   - width: the number of columns.
func newLines[T sample](width int) lines[T] {
	memory := make([]T, 2*(width+extra))
	return lines[T]{memory[width+extra:], memory[:width+extra]}
}

// next goes to the next row.
//
// Parameters:
//   - width: the number of columns.
func (l *lines[T]) next(width int) {
	l.current, l.previous = l.previous, l.current
	l.current[margin-1] = l.previous[margin]
	l.previous[margin+width] = l.previous[margin+width-1]
}

// row returns the samples of the current row.
//
// Parameters:
//   - width: the number of columns.
func (l *lines[T]) row(width int) []T { return l.current[margin:][:width] }

// predict returns the median of the left sample, the sample above and the gradient of the three neighbors.
//
// Parameters:
//   - left, top, corner: the neighbors.
func predict(left, top, corner int32) int32 {
	gradient := left + top - corner
	return max(min(left, top), min(max(left, top), gradient))
}

// runBits has the number of bits for the length of a run.
var runBits = [41]uint8{
	0, 0, 0, 0, 1, 1, 1, 1, 2, 2, 2, 2, 3, 3, 3, 3, 4, 4, 5, 5, 6, 6, 7, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20, 21, 22, 23, 24,
}

// lineReader reads the rows of a plane.
type lineReader[T sample] struct {
	*slice
	lines[T]
	table *contextTable
	state *planeState
	width int
	depth int // The number of bits of a sample.
}

// newLineReader returns a reader for a plane.
//
// Parameters:
//   - s: the slice.
//   - plane: the number of the contexts of the plane.
//   - width: the number of columns.
//   - depth: the number of bits of a sample.
func newLineReader[T sample](s *slice, plane, width, depth int) *lineReader[T] {
	state := &s.planes[plane]
	return &lineReader[T]{slice: s, lines: newLines[T](width), state: state, table: &s.tables[state.table], width: width, depth: depth}
}

// read reads the next row. The result is false if there is no more data.
func (l *lineReader[T]) read() bool {
	l.next(l.width)
	switch {
	case l.depth == 0:
		clear(l.row(l.width))
		return true
	case l.isAtEnd():
		return false
	case l.isRaw:
		l.readRaw()
		return true
	case l.isRice:
		return l.readRice()
	}
	return l.readRange()
}

// readRaw reads a row that has the bits of the samples.
func (l *lineReader[T]) readRaw() {
	row := l.row(l.width)
	for x := range row {
		v := int32(0)
		for range l.depth {
			state := uint8(rangecoder.Middle)
			v <<= 1
			if l.coder.Bit(&state) {
				v++
			}
		}
		row[x] = T(v)
	}
}

// neighbors has the samples around a sample.
type neighbors struct{ left, top, corner int32 }

// neighbors returns the neighbors of a sample.
//
// Parameters:
//   - x: the column.
func (l *lineReader[T]) neighbors(x int) neighbors {
	return neighbors{int32(l.current[x+margin-1]), int32(l.previous[x+margin]), int32(l.previous[x+margin-1])}
}

// context returns the context of a sample and its neighbors. The context is negative if the difference has the opposite sign.
//
// Parameters:
//   - x: the column.
//   - isWide: refer to [contextTable.isWide].
func (l *lineReader[T]) context(x int, isWide bool) (int32, neighbors) {
	above, current := l.previous[x+margin-1:][:3], l.current[x+margin-2:][:3]
	n := neighbors{left: int32(current[1]), top: int32(above[1]), corner: int32(above[0])}
	v := &l.table.values
	c := v[0][uint8(n.left-n.corner)] + v[1][uint8(n.corner-n.top)] + v[2][uint8(n.top-int32(above[2]))]
	if isWide { // The current row still has the sample two rows above.
		c += v[3][uint8(int32(current[0])-n.left)] + v[4][uint8(int32(current[2])-n.top)]
	}
	return int32(c), n
}

// endInterval is the number of columns after which the reader examines the end of the data.
const endInterval = 1024

// readRange reads a row with the arithmetic coder.
func (l *lineReader[T]) readRange() bool {
	mask := int32(1)<<l.depth - 1
	isWide := l.table.isWide()
	for x := range l.width {
		if x%endInterval == 0 && l.isAtEnd() {
			return false
		}
		c, n := l.context(x, isWide)
		sign := c >> 31
		difference := l.coder.Number(&l.state.ranges[(c^sign)-sign], true)
		l.current[x+margin] = T((predict(n.left, n.top, n.corner) + (difference ^ sign) - sign) & mask)
	}
	return true
}

// readRice reads a row with Golomb-Rice codes. Such a row can have runs of samples that are the same as the prediction.
func (l *lineReader[T]) readRice() bool {
	mask := int32(1)<<l.depth - 1
	isWide := l.table.isWide()
	const (
		noRun = iota
		run
		lastRun // A different sample is after this run.
	)
	mode, count := noRun, 0
	for x := 0; x < l.width; x++ {
		if x%endInterval == 0 && l.isAtEnd() {
			return false
		}
		c, n := l.context(x, isWide)
		sign := c >> 31
		c = (c ^ sign) - sign
		if c == 0 && mode == noRun {
			mode = run
		}
		difference := int32(0)
		if mode == noRun {
			difference = l.state.rice[c].read(&l.bits, l.depth)
		} else {
			if count == 0 && mode == run {
				size := int(runBits[l.runIndex])
				if l.bits.Flag() {
					count = 1 << size
					if x+count <= l.width {
						l.runIndex++
					}
				} else {
					count = int(l.bits.Bits(size))
					l.runIndex = max(l.runIndex-1, 0)
					mode = lastRun
				}
			}
			if length := min(count, l.width-x) - 1; length > 0 && n.left == n.corner {
				// The prediction of each sample in the run is the sample above it.
				copy(l.current[x+margin:][:length], l.previous[x+margin:])
				x += length
				count -= length
				n = l.neighbors(x)
			}
			for ; count > 1 && l.width-x > 1; count-- {
				l.current[x+margin] = T(predict(n.left, n.top, n.corner))
				x++
				n = l.neighbors(x)
			}
			if count--; count < 0 {
				mode, count = noRun, 0
				// The difference is not zero, because then the run is longer.
				if difference = l.state.rice[c].read(&l.bits, l.depth); difference >= 0 {
					difference++
				}
			}
		}
		l.current[x+margin] = T((predict(n.left, n.top, n.corner) + (difference ^ sign) - sign) & mask)
	}
	return true
}
