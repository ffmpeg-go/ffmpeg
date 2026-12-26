// Headers of VC-1 streams
// Copyright (c) 2011 Mashiat Sarker Shakkhar
// Copyright (c) 2006-2007 Konstantin Shishkov
// Copyright (c) 2005 Alex Beregszaszi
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

// Ported to Go from libavcodec/vc1.c and libavcodec/vc1_common.h in FFmpeg 9.1.

package vc1

import (
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// profile is the set of the functions of the format that a stream can use.
type profile uint8

// These are the values of [profile]. The values in the bitstream are the same.
const (
	profileSimple profile = iota
	profileMain
	profileComplex
	profileAdvanced
)

// quantizerMode tells how the header of a picture selects the type of the quantizer.
type quantizerMode uint8

// These are the values of [quantizerMode]. A uniform quantizer has the same distance between all values.
const (
	quantizerFromIndex quantizerMode = iota
	quantizerFromHeader
	quantizerNotUniform
	quantizerUniform
)

// sequence has the properties of a stream. A stream of the advanced profile has them in two headers. The second one is the entry
// point, from which a decoder can start.
type sequence struct {
	stream *avcodec.Parameters // The headers change the size and other properties.

	profile          profile
	hasFormat        bool // A header had the chroma format that the decoder supports.
	hasSprites       bool // The decoder moves and mixes pictures.
	hasFilter        bool // The decoder filters the edges of blocks.
	hasIntraX8       bool // I-pictures can have the type that the package intrax8 decodes.
	hasSizeChanges   bool
	hasFastTransform bool
	hasFastChroma    bool // Chroma vectors have no quarters of a pixel.
	hasLongVectors   bool
	hasSplits        bool  // The header of a picture can select the shape of the transforms.
	hasOverlap       bool  // The decoder makes the edges of intra blocks smooth.
	hasReducedRange  bool  // A picture can have a smaller range of values.
	hasInterpolation bool  // A picture has a flag for the interpolation of pictures. The decoder ignores it.
	isNewRuntime     bool  // The stream is not from a test version of the first encoder.
	quantizerChanges uint8 // Tells how the quantizer can change in a picture. Zero means that it cannot.
	quantizerMode    quantizerMode
	mostBPictures    int // The largest number of B-pictures between two other pictures.

	// These are only for the advanced profile.
	hasPostProcessing  bool
	hasDisplayFlags    bool // The pictures tell how to show them.
	isInterlaced       bool
	hasPictureCounter  bool
	hasPanScan         bool
	hasDistance        bool // The pictures tell the distance to the reference picture.
	hasLongDifferences bool // Differences of vectors can have a larger range.
	level              int
	mostWidth          int
	mostHeight         int
	buckets            int // The number of data rates for the test of the data buffer. Negative if there are none.
}

// setSize changes the size of the pictures.
//
// Parameters:
//   - width, height: the size in pixels.
func (s *sequence) setSize(width, height int) error {
	err := avutil.CheckImageSize(width, height)
	if err != nil {
		width, height, err = 0, 0, fmt.Errorf("%w: %w", err, avutil.ErrInvalidData)
	}
	s.stream.Width, s.stream.Height = width, height
	return err
}

// readUnary counts equal bits.
//
// Parameters:
//   - r: the bitstream.
//   - stop: the bit after the equal bits. It is not there if the count is the largest one.
//   - most: the largest count.
func readUnary(r *bitio.Reader, stop uint, most int) int {
	window := r.Window()
	if stop == 0 {
		window = ^window
	}
	count := bits.LeadingZeros64(window)
	if count >= most {
		r.Skip(most)
		return most
	}
	r.Skip(count + 1)
	return count
}

// readTernary reads a number from 0 to 2.
//
// Parameters:
//   - r: the bitstream.
func readTernary(r *bitio.Reader) int { return readUnary(r, 0, 2) }

// read reads the first header of a stream.
//
// Parameters:
//   - r: the header.
func (s *sequence) read(r *bitio.Reader) error {
	s.profile = profile(r.Bits(2))
	if s.profile == profileAdvanced {
		return s.readAdvanced(r)
	}
	isOldInterlaced := r.Flag()
	s.hasSprites = r.Flag()
	if isOldInterlaced {
		return picture.Unsupported("old interlaced mode")
	}
	s.hasFormat = true
	r.Skip(3 + 5) // The frame rate and the bit rate, only for a filter after the decoder.
	s.hasFilter = r.Flag()
	s.hasIntraX8 = r.Flag()
	s.hasSizeChanges = r.Flag()
	s.hasFastTransform = r.Flag()
	s.hasFastChroma = r.Flag()
	if s.profile == profileSimple && !s.hasFastChroma {
		return picture.Invalid("chroma vectors")
	}
	s.hasLongVectors = r.Flag()
	if s.profile == profileSimple && s.hasLongVectors {
		return picture.Invalid("vector range")
	}
	s.quantizerChanges = uint8(r.Bits(2))
	s.hasSplits = r.Flag()
	if r.Flag() {
		return picture.Invalid("transform table")
	}
	s.hasOverlap = r.Flag()
	r.Skip(1) // The flag for start codes, which the decoder does not use.
	s.hasReducedRange = r.Flag()
	s.mostBPictures = int(r.Bits(3))
	s.quantizerMode = quantizerMode(r.Bits(2))
	s.hasInterpolation = r.Flag()
	if s.hasSprites {
		width, height := int(r.Bits(11)), int(r.Bits(11))
		if err := s.setSize(width, height); err != nil {
			return err
		}
		r.Skip(5) // The frame rate.
		s.hasIntraX8 = r.Flag()
		if r.Flag() {
			return picture.Unsupported("sprite feature")
		}
		r.Skip(3)
		s.isNewRuntime = false
	} else {
		s.isNewRuntime = r.Flag()
	}
	return nil
}

// These are the frame rates that have a code: a number of frames, and the length of a second in milliseconds.
var (
	frameRates    = [7]int{24, 25, 30, 50, 60, 48, 72}
	secondLengths = [2]int{1000, 1001}
)

// pixelAspects has the aspects of a pixel that have a code.
var pixelAspects = [14]avutil.Rational{
	{}, {Num: 1, Den: 1}, {Num: 12, Den: 11}, {Num: 10, Den: 11}, {Num: 16, Den: 11}, {Num: 40, Den: 33}, {Num: 24, Den: 11},
	{Num: 20, Den: 11}, {Num: 32, Den: 11}, {Num: 80, Den: 33}, {Num: 18, Den: 11}, {Num: 15, Den: 11}, {Num: 64, Den: 33},
	{Num: 160, Den: 99},
}

// readAdvanced reads the first header of a stream of the advanced profile after the number of the profile.
//
// Parameters:
//   - r: the header.
func (s *sequence) readAdvanced(r *bitio.Reader) error {
	s.isNewRuntime = true
	s.level = int(r.Bits(3))
	if s.hasFormat = r.Bits(2) == 1; !s.hasFormat {
		return picture.Unsupported("chroma format")
	}
	r.Skip(3 + 5) // Refer to read.
	s.hasPostProcessing = r.Flag()
	s.mostWidth = int(r.Bits(12)+1) << 1
	s.mostHeight = int(r.Bits(12)+1) << 1
	s.hasDisplayFlags = r.Flag()
	s.isInterlaced = r.Flag()
	s.hasPictureCounter = r.Flag()
	s.hasInterpolation = r.Flag()
	r.Skip(1)
	if r.Flag() {
		return picture.Unsupported("segmented frames")
	}
	s.mostBPictures = 7
	if r.Flag() {
		s.readDisplay(r)
	}
	s.buckets = -1
	if r.Flag() {
		s.buckets = int(r.Bits(5))
		r.Skip(4 + 4 + s.buckets*32) // The data rates and the sizes of the buffer.
	}
	return nil
}

// readDisplay reads the part of the header that tells how to show the pictures.
//
// Parameters:
//   - r: the header.
func (s *sequence) readDisplay(r *bitio.Reader) {
	const explicitAspect = 15
	width, height := int64(r.Bits(14)+1), int64(r.Bits(14)+1)
	aspect := uint32(0)
	if r.Flag() {
		aspect = r.Bits(4)
	}
	switch {
	case aspect > 0 && int(aspect) < len(pixelAspects):
		s.stream.SampleAspect = pixelAspects[aspect]
	case aspect == explicitAspect:
		s.stream.SampleAspect.Num = int(r.Bits(8)) + 1
		s.stream.SampleAspect.Den = int(r.Bits(8)) + 1
	case s.stream.Width <= s.mostWidth && s.stream.Height <= s.mostHeight:
		s.stream.SampleAspect, _ = avutil.Reduce(int64(s.stream.Height)*width, int64(s.stream.Width)*height, 1<<30)
	}
	if avutil.CheckAspect(s.stream.Width, s.stream.Height, s.stream.SampleAspect) != nil {
		s.stream.SampleAspect = avutil.Rational{Den: 1}
	}
	if r.Flag() {
		s.readFrameRate(r)
	}
	if r.Flag() {
		s.readColors(r)
	}
}

// readFrameRate reads the frame rate.
//
// Parameters:
//   - r: the header.
func (s *sequence) readFrameRate(r *bitio.Reader) {
	if r.Flag() {
		s.stream.FrameRate = avutil.Rational{Num: int(r.Bits(16)) + 1, Den: 32}
		return
	}
	rate, length := int(r.Bits(8))-1, int(r.Bits(4))-1
	if rate >= 0 && rate < len(frameRates) && length >= 0 && length < len(secondLengths) {
		s.stream.FrameRate = avutil.Rational{Num: frameRates[rate] * 1000, Den: secondLengths[length]}
	}
}

// readColors reads the color properties. The standard permits only some of the codes.
//
// Parameters:
//   - r: the header.
func (s *sequence) readColors(r *bitio.Reader) {
	color := &s.stream.Color
	if code := int(r.Bits(8)); code == 1 || code == 5 || code == 6 {
		color.Primaries = avutil.FromColorCode[avutil.ColorPrimaries](code)
	}
	if code := int(r.Bits(8)); code == 1 || code == 7 {
		color.Transfer = avutil.FromColorCode[avutil.ColorTransfer](code)
	}
	if code := int(r.Bits(8)); code == 1 || code == 6 || code == 7 {
		color.Space = avutil.FromColorCode[avutil.ColorSpace](code)
	}
}

// readEntryPoint reads the second header of a stream of the advanced profile.
//
// Parameters:
//   - r: the header.
func (s *sequence) readEntryPoint(r *bitio.Reader) error {
	r.Skip(2) // These tell which B-pictures the decoder can show after a jump to this position.
	s.hasPanScan = r.Flag()
	s.hasDistance = r.Flag()
	s.hasFilter = r.Flag()
	s.hasFastChroma = r.Flag()
	s.hasLongVectors = r.Flag()
	s.quantizerChanges = uint8(r.Bits(2))
	s.hasSplits = r.Flag()
	s.hasOverlap = r.Flag()
	s.quantizerMode = quantizerMode(r.Bits(2))
	r.Skip(8 * max(s.buckets, 0))
	width, height := s.mostWidth, s.mostHeight
	if r.Flag() {
		width = int(r.Bits(12)+1) << 1
		height = int(r.Bits(12)+1) << 1
	}
	if err := s.setSize(width, height); err != nil {
		return err
	}
	if s.hasLongVectors {
		s.hasLongDifferences = r.Flag()
	}
	// The factors for the range of luma and chroma follow. The decoder ignores them, as FFmpeg does.
	return nil
}

// These are the start codes of the advanced profile.
const (
	codeEnd        = 0x10A
	codeSlice      = 0x10B
	codeField      = 0x10C
	codeFrame      = 0x10D
	codeEntryPoint = 0x10E
	codeSequence   = 0x10F
)

// unit is a part of the data that has a start code.
type unit struct {
	code uint32
	data []byte // The data between the start code and the next one.
}

// units divides data at the start codes. It ignores the bytes before the first one.
//
// Parameters:
//   - data: the data.
//   - yield: gets each part. It returns false to stop.
func units(data []byte) func(yield func(unit) bool) {
	return func(yield func(unit) bool) {
		at := nextUnit(data, 0)
		for at < len(data) {
			next := nextUnit(data, at+4)
			code := uint32(data[at])<<24 | uint32(data[at+1])<<16 | uint32(data[at+2])<<8 | uint32(data[at+3])
			if next > at+4 && !yield(unit{code, data[at+4 : next]}) {
				return
			}
			at = next
		}
	}
}

// nextUnit returns the position of the next start code, or the end of the data.
//
// Parameters:
//   - data: the data.
//   - from: the position where the search starts.
func nextUnit(data []byte, from int) int {
	if len(data)-from < 4 {
		return len(data)
	}
	end, state := avcodec.NextCode(data[from:], ^uint32(0))
	if state&^0xFF != 0x100 {
		return len(data)
	}
	return from + end - 4
}

// unescape removes the bytes that prevent false start codes.
//
// Parameters:
//   - buffer: memory for the result.
//   - data: the data of a [unit].
func unescape(buffer, data []byte) []byte {
	if len(data) < 4 {
		return append(buffer, data...)
	}
	start := 0
	for i := 2; i < len(data)-1; i++ {
		if data[i] == 3 && data[i-1] == 0 && data[i-2] == 0 && data[i+1] < 4 {
			buffer = append(buffer, data[start:i]...)
			start = i + 1
			i++ // The byte after it cannot be a byte of this type.
		}
	}
	return append(buffer, data[start:]...)
}

// readExtradata reads the headers from the header of the file. The results tell which headers are there.
//
// Parameters:
//   - extradata: the data.
func (s *sequence) readExtradata(extradata []byte) (hasSequence, hasEntryPoint bool, err error) {
	for u := range units(extradata) {
		r := bitio.NewReader(unescape(nil, u.data))
		switch u.code {
		case codeSequence:
			err = s.read(&r)
			hasSequence = hasSequence || err == nil
		case codeEntryPoint:
			err = s.readEntryPoint(&r)
			hasEntryPoint = hasEntryPoint || err == nil
		}
		if err != nil {
			break
		}
	}
	return hasSequence, hasEntryPoint, err
}
