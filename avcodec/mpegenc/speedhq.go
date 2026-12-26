// SpeedHQ encoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
// Copyright (c) 2020 FFmpeg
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

// Ported to Go from libavcodec/speedhqenc.c and libavcodec/speedhq.c in FFmpeg 9.1.

package mpegenc

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: "speedhq", LongName: "NewTek SpeedHQ", ID: avcodec.SpeedHQ, Type: avcodec.Video, Options: slices.Clone(intraNames)},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P},
			Ranges:       []avutil.ColorRange{avutil.RangeLimited},
		},
		New: newSpeedHQ,
	})
}

// speedHQSlices is the number of slices in a picture. Each slice has each fourth row of macroblocks.
const speedHQSlices = 4

// speedHQExtras has the coefficients that have a code in SpeedHQ, but not in the table of MPEG-2 for intra blocks. The other
// codes are the same, but SpeedHQ writes the last bit first.
var speedHQExtras = [10]struct {
	run, level int
	code       mpegtables.Code
}{
	{1, 19, mpegtables.Code{Bits: 0x0300, Length: 13}}, {1, 20, mpegtables.Code{Bits: 0x1D00, Length: 13}}, {2, 6, mpegtables.Code{Bits: 0x0180, Length: 12}}, {2, 7, mpegtables.Code{Bits: 0x0280, Length: 12}}, {2, 8, mpegtables.Code{Bits: 0x0C80, Length: 12}},
	{2, 9, mpegtables.Code{Bits: 0x0080, Length: 12}}, {2, 10, mpegtables.Code{Bits: 0x0B00, Length: 13}}, {2, 11, mpegtables.Code{Bits: 0x1300, Length: 13}}, {3, 5, mpegtables.Code{Bits: 0x0D80, Length: 12}}, {4, 4, mpegtables.Code{Bits: 0x0B80, Length: 12}},
}

// These are the tables of SpeedHQ. The first bit in the bitstream is the lowest bit of a code.
var (
	speedHQCodes   [lengthCount]signedCode // The code of each coefficient. The length is zero if there is no code.
	speedHQLengths lengthTable             // The lengths for the trellis quantizer.
	speedHQSizes   [2][12]mpegtables.Code  // The codes for the sizes of the mean values of luma and chroma blocks.
)

// signedCode is the code of a coefficient with its sign. It can have 17 bits.
type signedCode struct {
	bits   uint32
	length uint8
}

// makeSpeedHQTables calculates the tables of SpeedHQ.
var makeSpeedHQTables = sync.OnceFunc(func() {
	reverse := func(c mpegtables.Code) mpegtables.Code {
		return mpegtables.Code{Bits: bits.Reverse16(c.Bits) >> (16 - c.Length), Length: c.Length}
	}
	for i := range speedHQSizes[0] {
		speedHQSizes[0][i], speedHQSizes[1][i] = reverse(mpegtables.LumaSizeCodes[i]), reverse(mpegtables.ChromaSizeCodes[i])
	}
	add := func(run, level int, c mpegtables.Code) {
		index := run*2*maxLevel + maxLevel
		speedHQCodes[index+level] = signedCode{uint32(c.Bits), c.Length + 1}
		speedHQCodes[index-level] = signedCode{uint32(c.Bits) | 1<<c.Length, c.Length + 1}
	}
	for i, c := range mpegtables.IntraCoefficientCodes[:mpegtables.CoefficientCount] {
		add(int(mpegtables.CoefficientRuns[i]), int(mpegtables.CoefficientLevels[i]), reverse(c))
	}
	for _, extra := range speedHQExtras {
		add(extra.run, extra.level, extra.code)
	}
	// FFmpeg uses an estimate for the coefficients after the first 111 codes, and for the coefficients without a code.
	const estimate, firstEstimated = 27, 22
	for i, c := range speedHQCodes {
		if speedHQLengths[i] = c.length; c.length == 0 || i/(2*maxLevel) >= firstEstimated {
			speedHQLengths[i] = estimate
		}
	}
})

// speedHQ is the [format] of SpeedHQ.
type speedHQ struct {
	plainFormat
	order   []int                             // The order of the blocks in a macroblock.
	writers [speedHQSlices]bitio.LittleWriter // The output of each slice.
}

