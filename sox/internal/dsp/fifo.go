// Addressable FIFO buffer
// Copyright (c) 2007 robs@users.sourceforge.net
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

// Ported to Go from src/fifo.h in sox_ng 14.9.0.1.

package dsp

// FIFO is a queue of values that the user can read and write in blocks. The zero value is an empty queue.
type FIFO[T any] struct {
	data  []T
	begin int
}

// Queue returns the queue itself. It gives access to the queue in a type that contains one.
func (f *FIFO[T]) Queue() *FIFO[T] { return f }

// Len returns the number of values.
func (f *FIFO[T]) Len() int { return len(f.data) - f.begin }

// Peek returns all values. They stay in the queue. The slice is valid until the subsequent call of Extend.
func (f *FIFO[T]) Peek() []T { return f.data[f.begin:] }

// Extend adds values and returns the space for them. The space can contain old data.
//
// Parameters:
//   - n: the number of values.
func (f *FIFO[T]) Extend(n int) []T {
	if len(f.data)+n > cap(f.data) && f.begin >= len(f.data)/2 { // Most of the space is free.
		f.data = f.data[:copy(f.data, f.data[f.begin:])]
		f.begin = 0
	}
	length := len(f.data)
	if length+n > cap(f.data) {
		data := make([]T, length-f.begin, 2*(length+n))
		copy(data, f.data[f.begin:])
		f.data, f.begin = data, 0
		length = len(data)
	}
	f.data = f.data[:length+n]
	return f.data[length:]
}

// Zeros adds zeros.
//
// Parameters:
//   - n: the number of zeros.
func (f *FIFO[T]) Zeros(n int) { clear(f.Extend(n)) }

// Next removes the first values and returns them. The slice is valid until the subsequent call of Extend.
//
// Parameters:
//   - n: the number of values. It must not be more than Len.
func (f *FIFO[T]) Next(n int) []T {
	values := f.data[f.begin:][:n]
	if f.begin += n; f.begin == len(f.data) {
		f.data, f.begin = f.data[:0], 0
	}
	return values
}

// Trim removes the last values.
//
// Parameters:
//   - n: the number of values to remove.
func (f *FIFO[T]) Trim(n int) { f.data = f.data[:len(f.data)-n] }
