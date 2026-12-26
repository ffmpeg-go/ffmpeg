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

package vp8

import (
	"encoding/binary"
	"math/rand/v2"

	"github.com/ffmpeg-go/ffmpeg/internal/codectest"
)

// frameWriter writes frames with correct headers and random data. Almost all sequences of bits are correct data for the
// arithmetic decoder. Thus the macroblocks use all modes and vectors, and encoders rarely do that.
//
// The struct is also an arithmetic encoder. RFC 6386 describes this algorithm in section 7.
type frameWriter struct {
	random        *rand.Rand
	isOld         bool // The format is VP7.
	width, height int
	isFullRange   bool
	rate          int  // The number of bytes for the coefficients of a macroblock.
	hasGolden     bool // The previous frame is also the golden frame.

	data   []byte
	window uint32
	width8 uint32 // The width of the interval.
	count  int    // The number of bits before the next byte.
}

// completeRate is the rate for streams without errors. After the end of the data, FFmpeg shows memory without defined contents.
const completeRate = 800

// randomStream makes an IVF file with random frames.
//
// Parameters:
//   - isOld: the format is VP7, not VP8.
//   - seed: the start of the random numbers.
//   - frames: the number of frames.
//   - largest: the largest width and height.
//   - rate: the number of bytes for the coefficients of a macroblock. The constant completeRate is sufficient for all data.
func randomStream(isOld bool, seed uint64, frames, largest, rate int) (file []byte) {
	w := &frameWriter{random: rand.New(rand.NewPCG(seed, 8)), isOld: isOld, isFullRange: seed&1 != 0, rate: rate}
	tag, frame := "VP80", w.frame
	if isOld {
		tag, frame = "VP70", w.oldFrame
	}
	for i := range frames {
		isKey := i == 0 || w.chance(12)
		if i == 0 || isKey && w.chance(2) {
			w.width, w.height = 1+w.random.IntN(largest), 1+w.random.IntN(largest)
		}
		w.data, w.window, w.width8, w.count = nil, 0, 255, 24
		file = codectest.AppendIVF(file, tag, frame(isKey))
	}
	return file
}

// chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (w *frameWriter) chance(n int) bool { return w.random.IntN(n) == 0 }

