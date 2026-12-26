// Random streams of MPEG-4 part 2 for the tests
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videoenc.c in FFmpeg 9.1.

package mpegdec

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// mpeg4Writer writes a random stream of MPEG-4.
type mpeg4Writer struct {
	*randomWriter
	mbWidth, mbHeight int

	// These are the tools in the header of the layer.
	interlaced, hasMatrices, quarters, parted, reversible bool
	points                                                int // The number of points of the global motion, or -1.

	// These are the properties of the picture.
	kind              avutil.PictureType
	forward, backward int // The sizes of the vectors.
	meanLimit         int
	quantizer         int
	skipped           []bool // The macroblocks of the last reference that have no data.
}

// These are the numbers for the time.
const (
	unitsPerSecond = 1000
	timeBits       = 10
)

// randomMPEG4 makes a random stream of MPEG-4.
//
// Parameters:
//   - seed: the start of the random numbers.
//   - tag: the code of the codec in the file.
//   - encoder: the name of the encoder in the stream.
//   - pictures: the number of pictures.
func randomMPEG4(seed uint64, tag, encoder string, pictures int) *codectest.Clip {
	w := &mpeg4Writer{randomWriter: newRandomWriter(seed), points: -1}
	w.mbWidth, w.mbHeight = 1+w.random.IntN(9), 1+w.random.IntN(9)
	// With a size of one pixel, the reference has no chroma for the streams of old encoders, and the result of FFmpeg is not defined.
	clip := codectest.NewClip(avcodec.MPEG4, tag, 16*w.mbWidth-w.random.IntN(15), 16*w.mbHeight-w.random.IntN(15))
	w.interlaced, w.hasMatrices, w.quarters = w.chance(3), w.chance(3), w.chance(2)
	if w.chance(3) {
		w.points = w.random.IntN(4)
	}
	if !w.interlaced && w.chance(3) {
		w.parted, w.reversible = true, w.chance(2)
	}
	clip.Extradata = w.layer(clip.Width, clip.Height, encoder)
	w.skipped = make([]bool, w.mbWidth*w.mbHeight)
	reference := 0 // The time of the last picture that is not a B-picture.
	for i := range pictures {
		time := reference - 2
		switch {
		case i == 0 || w.chance(12):
			w.kind = avutil.PictureI
		case i > 1 && w.kind != avutil.PictureB && w.chance(2):
			w.kind = avutil.PictureB
		case w.points >= 0 && !w.chance(3):
			w.kind = avutil.PictureS
		default:
			w.kind = avutil.PictureP
		}
		if w.kind != avutil.PictureB {
			reference += 4 + 2*w.random.IntN(3)
			time = reference
		}
		w.Writer = bitio.NewWriter(nil)
		w.picture(time, clip.Width, clip.Height)
		clip.Packets = append(clip.Packets, w.Bytes())
	}
	return clip
}

// layer returns the header of the layer.
//
// Parameters:
//   - width, height: the size of the picture.
//   - encoder: refer to [randomMPEG4].
func (w *mpeg4Writer) layer(width, height int, encoder string) []byte {
	w.Writer = bitio.NewWriter(nil)
	w.Bits(32, 0x100)
	w.Bits(32, 0x120)
	w.Bits(1, 0)
	w.Bits(8, 17) // Advanced simple profile.
	w.Bits(1, 1)
	w.Bits(4, 2) // The version of the syntax.
	w.Bits(3, 1)
	w.Bits(4, 1) // Square pixels.
	w.Bits(4, 1<<3|1<<1)
	w.Bits(1, 0) // No model of the buffer.
	w.Bits(2, 0) // The shape is a rectangle.
	w.Bits(1, 1)
	w.Bits(16, unitsPerSecond)
	w.Bits(2, 2)
	w.Bits(1, 1)
	w.Bits(13, uint32(width))
	w.Bits(1, 1)
	w.Bits(13, uint32(height))
	w.Bits(1, 1)
	w.Flag(w.interlaced)
	w.Bits(1, 1)
	if w.points < 0 {
		w.Bits(2, 0)
	} else {
		w.Bits(2, 2)
		w.Bits(6, uint32(w.points))
		w.noise(2)
		w.Bits(1, 0)
	}
	w.Bits(1, 0)
	if w.Flag(w.hasMatrices); w.hasMatrices {
		for range 2 {
			if w.flag(2) {
				for range 1 + w.random.IntN(63) {
					w.Bits(8, uint32(8+w.random.IntN(100)))
				}
				w.Bits(8, 0)
			}
		}
	}
	w.Flag(w.quarters)
	w.Bits(1, 1) // No information about the complexity.
	w.Bits(1, 0) // There are markers.
	if w.Flag(w.parted); w.parted {
		w.Flag(w.reversible)
	}
	w.Bits(3, 0)
	w.stuff()
	w.Bits(32, 0x1B2)
	w.Append([]byte(encoder))
	return w.Bytes()
}

