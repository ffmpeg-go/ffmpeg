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

package jpeg2000

import (
	"encoding/binary"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// headerWriter writes the bits of a packet header.
type headerWriter struct {
	data []byte
	left int // The number of free bits in the last byte.
}

// bits writes a number.
//
// Parameters:
//   - count: the number of bits.
//   - v: the number.
func (w *headerWriter) bits(count, v int) {
	for i := count - 1; i >= 0; i-- {
		if w.left == 0 {
			w.left = 8
			if n := len(w.data); n > 0 && w.data[n-1] == 0xFF {
				w.left = 7 // The highest bit after a byte with the value 0xFF is always zero.
			}
			w.data = append(w.data, 0)
		}
		w.left--
		w.data[len(w.data)-1] |= byte(v >> i & 1 << w.left)
	}
}

// size writes the size of a segment.
//
// Parameters:
//   - v: the size.
//   - more: the number of bits in addition to the usual ones.
func (w *headerWriter) size(v, more int) { w.bits(randomSizeBits+more, v) }

// passes writes the number of coding passes.
//
// Parameters:
//   - n: the number, which is 36 or less.
func (w *headerWriter) passes(n int) {
	switch {
	case n == 1:
		w.bits(1, 0)
	case n == 2:
		w.bits(2, 2)
	case n < 6:
		w.bits(4, 12+n-3)
	default:
		w.bits(9, 15<<5+n-6)
	}
}

const (
	randomSizeBits = 9 // The number of bits of the size of a segment.
	randomComps    = 3
)

// randomPicture makes pictures in which the code blocks have random data. The decoders accept almost all such data.
type randomPicture struct {
	*rand.Rand
	coding
	quantizer
	depth int
}

// segments returns the data of the code block and writes the sizes to the packet header.
//
// Parameters:
//   - w: the packet header.
//   - planes: the number of magnitude bits.
func (r *randomPicture) segments(w *headerWriter, planes int) []byte {
	const mostSize = 1<<randomSizeBits - 1
	noise := func(size int) []byte {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(r.Uint32() >> r.IntN(5)) // Small values are more frequent.
		}
		return data
	}
	zeros := r.IntN(planes)
	if r.coding.style&styleFast != 0 {
		zeros = max(0, planes-r.IntN(10)-1)
	}
	w.bits(zeros, 0) // The number of planes is a value in a tree that has only one node.
	w.bits(1, 1)
	passes := 1 + r.IntN(min(36, 3*(planes-zeros)+1))
	isFast := r.coding.style&styleFast != 0
	if isFast {
		passes = 1 + r.IntN(3)
	}
	w.passes(passes)
	w.bits(randomSizeBits-3, -1) // A block starts with three bits for a size.
	w.bits(1, 0)
	if isFast {
		data := noise(2 + r.IntN(mostSize-2))
		codes := min(max(2, r.IntN(len(data)+1)), 4079)
		data[len(data)-1], data[len(data)-2] = byte(codes>>4), data[len(data)-2]&0xF0|byte(codes&15)
		w.size(len(data), 0)
		if passes > 1 {
			more := noise(r.IntN(200))
			w.size(len(more), log2(passes-1))
			data = append(data, more...)
		}
		return data
	}
	var data []byte
	for first, i := 0, 0; i < passes; i++ {
		if i == passes-1 || segmentEnd(r.coding.style, i) != endNone {
			part := noise(r.IntN(mostSize) / (1 + r.IntN(passes)))
			w.size(len(part), log2(i+1-first))
			data = append(data, part...)
			first = i + 1
		}
	}
	return data
}

// appendSegment appends a marker segment.
//
// Parameters:
//   - data: the bytes before the segment.
//   - marker: the marker.
//   - values: numbers with a known size.
func appendSegment(data []byte, marker uint16, values ...any) []byte {
	var body []byte
	for _, v := range values {
		body, _ = binary.Append(body, binary.BigEndian, v)
	}
	data = binary.BigEndian.AppendUint16(data, marker)
	return append(binary.BigEndian.AppendUint16(data, uint16(len(body)+2)), body...)
}

