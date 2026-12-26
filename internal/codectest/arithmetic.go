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

package codectest

import "math/rand/v2"

// ArithmeticWriter encodes numbers for the arithmetic decoder of the codecs from On2 and Google. RFC 6386 describes the algorithm in
// section 7. It also makes random data for such a decoder.
type ArithmeticWriter struct {
	Random *rand.Rand
	data   []byte
	window uint32
	width  uint32 // The width of the interval.
	count  int    // The number of bits before the next byte.
}

// NewArithmeticWriter makes a writer.
//
// Parameters:
//   - seed, stream: the start of the random numbers.
func NewArithmeticWriter(seed, stream uint64) ArithmeticWriter {
	w := ArithmeticWriter{Random: rand.New(rand.NewPCG(seed, stream))}
	w.Start()
	return w
}

// Start prepares the writer for new data.
func (w *ArithmeticWriter) Start() { w.data, w.window, w.width, w.count = nil, 0, 255, 24 }

// Finish completes the data and returns them.
func (w *ArithmeticWriter) Finish() []byte {
	for range 4 { // The decoder needs all bits of the window.
		w.Number(0, 8)
	}
	return w.data
}

// Chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (w *ArithmeticWriter) Chance(n int) bool { return w.Random.IntN(n) == 0 }

// Put encodes one bit. It returns the bit.
//
// Parameters:
//   - bit: the bit.
//   - probability: the probability of a zero, in units of 1/256.
func (w *ArithmeticWriter) Put(bit bool, probability uint8) bool {
	split := 1 + (w.width-1)*uint32(probability)>>8
	if bit {
		if w.window += split; w.window < split { // The addition has a carry.
			w.carry()
		}
		w.width -= split
	} else {
		w.width = split
	}
	for ; w.width < 128; w.width <<= 1 {
		if w.window&(1<<31) != 0 {
			w.carry()
		}
		w.window <<= 1
		if w.count--; w.count == 0 {
			w.data = append(w.data, byte(w.window>>24))
			w.window &= 1<<24 - 1
			w.count = 8
		}
	}
	return bit
}

// carry adds 1 to the bytes that are complete.
func (w *ArithmeticWriter) carry() {
	for i := len(w.data) - 1; i >= 0; i-- {
		if w.data[i]++; w.data[i] != 0 {
			return
		}
	}
}

// Flag encodes a bit that is one time in n true. It returns the bit.
//
// Parameters:
//   - n: the number.
func (w *ArithmeticWriter) Flag(n int) bool { return w.Put(w.Chance(n), 128) }

// Number encodes a number.
//
// Parameters:
//   - value: the number.
//   - bits: its number of bits.
func (w *ArithmeticWriter) Number(value, bits int) {
	for i := bits - 1; i >= 0; i-- {
		w.Put(value>>i&1 != 0, 128)
	}
}

// Any encodes a random number.
//
// Parameters:
//   - bits: the number of bits.
func (w *ArithmeticWriter) Any(bits int) { w.Number(w.Random.IntN(1<<bits), bits) }

// Noise returns random data for the arithmetic decoder.
//
// Parameters:
//   - size: the largest number of bytes. The smallest number is a half of it.
func (w *ArithmeticWriter) Noise(size int) []byte {
	data := make([]byte, size/2+w.Random.IntN(size/2+1))
	for i := range data {
		data[i] = byte(w.Random.Uint32())
	}
	data[0] = min(data[0], 254) // An encoder cannot write 255, and the C version then does not decode the data correctly.
	return data
}
