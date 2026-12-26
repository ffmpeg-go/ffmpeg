// State of the encoders of the MPEG family
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2004 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpegvideo_enc.c, libavcodec/mpegvideo.c, and libavcodec/motion_est.c in FFmpeg 9.1.

// Package mpegenc contains the encoders for MPEG-1, MPEG-2 and MPEG-4 video.
//
// The type encoder has the state that is the same for a picture, and the steps to encode a picture. The type slice has the
// state for a number of macroblock rows. A goroutine encodes each slice. The interface format has the parts that are different
// for each format.
package mpegenc

import (
	"sync"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/blocks"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

const (
	maxCode     = 7  // The largest code for the range of the vectors.
	maxBCount   = 16 // The largest number of B-pictures between two other pictures.
	maxSlices   = 32
	planeBorder = 32 // The number of pixels around each plane. Vectors can point to them.
)

// format is the part of an encoder that is different for each format of the bitstream.
type format interface {
	// startPicture prepares the header before the search for vectors.
	startPicture(e *encoder)
	// restorePicture removes the changes of startPicture. The encoder calls it before it encodes the same picture again.
	restorePicture(e *encoder)
	// limitQuantizers changes the quantizers of the macroblocks to values that the format permits.
	limitQuantizers(e *encoder)
	// writePictureHeader writes the header to the first slice.
	writePictureHeader(s *slice) error
	// startsPacket tells if a packet starts at the macroblock. The parameter wanted tells if the encoder needs a packet.
	startsPacket(s *slice, wanted bool) bool
	// startPacket writes the header of a packet and resets the prediction.
	startPacket(s *slice)
	// writeMacroblock writes the macroblock. The parameter v is its vector if it has only one.
	writeMacroblock(s *slice, v point)
	// endPacket writes the end of a packet, but does not align the output.
	endPacket(s *slice)
	// writeStuffing fills the output. The parameter count is the number of bytes.
	writeStuffing(w *bitio.Writer, count int)
}

// plainFormat has the methods of [format] for the formats that do not need them.
type plainFormat struct{}

func (plainFormat) startPicture(*encoder)    {}
func (plainFormat) restorePicture(*encoder)  {}
func (plainFormat) limitQuantizers(*encoder) {}
func (plainFormat) endPacket(*slice)         {}

// properties has the values that a format sets one time.
type properties struct {
	format             format
	h263               bool // The bitstream is similar to H.263.
	isMPEG4            bool
	mpegMatrix         bool // The quantizer uses a matrix.
	hasPackets         bool // The slices have more than one packet, or there is more than one slice.
	unrestricted       bool // The vectors can point outside the picture.
	alternatesRounding bool // The motion compensation of each second picture rounds down.
	lowDelay           bool // There are no B-pictures.
	hasDirect          bool // The format has the direct mode.
	partitioned        bool // The macroblocks have their data in different partitions.
	alternateScan      bool
	progressive        bool // All pictures are progressive.
	firstMean          int  // The mean value for the prediction of the first block, if the prediction uses the last block.

	lumaMeanScales, chromaMeanScales *[32]uint8 // The scale of the mean value for each quantizer.
	chromaScales                     *[32]uint8 // The quantizer of the chroma for each quantizer. Nil if it is the same.
	vectorCosts                      *vectorCostTable
	smallestRange                    int // The range of the vectors for a code is this number, shifted by the code.
	rangeLimit                       int // The vectors for which bestCode finds a code are smaller.

	tables     quantizerTables
	scan       *scanOrder
	lengths    codeLengths
	unquantize unquantizer
}

// plane is one plane of a picture with a border.
type plane struct {
	pixels        []byte
	origin        int // The index of the first pixel in the picture.
	stride        int
	width, height int // The size without the border. It contains only complete macroblocks.
}

// index returns the index of a pixel.
//
// Parameters:
//   - x, y: the position.
func (p *plane) index(x, y int) int { return p.origin + y*p.stride + x }

// at returns the pixels from a position.
//
// Parameters:
//   - x, y: the position.
func (p *plane) at(x, y int) []byte { return p.pixels[p.index(x, y):] }

// newPlane makes a plane.
//
// Parameters:
//   - width, height: the size. The border is not included.
func newPlane(width, height int) plane {
	stride := (width + 2*planeBorder + 31) &^ 31
	return plane{
		pixels: make([]byte, stride*(height+2*planeBorder)), origin: planeBorder*stride + planeBorder,
		stride: stride, width: width, height: height,
	}
}

// extend repeats the pixels at the edges.
//
// Parameters:
//   - width, height: the size of the area with correct pixels.
func (p *plane) extend(width, height int) {
	for y := range height {
		row := p.pixels[p.index(-planeBorder, y):][:p.stride]
		for x := range row[:planeBorder] {
			row[x] = row[planeBorder]
		}
		for x := planeBorder + width; x < len(row); x++ {
			row[x] = row[planeBorder+width-1]
		}
	}
	first, last := p.index(-planeBorder, 0), p.index(-planeBorder, height-1)
	for y := 1; y <= planeBorder; y++ {
		copy(p.pixels[first-y*p.stride:][:p.stride], p.pixels[first:])
	}
	for at := last + p.stride; at < len(p.pixels); at += p.stride {
		copy(p.pixels[at:][:p.stride], p.pixels[last:])
	}
}

// picture is a picture that the encoder gets or makes.
type picture struct {
	source [3]plane // The pixels from the user.
	planes [3]plane // The pixels that the decoder shows.

	vectors []vector     // The vectors of each block.
	types   []vectorType // The type of each macroblock.
	skipped []bool       // The macroblock has no data.
	isIntra []bool

	kind          avutil.PictureType // The type that the user or the encoder selected.
	pts           int64
	duration      int64
	quality       int // The Lagrange factor.
	number, coded int // The position in the order of the display and of the bitstream.
	intraScore    int // The number of macroblocks that are not similar to the last picture, plus one.
	topFieldFirst bool
	sideData      avutil.FrameDataList
	references    int
}

// encoder encodes pictures. The slices have a pointer to it.
type encoder struct {
	properties
	options    options
	parameters avcodec.Parameters
	messages   *avutil.Options // Gets the warnings.

	width, height                   int
	mbWidth, mbHeight, mbCount      int // The numbers of macroblocks.
	mbStride, blockStride           int // The distances between two rows in the tables of macroblocks and of 8x8 blocks.
	stride, chromaStride            int
	chromaShift                     uint // 1 if the chroma has half of the rows.
	blockCount                      int  // The number of blocks in a macroblock.
	vectorShift                     uint // The number of bits for the fraction in a vector.
	quarter                         bool // The unit of the vectors is a quarter of a pixel.
	intraOnly, adaptive, fixedScale bool
	hasPlainQuantizer, keepsAll     bool
	quantize                        quantizer
	compareFull, comparePre         comparer
	compareSub, compareFinal        comparer
	compareQuarter                  comparer // The method for full pixels with the flags of the method for fractions.
	compareFields                   compareSet
	compareResult, compareSkip      compareSet
	timeBase, frameRate             avutil.Rational
	slices                          []*slice
	rates                           *rateControl
	remake                          func(*avcodec.Parameters, *avutil.Options) (avcodec.Encoder, error) // Makes an encoder of the same type.

	// These fields are for the current picture.
	current, previous, next    *picture
	kind                       avutil.PictureType
	pictureNumber              int
	base                       quality
	forwardCode, backwardCode  int
	noRounding                 bool
	keepsPicture               bool // Other pictures or the user need the pixels.
	topFieldFirst              bool
	pastDistance               int // The time from the previous picture to this picture.
	referenceDistance          int // The time from the previous picture to the next picture.
	differenceSum, varianceSum int64
	headerBits                 int
	lambdas, qscales           []int // The values of each macroblock.
	candidates                 []candidates
	variances, differences     []uint16
	means                      []uint8
	wasIntra                   []bool // Nil if the format does not use the last blocks for the prediction.
	vectors                    motionTables
	noiseOffsets               [2][64]int

	pipeline
}

// quality has the quantizer and the Lagrange factors.
type quality struct {
	qscale, lambda, lambda2 int
}

// slice encodes a number of macroblock rows.
type slice struct {
	*encoder
	startY, endY int

	codingState
	macroblock
	lambda, lambda2        int
	chromaQscale           int
	lumaScale, chromaScale int    // The scale of the mean value.
	mbX, mbY, xy           int    // The position and the index of the macroblock.
	blocks                 [6]int // The indexes of the blocks.
	firstLine              bool   // The macroblocks above are not in the same packet.
	quarterFilter          blocks.QuarterFilter
	fieldSelect            [2][2]int
	lastDirections         directions
	packetX, packetY       int // The first macroblock of the packet.
	packetStart            int // The position of the packet in the output.
	skipAll                bool
	acPrediction           bool
	bits                   writers
	input, output          window // The pixels of the macroblock from the user and for the decoder.
	places                 [8]blockPlace
	coefficients           *[8]block
	codedScore             [8]int
	border                 []byte
	trials                 *trials
	motion                 motionSearch
	noise                  denoiser
	errors                 [3]int
	predictedMeans         []int16 // The mean values of the blocks. Nil if the format does not need them.
	predictedEdges         [][16]int16
	searchCodes            [2]int // The codes for the range of the vectors of the two directions. The search uses them for the costs.
}

// mbIndex returns the index of a macroblock in the tables. The tables have more rows and columns at the edges.
//
// Parameters:
//   - x, y: the position.
func (e *encoder) mbIndex(x, y int) int { return (y+1)*e.mbStride + 1 + x }

// blockIndexes returns the indexes of the blocks of a macroblock in the tables with 8x8 blocks. The chroma is after the luma.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (e *encoder) blockIndexes(x, y int) [6]int {
	origin := e.blockStride + 4
	first := origin + 2*y*e.blockStride + 2*x
	chroma := origin + 2*e.mbHeight*e.blockStride + x
	return [6]int{
		first, first + 1, first + e.blockStride, first + e.blockStride + 1,
		chroma + (y+1)*e.mbStride, chroma + (y+e.mbHeight+2)*e.mbStride,
	}
}