// newSpeedHQ makes an encoder for SpeedHQ.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newSpeedHQ(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{options: readOptions(o), remake: newSpeedHQ}
	switch {
	case e.options.has(flagRateQuantizer):
		return nil, errors.New("QP RD is not compatible with SpeedHQ. The quantizer cannot change in a picture")
	case frames.Width > 65500 || frames.Height > 65500:
		return nil, errors.New("SpeedHQ does not support resolutions above 65500x65500")
	case frames.Width%16 != 0:
		return nil, errors.New("width must be a multiple of 16")
	}
	makeSpeedHQTables()
	h, tag := &speedHQ{order: []int{0, 1, 2, 3, 4, 5}}, "SHQ0"
	switch frames.PixelFormat {
	case avutil.PixelFormatYUV422P:
		h.order, tag = []int{0, 1, 2, 3, 4, 5, 6, 7}, "SHQ2"
	case avutil.PixelFormatYUV444P:
		h.order, tag = []int{0, 1, 2, 3, 4, 5, 8, 9, 6, 7, 10, 11}, "SHQ4"
	}
	e.properties = properties{
		format: h, family: familySpeedHQ, mpegMatrix: true, interleaved: speedHQSlices, lowDelay: true, progressive: true,
		lumaMeanScales: &mpeg12MeanScales[3], chromaMeanScales: &mpeg12MeanScales[3], firstMean: 1024,
		vectorCosts: &costs261, smallestRange: 16, scan: newScan(mpegtables.ZigzagOrder), unquantize: unquantizeMPEG1,
		lengths: codeLengths{intra: runLengths{&speedHQLengths, &speedHQLengths}},
		tables:  quantizerTables{minLevel: -2048, maxLevel: 2047, intraMatrix: mpegtables.IntraMatrix, interMatrix: mpegtables.IntraMatrix},
	}
	e.options.pictureGroup, e.options.packetSize = 0, 0 // All pictures are I-pictures, and there are no packets.
	e.parameters.ID = avcodec.SpeedHQ
	if err := e.setUp(frames, o); err != nil {
		return nil, err
	}
	e.parameters.Tag = binary.LittleEndian.Uint32([]byte(tag))
	return e, nil
}

// writePictureHeader implements [format]. The first number is the quality, and the second number is the position of the second
// field, which is not there.
func (h *speedHQ) writePictureHeader(s *slice) error {
	s.bits[0].Append([]byte{byte(100 - 2*s.qscale), 4, 0, 0})
	return nil
}

// startMacroblock implements [format].
func (h *speedHQ) startMacroblock(s *slice) {
	if s.mbX != 0 {
		return
	}
	s.lastMeans = [3]int{s.firstMean, s.firstMean, s.firstMean}
	if s.mbY == s.startY {
		w := &h.writers[s.index]
		*w = bitio.NewLittleWriter(w.Bytes())
		w.Bits(8*speedHQSizeBytes, 0) // endSlice writes the size here.
	}
}

// speedHQSizeBytes is the number of bytes for the size of a slice.
const speedHQSizeBytes = 3

// writeMacroblock implements [format].
func (h *speedHQ) writeMacroblock(s *slice, _ point) {
	w := &h.writers[s.index]
	for _, n := range h.order {
		component := 0
		if n > 3 {
			component = n&1 + 1
		}
		mean := int(s.coefficients[n][0])
		writeSpeedHQMean(w, &speedHQSizes[min(component, 1)], s.lastMeans[component]-mean)
		s.lastMeans[component] = mean
		writeSpeedHQBlock(w, &s.coefficients[n], s.scan.order[1:max(s.lastIndex[n], 0)+1])
	}
}

// writeSpeedHQMean writes the difference of two mean values.
//
// Parameters:
//   - w: the output.
//   - codes: the codes for the size of the difference.
//   - difference: the difference.
func writeSpeedHQMean(w *bitio.LittleWriter, codes *[12]mpegtables.Code, difference int) {
	size := bits.Len(uint(absolute(difference)))
	if difference < 0 {
		difference--
	}
	c := codes[size]
	w.Bits(int(c.Length)+size, uint32(c.Bits)|uint32(difference)&(1<<size-1)<<c.Length)
}

// writeSpeedHQBlock writes the coefficients of a block after the mean value.
//
// Parameters:
//   - w: the output.
//   - b: the block.
//   - order: the indexes of the coefficients.
func writeSpeedHQBlock(w *bitio.LittleWriter, b *block, order []uint8) {
	run := 0
	for _, i := range order {
		level := int(b[i])
		if level == 0 {
			run++
			continue
		}
		c := signedCode{}
		if uint(level+maxLevel) < 2*maxLevel {
			c = speedHQCodes[run*2*maxLevel+maxLevel+level]
		}
		if c.length != 0 {
			w.Bits(int(c.length), c.bits)
		} else {
			const escape = 0x20
			w.Bits(6+6+12, uint32(escape|run<<6|(level+2048)<<12))
		}
		run = 0
	}
	const endOfBlock = 6
	w.Bits(4, endOfBlock)
}

// endSlice implements [format]. It writes the size of the slice and its data. After the last slice, there is the size of a slice
// that is not there.
func (h *speedHQ) endSlice(s *slice) {
	w := &h.writers[s.index]
	size := w.Len()
	data := w.Bytes()
	data[0], data[1], data[2] = byte(len(data)), byte(len(data)>>8), byte(len(data)>>16)
	s.bits[0].Append(data)
	if s.index == len(s.slices)-1 {
		s.intraBits = size
		s.bits[0].Append([]byte{0, 0, 0})
	} else {
		s.intraBits = 8 * len(data)
	}
	// In FFmpeg, the size of the first slice is a part of the header.
	if s.index == 0 {
		s.intraBits -= 8 * speedHQSizeBytes
		s.headerBits += 8 * speedHQSizeBytes
		s.lastBits += 8 * speedHQSizeBytes
	}
	s.lastBits += s.intraBits
}
