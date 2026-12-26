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

package h264_test

import (
	"github.com/avsuite-go/ffmpeg/avcodec/nal"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"math/bits"
	"math/rand/v2"
)

// These are the types of the pictures, with the numbers of slice_type.
const (
	predicted = iota
	bidirectional
	intra
)

// The size of the random pictures in macroblocks.
const columns, rows = 5, 4

// pictureWriter writes pictures with random macroblocks. An encoder rarely mixes fields, frames and macroblock pairs with all
// types of prediction, but this program does.
type pictureWriter struct {
	bitio.Writer
	random   *rand.Rand
	adaptive bool // True if each pair of macroblocks in a frame can use fields.

	stored      int // The number of reference frames that are available.
	frameNumber int
	order       int // The position of the last reference picture.
	stream      []byte
}

// randomStream makes a stream with random motion.
//
// Parameters:
//   - seed: the start of the random numbers.
//   - pictures: the number of frames.
func randomStream(seed uint64, pictures int) []byte {
	random := rand.New(rand.NewPCG(seed, 0))
	w := &pictureWriter{random: random, adaptive: seed%3 != 0}
	const main, level = 77, 30
	w.Bits(24, main<<16|level)
	// The number of the set, the size of the frame number, the type and the size of the order, and the number of references.
	w.numbers(0, 4, 0, 4, 4)
	w.Flag(false)
	w.numbers(columns-1, rows/2-1)
	w.Flag(false) // The stream can have fields.
	w.Flag(w.adaptive)
	w.Bits(3, 0b101) // The blocks of direct prediction have 8x8 samples. There is more information.
	w.Bits(9, 1)     // The only information is the number of pictures that the decoder must keep before it shows one.
	w.Flag(true)
	w.numbers(0, 0, 16, 16, 2, 4)
	w.unit(0x27)

	w.numbers(0, 0)
	w.Bits(2, 0b01)    // There are no arithmetic codes. The distance to the bottom field is available.
	w.numbers(0, 0, 0) // The groups of slices and the number of references.
	w.Bits(1, 0)
	w.Bits(2, uint32(2*(seed%2))) // The weights can come from the distances of the pictures.
	w.numbers(0, 0, 0)            // The quantizers.
	w.Bits(3, 0)
	w.unit(0x28)
	for i := range pictures {
		kind := intra
		if i > 0 {
			kind = w.random.IntN(2)
		}
		w.frame(kind, i == 0)
	}
	return w.stream
}

// numbers writes numbers with a variable length.
//
// Parameters:
//   - list: the numbers.
func (w *pictureWriter) numbers(list ...uint32) {
	for _, v := range list {
		w.Bits(2*bits.Len32(v+1)-1, v+1)
	}
}

// unit adds the bits to the stream as a unit, and starts again.
//
// Parameters:
//   - header: the first byte of the unit.
func (w *pictureWriter) unit(header byte) {
	w.Flag(true)
	w.stream = nal.AppendLong(w.stream, append([]byte{header}, nal.AppendPayload(nil, w.Bytes())...))
	w.Writer = bitio.Writer{}
}

// frame writes a frame as one picture or as two fields.
//
// Parameters:
//   - kind: the type of the picture.
//   - key: true for the first picture.
func (w *pictureWriter) frame(kind int, key bool) {
	order := w.order - 2 - 2*w.random.IntN(2)
	if kind != bidirectional {
		w.order += 8
		order = w.order
	}
	if w.random.IntN(2) == 0 {
		w.picture(kind, key, order, -1)
	} else {
		bottomFirst := w.random.IntN(2)
		w.picture(kind, key, order, bottomFirst)
		if kind == intra {
			kind = predicted
		}
		w.picture(kind, false, order+1, 1-bottomFirst)
	}
	if kind != bidirectional {
		w.stored = min(w.stored+1, 4)
		w.frameNumber++
	}
}

// signed writes a signed number with a variable length.
//
// Parameters:
//   - v: the number.
func (w *pictureWriter) signed(v int) {
	if v > 0 {
		w.numbers(uint32(2*v - 1))
	} else {
		w.numbers(uint32(-2 * v))
	}
}

