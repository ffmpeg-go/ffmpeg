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

package vp3

import (
	"encoding/binary"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// format is one of the formats of the package.
type format struct {
	name    string
	id      avcodec.ID
	tag     string
	version int // The version in the key frames.
	theora  int // The version of Theora, or zero.
	want    []string
}

// frameWriter writes frames with a correct structure and random contents. Almost all sequences of bits are correct types, vectors and
// coefficients. The lists of blocks need the correct number of elements, thus the writer makes them.
type frameWriter struct {
	format
	bitio.Writer
	random *rand.Rand
	layout decoder // It has only the lists for the size of the frames.
	pixels int     // The number of the pixel format in the headers of Theora.
	rate   int     // The number of bytes for the coefficients of a block.
}

// completeRate is the rate for streams without errors. After the end of the data, FFmpeg uses old coefficients.
const completeRate = 160

// randomStream makes a stream with random frames.
//
// Parameters:
//   - f: the format.
//   - seed: the start of the random numbers.
//   - frames: the number of frames.
//   - largest: the largest number of columns and rows, in macroblocks.
//   - rate: the number of bytes for the coefficients of a block. The constant completeRate is sufficient for all data.
func randomStream(f format, seed uint64, frames, largest, rate int) *codectest.Clip {
	w := &frameWriter{format: f, random: rand.New(rand.NewPCG(seed, 3)), rate: rate}
	w.pixels = [4]int{0, 0, 2, 3}[w.random.IntN(4)] // 1 does not exist.
	columns, rows := 2+w.random.IntN(largest), 1+w.random.IntN(largest)
	width, height := 16*columns-w.random.IntN(14), 16*rows-w.random.IntN(16)
	clip := codectest.NewClip(f.id, f.tag, width, height)
	if f.theora == 0 {
		w.setSize(avutil.PixelFormatYUV420P, width, height)
	} else {
		first, third := w.headers(width, height)
		for _, header := range [][]byte{first, []byte("\x81theora"), third} {
			clip.Extradata = append(binary.BigEndian.AppendUint16(clip.Extradata, uint16(len(header))), header...)
		}
	}
	for i := range frames {
		isKey := i == 0 || w.chance(10)
		if isKey && i > 0 && f.theora >= alpha3 && w.chance(2) {
			// The headers can also be between the frames.
			first, third := w.headers(18+w.random.IntN(16*largest), 1+w.random.IntN(16*largest))
			clip.Packets = append(clip.Packets, first, third)
		}
		clip.Packets = append(clip.Packets, w.frame(isKey))
	}
	return clip
}

// chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (w *frameWriter) chance(n int) bool { return w.random.IntN(n) == 0 }

// setSize prepares the lists of blocks.
//
// Parameters:
//   - pixels: the pixel format.
//   - width, height: the size of the frames.
func (w *frameWriter) setSize(pixels avutil.PixelFormat, width, height int) {
	w.layout = decoder{}
	w.layout.Stream.PixelFormat = pixels
	if err := w.layout.resize(width, height); err != nil {
		panic(err)
	}
}

// headers returns the first and the third header of a Theora stream.
//
// Parameters:
//   - width, height: the size of the visible part of the frames.
func (w *frameWriter) headers(width, height int) (first, third []byte) {
	columns, rows := (width+15)/16, (height+15)/16
	pixels, number := avutil.PixelFormatYUV420P, 0
	h := bitio.NewWriter(nil)
	h.Append([]byte("\x80theora"))
	h.Bits(24, uint32(w.theora))
	h.Bits(16, uint32(columns))
	h.Bits(16, uint32(rows))
	if w.theora >= alpha3 {
		h.Bits(24, uint32(width))
		h.Bits(24, uint32(height))
		h.Bits(8, uint32(w.random.IntN(16*columns-width+1)))
		h.Bits(8, uint32(w.random.IntN(16*rows-height+1)))
		number = w.pixels
		pixels = [4]avutil.PixelFormat{pixels, pixels, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P}[number]
	}
	h.Bits(32, 25)
	h.Bits(32, 1)
	h.Bits(24, 0)
	h.Bits(24, 0)
	if w.theora < alpha3 {
		h.Bits(5, 0)
	}
	h.Bits(8+24+6, 0)
	if w.theora >= alpha3 {
		h.Bits(5, 0)
		h.Bits(2, uint32(number))
		h.Bits(3, 0)
	}
	h.Append(make([]byte, TheoraHeaderSize-len(h.Bytes())))
	w.setSize(pixels, 16*columns, 16*rows)
	return h.Bytes(), w.tables()
}

// tables returns the third header of a Theora stream.
func (w *frameWriter) tables() []byte {
	h := bitio.NewWriter(nil)
	h.Append([]byte("\x82theora"))
	any := func(bits int) { h.Bits(bits, w.random.Uint32()) }
	bits := 1 + w.random.IntN(7)
	h.Bits(3, uint32(bits))
	for range 64 {
		any(bits)
	}
	for range 2 {
		h.Bits(4, 3) // The scales have 4 bits. Larger factors make sums that do not fit in 16 bits, and the fast transform needs that.
		for range 64 {
			any(4)
		}
	}
	matrices := 1 + w.random.IntN(5)
	h.Bits(9, uint32(matrices-1))
	for range matrices * 64 {
		any(8)
	}
	matrixBits := []int{1, 1, 2, 2, 3}[matrices-1]
	for i := range 6 {
		if i > 0 && w.chance(3) {
			h.Bits(1, 0)
			if i >= 3 {
				any(1)
			}
			continue
		}
		if i > 0 {
			h.Bits(1, 1)
		}
		for quantizer := 0; ; {
			h.Bits(matrixBits, uint32(w.random.IntN(matrices)))
			if quantizer == 63 {
				break
			}
			size := 1 + w.random.IntN(63-quantizer)
			sizeBits := 0
			for 1<<sizeBits <= 63-quantizer {
				sizeBits++
			}
			h.Bits(sizeBits, uint32(size-1))
			quantizer += size
		}
	}
	for range tokenTables {
		w.tree(&h, w.random.Perm(32)[w.random.IntN(8):], 0)
	}
	return h.Bytes()
}

// tree writes the tree of a set of codes.
//
// Parameters:
//   - h: the header.
//   - tokens: the tokens in the tree.
//   - depth: the number of bits before this part of the tree.
func (w *frameWriter) tree(h *bitio.Writer, tokens []int, depth int) {
	h.Flag(len(tokens) == 1)
	if len(tokens) == 1 {
		h.Bits(5, uint32(tokens[0]))
		return
	}
	first := 1 + w.random.IntN(len(tokens)-1)
	if depth > 6 {
		first = len(tokens) / 2 // Limit the length of the codes.
	}
	w.tree(h, tokens[:first], depth+1)
	w.tree(h, tokens[first:], depth+1)
}

// frame returns a frame.
//
// Parameters:
//   - isKey: the frame is a key frame.
func (w *frameWriter) frame(isKey bool) []byte {
	w.Writer = bitio.NewWriter(nil)
	if w.theora != 0 {
		w.Flag(false)
	}
	w.Flag(!isKey)
	if w.theora == 0 {
		w.Bits(1, 0)
	}
	quantizers := 1
	if w.theora >= alpha3 {
		quantizers += w.random.IntN(3)
	}
	for i := range quantizers {
		if w.theora < alpha3 {
			w.Bits(6, 63-uint32(w.random.IntN(3))) // Refer to tables.
		} else {
			w.Bits(6, w.random.Uint32())
		}
		if w.theora >= alpha3 && i < 2 {
			w.Flag(i+1 < quantizers)
		}
	}
	if isKey {
		w.keyHeader()
	}
	isComplete := quantizers > 1 // The number of blocks must be known.
	switch {
	case isKey:
	case w.version >= firstVP4:
		w.macroblocks4()
	default:
		w.superblocks(isComplete)
	}
	if isComplete {
		if !isKey {
			w.vectors()
		}
		w.choices(quantizers)
	}
	noise := make([]byte, w.rate*len(w.layout.kinds)+16)
	for i := range noise {
		noise[i] = byte(w.random.Uint32())
	}
	out := bitio.NewWriter(nil)
	out.Join(&w.Writer)
	for _, b := range noise {
		out.Bits(8, uint32(b))
	}
	return out.Bytes()
}

// keyHeader writes the part of the header that only a key frame has.
func (w *frameWriter) keyHeader() {
	if w.theora == 0 {
		w.Bits(8, 0)
		if w.version == 0 {
			return
		}
		w.Bits(5, uint32(w.version))
	}
	w.Bits(3, 0)
	if w.version >= firstVP4 {
		columns, rows := w.layout.planes[0].size(16)
		w.Bits(8, uint32(rows))
		w.Bits(8, uint32(columns))
		w.Bits(16, 1<<11|1<<8|1<<3|1)
		w.Bits(2, 0)
	}
}

// code writes a variable-length code.
//
// Parameters:
//   - codes: the codes.
//   - i: the index of the code.
func (w *frameWriter) code(codes []bitio.Code, i int) { w.Bits(codes[i].Length, codes[i].Bits) }

// superblockCodes has the codes of superblockRuns.
var superblockCodes = bitio.CodesFromLengths[uint8]([]int8{
	1, 3, 3, 4, 4, 6, 6, 6, 6, 8, 8, 8, 8, 8, 8, 8, 8, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 10, 6,
}, nil)

// runs writes bits as the numbers of equal bits.
//
// Parameters:
//   - bits: the bits.
func (w *frameWriter) runs(bits []bool) {
	w.Flag(bits[0])
	for start := 0; start < len(bits); {
		end := start
		for end < len(bits) && bits[end] == bits[start] {
			end++
		}
		count := end - start
		w.code(superblockCodes, min(count, 34)-1)
		if count >= 34 {
			w.Bits(12, uint32(count-34))
		}
		start = end
	}
}

// randomRuns calls a function for each element of a list with a random value. The values stay the same for some elements.
//
// Parameters:
//   - count: the number of elements.
//   - values: the number of values.
//   - set: the function.
func (w *frameWriter) randomRuns(count, values int, set func(i, value int)) {
	value := 0
	for i := range count {
		if i == 0 || w.chance(4) {
			value = w.random.IntN(values)
		}
		set(i, value)
	}
}

// superblocks writes the list of superblocks.
//
// Parameters:
//   - isComplete: all blocks are in the frame.
func (w *frameWriter) superblocks(isComplete bool) {
	hasSome := make([]bool, len(w.layout.order)/16)
	var others []bool
	w.randomRuns(len(hasSome), 3, func(i, value int) {
		if isComplete {
			value = allBlocks
		}
		hasSome[i] = value == someBlocks
		if !hasSome[i] {
			others = append(others, value == allBlocks)
		}
	})
	w.runs(hasSome)
	if len(others) > 0 {
		w.runs(others)
	}
}

// vectors writes the types and the vectors for a frame with all blocks.
func (w *frameWriter) vectors() {
	w.Bits(3, 7)
	kinds := make([]int, len(w.layout.macroblocks))
	for i := range kinds {
		kinds[i] = w.random.IntN(kindCopy)
		w.Bits(3, uint32(kinds[i]))
	}
	w.Flag(true)
	for _, kind := range kinds {
		count := 0
		switch kind {
		case kindDelta, kindGoldenDelta:
			count = 1
		case kindFour:
			count = 4
		}
		for range count {
			w.Bits(12, w.random.Uint32())
		}
	}
}

// choices writes the quantizers of all blocks.
//
// Parameters:
//   - quantizers: the number of quantizers.
func (w *frameWriter) choices(quantizers int) {
	left := len(w.layout.kinds)
	for range quantizers - 1 {
		bits := make([]bool, left)
		w.randomRuns(left, 2, func(i, value int) {
			if bits[i] = value != 0; !bits[i] {
				left--
			}
		})
		if len(bits) > 0 {
			w.runs(bits)
		}
	}
}

// macroblocks4 writes the list of macroblocks of VP4.
func (w *frameWriter) macroblocks4() {
	count := 0
	for i := range w.layout.planes {
		columns, rows := w.layout.planes[i].size(16)
		count += columns * rows
	}
	isAll := make([]bool, count)
	var hasSome []bool
	w.randomRuns(count, 3, func(i, value int) {
		if isAll[i] = value == allBlocks; !isAll[i] {
			hasSome = append(hasSome, value == someBlocks)
		}
	})
	for _, bits := range [][]bool{isAll, hasSome} {
		if len(bits) == 0 {
			continue
		}
		w.Flag(bits[0])
		for start := 0; start < len(bits); {
			end := start
			for end < len(bits) && bits[end] == bits[start] {
				end++
			}
			w.count4(end - start)
			start = end
		}
	}
}

// count4 writes a number of macroblocks. Refer to readCount4.
//
// Parameters:
//   - count: the number.
func (w *frameWriter) count4(count int) {
	for ; count > 256; count -= 256 {
		w.Bits(9, 1<<9-1)
	}
	if count == 1 {
		w.Bits(1, 0)
		return
	}
	size := 0
	for 2<<size < count {
		size++
	}
	if size < 7 {
		w.Bits(size+2, 1<<(size+2)-2)
	} else {
		w.Bits(9, 1<<9-2)
	}
	w.Bits(size, uint32(count-1-1<<size))
}
