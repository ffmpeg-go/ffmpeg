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

package celp

import "github.com/avsuite-go/ffmpeg/internal/bitio"

// Field is a part of a frame of a speech codec. The bits of a value can be in more than one field, because the bits that are
// important for the sound are usually together.
//
// The numbers are the index of the value, the number of values in sequence that have such a field, the number of bits of each
// field, and the position of the bits in the value.
type Field [4]int

// ReadFields reads the values of a frame.
//
// Parameters:
//   - r: the bits.
//   - layout: the fields in the order of the bits.
//   - values: the values. The function replaces all of them. A value without a field becomes zero.
func ReadFields(r *bitio.Reader, layout []Field, values []int32) {
	clear(values)
	for _, f := range layout {
		at, count, bits, shift := f[0], f[1], f[2], f[3]
		for i := range count {
			values[at+i] |= int32(r.Bits(bits) << shift)
		}
	}
}

// PacketRate returns the rate of a packet of a codec with a variable rate, such as QCELP and EVRC. The first byte of a packet can
// contain the rate. A packet without this byte is one byte smaller.
//
// Parameters:
//   - data: the packet.
//   - sizes: the size of a packet for each rate, including the first byte.
//
// It returns the data without the first byte. The rate is -1 if the packet is not valid.
func PacketRate(data []byte, sizes []int) (rate int, frame []byte) {
	for i, size := range sizes {
		if len(data) == size {
			if claimed := int(data[0]); claimed <= i {
				return claimed, data[1:]
			}
			return -1, nil
		}
	}
	for i, size := range sizes {
		if len(data) == size-1 {
			return i, data
		}
	}
	return -1, nil
}

// ExpandBandwidth makes the peaks of a synthesis filter lower and wider.
//
// Parameters:
//   - dst: the result. It can be the same memory as src.
//   - src: the coefficients.
//   - factor: the factor of the first coefficient. Each coefficient has this factor one time more than the one before it.
func ExpandBandwidth(dst, src []float32, factor float64) {
	power := factor
	for i, v := range src {
		dst[i] = float32(float64(v) * power)
		power *= factor
	}
}
