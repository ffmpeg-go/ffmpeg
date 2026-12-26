// H.261 encoder
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
// Copyright (c) 2004 Maarten Daniels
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

// Ported to Go from libavcodec/h261enc.c and libavcodec/h261.c in FFmpeg 9.1.

package mpegenc

import (
	"fmt"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{Name: "h261", LongName: "H.261", ID: avcodec.H261, Type: avcodec.Video, Options: slices.Clone(optionNames)},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P}, Ranges: []avutil.ColorRange{avutil.RangeLimited},
		},
		New: newH261,
	})
}

// These values are for the groups of blocks of H.261. A group has three rows. A large picture has two groups in each row.
const (
	groupWidth = 11
	groupSize  = 3 * groupWidth
)

var (
	codes261 runCodes        // The code of the last coefficient contains the code for the end of the block.
	costs261 vectorCostTable // The encoder does not calculate the costs of vectors. All values are zero.
)

// makeH261Codes calculates the table with the codes for the coefficients.
var makeH261Codes = sync.OnceFunc(func() {
	codes261.fillEscapes(h261Escape)
	for i, c := range mpegtables.RunCodes261 {
		index, level := int(mpegtables.Runs261[i])*2*maxLevel+maxLevel, int(mpegtables.Levels261[i])
		for sign, at := range [2]int{index + level, index - level} {
			value := uint32(c.Bits)<<1 | uint32(sign)
			codes261.bits[0][at], codes261.lengths[0][at] = value, c.Length+1
			codes261.bits[1][at], codes261.lengths[1][at] = value<<2|endOfBlock, c.Length+3
		}
	}
})

// endOfBlock is the code with two bits after the last coefficient of a block.
const endOfBlock = 2

// h261Escape is the [escapeFunc] of H.261.
func h261Escape(last, run, level int) (code uint64, length int) {
	code, length = 1<<14|uint64(run)<<8|uint64(level)&0xFF, 20
	if last != 0 {
		return code<<2 | endOfBlock, length + 2
	}
	return code, length
}

// h261 is the [format] of H.261.
type h261 struct {
	plainFormat
	isLarge bool // The size is 352x288, and not 176x144.
	group   int  // The number of the last group of blocks.
	// filters tells if the filter for the prediction is on in the last macroblock that the encoder wrote. FFmpeg uses this value
	// for the prediction of the subsequent macroblock, thus the first macroblock with the filter does not get it.
	filters bool
}

// newH261 makes an encoder for H.261.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newH261(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	makeH261Codes()
	e := &encoder{options: readOptions(o), remake: newH261}
	h := &h261{isLarge: frames.Width == 352 && frames.Height == 288}
	if !h.isLarge && (frames.Width != 176 || frames.Height != 144) {
		return nil, fmt.Errorf("The specified picture size of %dx%d is not valid for the H.261 codec. Valid sizes are 176x144, 352x288",
			frames.Width, frames.Height)
	}
	e.properties = properties{
		format: h, family: familyH261, lowDelay: true, progressive: true,
		lumaMeanScales: &mpeg12MeanScales[0], chromaMeanScales: &mpeg12MeanScales[0],
		vectorCosts: &costs261, smallestRange: 16, scan: newScan(mpegtables.ZigzagOrder), unquantize: unquantizeH263,
		lengths:          codeLengths{intra: codes261.runLengths(), inter: codes261.runLengths(), escape: 20},
		tables:           quantizerTables{minLevel: -127, maxLevel: 127},
		changePrediction: h.filterPrediction,
	}
	e.tables.setFlatMatrices()
	e.options.packetSize = 0 // The format does not have packets.
	e.options.compareSub = e.options.compareFull
	e.parameters.ID = avcodec.H261
	return e, e.setUp(frames, o)
}

// writePictureHeader implements [format].
func (h *h261) writePictureHeader(s *slice) error {
	w := &s.bits[0]
	w.Bits(20, 0x10)
	w.Bits(5, uint32(int64(s.pictureNumber)*30000*int64(s.timeBase.Num)/(1001*int64(s.timeBase.Den)))&31)
	w.Bits(2, 0) // There is no split screen and no document camera.
	w.Flag(s.kind == avutil.PictureI)
	w.Flag(h.isLarge)
	w.Bits(2, 3) // There is no still image, and the second bit is reserved.
	w.Flag(false)
	h.group = -1
	if h.isLarge {
		h.group = 0
	}
	return nil
}

// startMacroblock implements [format]. It writes the header of a group of blocks. In a large picture, it also moves to the
// macroblock that is next in the bitstream.
func (h *h261) startMacroblock(s *slice) {
	index := s.mbX + s.mbY*s.mbWidth
	if index%groupSize == 0 {
		h.startGroup(s)
	}
	if index%groupWidth == 0 {
		s.lastVectors = [2][2]point{}
	}
	if h.isLarge {
		group := index / groupSize
		s.mbY = group/2*3 + index%groupSize/groupWidth
		s.setPosition(group%2*groupWidth + index%groupWidth)
		s.setPixels()
	}
}

