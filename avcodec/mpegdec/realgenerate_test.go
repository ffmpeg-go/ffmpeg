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

// Ported to Go from libavcodec/rv10enc.c and libavcodec/rv20enc.c in FFmpeg 9.1.

package mpegdec

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// realWriter makes streams of RealVideo 1 and 2 with random macroblocks.
type realWriter struct {
	*randomWriter
	clip      *codectest.Clip
	isSecond  bool // The stream is RealVideo 2.
	version   uint32
	resizes   bool // A picture can have a different size.
	kind      avutil.PictureType
	quantizer int
	isStarted [3]bool // The slice has a mean value for the plane.
}

// realVersions has the versions with a different syntax.
var realVersions = [2][3]uint32{{0x10000000, 0x10003000, 0x10002000}, {0x20103001, 0x20200002, 0x20201002}}

// realKind describes the streams of a version of RealVideo.
//
// Parameters:
//   - id: the codec.
//   - want: the summaries of the first streams.
func realKind(id avcodec.ID, want ...string) streamKind {
	return streamKind{"random " + string(id), func(seed uint64, pictures int) *codectest.Clip {
		return randomReal(seed, id, pictures)
	}, want}
}

// randomReal makes a random stream of RealVideo.
//
// Parameters:
//   - seed: the start of the random numbers.
//   - id: the codec.
//   - pictures: the number of pictures.
func randomReal(seed uint64, id avcodec.ID, pictures int) *codectest.Clip {
	w := &realWriter{randomWriter: newRandomWriter(seed), isSecond: id == avcodec.RV20}
	w.clip = codectest.NewClip(id, "REAL", 8+4*w.random.IntN(30), 8+4*w.random.IntN(30))
	versions := realVersions[0]
	if w.isSecond {
		versions = realVersions[1]
	}
	w.version = versions[w.random.IntN(len(versions))]
	w.resizes = w.isSecond && w.chance(3)
	extradata := []byte{0, 0, 0, byte(w.random.IntN(2)), 0, 0, 0, 0}
	binary.BigEndian.PutUint32(extradata[4:], w.version)
	if w.resizes {
		extradata[1] = 1
		extradata = append(extradata, byte(2+w.random.IntN(20)), byte(2+w.random.IntN(20)))
	}
	w.clip.Extradata = extradata
	hasBoth := w.isSecond && w.version>>20&0xFF >= 2
	reference := 0 // The time of the last picture that is not a B-picture.
	size := 0      // The number of the size.
	for i := range pictures {
		time := reference - 1
		switch {
		case i == 0 || w.chance(8):
			w.kind = avutil.PictureI
			if w.resizes {
				size = w.random.IntN(2)
			}
		case hasBoth && i > 1 && w.kind != avutil.PictureB && w.chance(2):
			w.kind = avutil.PictureB
		default:
			w.kind = avutil.PictureP
		}
		if w.kind != avutil.PictureB {
			reference += 2 + w.random.IntN(3)
			time = reference
		}
		w.clip.Packets = append(w.clip.Packets, w.packet(time, size))
	}
	return w.clip
}

// packet returns a picture.
//
// Parameters:
//   - time: the time of the picture.
//   - size: the number of the size.
func (w *realWriter) packet(time, size int) []byte {
	width, height := w.clip.Width, w.clip.Height
	if size > 0 {
		width, height = 4*int(w.clip.Extradata[8]), 4*int(w.clip.Extradata[9])
	}
	l := newLayout(width, height)
	all := l.mbWidth * l.mbHeight
	var starts []int // The positions of the slices.
	var data []byte
	for first := 0; first < all; {
		next := all
		if w.chance(2) {
			next = first + 1 + w.random.IntN(all-first)
		}
		if w.version == realVersions[0][2] {
			// With overlapped blocks, FFmpeg uses old data for the macroblock after a slice in the same row.
			next = (next + l.mbWidth - 1) / l.mbWidth * l.mbWidth
		}
		w.Writer, w.isStarted = bitio.NewWriter(nil), [3]bool{}
		w.quantizer = 1 + w.random.IntN(31)
		if w.isSecond {
			w.secondHeader(time, size, first, l)
		} else {
			w.firstHeader(first, next, l)
		}
		for range next - first {
			w.macroblock()
		}
		slice := w.Bytes()
		starts = append(starts, len(data))
		// The slice can have two parts in the list. The first part must not end with zeros, because they would be the end of the slice.
		if cut := len(slice) * 2 / 3; w.chance(3) && slice[cut-1]&1 != 0 {
			starts = append(starts, len(data)+cut)
		}
		data = append(data, slice...)
		first = next
	}
	packet := []byte{byte(len(starts) - 1)}
	for _, start := range starts {
		packet = append(packet, 1, 0, 0, 0)
		packet = binary.LittleEndian.AppendUint32(packet, uint32(start))
	}
	return append(packet, data...)
}

// firstHeader writes the header of a slice of RealVideo 1.
//
// Parameters:
//   - first, next: the numbers of the first macroblock of the slice, and of the first one after it.
//   - l: the size of the picture.
func (w *realWriter) firstHeader(first, next int, l layout) {
	w.Bits(1, 1)
	w.Flag(w.kind == avutil.PictureP)
	w.Bits(1, 0)
	w.Bits(5, uint32(w.quantizer))
	if w.kind == avutil.PictureI && w.version != realVersions[0][0] {
		w.noise(24) // The mean values.
	}
	w.Bits(6, uint32(first%l.mbWidth))
	w.Bits(6, uint32(first/l.mbWidth))
	w.Bits(12, uint32(next-first))
	w.noise(3)
}

