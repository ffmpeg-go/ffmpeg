// Tag trees and the bits of the packet headers of JPEG 2000
// Copyright (c) 2007 Kamil Nowosad
// Copyright (c) 2013 Nicolas Bertrand <nicoinattendu@gmail.com>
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

// Ported to Go from libavcodec/jpeg2000.c and libavcodec/jpeg2000dec.c in FFmpeg 9.1.

package jpeg2000

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// A node is a value in a tag tree. A value is not smaller than that of its parent.
type node struct {
	value  uint8
	known  bool  // True if the value is final.
	parent int32 // The index of the parent, or -1.
}

// A tagTree codes a table of numbers. Each level of the tree has the minimum of up to four numbers of the level below it.
type tagTree []node

// newTagTree makes a tree in which all values are zero.
//
// Parameters:
//   - width, height: the size of the table.
func newTagTree(width, height int) tagTree {
	size := 1
	for w, h := width, height; w > 1 || h > 1; w, h = (w+1)/2, (h+1)/2 {
		size += w * h
	}
	t := make(tagTree, size)
	start := 0
	for w, h := width, height; w > 1 || h > 1; {
		next, parentWidth := start+w*h, (w+1)/2
		for i := range w * h {
			t[start+i].parent = int32(next + i/w/2*parentWidth + i%w/2)
		}
		start, w, h = next, parentWidth, (h+1)/2
	}
	t[start].parent = -1
	return t
}

// headerBits reads the bits of a packet header. After a byte with the value 0xFF, the next byte has only seven bits.
type headerBits struct {
	*bitio.Bytes
	left uint // The number of bits that remain in the next byte.
}

// bit reads one bit. The bits after the end of the data are zero.
func (h *headerBits) bit() int {
	if h.left == 0 {
		h.left = 8
		if h.Byte() == 0xFF {
			h.left = 7
		}
	}
	h.left--
	return int(h.PeekByte()>>h.left) & 1
}

// bits reads a number.
//
// Parameters:
//   - count: the number of bits.
func (h *headerBits) bits(count int) int {
	v := 0
	for range count {
		v = v<<1 | h.bit()
	}
	return v
}

// end goes to the first byte after the header.
func (h *headerBits) end() {
	if h.Byte() == 0xFF {
		h.Skip(1)
	}
	h.left = 8
}

// tagValue reads a value in a tag tree.
//
// Parameters:
//   - t: the tree.
//   - leaf: the index of the value.
//   - limit: the function stops when it knows that the value is not less than this number.
//
// The result is the value, or limit if the value is not less.
func (h *headerBits) tagValue(t tagTree, leaf, limit int) int {
	var path [32]int32
	depth, at := 0, int32(leaf)
	for at >= 0 && !t[at].known {
		path[depth] = at
		depth++
		at = t[at].parent
	}
	value := 0
	if at >= 0 {
		value = int(t[at].value)
	} else {
		value = int(t[path[depth-1]].value)
	}
	for value < limit && depth > 0 {
		depth--
		n := &t[path[depth]]
		value = max(value, int(n.value))
		for value < limit {
			if h.bit() != 0 {
				n.known = true
				break
			}
			value++
		}
		n.value = uint8(value)
	}
	return value
}

// passes reads the number of new coding passes of a code block.
func (h *headerBits) passes() int {
	if h.bit() == 0 {
		return 1
	}
	if h.bit() == 0 {
		return 2
	}
	if v := h.bits(2); v != 3 {
		return 3 + v
	}
	if v := h.bits(5); v != 31 {
		return 6 + v
	}
	return 37 + h.bits(7)
}

// ones reads a number that is coded as a sequence of ones with a zero at the end.
func (h *headerBits) ones() int {
	count := 0
	for h.bit() != 0 {
		count++
	}
	return count
}
