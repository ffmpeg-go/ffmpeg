// Native Vorbis encoder
// Copyright (c) 2006 Oded Shimon <ods15@ods15.dyndns.org>
//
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

// Ported to Go from libavcodec/vorbisenc.c in FFmpeg 9.1.

package vorbis

import (
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// startHeader starts a header.
//
// Parameters:
//   - kind: the first byte.
func startHeader(kind uint32) *bitio.LittleWriter {
	w := &bitio.LittleWriter{}
	w.Bits(8, kind)
	for _, c := range []byte("vorbis") {
		w.Bits(8, uint32(c))
	}
	return w
}

// identification returns the first header.
func (e *encoder) identification() []byte {
	w := startHeader(1)
	w.Bits(32, 0) // The version.
	w.Bits(8, encoderChannels)
	w.Bits(32, uint32(e.parameters.SampleRate))
	for range 3 {
		w.Bits(32, 0) // A bit rate.
	}
	w.Bits(4, frameBits+1) // The short blocks. The encoder does not use them.
	w.Bits(4, frameBits+1)
	w.Bits(1, 1)
	return w.Bytes()
}

// comment returns the second header. It has no contents.
func (e *encoder) comment() []byte {
	w := startHeader(3)
	w.Bits(32, 0)
	w.Bits(32, 0)
	w.Bits(1, 1)
	return w.Bytes()
}

// setup returns the third header.
func (e *encoder) setup() []byte {
	w := startHeader(5)
	w.Bits(8, uint32(len(e.codebooks)-1))
	for _, b := range e.codebooks {
		b.writeHeader(w)
	}
	w.Bits(6, 0) // One time domain transform, which does nothing.
	w.Bits(16, 0)

	w.Bits(6, 0) // One floor.
	w.Bits(16, 1)
	w.Bits(5, uint32(len(floorPartitions)))
	for _, class := range floorPartitions {
		w.Bits(4, uint32(class))
	}
	for _, class := range floorClasses {
		w.Bits(3, uint32(class.points-1))
		w.Bits(2, uint32(class.bits))
		if class.bits > 0 {
			w.Bits(8, uint32(class.selector))
		}
		for _, number := range class.books {
			w.Bits(8, uint32(number+1))
		}
	}
	w.Bits(2, multiplier-1)
	w.Bits(4, frameBits)
	for _, x := range floorPositions[2:] {
		w.Bits(frameBits, uint32(x))
	}

	w.Bits(6, 0) // One residue.
	w.Bits(16, 2)
	w.Bits(24, 0)
	w.Bits(24, residueSize)
	w.Bits(24, partitionSize-1)
	w.Bits(6, uint32(len(residueBooks)-1))
	w.Bits(8, classBook)
	for _, books := range residueBooks {
		inUse := uint32(0)
		for pass, number := range books {
			if number > 0 {
				inUse |= 1 << pass
			}
		}
		w.Bits(3, inUse)
		w.Bits(1, 0) // No class uses the passes after the first three.
	}
	for _, books := range residueBooks {
		for _, number := range books {
			if number > 0 {
				w.Bits(8, uint32(number))
			}
		}
	}

	w.Bits(6, 0) // One mapping, with one submap.
	w.Bits(16, 0)
	w.Bits(1, 0)
	w.Bits(1, 1) // The second channel is the angle of the first one.
	w.Bits(8, 0)
	w.Bits(1, 0)
	w.Bits(1, 1)
	w.Bits(2, 0)
	w.Bits(3*8, 0)

	w.Bits(6, 1) // Two modes: one for short blocks and one for long blocks.
	for size := range uint32(2) {
		w.Bits(1, size)
		w.Bits(32, 0)
		w.Bits(8, 0)
	}
	w.Bits(1, 1)
	return w.Bytes()
}

// writeHeader writes a codebook to the third header.
//
// Parameters:
//   - w: the writer.
func (b *encoderCodebook) writeHeader(w *bitio.LittleWriter) {
	w.Bits(24, codebookMark)
	w.Bits(16, uint32(b.dimensions))
	w.Bits(24, uint32(b.entries))
	b.writeLengths(w)
	if b.step == 0 {
		w.Bits(4, 0)
		return
	}
	w.Bits(4, 1)
	writeFloat(w, b.lowest)
	writeFloat(w, b.step)
	count := b.valueCount()
	width := widthOf(count - 1)
	w.Bits(4, uint32(width-1))
	w.Bits(1, 0) // The values of a vector do not depend on each other.
	for i := range count {
		w.Bits(width, uint32(valueAt(i, count)))
	}
}

// writeLengths writes the lengths of the codes.
//
// Parameters:
//   - w: the writer.
func (b *encoderCodebook) writeLengths(w *bitio.LittleWriter) {
	isSparse := len(b.lengths) < b.entries || slices.Contains(b.lengths, 0)
	if !isSparse && slices.IsSorted(b.lengths) {
		// Write only the number of codes for each length.
		w.Bits(1, 1)
		w.Bits(5, uint32(b.lengths[0]-1))
		for rest, length := b.lengths, b.lengths[0]; len(rest) > 0; length++ {
			count := slices.IndexFunc(rest, func(v uint8) bool { return v != length })
			if count < 0 {
				count = len(rest)
			}
			w.Bits(widthOf(len(rest)), uint32(count))
			rest = rest[count:]
		}
		return
	}
	w.Bits(1, 0)
	if !isSparse {
		w.Bits(1, 0)
		for _, length := range b.lengths {
			w.Bits(5, uint32(length-1))
		}
		return
	}
	w.Bits(1, 1)
	for i := range b.entries {
		if i >= len(b.lengths) || b.lengths[i] == 0 {
			w.Bits(1, 0)
			continue
		}
		w.Bits(1, 1)
		w.Bits(5, uint32(b.lengths[i]-1))
	}
}

// writeFloat writes a number with a mantissa of 21 bits and an exponent of 10 bits.
//
// Parameters:
//   - w: the writer.
//   - v: the number.
func writeFloat(w *bitio.LittleWriter, v float32) {
	fraction, exponent := math.Frexp(math.Abs(float64(v)))
	bits := uint32(math.Ldexp(fraction, 20)) | uint32(exponent+768)<<21
	if v < 0 {
		bits |= 1 << 31
	}
	w.Bits(32, bits)
}
