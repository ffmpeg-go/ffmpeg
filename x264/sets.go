// The parameter sets of the x264 encoder
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/set.c and common/set.c in x264 core 165, commit b35605ac.

package x264

import (
	"bytes"
	"fmt"
	"math"
	"math/bits"
	"os"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These are the numbers of the quantization matrices.
const (
	matrixIntraY = iota
	matrixInterY
	matrixIntraC
	matrixInterC
)

// These are the types of the messages with supplemental data.
const (
	messageBufferingPeriod     = 0
	messagePictureTiming       = 1
	messageUserData            = 5
	messageRecoveryPoint       = 6
	messageMarkingRepetition   = 7
	messageFramePacking        = 45
	messageMasteringDisplay    = 137
	messageContentLight        = 144
	messageAlternativeTransfer = 147
)

// level has the limits of a level of the standard.
type level struct {
	number       int
	rate         int // The number of macroblocks each second.
	size         int // The number of macroblocks in a picture.
	buffer       int // The number of macroblocks in the buffer for decoded pictures.
	bitrate, cpb int // The bit rate and the size of the buffer for the stream, in kilobits.
	vectorRange  int // The longest vertical vector in pixels.
	vectorsPair  int // The number of vectors in two macroblocks.
	sliceRate    int
	minCompress  int
	bipredict8x8 bool
	direct8x8    bool
	progressive  bool // The level permits no interlaced pictures.
}

// levels has the levels of the standard.
var levels = []level{
	{10, 1485, 99, 396, 64, 175, 64, 64, 0, 2, false, false, true},
	{9, 1485, 99, 396, 128, 350, 64, 64, 0, 2, false, false, true}, // This is level 1b.
	{11, 3000, 396, 900, 192, 500, 128, 64, 0, 2, false, false, true},
	{12, 6000, 396, 2376, 384, 1000, 128, 64, 0, 2, false, false, true},
	{13, 11880, 396, 2376, 768, 2000, 128, 64, 0, 2, false, false, true},
	{20, 11880, 396, 2376, 2000, 2000, 128, 64, 0, 2, false, false, true},
	{21, 19800, 792, 4752, 4000, 4000, 256, 64, 0, 2, false, false, false},
	{22, 20250, 1620, 8100, 4000, 4000, 256, 64, 0, 2, false, false, false},
	{30, 40500, 1620, 8100, 10000, 10000, 256, 32, 22, 2, false, true, false},
	{31, 108000, 3600, 18000, 14000, 14000, 512, 16, 60, 4, true, true, false},
	{32, 216000, 5120, 20480, 20000, 20000, 512, 16, 60, 4, true, true, false},
	{40, 245760, 8192, 32768, 20000, 25000, 512, 16, 60, 4, true, true, false},
	{41, 245760, 8192, 32768, 50000, 62500, 512, 16, 24, 2, true, true, false},
	{42, 522240, 8704, 34816, 50000, 62500, 512, 16, 24, 2, true, true, true},
	{50, 589824, 22080, 110400, 135000, 135000, 512, 16, 24, 2, true, true, true},
	{51, 983040, 36864, 184320, 240000, 240000, 512, 16, 24, 2, true, true, true},
	{52, 2073600, 36864, 184320, 240000, 240000, 512, 16, 24, 2, true, true, true},
	{60, 4177920, 139264, 696320, 240000, 240000, 8192, 16, 24, 2, true, true, true},
	{61, 8355840, 139264, 696320, 480000, 480000, 8192, 16, 24, 2, true, true, true},
	{62, 16711680, 139264, 696320, 800000, 800000, 8192, 16, 24, 2, true, true, true},
}

// bitWriter writes the headers and the data of the stream.
type bitWriter struct{ bitio.Writer }

// unsigned writes a number with the exponential Golomb code.
//
// Parameters:
//   - v: the number.
func (w *bitWriter) unsigned(v int) {
	size := bits.Len32(uint32(v + 1))
	w.Bits(size-1, 0)
	w.Bits(size, uint32(v+1))
}

// signed writes a number that can be negative.
//
// Parameters:
//   - v: the number.
func (w *bitWriter) signed(v int) {
	if v > 0 {
		w.unsigned(2*v - 1)
	} else {
		w.unsigned(-2 * v)
	}
}

// truncated writes a number with the truncated exponential Golomb code.
//
// Parameters:
//   - most: the largest number.
//   - v: the number.
func (w *bitWriter) truncated(most, v int) {
	if most == 1 {
		w.Bits(1, uint32(1^v))
	} else {
		w.unsigned(v)
	}
}

// numbers writes some unsigned numbers.
//
// Parameters:
//   - list: the numbers.
func (w *bitWriter) numbers(list ...int) {
	for _, v := range list {
		w.unsigned(v)
	}
}

// flags writes some conditions.
//
// Parameters:
//   - list: the conditions.
func (w *bitWriter) flags(list ...bool) {
	for _, v := range list {
		w.Flag(v)
	}
}

// trail writes the last bits of a unit.
func (w *bitWriter) trail() {
	w.Bits(1, 1)
	w.Align()
}

// message writes a message with supplemental data.
//
// Parameters:
//   - kind: the type.
//   - data: the data.
func (w *bitWriter) message(kind int, data []byte) {
	for _, v := range [2]int{kind, len(data)} {
		for ; v >= 255; v -= 255 {
			w.Bits(8, 255)
		}
		w.Bits(8, uint32(v))
	}
	w.Append(data)
	w.trail()
}

// messageBits writes a message that has fields of bits.
//
// Parameters:
//   - kind: the type.
//   - q: the data.
func (w *bitWriter) messageBits(kind int, q *bitWriter) {
	if q.Len()&7 != 0 {
		q.trail()
	}
	w.message(kind, q.Bytes())
}

// signedSize returns the number of bits for a signed number.
//
// Parameters:
//   - v: the number.
func signedSize(v int) int {
	u := -2 * v
	if v > 0 {
		u = 2*v - 1
	}
	return 2*bits.Len32(uint32(u+1)) - 1
}

// unsignedSize returns the number of bits for an unsigned number.
//
// Parameters:
//   - v: the number.
func unsignedSize(v int) int { return 2*bits.Len32(uint32(v+1)) - 1 }

// truncatedSize returns the number of bits for a number with the truncated code.
//
// Parameters:
//   - most: the largest number.
//   - v: the number.
func truncatedSize(most, v int) int {
	if most == 1 {
		return 1
	}
	return unsignedSize(v)
}

// referenceDecoder has the settings of the hypothetical reference decoder.
type referenceDecoder struct {
	rateScale, sizeScale int
	rateValue, sizeValue int
	rate, size           int
	constant             bool
	initialDelayLength   int
	removalDelayLength   int
	outputDelayLength    int
	timeOffsetLength     int
}

// sequence is the sequence parameter set.
type sequence struct {
	id, profile, level  int
	constraint0         bool
	constraint1         bool
	constraint3         bool
	numberBits          int // The number of bits for the number of a reference picture.
	pocType             int
	pocBits             int
	references          int
	width, height       int // The size in macroblocks.
	progressive         bool
	adaptiveFields      bool
	crop                CropRectangle
	sampleWidth         int
	sampleHeight        int
	overscan            int
	videoFormat         int
	fullRange           bool
	primaries, transfer int
	matrix              int
	chromaLocation      int
	timing              bool
	units, scale        uint32
	fixedRate           bool
	hrdPresent          bool
	hrd                 referenceDecoder
	structurePresent    bool
	restriction         bool
	vectorBits          int
	reorderFrames       int
	bufferFrames        int
	lossless            bool
	chroma              chromaFormat
	intraHD, intra4K    bool
	matrixPreset        MatrixPreset
	matrices            [8][]uint8
}

// pictureSet is the picture parameter set.
type pictureSet struct {
	id, sequence          int
	cabac                 bool
	pictureOrder          bool
	references            [2]int // The number of reference pictures in each list.
	weighted              bool
	bipredictWeights      int
	quantizer             int
	chromaQuantizerOffset int
	constrainedIntra      bool
	transform8x8          bool
}

// newSequence returns the sequence parameter set.
//
// Parameters:
//   - p: the settings.
func newSequence(p *Parameters) *sequence {
	s := &sequence{id: p.SetID, width: (p.Width + 15) / 16, height: (p.Height + 15) / 16, chroma: p.Format.chroma()}
	s.progressive = !p.Interlaced && !p.FakeInterlaced
	if !s.progressive {
		s.height = (s.height + 1) &^ 1
	}
	s.lossless = p.Rate.Method == RateConstantQuantizer && p.Rate.Quantizer == 0
	switch {
	case s.lossless || s.chroma == chroma444:
		s.profile = profileHigh444
	case s.chroma == chroma422:
		s.profile = profileHigh422
	case p.Depth > 8:
		s.profile = profileHigh10
	case p.Analysis.Transform8x8 || p.Matrix != MatrixFlat || s.chroma == chroma400:
		s.profile = profileHigh
	case p.CABAC || p.BFrames > 0 || !s.progressive || p.Analysis.WeightedP > 0:
		s.profile = profileMain
	default:
		s.profile = profileBaseline
	}
	s.constraint0, s.constraint1 = s.profile == profileBaseline, s.profile <= profileMain
	s.level = p.Level
	if p.Level == 9 && s.profile <= profileMain {
		// The constraint selects level 1b.
		s.constraint3, s.level = true, 11
	}
	if p.KeyframeMax == 1 && s.profile >= profileHigh {
		s.constraint3 = true
	}
	s.setReferences(p)
	s.adaptiveFields = p.Interlaced
	s.setCrop(p)
	s.setUsability(p)
	s.hrdPresent, s.structurePresent = p.HRD != HRDNone, p.PictureStructure
	s.restriction = !(s.constraint3 && s.profile >= profileHigh)
	s.vectorBits = int(math.Log2(float64(float32(max(1, p.Analysis.VectorRange*4-1))))) + 1
	s.intraHD, s.intra4K = p.AVCIntraClass != 0 && p.AVCIntraClass <= 200, p.AVCIntraClass > 200
	s.matrixPreset = p.Matrix
	return s
}

// setReferences calculates the fields for the reference pictures and the order of the pictures.
//
// Parameters:
//   - p: the settings.
func (s *sequence) setReferences(p *Parameters) {
	pyramid := toInt(p.BPyramid != PyramidNone)
	s.reorderFrames = pick(pyramid != 0, 2, toInt(p.BFrames != 0))
	// The pyramid has one more picture, thus the order in which the decoder removes pictures is always the same.
	s.bufferFrames = min(maxReferences, max(p.References, 1+s.reorderFrames, pick(pyramid != 0, 4, 1), p.DecodedBufferSize))
	s.references = s.bufferFrames - toInt(p.BPyramid == PyramidStrict)
	if p.KeyframeMax == 1 {
		s.references, s.bufferFrames = 0, 0
	}
	most := s.bufferFrames*(pyramid+1) + 1
	if p.IntraRefresh {
		// The number of pictures until the picture is complete is also in the stream.
		most = max(most, min(s.width-1, p.KeyframeMax)+p.BFrames)
	}
	s.numberBits = max(4, bits.Len(uint(most)))
	s.pocType = pick(p.BFrames != 0 || p.Interlaced || p.AVCIntraClass != 0, 0, 2)
	if s.pocType == 0 {
		s.pocBits = max(4, bits.Len(uint((p.BFrames+2)*(pyramid+1)*4)))
	}
}

// setCrop calculates the fields that can change while the encoder operates.
//
// Parameters:
//   - p: the settings.
func (s *sequence) setCrop(p *Parameters) {
	s.crop = p.Crop
	s.crop.Right += s.width*16 - p.Width
	s.crop.Bottom += s.height*16 - p.Height
	s.sampleWidth, s.sampleHeight = 0, 0
	if p.Usability.SampleWidth > 0 && p.Usability.SampleHeight > 0 {
		s.sampleWidth, s.sampleHeight = p.Usability.SampleWidth, p.Usability.SampleHeight
	}
}

// setUsability calculates the fields that describe the video.
//
// Parameters:
//   - p: the settings.
func (s *sequence) setUsability(p *Parameters) {
	u := &p.Usability
	// inRange returns a value, or a default if the value is not in the table.
	inRange := func(v, most, other int) int { return pick(v >= 0 && v <= most, v, other) }
	rgb := p.Format >= BGR
	s.overscan = pick(u.Overscan > 0 && u.Overscan <= 2, u.Overscan, 0)
	s.videoFormat = inRange(u.VideoFormat, 5, 5)
	s.fullRange = inRange(u.FullRange, 1, toInt(rgb)) != 0
	s.primaries = inRange(u.Primaries, 12, 2)
	s.transfer = inRange(u.Transfer, 18, 2)
	s.matrix = inRange(u.Matrix, 14, pick(rgb, 0, 2))
	if u.ChromaLocation > 0 && u.ChromaLocation <= 5 && s.chroma == chroma420 {
		s.chromaLocation = u.ChromaLocation
	}
	s.timing = p.TimeNum > 0 && p.TimeDen > 0
	if s.timing {
		s.units, s.scale, s.fixedRate = p.TimeNum, p.TimeDen*2, !p.VariableRate
	}
}

// defaultMatrices has the matrices of the standard. They are in the order of the matrices of a sequence.
var defaultMatrices = [8][]uint8{
	jvt4Intra[:], jvt4Inter[:], jvt4Intra[:], jvt4Inter[:], jvt8Intra[:], jvt8Inter[:], jvt8Intra[:], jvt8Inter[:],
}

// setMatrices selects the quantization matrices.
//
// Parameters:
//   - p: the settings.
func (s *sequence) setMatrices(p *Parameters) {
	switch s.matrixPreset {
	case MatrixFlat:
		for i := range s.matrices {
			s.matrices[i] = flatMatrix8[:]
		}
	case MatrixJVT:
		s.matrices = defaultMatrices
	case MatrixCustom:
		for i := range 4 {
			// The transforms of the encoder exchange rows and columns.
			s.matrices[i] = transpose(p.Matrices4[i][:], 4)
			s.matrices[i+4] = transpose(p.Matrices8[i][:], 8)
		}
		for i, m := range s.matrices {
			if bytes.IndexByte(m, 0) >= 0 {
				s.matrices[i] = defaultMatrices[i]
			}
		}
	}
}

// transpose exchanges the rows and the columns of a matrix.
//
// Parameters:
//   - m: the matrix.
//   - size: the number of rows.
func transpose(m []uint8, size int) []uint8 {
	out := make([]uint8, size*size)
	for i := range out {
		out[i] = m[i%size*size+i/size]
	}
	return out
}

// writeMatrix writes a quantization matrix.
//
// Parameters:
//   - w: gets the matrix.
//   - index: the matrix.
func (s *sequence) writeMatrix(w *bitWriter, index int) {
	size, scan := 16, scan4[0][:]
	if index >= 4 {
		size, scan = 64, scan8[0][:]
	}
	matrix, standard := s.matrices[index][:size], defaultMatrices[index][:size]
	previous := standard
	if index&2 != 0 {
		previous = s.matrices[index-2][:size]
	}
	if bytes.Equal(matrix, previous) {
		w.Flag(false)
		return
	}
	w.Flag(true)
	if bytes.Equal(matrix, standard) {
		w.signed(-8)
		return
	}
	// A special value tells that the last elements are equal.
	run := size
	for run > 1 && matrix[scan[run-1]] == matrix[scan[run-2]] {
		run--
	}
	if run < size && size-run < signedSize(int(int8(-matrix[scan[run]]))) {
		run = size
	}
	last := uint8(8)
	for _, at := range scan[:run] {
		w.signed(int(int8(matrix[at] - last)))
		last = matrix[at]
	}
	if run < size {
		w.signed(int(int8(-matrix[scan[run]])))
	}
}

// aspectRatios has the aspect ratios that have a number in the stream. The first one has the number 1.
var aspectRatios = [][2]int{
	{1, 1}, {12, 11}, {10, 11}, {16, 11}, {40, 33}, {24, 11}, {20, 11}, {32, 11}, {80, 33}, {18, 11}, {15, 11}, {64, 33}, {160, 99},
	{4, 3}, {3, 2}, {2, 1},
}

// write writes the sequence parameter set.
//
// Parameters:
//   - w: gets the data.
//   - depth: the number of bits in a sample.
func (s *sequence) write(w *bitWriter, depth int) {
	w.Bits(8, uint32(s.profile))
	w.flags(s.constraint0, s.constraint1, false, s.constraint3)
	w.Bits(4, 0)
	w.Bits(8, uint32(s.level))
	w.unsigned(s.id)
	if s.profile >= profileHigh {
		w.unsigned(int(s.chroma))
		if s.chroma == chroma444 {
			w.Flag(false) // The planes are not separate pictures.
		}
		w.numbers(depth-8, depth-8)
		w.Flag(s.lossless)
		w.Flag(s.intraHD)
		if s.intraHD {
			s.writeIntraMatrices(w)
		}
	}
	w.numbers(s.numberBits-4, s.pocType)
	if s.pocType == 0 {
		w.unsigned(s.pocBits - 4)
	}
	w.unsigned(s.references)
	w.Flag(false) // The numbers of the pictures have no gaps.
	w.numbers(s.width-1, s.height>>toInt(!s.progressive)-1)
	w.Flag(s.progressive)
	if !s.progressive {
		w.Flag(s.adaptiveFields)
	}
	w.Flag(true) // The direct prediction uses blocks of 8x8 pixels.
	cropped := s.crop != CropRectangle{}
	w.Flag(cropped)
	if cropped {
		shiftX := toInt(s.chroma == chroma420 || s.chroma == chroma422)
		shiftY := toInt(s.chroma == chroma420) + toInt(!s.progressive)
		w.numbers(s.crop.Left>>shiftX, s.crop.Right>>shiftX, s.crop.Top>>shiftY, s.crop.Bottom>>shiftY)
	}
	w.Flag(true)
	s.writeUsability(w)
	w.trail()
}

// writeIntraMatrices writes the matrices of a stream with AVC-Intra.
//
// Parameters:
//   - w: gets the data.
func (s *sequence) writeIntraMatrices(w *bitWriter) {
	s.writeMatrix(w, matrixIntraY)
	s.writeMatrix(w, matrixIntraC)
	s.writeMatrix(w, matrixIntraC)
	w.flags(false, false, false)
	s.writeMatrix(w, matrixIntraY+4)
	w.Flag(false)
	if s.chroma == chroma444 {
		for range 2 {
			s.writeMatrix(w, matrixIntraC+4)
			w.Flag(false)
		}
	}
}

// writeUsability writes the description of the video.
//
// Parameters:
//   - w: gets the data.
func (s *sequence) writeUsability(w *bitWriter) {
	w.Flag(s.sampleWidth > 0)
	if s.sampleWidth > 0 {
		number := 255
		for i, ratio := range aspectRatios {
			if ratio == [2]int{s.sampleWidth, s.sampleHeight} {
				number = i + 1
			}
		}
		w.Bits(8, uint32(number))
		if number == 255 {
			w.Bits(16, uint32(s.sampleWidth))
			w.Bits(16, uint32(s.sampleHeight))
		}
	}
	w.Flag(s.overscan != 0)
	if s.overscan != 0 {
		w.Flag(s.overscan == 2)
	}
	colors := s.primaries != 2 || s.transfer != 2 || s.matrix != 2
	signal := s.videoFormat != 5 || s.fullRange || colors
	w.Flag(signal)
	if signal {
		w.Bits(3, uint32(s.videoFormat))
		w.flags(s.fullRange, colors)
		if colors {
			w.Bits(8, uint32(s.primaries))
			w.Bits(8, uint32(s.transfer))
			w.Bits(8, uint32(s.matrix))
		}
	}
	w.Flag(s.chromaLocation != 0)
	if s.chromaLocation != 0 {
		w.numbers(s.chromaLocation, s.chromaLocation)
	}
	w.Flag(s.timing)
	if s.timing {
		w.Bits(32, s.units)
		w.Bits(32, s.scale)
		w.Flag(s.fixedRate)
	}
	w.Flag(s.hrdPresent)
	if s.hrdPresent {
		w.unsigned(0)
		w.Bits(4, uint32(s.hrd.rateScale))
		w.Bits(4, uint32(s.hrd.sizeScale))
		w.numbers(s.hrd.rateValue-1, s.hrd.sizeValue-1)
		w.Flag(s.hrd.constant)
		w.Bits(5, uint32(s.hrd.initialDelayLength-1))
		w.Bits(5, uint32(s.hrd.removalDelayLength-1))
		w.Bits(5, uint32(s.hrd.outputDelayLength-1))
		w.Bits(5, uint32(s.hrd.timeOffsetLength))
	}
	w.Flag(false)
	if s.hrdPresent {
		w.Flag(false)
	}
	w.flags(s.structurePresent, s.restriction)
	if s.restriction {
		w.Flag(true)
		w.numbers(0, 0, s.vectorBits, s.vectorBits, s.reorderFrames, s.bufferFrames)
	}
}

// newPictureSet returns the picture parameter set.
//
// Parameters:
//   - p: the settings.
//   - s: the sequence parameter set.
func newPictureSet(p *Parameters, s *sequence) *pictureSet {
	offset := 6 * (p.Depth - 8)
	quantizer := 26 + offset
	if p.Rate.Method != RateAverage && !p.Stitchable {
		quantizer = min(p.Rate.Quantizer, maxSpecQuantizer+offset)
	}
	return &pictureSet{
		id: s.id, sequence: s.id, cabac: p.CABAC, pictureOrder: p.AVCIntraClass == 0 && p.Interlaced,
		references: [2]int{p.References, 1}, weighted: p.Analysis.WeightedP > 0,
		bipredictWeights: 2 * toInt(p.Analysis.WeightedB), quantizer: quantizer, chromaQuantizerOffset: p.Analysis.ChromaOffset,
		constrainedIntra: p.ConstrainedIntra, transform8x8: p.Analysis.Transform8x8,
	}
}

// write writes the picture parameter set.
//
// Parameters:
//   - w: gets the data.
//   - s: the sequence parameter set.
//   - depth: the number of bits in a sample.
func (p *pictureSet) write(w *bitWriter, s *sequence, depth int) {
	w.numbers(p.id, p.sequence)
	w.flags(p.cabac, p.pictureOrder)
	w.numbers(0, p.references[0]-1, p.references[1]-1)
	w.Flag(p.weighted)
	w.Bits(2, uint32(p.bipredictWeights))
	w.signed(p.quantizer - 26 - 6*(depth-8))
	w.signed(0)
	w.signed(p.chromaQuantizerOffset)
	w.flags(true, p.constrainedIntra, false)
	matrices := !s.intraHD && s.matrixPreset != MatrixFlat
	if p.transform8x8 || matrices {
		w.flags(p.transform8x8, matrices)
		if matrices {
			s.writePictureMatrices(w, p.transform8x8)
		}
		w.signed(p.chromaQuantizerOffset)
	}
	w.trail()
}

// writePictureMatrices writes the matrices of the picture parameter set.
//
// Parameters:
//   - w: gets the data.
//   - large: also write the matrices for the 8x8 transform.
func (s *sequence) writePictureMatrices(w *bitWriter, large bool) {
	s.writeMatrix(w, matrixIntraY)
	s.writeMatrix(w, matrixIntraC)
	if s.intra4K {
		s.writeMatrix(w, matrixIntraC)
		w.flags(false, false, false)
	} else {
		// The matrices of the two chroma planes are equal.
		w.Flag(false)
		s.writeMatrix(w, matrixInterY)
		s.writeMatrix(w, matrixInterC)
		w.Flag(false)
	}
	if !large {
		return
	}
	s.writeMatrix(w, matrixIntraY+4)
	if s.intra4K {
		w.Flag(false)
	} else {
		s.writeMatrix(w, matrixInterY+4)
	}
	if s.chroma == chroma444 {
		s.writeMatrix(w, matrixIntraC+4)
		s.writeMatrix(w, matrixInterC+4)
		w.flags(false, false)
	}
}

// checkLevel compares the settings with the limits of the level. It returns true if they obey the limits.
//
// Parameters:
//   - p: the settings.
//   - s: the sequence parameter set.
//   - warn: gets a message for each limit that the settings do not obey, or nil.
func checkLevel(p *Parameters, s *sequence, warn func(message string)) bool {
	ok := true
	report := func(format string, args ...any) {
		ok = false
		if warn != nil {
			warn(fmt.Sprintf(format, args...))
		}
	}
	l := &level{}
	for i := range levels {
		if levels[i].number == p.Level {
			l = &levels[i]
		}
	}
	size := s.width * s.height
	buffer := size * s.bufferFrames
	factor := 4
	switch {
	case s.profile >= profileHigh422:
		factor = 16
	case s.profile == profileHigh10:
		factor = 12
	case s.profile == profileHigh:
		factor = 5
	}
	if l.size < size || l.size*8 < s.width*s.width || l.size*8 < s.height*s.height {
		report("frame MB size (%dx%d) > level limit (%d)", s.width, s.height, l.size)
	}
	if buffer > l.buffer {
		report("DPB size (%d frames, %d mbs) > level limit (%d frames, %d mbs)", s.bufferFrames, buffer, l.buffer/size, l.buffer)
	}
	check := func(name string, limit, v int) {
		if v > limit {
			report("%s (%d) > level limit (%d)", name, v, limit)
		}
	}
	check("VBV bitrate", l.bitrate*factor/4, p.Rate.BufferRate)
	check("VBV buffer", l.cpb*factor/4, p.Rate.BufferSize)
	check("MV range", l.vectorRange, p.Analysis.VectorRange)
	check("interlaced", toInt(!l.progressive), toInt(p.Interlaced))
	check("fake interlaced", toInt(!l.progressive), toInt(p.FakeInterlaced))
	if p.RateDen > 0 {
		check("MB rate", l.rate, int(int64(size)*int64(p.RateNum)/int64(p.RateDen)))
	}
	return ok
}

// matrixTables has the factors for the quantization. The first index is the number of the matrix.
type matrixTables struct {
	dequant4  [4][6][16]int32
	dequant8  [4][6][64]int32
	unquant4  [4][specQuantizers][16]int32
	unquant8  [4][specQuantizers][64]int32
	quant4    [4][specQuantizers][16]uint32
	quant8    [4][specQuantizers][64]uint32
	bias4     [4][specQuantizers][16]uint32
	bias8     [4][specQuantizers][64]uint32
	fullBias4 [4][specQuantizers][16]uint32 // The bias for the trellis.
	fullBias8 [4][specQuantizers][64]uint32
	// The offsets that remove small coefficients at quantizers above the standard. The second index is 0 for the luma with the
	// 4x4 transform, 1 for the luma with the 8x8 transform, 2 and 3 for the same with the chroma.
	emergency [extraQuantizers][4][64]uint32
}

// These are the factors for a flat matrix. The columns are for the positions of the coefficients.
var (
	dequant4Scales = [6][3]int32{{10, 13, 16}, {11, 14, 18}, {13, 16, 20}, {14, 18, 23}, {16, 20, 25}, {18, 23, 29}}
	quant4Scales   = [6][3]int32{
		{13107, 8066, 5243}, {11916, 7490, 4660}, {10082, 6554, 4194}, {9362, 5825, 3647}, {8192, 5243, 3355}, {7282, 4559, 2893},
	}
	quant8Columns  = [16]uint8{0, 3, 4, 3, 3, 1, 5, 1, 4, 5, 2, 5, 3, 1, 5, 1}
	dequant8Scales = [6][6]int32{
		{20, 18, 32, 19, 25, 24}, {22, 19, 35, 21, 28, 26}, {26, 23, 42, 24, 33, 31}, {28, 25, 45, 26, 35, 33},
		{32, 28, 51, 30, 40, 38}, {36, 32, 58, 34, 46, 43},
	}
	quant8Scales = [6][6]int32{
		{13107, 11428, 20972, 12222, 16777, 15481}, {11916, 10826, 19174, 11058, 14980, 14290},
		{10082, 8943, 15978, 9675, 12710, 11985}, {9362, 8228, 14913, 8931, 11984, 11259},
		{8192, 7346, 13159, 7740, 10486, 9777}, {7282, 6428, 11570, 6830, 9118, 8640},
	}
)

// quantizerLimits collects the quantizers that the factors do not permit.
type quantizerLimits struct {
	most         int32 // The largest factor.
	luma, chroma int   // The largest quantizers with a factor that is too large.
	zero         int   // The smallest quantizer with a factor of zero.
}

// fillMatrix calculates the factors for a matrix and a quantizer.
//
// Parameters:
//   - matrix: the number of the matrix.
//   - quantizer: the quantizer.
//   - shift: the difference between the shifts of the two transforms: -1 for 4x4, or 0 for 8x8.
//   - scales: the factors for the quantizers from 0 to 5.
//   - deadZone: the dead zone.
//   - quant, unquant, bias, fullBias: gets the factors.
func (l *quantizerLimits) fillMatrix(
	matrix, quantizer, shift int, scales []int32, deadZone int32, quant []uint32, unquant []int32, bias, fullBias []uint32,
) {
	divide := func(n, d int32) int32 { return (n + d>>1) / d }
	for i, scale := range scales {
		unquant[i] = int32(uint64(1) << (quantizer/6 + 16 + shift + 8) / uint64(scale))
		j := scale
		if s := quantizer/6 + shift; s <= 0 {
			j <<= -s
		} else {
			j = (j + 1<<(s-1)) >> s
		}
		quant[i] = uint32(uint16(j))
		if j == 0 {
			l.zero = min(l.zero, quantizer)
			continue
		}
		// The bias rounds to the nearest level, but the dead zone cannot be negative.
		fullBias[i] = uint32(1 << 15 / j)
		bias[i] = uint32(min(divide(deadZone<<10, j), 1<<15/j))
		if j > l.most {
			if matrix < 2 {
				l.luma = max(l.luma, quantizer)
			} else {
				l.chroma = max(l.chroma, quantizer)
			}
		}
	}
}

// initMatrices calculates the factors for the quantization, and the limits for the quantizer.
func (h *coder[P]) initMatrices() error {
	p, s := h.param, h.sps
	t := &matrixTables{}
	h.matrices = t
	deadZones := [4]int32{32 - int32(p.Analysis.DeadZone[1]), 32 - int32(p.Analysis.DeadZone[0]), 32 - 11, 32 - 21}
	depth := depthOf[P]()
	limits := quantizerLimits{most: int32(min(0xffff, 1<<(25-depth)-1)), luma: -1, chroma: -1, zero: maxQuantizer[P]() + 1}
	largeCount := 0
	if p.Analysis.Transform8x8 {
		largeCount = pick(s.chroma == chroma444, 4, 2)
	}
	var scales4 [4][6][16]int32
	var scales8 [4][6][64]int32
	divide := func(n, d int32) int32 { return (n + d>>1) / d }
	for q := range 6 {
		for list := range 4 {
			for i := range 16 {
				column, m := i&1+i>>2&1, int32(s.matrices[list][i])
				t.dequant4[list][q][i] = dequant4Scales[q][column] * m
				scales4[list][q][i] = divide(quant4Scales[q][column]*16, m)
			}
		}
		for list := range largeCount {
			for i := range 64 {
				column, m := quant8Columns[i>>1&12|i&3], int32(s.matrices[4+list][i])
				t.dequant8[list][q][i] = dequant8Scales[q][column] * m
				scales8[list][q][i] = divide(quant8Scales[q][column]*16, m)
			}
		}
	}
	for q := range maxQuantizerSpec[P]() + 1 {
		for i := range 4 {
			limits.fillMatrix(
				i, q, -1, scales4[i][q%6][:], deadZones[i], t.quant4[i][q][:], t.unquant4[i][q][:], t.bias4[i][q][:],
				t.fullBias4[i][q][:],
			)
		}
		for i := range largeCount {
			limits.fillMatrix(
				i, q, 0, scales8[i][q%6][:], deadZones[i], t.quant8[i][q][:], t.unquant8[i][q][:], t.bias8[i][q][:],
				t.fullBias8[i][q][:],
			)
		}
	}
	t.initEmergency(maxQuantizerSpec[P](), depth, p.Analysis.Transform8x8)
	if h.mb.lossless {
		return nil
	}
	return h.limitQuantizers(&limits)
}

// initEmergency calculates the offsets for the quantizers above the standard.
//
// Parameters:
//   - last: the largest quantizer of the standard.
//   - depth: the number of bits in a sample.
//   - large: the encoder uses the 8x8 transform.
func (t *matrixTables) initEmergency(last, depth int, large bool) {
	most := 1<<(7+depth) - 1
	for q := range extraQuantizers {
		for category := range 4 {
			size := 16
			if category&1 != 0 {
				if !large {
					continue
				}
				size = 64
			}
			for i := range size {
				threshold := pick(i > 0 && category >= 2, 0, extraQuantizers*2/3)
				var offset int
				switch {
				case q == extraQuantizers-1:
					// The last quantizer removes all coefficients.
					offset = most
				case q >= threshold:
					position := float64(q-threshold+1) / float64(extraQuantizers-threshold)
					start := float64(t.unquant4[matrixInterY][last][i&15])
					if size == 64 {
						start = float64(t.unquant8[matrixInterY][last][i])
					}
					bias := float64((float64(libm.Pow(2, position*extraQuantizers/10)*0.003) - 0.003) * start)
					offset = int(min(bias+0.5, float64(most)))
				}
				t.emergency[q][category][i] = uint32(offset)
			}
		}
	}
}

// limitQuantizers changes the limits of the rate control to quantizers that the factors permit.
//
// Parameters:
//   - l: the limits.
func (h *coder[P]) limitQuantizers(l *quantizerLimits) error {
	r := &h.param.Rate
	chroma := func(q int) int { return int(h.chromaQuantizer[min(q, maxQuantizerSpec[P]())]) }
	for chroma(r.QuantizerMin) <= l.chroma {
		r.QuantizerMin++
	}
	r.QuantizerMax = min(r.QuantizerMax, l.zero-1)
	r.QuantizerMin = max(r.QuantizerMin, l.luma+1)
	if !h.param.CABAC && h.sps.profile < profileHigh {
		// The baseline and main profiles do not have codes for very large levels.
		for chroma(r.QuantizerMax) <= 12 || r.QuantizerMax <= 12 {
			r.QuantizerMax++
		}
	}
	if r.QuantizerMin > r.QuantizerMax {
		return parameterError(fmt.Sprintf("impossible QP constraints for CQM (min=%d, max=%d)", r.QuantizerMin, r.QuantizerMax))
	}
	return nil
}

// loadMatrices reads the quantization matrices from a file. The format is the format of the reference encoder of the standard.
//
// Parameters:
//   - name: the name of the file.
func (p *Parameters) loadMatrices(name string) error {
	data, err := os.ReadFile(name)
	if err != nil {
		return fmt.Errorf("x264: can't open file '%s': %w", name, err)
	}
	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		lines[i], _, _ = strings.Cut(line, "#")
	}
	text := strings.Join(lines, "\n")
	p.Matrix = MatrixCustom
	for i, name := range [4]string{"INTRA4X4_LUMA", "INTER4X4_LUMA", "INTRA4X4_CHROMA", "INTER4X4_CHROMA"} {
		if err := parseMatrixList(text, name, p.Matrices4[i][:], defaultMatrices[i]); err != nil {
			return err
		}
	}
	names := []string{"INTRA8X8_LUMA", "INTER8X8_LUMA", "INTRA8X8_CHROMA", "INTER8X8_CHROMA"}
	for i, name := range names {
		if err := parseMatrixList(text, name, p.Matrices8[i][:], defaultMatrices[i+4]); err != nil {
			return err
		}
	}
	return nil
}

// parseMatrixList reads a matrix from the text of a file.
//
// Parameters:
//   - text: the text.
//   - name: the name of the matrix.
//   - matrix: gets the elements.
//   - standard: the matrix to use if the first element is zero.
func parseMatrixList(text, name string, matrix, standard []uint8) error {
	_, text, ok := strings.Cut(text, name)
	if !ok {
		copy(matrix, flatMatrix8[:])
		return nil
	}
	text = strings.TrimLeft(text, "UV")
	text, _, _ = strings.Cut(text, "INT")
	numbers := strings.FieldsFunc(text, func(r rune) bool { return r < '0' || r > '9' })
	if len(numbers) < len(matrix) && (len(numbers) == 0 || numbers[0] != "0") {
		return parameterError("not enough coefficients in list '" + name + "'")
	}
	for i := range matrix {
		v := -1
		fmt.Sscan(numbers[i], &v)
		if i == 0 && v == 0 {
			copy(matrix, standard)
			return nil
		}
		if v < 1 || v > 255 {
			return parameterError("bad coefficient in list '" + name + "'")
		}
		matrix[i] = uint8(v)
	}
	return nil
}