// stuff writes a zero and ones up to the end of the byte.
func (w *mpeg4Writer) stuff() {
	w.Bits(1, 0)
	for w.Len()%8 != 0 {
		w.Bits(1, 1)
	}
}

// picture writes a picture.
//
// Parameters:
//   - time: the time.
//   - width, height: the size of the picture.
func (w *mpeg4Writer) picture(time, width, height int) {
	w.Bits(32, 0x1B6)
	w.Bits(2, map[avutil.PictureType]uint32{avutil.PictureI: 0, avutil.PictureP: 1, avutil.PictureB: 2, avutil.PictureS: 3}[w.kind])
	w.Bits(2, 1)
	w.Bits(timeBits, uint32(time))
	w.Bits(2, 3)
	if w.kind == avutil.PictureP || w.kind == avutil.PictureS {
		w.noise(1)
	}
	limit := w.random.IntN(8)
	w.meanLimit = int(mpegtables.MeanLimits[limit])
	w.Bits(3, uint32(limit))
	if w.interlaced {
		w.noise(2)
	}
	if w.kind == avutil.PictureS {
		lengths := bitio.CodesFromLengths[int8](mpegtables.TrajectoryLengths[:], nil)
		for range 2 * w.points {
			size := w.random.IntN(6)
			w.Bits(lengths[size].Length, lengths[size].Bits)
			w.noise(size)
			w.Bits(1, 1)
		}
	}
	w.quantizer = 1 + w.random.IntN(31)
	w.Bits(5, uint32(w.quantizer))
	w.forward, w.backward = 1, 1
	if w.kind != avutil.PictureI {
		w.forward = 1 + w.random.IntN(3)
		w.Bits(3, uint32(w.forward))
	}
	if w.kind == avutil.PictureB {
		w.backward = 1 + w.random.IntN(3)
		w.Bits(3, uint32(w.backward))
	}

	count := w.mbWidth * w.mbHeight
	for first := 0; first < count; {
		if first > 0 {
			zeros := 16
			if w.kind != avutil.PictureI {
				zeros = max(w.forward, w.backward, 1) + 15
			}
			if w.kind == avutil.PictureB {
				zeros = max(zeros, 17)
			}
			w.Bits(zeros, 0)
			w.Bits(1, 1)
			w.Bits(max(bits.Len(uint(count-1)), 1), uint32(first))
			w.quantizer = 1 + w.random.IntN(31)
			w.Bits(5, uint32(w.quantizer))
			w.Bits(1, 0)
		}
		next := min(first+1+w.random.IntN(count), count)
		if w.parted && w.kind != avutil.PictureB {
			w.partedSlice(first, next)
		} else {
			for mb := first; mb < next; mb++ {
				w.macroblock(mb)
			}
		}
		w.stuff()
		first = next
	}
}

// addQuantizer writes a change of the quantizer.
func (w *mpeg4Writer) addQuantizer() {
	change := w.random.IntN(4)
	w.Bits(2, uint32(change))
	w.quantizer = min(max(w.quantizer+quantizerSteps[change], 1), 31)
}

// randomType is the information about a macroblock for the next parts of a slice.
type randomType struct {
	isSkipped, isIntra, hasQuantizer, hasFour, isGlobal, hasMeans bool
	chroma, luma                                                  int // The blocks with coefficients.
}

