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

package vp6

import "github.com/avsuite-go/ffmpeg/internal/codectest"

// frameWriter writes frames with correct headers and random data. Almost all sequences of bits are correct data for the
// arithmetic decoder. Thus the macroblocks use all types and vectors, and encoders rarely do that.
type frameWriter struct {
	codectest.ArithmeticWriter
	columns, rows int
	rate          int // The number of bytes for the coefficients of a macroblock.
	subversion    int // This and the next field are for VP6 only.
	hasFilters    bool
	noFields      bool
}

// completeRate is the rate for streams without errors. After the end of the data, FFmpeg shows memory without defined contents.
const completeRate = 800

// randomStream makes an IVF file with random frames.
//
// Parameters:
//   - f: the format.
//   - seed: the start of the random numbers.
//   - frames: the number of frames.
//   - largest: the largest number of columns and rows, in macroblocks.
//   - rate: the number of bytes for the coefficients of a macroblock. The constant completeRate is sufficient for all data.
func randomStream(f format, seed uint64, frames, largest, rate int) (file []byte) {
	w := &frameWriter{ArithmeticWriter: codectest.NewArithmeticWriter(seed, 6), rate: rate}
	w.noFields = f.hasAlpha // FFmpeg does not write all rows of an alpha channel with fields.
	alpha := *w             // The alpha channel has its own state.
	for i := range frames {
		isKey := i == 0 || w.Chance(12)
		if i == 0 || isKey && w.Chance(2) {
			w.columns, w.rows = 1+w.Random.IntN(largest), 1+w.Random.IntN(largest)
			alpha.columns, alpha.rows = w.columns, w.rows
		}
		data := f.frame(w, isKey)
		if f.hasAlpha {
			data = append([]byte{byte(len(data) >> 16), byte(len(data) >> 8), byte(len(data))}, data...)
			data = append(data, f.frame(&alpha, isKey)...)
		}
		file = codectest.AppendIVF(file, f.tag, data)
	}
	return file
}

// blocks returns the number of macroblocks, and some more for short frames.
func (w *frameWriter) blocks() int { return w.columns*w.rows + 2 }

// quantizer is the index with the smallest factors. Random coefficients with larger factors make sums that do not fit in 16 bits,
// and the fast transform needs that.
const quantizer = 63

// frame5 returns a frame for VP5.
//
// Parameters:
//   - isKey: the frame is a key frame.
func (w *frameWriter) frame5(isKey bool) []byte {
	w.Start()
	w.Put(!isKey, 128)
	w.Any(1)
	w.Number(quantizer, 6)
	if isKey {
		w.Any(8)
		w.Number(w.Random.IntN(6), 5)
		w.Any(2)
		w.Any(1) // The macroblocks can have fields.
		for range 2 {
			w.Number(w.rows, 8)
			w.Number(w.columns, 8)
		}
		w.Any(2)
	}
	return append(w.Finish(), w.Noise(w.rate*w.blocks())...)
}

// frame6 returns a frame for VP6.
//
// Parameters:
//   - isKey: the frame is a key frame.
func (w *frameWriter) frame6(isKey bool) []byte {
	w.Start()
	hasParts := w.Chance(2)
	first := byte(quantizer << 1)
	if hasParts {
		first |= 1
	}
	var header, size []byte
	if isKey {
		w.subversion = 1 + w.Random.IntN(8)
		filters := w.Random.IntN(4)
		w.hasFilters = filters != 0
		header = []byte{first, byte(w.subversion<<3 | filters<<1)}
		if !w.noFields {
			header[1] |= byte(w.Random.IntN(2))
		}
		size = []byte{byte(w.rows), byte(w.columns), byte(w.rows), byte(w.columns)}
		w.Any(2)
		if w.hasFilters {
			w.filter()
		}
	} else {
		header = []byte{first | 0x80}
		w.Flag(4) // This frame replaces the golden frame.
		if w.hasFilters {
			if w.Flag(2) {
				w.Any(1)
			}
			if w.subversion > 7 && w.Flag(2) {
				w.filter()
			}
		}
	}
	w.Flag(2) // The coefficients have Huffman codes, if they have their own part.
	data := append(size, w.Finish()...)
	if !hasParts && w.hasFilters {
		return append(append(header, data...), w.Noise(w.rate*w.blocks())...)
	}
	data = append(data, w.Noise(120*w.blocks())...)
	second := len(header) + 2 + len(data)
	header = append(header, byte(second>>8), byte(second))
	if second > 1<<16-1 {
		panic("the first part is too large")
	}
	return append(append(header, data...), w.Noise(w.rate*w.blocks())...)
}

// filter encodes a random filter for the pixels.
func (w *frameWriter) filter() {
	if w.Flag(2) {
		w.Any(5)
		w.Any(3)
	} else {
		w.Any(1)
	}
	if w.subversion > 7 {
		w.Any(4)
	}
}