// picture writes a picture in one slice.
//
// Parameters:
//   - kind: the type of the slice.
//   - key: true for a key picture.
//   - order: the position in the output.
//   - field: 0 for the top field, 1 for the bottom field, or -1 for a frame.
func (w *pictureWriter) picture(kind int, key bool, order, field int) {
	header := byte(1) // The type of the unit.
	if key {
		header = 5
	}
	if kind != bidirectional {
		header |= 1 << 5 // Other pictures can use this one.
	}
	w.numbers(0, uint32(kind), 0) // The first macroblock, the type and the parameter set.
	w.Bits(8, uint32(w.frameNumber))
	w.Flag(field >= 0)
	references := w.stored
	if field >= 0 {
		w.Flag(field == 1)
		references *= 2
		if kind == predicted && w.order == order-1 {
			references++ // The second field can use the first field.
		}
	}
	if key {
		w.numbers(0) // The number of the key picture.
	}
	w.Bits(8, uint32(order))
	if field < 0 {
		w.signed(w.random.IntN(3) - 1) // The distance to the bottom field.
	}
	if kind != intra {
		if kind == bidirectional {
			w.Flag(w.random.IntN(2) == 0) // Spatial or temporal prediction.
		}
		w.Flag(true)
		for range kind + 1 {
			w.numbers(uint32(references - 1))
		}
		w.Bits(kind+1, 0) // There are no changes to the lists.
	}
	if key {
		w.Bits(2, 0)
	} else if kind != bidirectional {
		w.Flag(false) // The oldest pictures go away.
	}
	w.signed(0) // The quantizer.
	w.macroblocks(kind, field < 0 && w.adaptive, columns*rows>>uint(min(field+1, 1)), references)
	w.unit(header)
}

// macroblocks writes the macroblocks of a slice.
//
// Parameters:
//   - kind: the type of the slice.
//   - pairs: true if each pair selects fields or frames.
//   - count: the number of macroblocks.
//   - references: the number of reference pictures in each list.
func (w *pictureWriter) macroblocks(kind int, pairs bool, count, references int) {
	run, skipped, fields := 0, false, false
	for i := range count {
		last := skipped
		if skipped = kind != intra && w.random.IntN(3) == 0; skipped {
			run++
			continue
		}
		if kind != intra {
			w.numbers(uint32(run))
			run = 0
		}
		available := references
		if pairs {
			if i%2 == 0 || last {
				fields = w.random.IntN(2) == 0
				w.Flag(fields)
			}
			if fields {
				available *= 2
			}
		}
		if kind == intra || w.random.IntN(12) == 0 {
			w.samples(kind)
		} else {
			w.motion(kind, available)
		}
	}
	if run > 0 {
		w.numbers(uint32(run))
	}
}

// samples writes a macroblock with samples.
//
// Parameters:
//   - kind: the type of the slice.
func (w *pictureWriter) samples(kind int) {
	const withSamples = 25
	w.numbers(uint32(withSamples + [...]int{5, 23, 0}[kind]))
	w.Align()
	start, across, down := w.random.IntN(100), w.random.IntN(5), w.random.IntN(5)
	for i := range 384 {
		w.Bits(8, uint32(start+i%16*across+i/16%16*down+w.random.IntN(8)))
	}
}

// These are the lists that a part of a macroblock uses.
const (
	first  = 1
	second = 2
	both   = first | second
)

// halves contains the lists of the two parts for the types of macroblocks from 4 in a bidirectional slice.
var halves = [...][2]int{
	{first, first}, {second, second}, {first, second}, {second, first}, {first, both}, {second, both}, {both, first}, {both, second},
	{both, both},
}

// quarters contains the lists and the number of vectors for each type of a quarter in a bidirectional slice.
var quarters = [...][2]int{
	{0, 0}, {first, 1}, {second, 1}, {both, 1}, {first, 2}, {first, 2}, {second, 2}, {second, 2}, {both, 2}, {both, 2}, {first, 4},
	{second, 4}, {both, 4},
}

// motion writes a macroblock with vectors and without coefficients.
//
// Parameters:
//   - kind: the type of the slice.
//   - references: the number of reference pictures in each list.
func (w *pictureWriter) motion(kind, references int) {
	var parts [][2]int // The lists and the number of vectors of each part.
	if kind == predicted {
		t := w.random.IntN(4)
		w.numbers(uint32(t))
		for range [...]int{1, 2, 2, 4}[t] {
			vectors := 1
			if t == 3 {
				s := w.random.IntN(4)
				w.numbers(uint32(s))
				vectors = [...]int{1, 2, 2, 4}[s]
			}
			parts = append(parts, [2]int{first, vectors})
		}
	} else {
		t := w.random.IntN(23)
		if w.random.IntN(3) == 0 {
			t = 22 // The type with quarters has the most combinations.
		}
		w.numbers(uint32(t))
		switch {
		case t == 22:
			for range 4 {
				s := w.random.IntN(len(quarters))
				w.numbers(uint32(s))
				parts = append(parts, quarters[s])
			}
		case t >= 4:
			for _, lists := range halves[(t-4)/2] {
				parts = append(parts, [2]int{lists, 1})
			}
		case t > 0:
			parts = [][2]int{{t, 1}}
		}
	}
	for list := first; list <= second; list++ {
		for _, p := range parts {
			if p[0]&list == 0 || references == 1 {
				continue
			}
			if reference := w.random.IntN(references); references == 2 {
				w.Flag(reference == 0)
			} else {
				w.numbers(uint32(reference))
			}
		}
	}
	for list := first; list <= second; list++ {
		for _, p := range parts {
			if p[0]&list == 0 {
				continue
			}
			for range 2 * p[1] {
				w.signed(w.random.IntN(41) - 20)
			}
		}
	}
	w.numbers(0) // There are no coefficients.
}