// macroblock writes a macroblock.
//
// Parameters:
//   - mb: the number of the macroblock.
func (w *mpeg4Writer) macroblock(mb int) {
	if w.kind == avutil.PictureB {
		if !w.skipped[mb] {
			w.bothMacroblock()
		}
		return
	}
	t := w.macroblockType(mb)
	if t.isSkipped {
		return
	}
	if t.isIntra {
		w.noise(1)
		w.lumaPattern(&t)
		t.hasMeans = w.quantizer < w.meanLimit
		if t.hasQuantizer {
			w.addQuantizer()
		}
		if w.interlaced {
			w.noise(1)
		}
		w.blocks(&t)
		return
	}
	if w.kind == avutil.PictureS && !t.hasFour {
		t.isGlobal = w.flag(2)
	}
	w.lumaPattern(&t)
	if t.hasQuantizer {
		w.addQuantizer()
	}
	if w.interlaced && t.luma|t.chroma != 0 {
		w.noise(1)
	}
	vectors := 1
	if t.hasFour {
		vectors = 4
	} else if !t.isGlobal && w.interlaced && w.flag(2) {
		w.noise(2)
		vectors = 2
	}
	if !t.isGlobal {
		for range vectors {
			w.vector(w.forward)
		}
	}
	w.blocks(&t)
}

// macroblockType writes the type of a macroblock that is not in a B-picture.
//
// Parameters:
//   - mb: the number of the macroblock.
func (w *mpeg4Writer) macroblockType(mb int) (t randomType) {
	w.skipped[mb] = false
	if w.kind == avutil.PictureI {
		i := w.pick(mpegtables.IntraTypeCodes[:8])
		return randomType{isIntra: true, chroma: i & 3, hasQuantizer: i&intraTypeQuantizer != 0}
	}
	if t.isSkipped = w.flag(4); t.isSkipped {
		w.skipped[mb] = w.kind == avutil.PictureP
		return t
	}
	i := w.pick(mpegtables.InterTypeCodes[:20])
	return randomType{
		isIntra: i&typeIntra != 0, hasFour: i&typeFour != 0, hasQuantizer: i&typeQuantizer != 0, chroma: i & 3,
	}
}

// lumaPattern writes the pattern of the luma blocks.
//
// Parameters:
//   - t: gets the pattern.
func (w *mpeg4Writer) lumaPattern(t *randomType) {
	if t.luma = w.pick(mpegtables.LumaPatternCodes[:]); !t.isIntra {
		t.luma ^= 15
	}
}

// bothMacroblock writes a macroblock of a B-picture.
func (w *mpeg4Writer) bothMacroblock() {
	if w.flag(5) {
		return
	}
	hasNoPattern := w.flag(3)
	kind := w.random.IntN(4)
	w.Bits(kind+1, 1)
	pattern := 0
	if !hasNoPattern {
		pattern = w.random.IntN(64)
		w.Bits(6, uint32(pattern))
	}
	if kind != 0 && pattern != 0 && w.flag(2) {
		change := w.random.IntN(2)
		w.Bits(1, uint32(change))
		w.quantizer = min(max(w.quantizer+4*change-2, 1), 31)
	}
	vectors := 1
	isForward, isBackward := kind == 1 || kind == 3, kind == 1 || kind == 2
	if w.interlaced {
		if pattern != 0 {
			w.noise(1)
		}
		if kind != 0 && w.flag(2) {
			vectors = 2
			for _, has := range [2]bool{isForward, isBackward} {
				if has {
					w.noise(2)
				}
			}
		}
	}
	if kind == 0 {
		w.vector(1)
	}
	for range vectors {
		if isForward {
			w.vector(w.forward)
		}
	}
	for range vectors {
		if isBackward {
			w.vector(w.backward)
		}
	}
	w.blocks(&randomType{chroma: pattern & 3, luma: pattern >> 2})
}

// mean writes a mean value. Most differences are positive, because a value less than zero is an error.
//
// Parameters:
//   - n: the number of the block.
func (w *mpeg4Writer) mean(n int) {
	codes := mpegtables.LumaMeanCodes[:]
	if n > 3 {
		codes = mpegtables.ChromaMeanCodes[:]
	}
	isPositive := !w.chance(3)
	size := w.random.IntN(3)
	if isPositive && w.chance(3) {
		size = w.random.IntN(10)
	}
	if codes[size].Write(&w.Writer); size > 0 {
		w.Flag(isPositive)
		w.noise(size - 1)
	}
	if size > 8 {
		w.Bits(1, 1)
	}
}