// secondHeader writes the header of a slice of RealVideo 2.
//
// Parameters:
//   - time: the time of the picture.
//   - size: the number of the size.
//   - first, l: refer to firstHeader.
func (w *realWriter) secondHeader(time, size, first int, l layout) {
	w.Bits(2, map[avutil.PictureType]uint32{avutil.PictureI: 0, avutil.PictureP: 2, avutil.PictureB: 3}[w.kind])
	w.Bits(1, 0)
	w.Bits(5, uint32(w.quantizer))
	if w.version == realVersions[1][0] {
		w.Bits(8, uint32(time)&0xFF)
	} else {
		w.noise(1)
		w.Bits(13, uint32(time*32)&0x1FFF)
	}
	if w.resizes {
		w.Bits(1, uint32(size))
	}
	w.Bits(positionBits(l), uint32(first))
	w.noise(1)
}

// macroblock writes a macroblock.
func (w *realWriter) macroblock() {
	var t randomType
	vectors := 1
	switch w.kind {
	case avutil.PictureI:
		i := w.pick(mpegtables.IntraTypeCodes[:8])
		t = randomType{isIntra: true, chroma: i & 3, hasQuantizer: i&intraTypeQuantizer != 0}
	case avutil.PictureP:
		if w.flag(4) {
			return
		}
		i := w.pick(mpegtables.InterTypeCodes[:20])
		t = randomType{isIntra: i&typeIntra != 0, hasFour: i&typeFour != 0, hasQuantizer: i&typeQuantizer != 0, chroma: i & 3}
		if t.hasFour {
			vectors = 4
		}
	default:
		codes := make([]mpegtables.Code, len(bothTypes))
		for i, k := range bothTypes[1:] {
			codes[1+i] = k.code
		}
		k := bothTypes[w.pick(codes)].kind
		t = randomType{isIntra: k.has(kindIntra), hasQuantizer: k.has(kindQuantizer)}
		if vectors = 0; k.has(kindForward) {
			vectors++
		}
		if k.has(kindBackward) {
			vectors++
		}
		if !k.has(kindPattern) {
			for range vectors {
				w.vector(1)
			}
			return
		}
		t.chroma = w.pick(bothPatternCodes[:])
	}
	isAdvanced, isPredicted := w.isSecond && w.kind == avutil.PictureI, false
	if isAdvanced {
		if isPredicted = w.flag(2); isPredicted {
			w.noise(1)
		}
	}
	w.lumaPattern(&t)
	if t.hasQuantizer {
		w.addQuantizer()
	}
	if !t.isIntra {
		for range vectors {
			w.vector(1)
		}
	}
	w.blocks(&t, isAdvanced)
}

// addQuantizer writes a change of the quantizer.
func (w *realWriter) addQuantizer() {
	switch {
	case !w.isSecond:
		w.noise(2)
	case w.flag(2):
		w.noise(1)
	default:
		w.Bits(5, 1+w.random.Uint32()%31)
	}
}

// blocks writes the coefficients of a macroblock.
//
// Parameters:
//   - t: the properties of the macroblock.
//   - isAdvanced: the macroblock has the advanced intra mode.
func (w *realWriter) blocks(t *randomType, isAdvanced bool) {
	codes, runs := mpegtables.InterRunCodes[:], mpegtables.InterRuns[:]
	if isAdvanced {
		codes, runs = mpegtables.AdvancedRunCodes[:], mpegtables.AdvancedRuns[:]
	}
	pattern := t.luma<<2 | t.chroma
	for n := range 6 {
		at := 0
		if t.isIntra && !isAdvanced {
			w.mean(n)
			at = 1
		}
		if pattern<<n&32 != 0 {
			w.coefficients(codes, runs, 58, at, w.escape)
		}
	}
}

// mean writes a mean value.
//
// Parameters:
//   - n: the number of the block.
func (w *realWriter) mean(n int) {
	if w.isSecond || w.version == realVersions[0][0] || w.kind != avutil.PictureI {
		w.Bits(8, 1+w.random.Uint32()%254)
		return
	}
	plane := max(n-3, 0)
	if !w.isStarted[plane] {
		w.isStarted[plane] = true
		return
	}
	isChroma := min(plane, 1)
	if w.chance(20) { // This is the code with 18 bits.
		w.Bits(7+2*isChroma, []uint32{0x7F, 0x1FE}[isChroma])
		w.noise(11 - 2*isChroma)
		return
	}
	codes := realMeanCodes(realMeanCounts[isChroma], len(realMeanRanges)-2*isChroma)
	size := 1 << w.random.IntN(8)
	c := codes[w.random.IntN(size)]
	w.Bits(c.Length, c.Bits)
}

// escape writes an escape code with a complete coefficient.
//
// Parameters: refer to [randomWriter.coefficients].
func (w *realWriter) escape(isLast bool, run int) {
	escapeCode.Write(&w.Writer)
	w.Flag(isLast)
	w.Bits(6, uint32(run))
	if !w.chance(4) {
		w.Bits(8, uint32(1+w.random.IntN(126))^(w.random.Uint32()&1*0xFF))
		return
	}
	w.Bits(8, 0x80)
	size := 12
	if w.isSecond {
		size = 11
	}
	w.Bits(size, uint32(130+w.random.IntN(400)))
}