// put encodes one bit. It returns the bit.
//
// Parameters:
//   - bit: the bit.
//   - probability: the probability of a zero, in units of 1/256.
func (w *frameWriter) put(bit bool, probability uint8) bool {
	split := 1 + (w.width8-1)*uint32(probability)>>8
	if bit {
		if w.window += split; w.window < split { // The addition has a carry.
			w.carry()
		}
		w.width8 -= split
	} else {
		w.width8 = split
	}
	for ; w.width8 < 128; w.width8 <<= 1 {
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
func (w *frameWriter) carry() {
	for i := len(w.data) - 1; i >= 0; i-- {
		if w.data[i]++; w.data[i] != 0 {
			return
		}
	}
}

// flag encodes a bit that is one time in n true. It returns the bit.
//
// Parameters:
//   - n: the number.
func (w *frameWriter) flag(n int) bool { return w.put(w.chance(n), 128) }

// number encodes a number.
//
// Parameters:
//   - value: the number.
//   - bits: its number of bits.
func (w *frameWriter) number(value, bits int) {
	for i := bits - 1; i >= 0; i-- {
		w.put(value>>i&1 != 0, 128)
	}
}

// any encodes a random number.
//
// Parameters:
//   - bits: the number of bits.
func (w *frameWriter) any(bits int) { w.number(w.random.IntN(1<<bits), bits) }

// option encodes a random number that is frequently missing.
//
// Parameters:
//   - bits: the number of bits.
//   - hasSign: the number has a sign after it.
func (w *frameWriter) option(bits int, hasSign bool) {
	if w.flag(4) {
		w.any(bits)
		if hasSign {
			w.flag(2)
		}
	}
}

// models encodes changes of the probabilities of the coefficients.
func (w *frameWriter) models() {
	isFrequent := w.chance(4)
	for _, kind := range tokenChanges {
		for _, band := range kind {
			for _, context := range band {
				for _, probability := range context {
					if w.put(isFrequent && w.chance(40), probability) {
						w.any(8)
					}
				}
			}
		}
	}
}

// interModels encodes the probabilities for a frame that is not a key frame.
//
// Parameters:
//   - references: the number of probabilities for the references.
//   - size: the number of probabilities for a component of a vector.
func (w *frameWriter) interModels(references, size int) {
	w.number(w.random.IntN(80), 8) // Most macroblocks have a reference.
	for range references - 1 {
		w.any(8)
	}
	for _, count := range []int{4, 3} {
		if w.flag(4) {
			for range count {
				w.number(1+w.random.IntN(255), 8)
			}
		}
	}
	isFrequent := w.chance(3)
	for _, component := range vectorChanges {
		for _, probability := range component[:size] {
			if w.put(isFrequent && w.chance(5), probability) {
				w.any(7)
			}
		}
	}
}

// finish adds random data for the modes, and returns the data of the encoder.
func (w *frameWriter) finish() []byte {
	for range 4 { // The arithmetic decoder needs all bits of the window.
		w.number(0, 8)
	}
	return append(w.data, w.noise(120*w.blocks())...) // This is sufficient for all modes.
}

// blocks returns the number of macroblocks.
func (w *frameWriter) blocks() int { return ((w.width + 15) / 16) * ((w.height + 15) / 16) }

// noise returns random data for the arithmetic decoder.
//
// Parameters:
//   - size: the largest number of bytes. The smallest number is a half of it.
func (w *frameWriter) noise(size int) []byte {
	data := make([]byte, size/2+w.random.IntN(size/2+1))
	for i := range data {
		data[i] = byte(w.random.Uint32())
	}
	data[0] = min(data[0], 254) // An encoder cannot write 255, and the C version then does not decode the data correctly.
	return data
}

// coefficients returns random data for the coefficients.
//
// Parameters:
//   - parts: the number of parts that have the coefficients.
func (w *frameWriter) coefficients(parts int) []byte {
	return w.noise(w.rate * (w.blocks()/parts + w.width/16 + 1))
}

// frame returns a frame for VP8.
//
// Parameters:
//   - isKey: the frame is a key frame.
func (w *frameWriter) frame(isKey bool) []byte {
	if isKey {
		w.flag(2)                 // The matrix of the colors.
		w.put(w.isFullRange, 128) // FFmpeg converts the pixels if the range changes in the stream.
	}
	if isSegmented := w.flag(2); isSegmented {
		hasNumbers := w.flag(2)
		if w.flag(2) { // The properties of the segments.
			w.flag(2)
			for _, bits := range []int{7, 6} {
				for range 4 {
					w.option(bits, true)
				}
			}
		}
		if hasNumbers {
			for range 3 {
				w.option(8, false)
			}
		}
	}
	w.flag(3) // The simple filter.
	w.any(6)
	w.any(3)
	if w.flag(2) && w.flag(2) {
		for range 8 {
			w.option(6, true)
		}
	}
	parts := w.random.IntN(4)
	w.number(parts, 2)
	w.any(7)
	for range 5 {
		w.option(4, true)
	}
	if !isKey {
		golden, alternate := w.flag(4), w.flag(4)
		for _, isCurrent := range []bool{golden, alternate} {
			if !isCurrent {
				w.any(2)
			}
		}
		w.flag(2)
		w.flag(2)
	}
	w.flag(2) // The next frame keeps the probabilities.
	if !isKey {
		w.put(!w.chance(8), 128) // This frame replaces the previous frame.
	}
	w.models()
	if w.flag(2) {
		w.any(8)
	}
	if !isKey {
		w.interModels(3, len(vectorChanges[0]))
	}

	first := w.finish()
	header := uint32(w.random.IntN(4)<<1 | len(first)<<5)
	if !isKey {
		header |= 1
	}
	if isKey || !w.chance(8) {
		header |= 0x10 // The frame is visible.
	}
	out := []byte{byte(header), byte(header >> 8), byte(header >> 16)}
	if isKey {
		out = append(out, 0x9D, 0x01, 0x2A)
		out = binary.LittleEndian.AppendUint16(out, uint16(w.width|w.random.IntN(4)<<14))
		out = binary.LittleEndian.AppendUint16(out, uint16(w.height|w.random.IntN(4)<<14))
	}
	out = append(out, first...)
	var data []byte
	for i := range 1 << parts {
		part := w.coefficients(1 << parts)
		if i < 1<<parts-1 {
			out = append(out, byte(len(part)), byte(len(part)>>8), byte(len(part)>>16))
		}
		data = append(data, part...)
	}
	return append(out, data...)
}

// oldFrame returns a frame for VP7.
//
// Parameters:
//   - isKey: the frame is a key frame.
func (w *frameWriter) oldFrame(isKey bool) []byte {
	profile := w.random.IntN(2)
	if isKey {
		w.number(w.width, 12)
		w.number(w.height, 12)
		w.any(4) // The scale.
	}
	for _, bits := range featureSizes[profile] {
		if !w.flag(4) {
			continue
		}
		w.any(8)
		for range 3 {
			w.option(8, false)
		}
		if bits > 0 {
			for range 4 {
				w.option(int(bits), false)
			}
		}
	}
	w.any(7)
	for range 5 {
		w.option(7, false)
	}
	canFade, hadGolden := true, w.hasGolden
	w.hasGolden = isKey || w.flag(4)
	if profile > 0 {
		w.flag(2) // The next frame keeps the probabilities.
		if !isKey {
			canFade = w.flag(2)
		}
	}
	// Without a golden frame, FFmpeg changes a frame that it already gave to the user.
	if canFade && w.put(hadGolden && w.chance(2), 128) {
		w.any(8)
		w.any(8)
	}
	if profile == 0 {
		w.flag(3) // The simple filter.
	}
	if w.flag(4) {
		for range 15 {
			w.any(4)
		}
	}
	if profile > 0 {
		w.flag(3)
	}
	w.any(6)
	w.any(3)
	w.models()
	if !isKey {
		w.interModels(2, 17)
	}

	first := w.finish()
	header := profile<<1 | len(first)<<4
	if !isKey {
		header |= 1
	}
	out := []byte{byte(header), byte(header >> 8), byte(header >> 16), 0}[:4-profile]
	return append(append(out, first...), w.coefficients(1)...)
}