// blockTableSize returns the number of elements in a table with 8x8 blocks.
func (e *encoder) blockTableSize() int {
	return e.blockStride + 4 + (2*e.mbHeight+1)*e.blockStride + 2*(e.mbHeight+2)*e.mbStride
}

// smallestCode returns the smallest code for a vector.
//
// Parameters:
//   - v: one coordinate of the vector.
func (e *encoder) smallestCode(v int) int {
	code := 1
	for limit := e.smallestRange << 1; code < maxCode && (v < -limit || v >= limit); limit <<= 1 {
		code++
	}
	return code
}

// warn adds a message for the user.
//
// Parameters:
//   - message: the text.
func (e *encoder) warn(message string) { e.messages.Warnings = append(e.messages.Warnings, message) }

// allocate makes the tables and the slices.
//
// Parameters:
//   - count: the number of slices.
func (e *encoder) allocate(count int) {
	size := (e.mbHeight + 3) * e.mbStride
	e.lambdas, e.qscales = make([]int, size), make([]int, size)
	e.candidates, e.means = make([]candidates, size), make([]uint8, size)
	e.variances, e.differences = make([]uint16, size), make([]uint16, size)
	e.vectors = newMotionTables(size, e.options.bPictures > 0, e.isMPEG4 || e.options.flags.Has(avcodec.FlagFieldMotion))
	hasPrediction := e.isMPEG4
	if hasPrediction {
		e.wasIntra = make([]bool, size)
	}
	e.slices = make([]*slice, count)
	for i := range e.slices {
		s := &slice{
			encoder: e, startY: (e.mbHeight*i + count/2) / count, endY: (e.mbHeight*(i+1) + count/2) / count,
			coefficients: new([8]block), trials: &trials{pixels: make([]byte, 32*e.stride)},
		}
		s.motion.scratch = make([]byte, 64*e.stride)
		s.motion.stride = [3]int{e.stride, e.chromaStride, e.chromaStride}
		s.motion.halfPelFunction = e.fractionSearch()
		if hasPrediction {
			s.predictedMeans = make([]int16, e.blockTableSize())
			s.predictedEdges = make([][16]int16, e.blockTableSize())
			for i := range s.predictedMeans {
				s.predictedMeans[i] = 1024
			}
		}
		if e.options.noiseReduction != 0 {
			s.noise.offsets = &e.noiseOffsets
		}
		e.slices[i] = s
	}
}

