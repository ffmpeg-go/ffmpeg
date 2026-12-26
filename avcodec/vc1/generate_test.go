// Random streams for the tests of VC-1
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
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

// Ported to Go from libavcodec/vc1.c in FFmpeg 9.1.

package vc1

import (
	"math/bits"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// randomStream writes streams with random contents. The headers are correct up to the quantizer. All other parts are noise: most
// numbers are a correct code, thus the decoder uses nearly all of its functions.
type randomStream struct {
	*rand.Rand
	sequence
	coding coding
	kind   uint32 // The code for the type of the picture, or for the types of the two fields.
}

// newRandomStream makes a stream.
//
// Parameters:
//   - seed: the start of the random numbers.
//   - id: the codec.
//   - tag: the code of the codec in the file.
//   - pictures: the number of pictures.
func newRandomStream(seed uint64, id avcodec.ID, tag string, pictures int) *codectest.Clip {
	s := &randomStream{Rand: rand.New(rand.NewPCG(seed, 9))}
	clip := codectest.NewClip(id, tag, 2*(9+s.IntN(60)), 2*(9+s.IntN(60)))
	s.hasSprites = tag == "WMVP" || tag == "WVP2"
	isAdvanced := tag == "WVC1" || tag == "WVP2"
	if isAdvanced {
		clip.Extradata = append(s.newAdvancedHeader(clip.Width, clip.Height), s.newEntryPoint()...)
	} else {
		clip.Extradata = s.newHeader(clip.Width, clip.Height)
	}
	for i := range pictures {
		packet := []byte(nil)
		if isAdvanced {
			packet = s.newAdvancedPicture(i, clip.Width, clip.Height)
		} else {
			packet = s.newPicture(i, clip.Width, clip.Height)
		}
		clip.Packets = append(clip.Packets, packet)
	}
	return clip
}

// chance is true one time in n.
//
// Parameters:
//   - n: the number.
func (s *randomStream) chance(n int) bool { return s.IntN(n) == 0 }

// flag writes a random bit, and returns it.
//
// Parameters:
//   - w: the output.
func (s *randomStream) flag(w *bitio.Writer) bool {
	v := s.chance(2)
	w.Flag(v)
	return v
}

// noise writes random bits.
//
// Parameters:
//   - w: the output.
//   - size: the number of bits.
func (s *randomStream) noise(w *bitio.Writer, size int) { w.Bits(size, s.Uint32()) }

// newHeader returns the header of a stream of the simple or the main profile.
//
// Parameters:
//   - width, height: the size of the parts of a picture with sprites.
func (s *randomStream) newHeader(width, height int) []byte {
	w := bitio.NewWriter(nil)
	s.profile = profile(s.IntN(2))
	isMain := s.profile == profileMain
	w.Bits(2, uint32(s.profile))
	w.Flag(false)
	w.Flag(s.hasSprites)
	s.noise(&w, 3+5)
	s.flag(&w)
	s.hasIntraX8 = s.flag(&w)
	s.hasSizeChanges = s.flag(&w)
	s.flag(&w)
	w.Flag(!isMain || s.chance(2))
	s.hasLongVectors = isMain && s.chance(2)
	w.Flag(s.hasLongVectors)
	s.noise(&w, 3)
	w.Flag(false)
	s.noise(&w, 2)
	s.hasReducedRange = s.flag(&w)
	s.mostBPictures = 3 * s.IntN(2)
	w.Bits(3, uint32(s.mostBPictures))
	s.noise(&w, 2)
	s.hasInterpolation = s.flag(&w)
	if s.hasSprites {
		w.Bits(11, uint32(width))
		w.Bits(11, uint32(height))
		s.noise(&w, 5)
		s.flag(&w)
		w.Flag(false)
		s.noise(&w, 3)
	}
	s.flag(&w)
	return w.Bytes()
}

// startQuantizer writes a random index of a quantizer. Smaller indices are more probable, because more functions need them.
//
// Parameters:
//   - w: the output.
func (s *randomStream) startQuantizer(w *bitio.Writer) { w.Bits(5, uint32(1+s.IntN(1+s.IntN(31)))) }

// fill writes noise for a number of macroblocks. The noise is too short one time in eight.
//
// Parameters:
//   - w: the output.
//   - count: the number of macroblocks.
func (s *randomStream) fill(w *bitio.Writer, count int) {
	size := count * (30 + s.IntN(100))
	if s.chance(8) {
		size = s.IntN(size)
	}
	density := s.IntN(3)
	for range size / 4 {
		word := s.Uint32()
		switch density {
		case 1:
			word |= s.Uint32() & s.Uint32()
		case 2:
			word &= s.Uint32() | s.Uint32()
		}
		w.Bits(32, word)
	}
}

// fixed writes a number in the fixed-point format.
//
// Parameters:
//   - w: the output.
//   - most: the number is from zero up to this number, or it is a little less than zero.
func (s *randomStream) fixed(w *bitio.Writer, most int) {
	w.Bits(30, uint32(s.IntN(most+most/8+1)-most/8)>>1+1<<29)
}

// sprites writes the first two flags of a picture with sprites. If the picture is the same as before, it also writes how to show it,
// and returns true.
//
// Parameters:
//   - w: the output.
//   - index: the number of the picture.
func (s *randomStream) sprites(w *bitio.Writer, index int) bool {
	isOld := index > 2 && !s.chance(3)
	w.Flag(isOld)
	isDouble := s.flag(w)
	if !isOld {
		return false
	}
	placements := 1
	if isDouble {
		placements++
	}
	for range placements {
		kind := s.IntN(4)
		w.Bits(2, uint32(kind))
		// The scales, the rotations and the position come in a different sequence for each kind.
		for _, most := range [4][]int{{100}, {2, 100}, {2, 100, 2}, {2, 1, 100, 1, 2}}[kind] {
			s.fixed(w, most*one)
		}
		s.fixed(w, 100*one)
		if s.flag(w) {
			s.fixed(w, one)
		}
	}
	s.noise(w, 2)
	w.Bits(30, 0)
	s.flag(w)
	return true
}

// newPicture returns a picture of the simple or the main profile.
//
// Parameters:
//   - index: the number of the picture.
//   - width, height: the size.
func (s *randomStream) newPicture(index, width, height int) []byte {
	w := bitio.NewWriter(nil)
	if s.hasSprites && s.sprites(&w, index) {
		return w.Bytes()
	}
	if s.hasInterpolation {
		s.flag(&w)
	}
	s.noise(&w, 2)
	if s.hasReducedRange {
		s.flag(&w)
	}
	isForward := index > 0 && !s.hasSprites && s.chance(2)
	w.Flag(isForward)
	isIntra := !isForward
	if s.mostBPictures > 0 && !isForward {
		isIntra = index < 2 || s.hasSprites || s.chance(3)
		if w.Flag(isIntra); !isIntra {
			w.Bits(3, uint32(s.IntN(7)))
		}
	}
	if isIntra {
		s.noise(&w, 7)
	}
	s.startQuantizer(&w)
	s.fill(&w, (width/16+1)*(height/16+1))
	return w.Bytes()
}

// newUnit returns a unit of the advanced profile.
//
// Parameters:
//   - code: the last byte of the start code.
//   - w: the contents.
func newUnit(code byte, w *bitio.Writer) []byte {
	unit, zeros := []byte{0, 0, 1, code}, 0
	for _, b := range w.Bytes() {
		if zeros >= 2 && b <= 3 {
			unit, zeros = append(unit, 3), 0 // This byte prevents a false start code.
		}
		unit = append(unit, b)
		if zeros++; b != 0 {
			zeros = 0
		}
	}
	return unit
}

// newAdvancedHeader returns the first header of the advanced profile.
//
// Parameters:
//   - width, height: the size.
func (s *randomStream) newAdvancedHeader(width, height int) []byte {
	s.isInterlaced, s.hasDisplayFlags, s.hasPictureCounter = !s.chance(4) && !s.hasSprites, s.chance(2), s.chance(2)
	s.hasPostProcessing, s.hasInterpolation = s.chance(2), s.chance(2)
	w := bitio.NewWriter(nil)
	w.Bits(2, uint32(profileAdvanced))
	s.noise(&w, 3)
	w.Bits(2, 1)
	s.noise(&w, 3+5)
	w.Flag(s.hasPostProcessing)
	w.Bits(12, uint32(width/2-1))
	w.Bits(12, uint32(height/2-1))
	for _, v := range []bool{s.hasDisplayFlags, s.isInterlaced, s.hasPictureCounter, s.hasInterpolation, true, false, false, false} {
		w.Flag(v)
	}
	w.Flag(true)
	return newUnit(codeSequence&0xFF, &w)
}

// newEntryPoint returns the second header of the advanced profile.
func (s *randomStream) newEntryPoint() []byte {
	w := bitio.NewWriter(nil)
	s.noise(&w, 3)
	s.hasDistance = s.flag(&w)
	s.noise(&w, 2)
	s.hasLongVectors = s.flag(&w)
	s.noise(&w, 6)
	w.Flag(false)
	if s.hasLongVectors {
		s.flag(&w)
	}
	w.Bits(3, 1)
	return newUnit(codeEntryPoint&0xFF, &w)
}

// unary writes a number as equal bits.
//
// Parameters:
//   - w: the output.
//   - v: the number. The bits after it are not there if it is the largest one.
//   - most: the largest number.
func unary(w *bitio.Writer, v, most int) {
	for range v {
		w.Flag(true)
	}
	if v < most {
		w.Flag(false)
	}
}

// pictureLayer writes the first part of the header of a picture or of a slice.
//
// Parameters:
//   - w: the output.
func (s *randomStream) pictureLayer(w *bitio.Writer) (isSkipped bool) {
	const skipped, isBackward = 4, 1
	if s.isInterlaced {
		unary(w, int(s.coding), 2)
	}
	if s.coding == twoFields {
		w.Bits(3, s.kind)
	} else {
		unary(w, int(s.kind), 4)
	}
	if s.hasPictureCounter {
		s.noise(w, 8)
	}
	if s.hasDisplayFlags {
		s.noise(w, 2)
	}
	if s.coding != twoFields && s.kind == skipped {
		return true
	}
	s.flag(w)
	if s.isInterlaced {
		s.flag(w)
	}
	switch {
	case s.coding == twoFields:
		if s.kind>>2 == 0 && s.hasDistance {
			w.Bits(2, uint32(s.IntN(3)))
		}
		if s.kind>>2 != 0 {
			w.Bits(3, uint32(s.IntN(7)))
		}
	case s.coding == progressive:
		if s.hasInterpolation {
			s.flag(w)
		}
		if s.kind == isBackward {
			w.Bits(3, uint32(s.IntN(7)))
		}
	}
	return false
}

// selectKind selects the type of the next picture.
//
// Parameters:
//   - index: the number of the picture.
func (s *randomStream) selectKind(index int) {
	const intraFrame = 2
	s.coding = progressive
	if s.isInterlaced {
		s.coding = coding(s.IntN(3))
	}
	switch {
	case s.coding == twoFields && index < 2:
		s.kind = uint32(s.IntN(2))
	case s.coding == twoFields:
		s.kind = uint32(s.IntN(8))
	case index == 0 || s.hasSprites:
		s.kind = intraFrame
	default:
		s.kind = uint32(bits.TrailingZeros32(s.Uint32() | 1<<(1+s.IntN(4))))
	}
}

// newAdvancedPicture returns a picture of the advanced profile.
//
// Parameters:
//   - index: the number of the picture.
//   - width, height: the size.
func (s *randomStream) newAdvancedPicture(index, width, height int) (packet []byte) {
	if index > 0 && s.chance(6) {
		packet = s.newEntryPoint()
	}
	s.selectKind(index)
	w := bitio.NewWriter(nil)
	if s.hasSprites && s.sprites(&w, index) {
		w.Flag(true)
		return append(packet, newUnit(codeFrame&0xFF, &w)...)
	}
	if s.pictureLayer(&w) {
		w.Flag(true)
		return append(packet, newUnit(codeFrame&0xFF, &w)...)
	}
	s.startQuantizer(&w)
	columns, rows, first := width/16+1, (height+15)/16, 0
	if s.coding == twoFields {
		rows = (rows + 1) / 2
	}
	code := byte(codeFrame & 0xFF)
	for {
		s.fill(&w, columns*(rows-first%rows))
		packet = append(packet, newUnit(code, &w)...)
		if s.coding == twoFields && first < rows && (first == rows-1 || s.chance(2)) {
			first, code = rows, codeField&0xFF
			w = bitio.NewWriter(nil)
		} else {
			if first++; s.hasSprites || s.chance(2) || first%rows == 0 || first >= 2*rows {
				return packet
			}
			code, w = codeSlice&0xFF, bitio.NewWriter(nil)
			w.Bits(9, uint32(first))
			if !s.flag(&w) {
				continue // The slice has no header.
			}
			s.pictureLayer(&w)
		}
		s.startQuantizer(&w)
	}
}