// blocks writes the coefficients of a macroblock.
//
// Parameters:
//   - t: the properties of the macroblock.
func (w *mpeg4Writer) blocks(t *randomType) {
	codes, runs, firstLast := mpegtables.InterRunCodes[:], mpegtables.InterRuns[:], 58
	escape := w.escape
	if t.isIntra {
		codes, runs, firstLast = mpegtables.IntraRunCodes[:], mpegtables.IntraRuns[:], 67
	}
	if w.reversible && w.kind != avutil.PictureB {
		escape, firstLast = w.reversibleEscape, 103
		codes, runs = mpegtables.ReversibleInterCodes[:], mpegtables.ReversibleInterRuns[:]
		if t.isIntra {
			codes, runs = mpegtables.ReversibleIntraCodes[:], mpegtables.ReversibleIntraRuns[:]
		}
	}
	pattern := t.luma<<2 | t.chroma
	for n := range 6 {
		at := 0
		if t.hasMeans {
			if at = 1; !w.parted {
				w.mean(n)
			}
		}
		if pattern<<n&32 != 0 {
			w.coefficients(codes, runs, firstLast, at, escape)
		}
	}
}

// escape writes an escape code with a complete coefficient.
//
// Parameters: refer to [randomWriter.coefficients].
func (w *mpeg4Writer) escape(isLast bool, run int) {
	w.Bits(7, 3)
	w.Bits(2, 3)
	w.Flag(isLast)
	w.Bits(6, uint32(run))
	w.Bits(1, 1)
	w.Bits(12, uint32(1+w.random.IntN(200))^(w.random.Uint32()&1*0xFFF)) // The coefficient is not zero.
	w.Bits(1, 1)
}

// reversibleEscape is [mpeg4Writer.escape] for the codes that a decoder can also read backward.
//
// Parameters: refer to escape.
func (w *mpeg4Writer) reversibleEscape(isLast bool, run int) {
	w.Bits(5, 1)
	w.Flag(isLast)
	w.Bits(6, uint32(run))
	w.Bits(1, 1)
	w.Bits(11, uint32(1+w.random.IntN(200)))
	w.Bits(5, 0x10)
	w.noise(1)
}

// partedSlice writes a slice with three parts.
//
// Parameters:
//   - first, next: the numbers of the first macroblock of the slice, and of the first one after it.
func (w *mpeg4Writer) partedSlice(first, next int) {
	list := make([]randomType, next-first)
	quantizer := w.quantizer
	quantizers := make([]int, len(list)) // The quantizers for the third part.
	isIntra := w.kind == avutil.PictureI
	means := func() {
		for n := range 6 {
			w.mean(n)
		}
	}
	for i := range list {
		list[i] = w.macroblockType(first + i)
		t := &list[i]
		switch {
		case t.isSkipped:
		case isIntra:
			if t.hasQuantizer {
				w.addQuantizer()
			}
			quantizers[i] = w.quantizer
			means()
		case t.isIntra:
		default:
			if w.kind == avutil.PictureS && !t.hasFour {
				t.isGlobal = w.flag(2)
			}
			vectors := 1
			if t.hasFour {
				vectors = 4
			}
			if !t.isGlobal {
				for range vectors {
					w.vector(w.forward)
				}
			}
		}
	}
	if isIntra {
		w.Bits(meanMarkerSize, meanMarker)
	} else {
		w.Bits(motionMarkerSize, motionMarker)
	}
	for i := range list {
		t := &list[i]
		if t.isSkipped {
			quantizers[i] = w.quantizer
			continue
		}
		if t.isIntra {
			w.noise(1)
		}
		w.lumaPattern(t)
		if isIntra {
			continue
		}
		if t.hasQuantizer {
			w.addQuantizer()
		}
		quantizers[i] = w.quantizer
		if t.isIntra {
			means()
		}
	}
	for i := range list {
		t := &list[i]
		// The size of the mean values depends on the quantizer before the macroblock.
		if t.hasMeans = t.isIntra && quantizer < w.meanLimit; !t.isSkipped {
			w.blocks(t)
		}
		quantizer = quantizers[i]
	}
}
