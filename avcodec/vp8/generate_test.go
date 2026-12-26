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

	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// frameWriter writes frames with correct headers and random data. Almost all sequences of bits are correct data for the
// arithmetic decoder. Thus the macroblocks use all modes and vectors, and encoders rarely do that.
type frameWriter struct {
	codectest.ArithmeticWriter
	isOld         bool // The format is VP7.
	width, height int
	isFullRange   bool
	rate          int  // The number of bytes for the coefficients of a macroblock.
	hasGolden     bool // The previous frame is also the golden frame.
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
	w := &frameWriter{ArithmeticWriter: codectest.NewArithmeticWriter(seed, 8), isOld: isOld, isFullRange: seed&1 != 0, rate: rate}
	tag, frame := "VP80", w.frame
	if isOld {
		tag, frame = "VP70", w.oldFrame
	}
	for i := range frames {
		isKey := i == 0 || w.Chance(12)
		if i == 0 || isKey && w.Chance(2) {
			w.width, w.height = 1+w.Random.IntN(largest), 1+w.Random.IntN(largest)
		}
		w.Start()
		file = codectest.AppendIVF(file, tag, frame(isKey))
	}
	return file
}

// option encodes a random number that is frequently missing.
//
// Parameters:
//   - bits: the number of bits.
//   - hasSign: the number has a sign after it.
func (w *frameWriter) option(bits int, hasSign bool) {
	if w.Flag(4) {
		w.Any(bits)
		if hasSign {
			w.Flag(2)
		}
	}
}

// models encodes changes of the probabilities of the coefficients.
func (w *frameWriter) models() {
	isFrequent := w.Chance(4)
	for _, kind := range tokenChanges {
		for _, band := range kind {
			for _, context := range band {
				for _, probability := range context {
					if w.Put(isFrequent && w.Chance(40), probability) {
						w.Any(8)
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
	w.Number(w.Random.IntN(80), 8) // Most macroblocks have a reference.
	for range references - 1 {
		w.Any(8)
	}
	for _, count := range []int{4, 3} {
		if w.Flag(4) {
			for range count {
				w.Number(1+w.Random.IntN(255), 8)
			}
		}
	}
	isFrequent := w.Chance(3)
	for _, component := range vectorChanges {
		for _, probability := range component[:size] {
			if w.Put(isFrequent && w.Chance(5), probability) {
				w.Any(7)
			}
		}
	}
}

// finish adds random data for the modes, and returns the data of the encoder.
func (w *frameWriter) finish() []byte {
	return append(w.Finish(), w.Noise(120*w.blocks())...) // This is sufficient for all modes.
}

// blocks returns the number of macroblocks.
func (w *frameWriter) blocks() int { return ((w.width + 15) / 16) * ((w.height + 15) / 16) }

// coefficients returns random data for the coefficients.
//
// Parameters:
//   - parts: the number of parts that have the coefficients.
func (w *frameWriter) coefficients(parts int) []byte {
	return w.Noise(w.rate * (w.blocks()/parts + w.width/16 + 1))
}

// frame returns a frame for VP8.
//
// Parameters:
//   - isKey: the frame is a key frame.
func (w *frameWriter) frame(isKey bool) []byte {
	if isKey {
		w.Flag(2)                 // The matrix of the colors.
		w.Put(w.isFullRange, 128) // FFmpeg converts the pixels if the range changes in the stream.
	}
	if isSegmented := w.Flag(2); isSegmented {
		hasNumbers := w.Flag(2)
		if w.Flag(2) { // The properties of the segments.
			w.Flag(2)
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
	w.Flag(3) // The simple filter.
	w.Any(6)
	w.Any(3)
	if w.Flag(2) && w.Flag(2) {
		for range 8 {
			w.option(6, true)
		}
	}
	parts := w.Random.IntN(4)
	w.Number(parts, 2)
	w.Any(7)
	for range 5 {
		w.option(4, true)
	}
	if !isKey {
		golden, alternate := w.Flag(4), w.Flag(4)
		for _, isCurrent := range []bool{golden, alternate} {
			if !isCurrent {
				w.Any(2)
			}
		}
		w.Flag(2)
		w.Flag(2)
	}
	w.Flag(2) // The next frame keeps the probabilities.
	if !isKey {
		w.Put(!w.Chance(8), 128) // This frame replaces the previous frame.
	}
	w.models()
	if w.Flag(2) {
		w.Any(8)
	}
	if !isKey {
		w.interModels(3, len(vectorChanges[0]))
	}

	first := w.finish()
	header := uint32(w.Random.IntN(4)<<1 | len(first)<<5)
	if !isKey {
		header |= 1
	}
	if isKey || !w.Chance(8) {
		header |= 0x10 // The frame is visible.
	}
	out := []byte{byte(header), byte(header >> 8), byte(header >> 16)}
	if isKey {
		out = append(out, 0x9D, 0x01, 0x2A)
		out = binary.LittleEndian.AppendUint16(out, uint16(w.width|w.Random.IntN(4)<<14))
		out = binary.LittleEndian.AppendUint16(out, uint16(w.height|w.Random.IntN(4)<<14))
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
	profile := w.Random.IntN(2)
	if isKey {
		w.Number(w.width, 12)
		w.Number(w.height, 12)
		w.Any(4) // The scale.
	}
	for _, bits := range featureSizes[profile] {
		if !w.Flag(4) {
			continue
		}
		w.Any(8)
		for range 3 {
			w.option(8, false)
		}
		if bits > 0 {
			for range 4 {
				w.option(int(bits), false)
			}
		}
	}
	w.Any(7)
	for range 5 {
		w.option(7, false)
	}
	canFade, hadGolden := true, w.hasGolden
	w.hasGolden = isKey || w.Flag(4)
	if profile > 0 {
		w.Flag(2) // The next frame keeps the probabilities.
		if !isKey {
			canFade = w.Flag(2)
		}
	}
	// Without a golden frame, FFmpeg changes a frame that it already gave to the user.
	if canFade && w.Put(hadGolden && w.Chance(2), 128) {
		w.Any(8)
		w.Any(8)
	}
	if profile == 0 {
		w.Flag(3) // The simple filter.
	}
	if w.Flag(4) {
		for range 15 {
			w.Any(4)
		}
	}
	if profile > 0 {
		w.Flag(3)
	}
	w.Any(6)
	w.Any(3)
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