// startGroup writes the header of a group of blocks.
//
// Parameters:
//   - s: the state of the slice.
func (h *h261) startGroup(s *slice) {
	if h.group++; !h.isLarge {
		h.group++ // A small picture has only the groups with odd numbers.
	}
	w := &s.bits[0]
	w.Bits(16, 1)
	w.Bits(4, uint32(h.group))
	w.Bits(5, uint32(s.qscale))
	w.Flag(false) // There is no additional information.
	s.skipRun = 0
}

// These values select the type of a macroblock in [mpegtables.TypeLengths261]. The encoder adds them.
const (
	type261Inter   = 1
	type261Vector  = 3 // The macroblock has a vector.
	type261Filter  = 3 // The macroblock also has a filter for the prediction.
	type261Pattern = 1 // The macroblock has coefficients.
	type261Change  = 1 // The quantizer changes.
)

// writeMacroblock implements [format].
func (h *h261) writeMacroblock(s *slice, v point) {
	w, pattern := &s.bits[0], 63
	h.filters = false
	if !s.intra {
		if pattern = s.codedBlocks(0); pattern == 0 && v == (point{}) {
			s.skipRun++
			s.lastVectors[0][0] = point{}
			s.qscale -= s.change
			return
		}
	}
	mpegtables.PositionCodes[s.skipRun].Write(w)
	s.skipRun = 0

	kind, hasVector := 0, false
	if !s.intra {
		kind, h.filters = type261Inter, s.options.flags.Has(avcodec.FlagLoopFilter)
		if hasVector = h.filters || v != (point{}); hasVector {
			kind += type261Vector
		}
		if h.filters {
			kind += type261Filter
		}
		if pattern != 0 {
			kind += type261Pattern
		}
	}
	changes := s.change != 0 && pattern != 0
	if changes {
		kind += type261Change
	} else {
		s.qscale -= s.change
	}
	w.Bits(mpegtables.TypeLengths261[kind], 1)
	if changes {
		s.setQuantizer(s.qscale + s.change) // FFmpeg adds the change a second time.
		w.Bits(5, uint32(s.qscale))
	}
	last := s.lastVectors[0][0]
	s.lastVectors[0][0] = point{}
	if hasVector {
		v = v.shift(1) // The unit is a full pixel.
		s.lastVectors[0][0] = v
		writeVector261(w, v.x-last.x)
		writeVector261(w, v.y-last.y)
	}
	if !s.intra && pattern != 0 {
		mpegtables.PatternCodes261[pattern-1].Write(w)
	}
	for i := range s.blockCount {
		h.writeBlock(s, i)
	}
}

// writeVector261 writes a difference of two vectors.
//
// Parameters:
//   - w: the output.
//   - difference: the difference of one coordinate. The decoder removes a multiple of 32.
func writeVector261(w *bitio.Writer, difference int) {
	difference = (difference+16)&31 - 16
	mpegtables.VectorCodes261[absolute(difference)].Write(w)
	if difference != 0 {
		w.Flag(difference < 0)
	}
}

// writeBlock writes the coefficients of a block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
func (*h261) writeBlock(s *slice, n int) {
	w, b, last, first := &s.bits[0], &s.coefficients[n], s.lastIndex[n], 0
	switch {
	case s.intra:
		first = 1
		b[0] = min(max(b[0], 1), 254) // The other values are not possible in the bitstream.
		mean := uint32(b[0])
		if mean == 128 {
			mean = 255
		}
		w.Bits(8, mean)
	case last < 0:
		return
	case b[0] == 1 || b[0] == -1:
		first = 1
		w.Flag(true) // This code is shorter than the usual code.
		w.Flag(b[0] < 0)
	}
	if last < first {
		w.Bits(2, endOfBlock)
		return
	}
	writeCoefficients(w, b, &s.scan.order, first, last, &codes261)
}

// filterPrediction makes the prediction of a macroblock smooth.
//
// Parameters:
//   - s: the state of the slice.
func (h *h261) filterPrediction(s *slice) {
	if !h.filters {
		return
	}
	s.setPlaces(false)
	for _, place := range s.places[:s.blockCount] {
		smoothBlock(s.output.pixels(place.plane, place.offset), place.stride)
	}
}

// smoothBlock filters the rows and the columns of a block. The pixels at the edges get only one of the two filters.
//
// Parameters:
//   - pixels, stride: the pixels of the block.
func smoothBlock(pixels []byte, stride int) {
	var sums [64]int
	for y := range 8 {
		row := pixels[y*stride:][:8]
		for x, v := range row {
			if sums[8*y+x] = 4 * int(v); y > 0 && y < 7 {
				sums[8*y+x] = int(pixels[(y-1)*stride+x]) + 2*int(v) + int(pixels[(y+1)*stride+x])
			}
		}
	}
	for y := range 8 {
		row, sum := pixels[y*stride:][:8], sums[8*y:][:8]
		row[0], row[7] = byte((sum[0]+2)>>2), byte((sum[7]+2)>>2)
		for x := 1; x < 7; x++ {
			row[x] = byte((sum[x-1] + 2*sum[x] + sum[x+1] + 8) >> 4)
		}
	}
}