// newRandomClip returns pictures with random coding parameters and random data.
//
// Parameters:
//   - seed: the seed of the random numbers. The blocks for an even number are for part 15.
func newRandomClip(seed uint64) *codectest.Clip {
	random := rand.New(rand.NewPCG(seed, 1))
	blockWidth := 2 + random.IntN(7)
	blockHeight := 2 + random.IntN(min(7, 11-blockWidth))
	width, height := 1+random.IntN(1<<blockWidth), 1+random.IntN(1<<blockHeight)
	clip := codectest.NewClip("jpeg2000", "MJ2C", width, height)
	for range 6 {
		r := &randomPicture{Rand: random, depth: []int{8, 8, 12, 16}[seed%4]}
		c := &r.coding
		c.levels, c.wavelet = 1+random.IntN(4), uint8(random.IntN(2))
		c.shown = c.levels
		c.style = uint8(random.IntN(int(styleFast))) &^ (1 << 4)
		if seed%2 == 0 {
			c.style = styleFast | c.style&styleCausal
		}
		c.blockWidth, c.blockHeight = uint8(blockWidth), uint8(blockHeight)
		for i := range c.precinctWidths {
			c.precinctWidths[i], c.precinctHeights[i] = 15, 15
		}
		r.guardBits, r.quantizer.style = 1+random.IntN(3), stepsAll
		clip.Packets = append(clip.Packets, r.picture(width, height))
	}
	return clip
}

// picture returns a picture.
//
// Parameters:
//   - width, height: the size.
func (r *randomPicture) picture(width, height int) []byte {
	var steps []uint16
	for i := range bandIndex(r.levels) {
		r.exponents[i], r.mantissas[i] = uint8(12+r.IntN(17)), uint16(r.IntN(1<<11))
		if r.coding.style&styleFast != 0 {
			r.exponents[i] = uint8(28 - r.guardBits - r.IntN(2))
		}
		steps = append(steps, uint16(r.exponents[i])<<11|r.mantissas[i])
	}
	sample := []uint8{uint8(r.depth - 1), 1, 1}
	data := []byte{markerCodestream >> 8, markerCodestream & 0xFF}
	data = appendSegment(data, markerSize, uint16(0), uint32(width), uint32(height), uint64(0), uint32(width), uint32(height), uint64(0),
		uint16(randomComps), sample, sample, sample)
	if r.coding.style&styleFast != 0 {
		data = appendSegment(data, markerCapabilities, uint32(1<<17), uint16(1<<12|1<<5))
	}
	data = appendSegment(data, markerCoding, uint8(0), uint8(orderLRCP), uint16(1), uint8(r.IntN(2)),
		uint8(r.levels-1), r.blockWidth-2, r.blockHeight-2, r.coding.style, r.wavelet)
	data = appendSegment(data, markerQuantizer, uint8(r.guardBits<<5)|r.quantizer.style, steps)
	if r.IntN(3) == 0 {
		data = appendSegment(data, markerRegion, uint8(r.IntN(randomComps)), uint8(0), uint8(1+r.IntN(4)))
	}
	data = appendSegment(data, markerTile, uint16(0), uint32(0), uint8(0), uint8(1))
	data = append(data, markerData>>8, markerData&0xFF)

	p := component{area: area{0, width, 0, height}, full: area{0, width, 0, height}}
	if err := p.build(&r.coding, &r.quantizer, r.depth); err != nil {
		panic(err)
	}
	for i := range p.levels {
		for range randomComps {
			w, body := headerWriter{}, []byte(nil)
			w.bits(1, 1)
			for j := range p.levels[i].bands {
				b := &p.levels[i].bands[j]
				if b.isEmpty() {
					continue
				}
				if hasData := r.IntN(8); hasData == 0 {
					w.bits(1, 0)
					continue
				}
				w.bits(1, 1)
				body = append(body, r.segments(&w, b.planes)...)
			}
			if w.data[len(w.data)-1] == 0xFF {
				w.data = append(w.data, 0)
			}
			data = append(append(data, w.data...), body...)
		}
	}
	return append(data, markerEnd>>8, markerEnd&0xFF)
}
