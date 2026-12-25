// Elements of Matroska files for the output
// Copyright (c) 2007 David Conrad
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

// Ported to Go from libavformat/matroskaenc.c in FFmpeg 9.1.

package matroska

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"
)

// elements is a buffer with EBML elements. Each method adds one element at its end.
type elements []byte

// checksumSize is the size of the element with the checksum.
const checksumSize = 6

// numberSize returns the number of bytes for a number with a variable size.
//
// Parameters:
//   - number: the number.
func numberSize(number uint64) int { return max((bits.Len64(number)+6)/7, 1) }

// lengthSize returns the number of bytes for the size of an element. The number that has only ones is not possible,
// because it means that the size is not known.
//
// Parameters:
//   - length: the size of the contents.
func lengthSize(length int) int { return numberSize(uint64(length) + 1) }

// id adds the number of an element.
//
// Parameters:
//   - id: the number. It contains the mark for its size.
func (e *elements) id(id uint32) {
	var number [4]byte
	binary.BigEndian.PutUint32(number[:], id)
	*e = append(*e, number[bits.LeadingZeros32(id)/8:]...)
}

// number adds a number with a variable size.
//
// Parameters:
//   - number: the number.
//   - size: the number of bytes.
func (e *elements) number(number uint64, size int) {
	number |= 1 << (7 * size)
	for i := size - 1; i >= 0; i-- {
		*e = append(*e, byte(number>>(8*i)))
	}
}

// start adds the number and the size of an element.
//
// Parameters:
//   - id: the number of the element.
//   - length: the size of the contents.
func (e *elements) start(id uint32, length int) {
	e.id(id)
	e.number(uint64(length), lengthSize(length))
}

// binary adds an element with bytes.
//
// Parameters:
//   - id: the number of the element.
//   - data: the bytes.
func (e *elements) binary(id uint32, data []byte) {
	e.start(id, len(data))
	*e = append(*e, data...)
}

// text adds an element with a text.
//
// Parameters:
//   - id: the number of the element.
//   - text: the text.
func (e *elements) text(id uint32, text string) {
	e.start(id, len(text))
	*e = append(*e, text...)
}

// uint adds an element with an unsigned number.
//
// Parameters:
//   - id: the number of the element.
//   - value: the value.
func (e *elements) uint(id uint32, value uint64) {
	e.integer(id, value, max((bits.Len64(value)+7)/8, 1))
}

// int adds an element with a signed number.
//
// Parameters:
//   - id: the number of the element.
//   - value: the value.
func (e *elements) int(id uint32, value int64) {
	magnitude := uint64(value ^ value>>63)
	e.integer(id, uint64(value), bits.Len64(magnitude)/8+1) // One more bit is necessary for the sign.
}

// integer adds an element with a number that has a given number of bytes.
//
// Parameters:
//   - id: the number of the element.
//   - value: the value.
//   - size: the number of bytes.
func (e *elements) integer(id uint32, value uint64, size int) {
	e.start(id, size)
	var data [8]byte
	binary.BigEndian.PutUint64(data[:], value)
	*e = append(*e, data[8-size:]...)
}

// uid adds an element with an identifier. The size does not depend on the value.
//
// Parameters:
//   - id: the number of the element.
//   - uid: the identifier.
func (e *elements) uid(id uint32, uid uint64) { e.integer(id, uid, 8) }

// float adds an element with a floating-point number.
//
// Parameters:
//   - id: the number of the element.
//   - value: the value.
func (e *elements) float(id uint32, value float64) { e.integer(id, math.Float64bits(value), 8) }

// flag adds an element with the value 1 if a condition is true.
//
// Parameters:
//   - id: the number of the element.
//   - condition: the condition.
func (e *elements) flag(id uint32, condition bool) {
	if condition {
		e.uint(id, 1)
	}
}

// void adds an empty element, which reserves space.
//
// Parameters:
//   - size: the size of the element with its number and its length, at least 2.
func (e *elements) void(size int) {
	e.id(idVoid)
	if size -= 2; size < 8 {
		e.number(uint64(size), 1)
	} else {
		size -= 7
		e.number(uint64(size), 8)
	}
	*e = append(*e, make([]byte, size)...)
}

// master adds an element that contains elements.
//
// Parameters:
//   - id: the number of the element.
//   - contents: the function adds the contents.
func (e *elements) master(id uint32, contents func()) {
	e.id(id)
	start := len(*e)
	contents()
	// Move the contents to make space for the size. The contents are small.
	var size elements
	length := len(*e) - start
	size.number(uint64(length), lengthSize(length))
	*e = slices.Insert(*e, start, size...)
}

// optional is [elements.master], but it adds nothing if there are no contents.
//
// Parameters:
//   - id: the number of the element.
//   - contents: the function adds the contents.
func (e *elements) optional(id uint32, contents func()) {
	start := len(*e)
	empty := false
	e.master(id, func() {
		before := len(*e)
		contents()
		empty = len(*e) == before
	})
	if empty {
		*e = (*e)[:start]
	}
}

// fixedMaster is [elements.master] with 8 bytes for the size. Thus the positions of the contents do not change.
//
// Parameters:
//   - id: the number of the element.
//   - contents: the function adds the contents.
func (e *elements) fixedMaster(id uint32, contents func()) {
	e.id(id)
	start := len(*e)
	*e = append(*e, make([]byte, 8)...)
	contents()
	size := (*e)[start:start]
	size.number(uint64(len(*e)-start-8), 8)
}

// replace writes elements at a position that the buffer already has. The size of the buffer does not change.
//
// Parameters:
//   - position: the position.
//   - contents: the function adds the elements to the given buffer.
func (e *elements) replace(position int, contents func(e *elements)) {
	var part elements
	contents(&part)
	copy((*e)[position:], part)
}