// fractionSearch selects the function that finds the fraction of a vector.
func (e *encoder) fractionSearch() func(p *probe) {
	switch {
	case e.quarter:
		return finishQuarter
	case e.options.compareSub == compareSAD && e.options.compareFull == compareSAD && e.options.compareFinal == compareSAD:
		return finishHalfSAD
	}
	return finishHalf
}

// run calls a function for each slice. The calls run at the same time.
//
// Parameters:
//   - f: the function.
func (e *encoder) run(f func(s *slice)) {
	if len(e.slices) == 1 {
		f(e.slices[0])
		return
	}
	var group sync.WaitGroup
	for _, s := range e.slices {
		group.Go(func() { f(s) })
	}
	group.Wait()
}

// newPicture makes a picture, or uses the memory of a picture that the encoder does not need.
func (e *encoder) newPicture() *picture {
	if last := len(e.unused) - 1; last >= 0 {
		p := e.unused[last]
		e.unused = e.unused[:last]
		*p = picture{
			source: p.source, planes: p.planes, vectors: p.vectors, types: p.types, skipped: p.skipped, isIntra: p.isIntra,
		}
		clear(p.vectors)
		return p
	}
	size := len(e.candidates)
	p := &picture{
		vectors: make([]vector, e.blockTableSize()), types: make([]vectorType, size),
		skipped: make([]bool, size), isIntra: make([]bool, size),
	}
	for i := range 3 {
		width, height := 16*e.mbWidth, 16*e.mbHeight
		if i > 0 {
			width, height = width/2, height>>e.chromaShift
		}
		p.source[i], p.planes[i] = newPlane(width, height), newPlane(width, height)
	}
	return p
}

// release tells that a user of a picture does not need it.
//
// Parameters:
//   - p: the picture. It can be nil.
func (e *encoder) release(p *picture) {
	if p == nil {
		return
	}
	if p.references--; p.references == 0 {
		e.unused = append(e.unused, p)
	}
}
