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

package bitio

import "math/bits"

// unary finds the end of a unary code. It returns the number of zeros and the number of bits that the code uses.
//
// Parameters:
//   - most: the maximum number of zeros. A code with so many zeros has no one at its end.
//   - zeros: returns the number of zeros at a distance from the start of the code. A result of 57 or more is a part of the zeros.
func unary(most int, zeros func(distance int) int) (count, used int) {
	for count < most {
		n := zeros(count)
		if n < 57 {
			if count += n; count < most {
				return count, count + 1
			}
			break
		}
		count += 57
	}
	return max(most, 0), max(most, 0)
}

// Unary reads a unary code: a number of zeros and a one.
//
// Parameters:
//   - most: the maximum number of zeros. A code with so many zeros has no one at its end.
func (r *Reader) Unary(most int) int {
	if n := bits.LeadingZeros64(r.window()); n < min(most, 57) {
		r.pos += n + 1
		return n
	}
	start := *r
	count, used := unary(most, func(distance int) int {
		r.pos = start.pos + distance
		return bits.LeadingZeros64(r.window())
	})
	r.pos = start.pos + used
	return count
}

// Unary reads a unary code: a number of zeros and a one.
//
// Parameters:
//   - most: the maximum number of zeros. A code with so many zeros has no one at its end.
func (r *LittleReader) Unary(most int) int {
	if n := bits.TrailingZeros64(r.window()); n < min(most, 57) {
		r.pos += n + 1
		return n
	}
	start := *r
	count, used := unary(most, func(distance int) int {
		r.pos = start.pos + distance
		return bits.TrailingZeros64(r.window())
	})
	r.pos = start.pos + used
	return count
}
