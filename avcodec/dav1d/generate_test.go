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

package dav1d

import (
	"encoding/binary"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec/av1"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// frameWriter writes frames with correct headers and random data. Almost all sequences of bits are correct data for the
// arithmetic decoder. Thus the blocks use all modes and all transforms, and encoders rarely do that.
type frameWriter struct {
	random   *rand.Rand
	sequence *sequenceHeader
	stored   [storedFrames]*frameHeader
}

// randomStream makes an IVF file with random frames.
//
// Parameters:
//   - seed: the start of the random numbers. It also selects the pixel format.
//   - frames: the number of frames.
//   - largest: the largest width and height.
func randomStream(seed uint64, frames, largest int) (file []byte) {
	w := &frameWriter{random: rand.New(rand.NewPCG(seed, 9))}
	header := w.sequenceHeader(int(seed%6), largest)
	for i := range frames {
		packet := appendUnit(nil, av1.TemporalDelimiter, nil)
		if i == 0 {
			packet = appendUnit(packet, av1.SequenceHeader, header)
		}
		file = codectest.AppendIVF(file, "AV01", append(packet, w.frame(i == 0)...))
	}
	return file
}

// appendUnit adds a unit to a packet.
//
// Parameters:
//   - packet: the packet.
//   - kind: the type of the unit.
//   - payload: the contents.
func appendUnit(packet []byte, kind av1.UnitType, payload []byte) []byte {
	packet = append(packet, byte(kind)<<3|2)
	return append(binary.AppendUvarint(packet, uint64(len(payload))), payload...)
}

// chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (w *frameWriter) chance(n int) bool { return w.random.IntN(n) == 0 }

// noise adds random bytes.
//
// Parameters:
//   - data: the memory that the function extends.
//   - n: the number of bytes.
func (w *frameWriter) noise(data []byte, n int) []byte {
	for range n {
		data = append(data, byte(w.random.Uint32()))
	}
	return data
}

// sequenceHeader makes a sequence header.
//
// Parameters:
//   - format: 0 for 4:2:0, 1 for gray, 2 for 4:4:4, 3 for 4:2:2, and 4 or 5 for a format with samples of 12 bits.
//   - largest: the largest width and height.
func (w *frameWriter) sequenceHeader(format, largest int) []byte {
	var b bitio.Writer
	flag := func(n int) bool {
		v := w.chance(n)
		b.Flag(v)
		return v
	}
	b.Bits(3, uint32([]int{0, 0, 1, 2, 2, 2}[format]))
	b.Bits(2+2+5+12, 0) // No times, and one operating point for all layers.
	b.Bits(5, 4)
	sizeBits := log2(largest-1) + 1
	b.Bits(4, uint32(sizeBits-1))
	b.Bits(4, uint32(sizeBits-1))
	b.Bits(sizeBits, uint32(largest-1))
	b.Bits(sizeBits, uint32(largest-1))
	b.Flag(false)
	for range 1 + 2 + 4 {
		b.Flag(!w.chance(4))
	}
	hasOrder := !w.chance(8)
	if b.Flag(hasOrder); hasOrder {
		b.Flag(!w.chance(4))
		b.Flag(!w.chance(4))
	}
	b.Bits(2, 3) // Each frame selects the tools for screens and the precision of the vectors.
	if hasOrder {
		b.Bits(3, uint32(2+w.random.IntN(6)))
	}
	for range 3 {
		b.Flag(!w.chance(3)) // The three filters.
	}

	if format >= 4 {
		b.Bits(2, 3)
	} else if flag(2) && format == 3 {
		b.Flag(false)
	}
	if format != 2 {
		b.Flag(format == 1)
	}
	b.Flag(false)
	flag(2)
	if format >= 4 {
		smallX := flag(2)
		if smallX && flag(2) {
			b.Bits(2, 0)
		}
	}
	if format == 0 {
		b.Bits(2, 0)
	}
	if format != 1 {
		flag(2)
	}
	flag(2)
	b.Flag(true)
	b.Align()
	s, err := readSequence(newHeaderReader(b.Bytes()))
	if err != nil {
		panic(err)
	}
	w.sequence = s
	return b.Bytes()
}

// frame makes the units of a frame.
//
// Parameters:
//   - isFirst: true for the first frame.
func (w *frameWriter) frame(isFirst bool) []byte {
	for {
		var b bitio.Writer
		if !isFirst && w.chance(12) {
			index := w.random.IntN(storedFrames)
			if h := w.stored[index]; h.isShowable {
				b.Flag(true)
				b.Bits(3, uint32(index))
				b.Flag(true)
				b.Align()
				return appendUnit(nil, av1.FrameHeader, b.Bytes())
			}
		}
		kind := frameInter
		if isFirst || w.chance(12) {
			kind = frameKey
		} else if w.chance(8) {
			kind = frameIntra + frameType(w.random.IntN(2))
		}
		b.Flag(false)
		b.Bits(2, uint32(kind))
		b.Flag(isFirst || !w.chance(5))
		// The reader finds the end of the header in random bits.
		b.Append(w.noise(nil, 800))
		data := b.Bytes()
		r := newHeaderReader(data)
		h, err := readFrame(r, w.sequence, &w.stored, 0, 0)
		if err != nil || !w.isPossible(h) {
			continue
		}
		var header bitio.Writer
		copied := bitio.NewReader(data)
		for range r.Position() {
			header.Flag(copied.Flag())
		}
		w.keep(h)
		return w.addTiles(&header, h)
	}
}

// isPossible tells if the references have a permitted size and if the tiles can have sufficient data.
//
// Parameters:
//   - h: the frame header.
func (w *frameWriter) isPossible(h *frameHeader) bool {
	if h.tiles.columns*h.tiles.rows > 1 && h.tiles.sizeBytes < 3 {
		return false
	}
	if h.isIntra() {
		return true
	}
	for _, index := range h.references {
		r := w.stored[index]
		if h.codedWidth*2 < r.width || h.height*2 < r.height || h.codedWidth > r.width*16 || h.height > r.height*16 {
			return false
		}
	}
	return true
}

// keep replaces the stored frames.
//
// Parameters:
//   - h: the header of the new frame.
func (w *frameWriter) keep(h *frameHeader) {
	for i := range w.stored {
		if h.refresh>>uint(i)&1 != 0 {
			w.stored[i] = h
		}
	}
}

// addTiles adds the data of all tiles to a header.
//
// Parameters:
//   - b: the header.
//   - h: the same header.
func (w *frameWriter) addTiles(b *bitio.Writer, h *frameHeader) []byte {
	b.Align()
	t := &h.tiles
	count := t.columns * t.rows
	if count > 1 {
		b.Flag(false)
		b.Align()
	}
	data := b.Bytes()
	for i := range count {
		n := 4*h.codedWidth*h.height/count + 6000
		if i < count-1 {
			size := binary.LittleEndian.AppendUint32(nil, uint32(n-1))
			data = append(data, size[:t.sizeBytes]...)
		}
		data = w.noise(data, n)
	}
	return appendUnit(nil, av1.Frame, data)
}
