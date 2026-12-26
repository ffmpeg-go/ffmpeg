// dav1d, entropy decoder
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/msac.c and src/msac.h in dav1d 1.6.0.

package dav1d

import "math/bits"

// symbolReader decodes the symbols of a tile.
type symbolReader struct {
	data     []byte // The bytes that are not in the window.
	window   uint64 // The next bits of the stream. The bits are inverted.
	size     uint32 // The size of the current interval, from 32768 to 65535.
	count    int32  // The number of bits in the window after the first 16 bits. It is negative after the end of the data.
	adaptive bool   // The probabilities change after each symbol.
}

const (
	windowShift      = 64 - 16
	probabilityShift = 6
	leastProbability = 4
)

// newSymbolReader makes a reader.
//
// Parameters:
//   - data: the bytes of a tile.
//   - adaptive: true if the probabilities change after each symbol.
func newSymbolReader(data []byte, adaptive bool) symbolReader {
	r := symbolReader{data: data, size: 0x8000, count: -15, adaptive: adaptive}
	r.refill()
	return r
}

// refill puts more bytes in the window.
func (r *symbolReader) refill() {
	shift := 64 - 24 - r.count
	window := r.window
	n := 0
	for {
		if n >= len(r.data) {
			window |= ^(^uint64(0xff) << uint(shift)) // The missing bits are zero in the stream.
			break
		}
		window |= uint64(^r.data[n]) << uint(shift)
		n++
		if shift -= 8; shift < 0 {
			break
		}
	}
	r.data = r.data[n:]
	r.window = window
	r.count = 64 - 24 - shift
}

// normalize sets the interval and makes its size at least 32768.
//
// Parameters:
//   - window: the new window.
//   - size: the new size.
func (r *symbolReader) normalize(window uint64, size uint32) {
	shift := bits.LeadingZeros16(uint16(size))
	count := r.count
	r.window = window << (uint(shift) & 63)
	r.size = size << (uint(shift) & 31)
	r.count = count - int32(shift)
	// The comparison without a sign prevents more calls after the end of the data.
	if uint32(count) < uint32(shift) {
		r.refill()
	}
}

// split divides the interval in two parts and returns the bit for the correct part.
//
// Parameters:
//   - size: the size of the part for a bit with the value 1.
func (r *symbolReader) split(size uint32) bool {
	limit := uint64(size) << windowShift
	if r.window >= limit {
		r.normalize(r.window-limit, r.size-size)
		return false
	}
	r.normalize(r.window, size)
	return true
}

// evenBit decodes a bit for which the two values have the same probability.
func (r *symbolReader) evenBit() bool { return r.split(r.size>>8<<7 + leastProbability) }

// bit decodes a bit.
//
// Parameters:
//   - probability: the probability of the value 1, multiplied by 32768.
func (r *symbolReader) bit(probability uint16) bool {
	return r.split((r.size>>8)*uint32(probability>>probabilityShift)>>(7-probabilityShift) + leastProbability)
}

// adaptiveBit decodes a bit and adapts its probability.
//
// Parameters:
//   - list: the probability and the number of the decoded bits.
func (r *symbolReader) adaptiveBit(list *[2]uint16) bool {
	p := list[0]
	bit := r.bit(p)
	if r.adaptive {
		count := list[1]
		rate := 4 + count>>4
		if bit {
			list[0] = p + (32768-p)>>rate
		} else {
			list[0] = p - p>>rate
		}
		if count < 32 {
			list[1] = count + 1
		}
	}
	return bit
}

// symbol decodes a symbol and adapts its probabilities.
//
// Parameters:
//   - list: the probabilities. The element at the index last has the number of the decoded symbols.
//   - last: the largest value of the symbol.
func (r *symbolReader) symbol(list []uint16, last int) int {
	list = list[:last+1]
	code, size := uint32(r.window>>windowShift), r.size>>8
	above, below := r.size, r.size
	least := uint32(leastProbability * last)
	value := 0
	for ; ; value++ {
		above = below
		below = size*uint32(list[value]>>probabilityShift)>>(7-probabilityShift) + least
		if value == last {
			below = 0 // This element is not a probability.
		}
		if code >= below {
			break
		}
		least -= leastProbability
	}
	r.normalize(r.window-uint64(below)<<windowShift, above-below)
	if r.adaptive {
		count := list[last]
		rate := 4 + count>>4
		if last > 2 {
			rate++
		}
		values := list[:last]
		for i, p := range values {
			if i < value {
				values[i] = p + (32768-p)>>rate
			} else {
				values[i] = p - p>>rate
			}
		}
		if count < 32 {
			list[last] = count + 1
		}
	}
	return value
}

// largeToken decodes the part of a coefficient that is larger than 2. The result is from 3 to 15.
//
// Parameters:
//   - list: the probabilities.
func (r *symbolReader) largeToken(list *[4]uint16) int {
	token := 3
	for range 4 {
		part := r.symbol(list[:], 3)
		token += part
		if part < 3 {
			break
		}
	}
	return token
}

// bits decodes a number whose bits have equal probabilities.
//
// Parameters:
//   - n: the number of bits.
func (r *symbolReader) bits(n int) int {
	v := 0
	for range n {
		v = v<<1 | number(r.evenBit())
	}
	return v
}

// uniform decodes a number for which all values have almost the same probability.
//
// Parameters:
//   - n: the number of the possible values. It is more than 1.
func (r *symbolReader) uniform(n int) int {
	length := log2(n) + 1
	short := 1<<uint(length) - n
	v := r.bits(length - 1)
	if v < short {
		return v
	}
	return v<<1 - short + number(r.evenBit())
}

// near decodes a number that is probably near a reference.
//
// Parameters:
//   - reference: the reference.
//   - n: the number of the possible values.
//   - k: the number of bits for the smallest distances. n>>k is 8.
func (r *symbolReader) near(reference, n, k int) int {
	start := 0
	if r.evenBit() {
		if r.evenBit() {
			k += number(r.evenBit()) + 1
		}
		start = 1 << uint(k)
	}
	v := r.bits(k) + start
	if reference*2 <= n {
		return unfold(reference, v)
	}
	return n - 1 - unfold(n-1-reference, v)
}

// unfold finds a number from its distance to a reference. Small codes are for numbers near the reference.
//
// Parameters:
//   - reference: the reference.
//   - code: the code of the distance.
func unfold(reference, code int) int {
	switch {
	case code > reference<<1:
		return code
	case code&1 == 0:
		return code>>1 + reference
	}
	return reference - (code+1)>>1
}
