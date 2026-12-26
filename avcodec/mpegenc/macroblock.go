// Encoding of macroblocks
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

// Ported to Go from libavcodec/mpegvideo_enc.c, libavcodec/ituh263enc.c, and libavcodec/h263.c in FFmpeg 9.1.

package mpegenc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// codingState is the state that each macroblock changes for the macroblock after it. When the encoder compares types, it
// puts back the state before each type.
type codingState struct {
	lastVectors [2][2]point // The vectors for the prediction. The first index is the direction.
	skipRun     int         // The number of macroblocks that were not written.
	lastMeans   [3]int      // The mean values of the last blocks for the prediction.
	statistics
	lastBits int  // The position of the last update of the statistics.
	skipped  bool // The macroblock has no data.
	qscale   int
	change   int // The change of the quantizer.

	escapeSize int // The number of bits for a level in the escape codes of Windows Media Video, or zero before the first code.
}

// statistics has the numbers of bits for the rate control with two passes.
type statistics struct {
	vectorBits, intraBits, interBits, otherBits int
	intraCount                                  int
}

// add adds the numbers of a different slice.
func (a *statistics) add(b *statistics) {
	a.vectorBits += b.vectorBits
	a.intraBits += b.intraBits
	a.interBits += b.interBits
	a.otherBits += b.otherBits
	a.intraCount += b.intraCount
}

// macroblock is the selected type of a macroblock with its vectors and its result.
type macroblock struct {
	mv         [2][4]point // The first index is the direction.
	vectorType vectorType
	directions directions
	intra      bool
	lastIndex  [maxBlocks]int // The position of the last coefficient in each block, or -1.
	interlaced bool           // The luma blocks have the rows of one field.
}

// writers has the output. A format uses the second and the third writer if it writes the data in partitions.
type writers [3]bitio.Writer

// len returns the number of bits.
func (w *writers) len() int { return w[0].Len() + w[1].Len() + w[2].Len() }

// trials has the state for the comparison of types.
type trials struct {
	before       codingState // The state before the macroblock.
	best         macroblock
	bestState    codingState
	bestScore    int
	index        int // The storage for the next type. The other storage has the best type.
	coefficients [2][maxBlocks]block
	writers      [2]writers
	pixels       []byte // The macroblock of the second storage. The first storage is in the picture.
}

// setQuantizer sets the quantizer and the values that depend on it.
//
// Parameters:
//   - qscale: the quantizer.
func (s *slice) setQuantizer(qscale int) {
	s.qscale = min(max(qscale, 1), 31)
	s.chromaQscale = s.qscale
	if s.chromaScales != nil {
		s.chromaQscale = int(s.chromaScales[s.qscale])
	}
	s.lumaScale, s.chromaScale = int(s.lumaMeanScales[s.qscale]), int(s.chromaMeanScales[s.chromaQscale])
}

// updateQuantizer selects the quantizer of a macroblock.
func (s *slice) updateQuantizer() {
	hasTrials := s.options.has(flagRateQuantizer)
	if !s.adaptive {
		if hasTrials {
			s.setQuantizer(s.qscale + s.change)
		}
		return
	}
	last := s.qscale
	s.lambda = s.lambdas[s.xy]
	s.lambda2 = (s.lambda*s.lambda + lambdaScale/2) >> lambdaShift
	if !hasTrials {
		s.change = s.qscales[s.xy] - last
		if s.family == familyH263 {
			s.change = min(max(s.change, -2), 2)
			if s.isMPEG4 && !s.intra {
				isOdd := s.change&1 != 0 || s.directions&moveDirect != 0
				if s.kind == avutil.PictureB && isOdd || s.vectorType == motion8x8 {
					s.change = 0
				}
			}
		}
	}
	s.setQuantizer(last + s.change)
}

// isInterlacedBetter compares blocks with the rows of the picture and blocks with the rows of one field.
//
// Parameters:
//   - source, prediction: the pixels of the macroblock. The prediction is nil for an intra macroblock.
func (s *slice) isInterlacedBetter(source, prediction []byte) bool {
	compare, stride := s.compareFields.difference[blocks.Size16], s.stride
	a, b := prediction, source
	bias := 400
	if prediction == nil {
		compare, a, b = s.compareFields.single[blocks.Size16], source, source
	} else if s.options.compareFields == compareVSSE {
		bias = 800
	}
	progressive := compare(s, a, b, stride, 8) + compare(s, a[8*stride:], b[8*stride:], stride, 8) - bias
	return progressive > 0 && progressive > compare(s, a, b, 2*stride, 8)+compare(s, a[stride:], b[stride:], 2*stride, 8)
}

// encodeMacroblock predicts, transforms, quantizes and writes a macroblock. The type and the vectors must be set.
//
// Parameters:
//   - v: the vector to write.
func (s *slice) encodeMacroblock(v point) {
	s.updateQuantizer()
	var skip [maxBlocks]bool
	if s.skipAll {
		for i := range skip {
			skip[i] = true
		}
	}
	source := &s.input
	prediction := []byte(nil)
	if !s.intra {
		s.predict()
		prediction = s.output.pixels(0, 0)
	}
	s.interlaced = s.options.flags.Has(avcodec.FlagFieldTransform) && s.isInterlacedBetter(source.pixels(0, 0), prediction)
	s.setPlaces(s.interlaced)

	count := s.blockCount
	if s.options.gray {
		count = 4
		skip[4], skip[5] = true, true
	}
	limit := 20 * s.qscale // Blocks with a smaller difference become zero.
	isQuiet := !s.intra && int(s.differences[s.xy]) < 2*s.qscale*s.qscale
	for i, place := range s.places[:count] {
		pixels := source.pixels(place.plane, place.offset)
		if s.intra {
			blocks.Read.Best(&s.coefficients[i], pixels, place.stride)
			continue
		}
		predicted := s.output.pixels(place.plane, place.offset)
		blocks.Subtract.Best(&s.coefficients[i], pixels, predicted, place.stride)
		if isQuiet && !skip[i] {
			skip[i] = sad8.Best(pixels, predicted, place.stride, 8) < limit
		}
	}
	s.quantizeMacroblock(&skip)
	if s.options.gray && s.intra {
		for i := 4; i < s.blockCount; i++ {
			s.lastIndex[i] = 0
			s.coefficients[i][0] = int16((1024 + s.chromaScale/2) / s.chromaScale)
		}
	}
	s.format.writeMacroblock(s, v)
}

// quantizeMacroblock transforms and quantizes the blocks of a macroblock.
//
// Parameters:
//   - skip: true for each block that becomes zero.
func (s *slice) quantizeMacroblock(skip *[maxBlocks]bool) {
	blocks := s.coefficients[:s.blockCount]
	shaping := s.options.noiseShaping != 0
	var original, weights [maxBlocks]block
	if shaping {
		copy(original[:], blocks)
		for i := range blocks {
			if !skip[i] {
				measureWeights(&weights[i], s.input.pixels(s.places[i].plane, s.places[i].offset), s.places[i].stride)
			}
		}
	}
	for i := range blocks {
		s.lastIndex[i] = -1
		if skip[i] {
			continue
		}
		last, overflow := s.quantize(s, &blocks[i], i, s.qscale)
		if overflow {
			s.limitLevels(&blocks[i], last)
		}
		s.lastIndex[i] = last
	}
	for i := range blocks {
		if shaping && !skip[i] {
			s.lastIndex[i] = s.refine(&blocks[i], &weights[i], &original[i], i, s.qscale)
		}
		if s.intra {
			continue
		}
		threshold := s.options.removeLuma
		if i > 3 {
			threshold = s.options.removeChroma
		}
		if threshold != 0 {
			s.removeSmall(i, threshold)
		}
	}
	if s.options.has(flagRatePattern) {
		for i := range blocks {
			if s.lastIndex[i] == -1 {
				s.codedScore[i] = math.MaxInt32 / 256
			}
		}
	}
	if s.alternateScan && !s.hasPlainQuantizer {
		s.correctLast(blocks)
	}
}

// correctLast finds the last coefficient of each block again. Some quantizers return an incorrect position.
//
// Parameters:
//   - blocks: the blocks.
func (s *slice) correctLast(blocks []block) {
	for i := range blocks {
		for last := &s.lastIndex[i]; *last > 0; *last-- {
			if blocks[i][s.scan.order[*last]] != 0 {
				break
			}
		}
	}
}

// removeSmall removes the coefficients of a block if only a small number of them is not zero, and all are 1 or -1.
//
// Parameters:
//   - i: the number of the block.
//   - threshold: the smallest score of a block that stays. If it is negative, the function can also remove the mean value.
func (s *slice) removeSmall(i, threshold int) {
	// weights has the score of a coefficient for the number of zeros before it.
	weights := [64]int8{
		3, 2, 2, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 1,
	}
	b, first, last := &s.coefficients[i], 1, &s.lastIndex[i]
	if threshold < 0 {
		first, threshold = 0, -threshold
	}
	if *last < first {
		return
	}
	score, run := 0, 0
	for position, j := range s.scan.order[:*last+1] {
		switch level := absolute(int(b[j])); {
		case level > 1:
			return
		case level == 0:
			run++
		case position >= first:
			score += int(weights[run])
			run = 0
		}
	}
	if score >= threshold {
		return
	}
	for _, j := range s.scan.order[first : *last+1] {
		b[j] = 0
	}
	*last = -1
	if b[0] != 0 {
		*last = 0
	}
}

// measureWeights measures how much noise the eye can see at each pixel. Noise is less visible near details.
//
// Parameters:
//   - weights: gets the results. A large weight permits more noise.
//   - pixels, stride: the pixels of the block.
func measureWeights(weights *block, pixels []byte, stride int) {
	for y := range 8 {
		for x := range 8 {
			sum, squares, count := 0, 0, 0
			for row := max(y-1, 0); row < min(y+2, 8); row++ {
				for _, v := range pixels[row*stride:][max(x-1, 0):min(x+2, 8)] {
					sum += int(v)
					squares += int(v) * int(v)
					count++
				}
			}
			weights[y*8+x] = int16(36 * squareRoot(uint32(count*squares-sum*sum)) / count)
		}
	}
}

// setType sets the type and the vectors of the macroblock.
//
// Parameters:
//   - kind: the type. It must have only one bit.
//
// It returns the vector to write. The vector is zero for types with more than one vector.
func (s *slice) setType(kind candidates) (v point) {
	t, xy := &s.vectors, s.xy
	s.intra, s.vectorType, s.directions = false, motion16x16, moveForward
	switch kind {
	case candidateIntra:
		s.intra, s.directions = true, 0
		s.mv[0][0] = point{}
		if s.wasIntra != nil {
			s.wasIntra[xy] = true
		}
	case candidateInter:
		return s.setVector(0, t.inter)
	case candidateSkipped:
		s.mv[0][0] = point{}
	case candidateInter4:
		s.vectorType = motion8x8
		for i, block := range s.blocks[:4] {
			s.mv[0][i] = s.current.vectors[block].point()
		}
	case candidateForward:
		return s.setVector(0, t.forward)
	case candidateBackward:
		s.directions = moveBackward
		return s.setVector(1, t.backward)
	case candidateBoth:
		s.directions = moveBoth
		s.setVector(0, t.bothForward)
		s.setVector(1, t.bothBackward)
	case candidateInterFields:
		s.setFieldVectors(0, &t.interFields, &t.interSelect)
	case candidateForwardFields:
		s.setFieldVectors(0, &t.bFields[0], &t.bSelect[0])
	case candidateBackwardFields:
		s.directions = moveBackward
		s.setFieldVectors(1, &t.bFields[1], &t.bSelect[1])
	case candidateBothFields:
		s.directions = moveBoth
		s.setFieldVectors(0, &t.bFields[0], &t.bSelect[0])
		s.setFieldVectors(1, &t.bFields[1], &t.bSelect[1])
	case candidateDirect, candidateDirectZero:
		s.directions = moveBoth | moveDirect
		if kind == candidateDirect {
			v = t.direct[xy].point()
		}
		s.setDirectVectors(v)
	}
	return v
}

// setVector copies the vector of a macroblock from a table.
//
// Parameters:
//   - direction: 0 for the previous picture and 1 for the next picture.
//   - table: the table.
func (s *slice) setVector(direction int, table []vector) point {
	s.mv[direction][0] = table[s.xy].point()
	return s.mv[direction][0]
}

// setFieldVectors copies the vectors of the two fields from the tables.
//
// Parameters:
//   - direction: refer to [slice.setVector].
//   - tables, selections: refer to [motionTables].
func (s *slice) setFieldVectors(direction int, tables *fieldVectors, selections *[2][]uint8) {
	s.vectorType = motionFields
	for i := range 2 {
		field := int(selections[i][s.xy])
		s.fieldSelect[direction][i] = field
		s.mv[direction][i] = tables[i][field][s.xy].point()
	}
}

// try encodes the macroblock with the current type, and keeps the result if it is better than the other types.
//
// Parameters:
//   - v: the vector to write.
func (s *slice) try(v point) {
	t := s.trials
	s.codingState = t.before
	index := t.index
	s.coefficients = &t.coefficients[index]
	for i := range s.bits {
		s.bits[i] = bitio.NewWriter(t.writers[index][i].Bytes())
	}
	picture := s.output
	if index == 1 {
		s.output = window{planes: [3][]byte{t.pixels, t.pixels[16*s.stride:], t.pixels[16*s.stride+8:]}}
	}
	s.encodeMacroblock(v)
	score := s.bits.len()
	if s.options.decision == decideRate {
		s.reconstruct()
		score = int(int32(score*s.lambda2 + s.measureError()<<lambdaShift))
	}
	s.output = picture
	t.writers[index] = s.bits
	if score < t.bestScore {
		t.bestScore = score
		t.index ^= 1
		t.best, t.bestState = s.macroblock, s.codingState
	}
}

// measureError compares the reconstructed macroblock with the source. Pixels outside the picture are not included.
func (s *slice) measureError() (sum int) {
	width, height := min(16, s.width-16*s.mbX), min(16, s.height-16*s.mbY)
	if width == 16 && height == 16 && s.chromaColumnShift == 1 {
		compare := &s.compareResult.difference
		return compare[blocks.Size16](s, s.input.pixels(0, 0), s.output.pixels(0, 0), s.stride, 16) +
			compare[blocks.Size8](s, s.input.pixels(1, 0), s.output.pixels(1, 0), s.chromaStride, 16>>s.chromaShift) +
			compare[blocks.Size8](s, s.input.pixels(2, 0), s.output.pixels(2, 0), s.chromaStride, 16>>s.chromaShift)
	}
	errors := s.measureSquares()
	return errors[0] + errors[1] + errors[2]
}

// measureSquares returns the sum of the squared errors of each plane. Pixels outside the picture are not included.
func (s *slice) measureSquares() (sums [3]int) {
	width, height := min(16, s.width-16*s.mbX), min(16, s.height-16*s.mbY)
	for i := range sums {
		a, b, stride := s.input.pixels(i, 0), s.output.pixels(i, 0), s.stride
		if i == 1 {
			width, height = width>>s.chromaColumnShift, height>>s.chromaShift
		}
		if i > 0 {
			stride = s.chromaStride
		}
		switch {
		case width == 16 && height == 16:
			sums[i] = sse16.Best(a, b, stride, 16)
		case width == 8 && height == 8:
			sums[i] = sse8.Best(a, b, stride, 8)
		default:
			for y := range height {
				for x, v := range a[y*stride:][:width] {
					sums[i] += square(int(v) - int(b[y*stride+x]))
				}
			}
		}
	}
	return sums
}

// trialOrder is the order in which the encoder tries the types.
var trialOrder = [...]candidates{
	candidateInter, candidateInterFields, candidateSkipped, candidateInter4, candidateForward, candidateBackward, candidateBoth,
	candidateForwardFields, candidateBackwardFields, candidateBothFields, candidateIntra,
}

// encodeBest tries all types of a macroblock and writes the best one.
//
// Parameters:
//   - kinds: the types.
func (s *slice) encodeBest(kinds candidates) {
	t := s.trials
	t.before, t.bestScore, t.index = s.codingState, math.MaxInt32, 0
	t.before.lastBits, t.before.skipped = 0, false
	output := s.bits
	for _, kind := range trialOrder {
		if kinds&kind != 0 {
			s.try(s.setType(kind))
		}
	}
	if s.options.has(flagRateQuantizer) && t.bestScore < math.MaxInt32 && t.best.vectorType == motion16x16 {
		s.tryQuantizers()
	}
	t.before.change = 0
	for _, kind := range [2]candidates{candidateDirect, candidateDirectZero} {
		if kinds&kind != 0 {
			s.try(s.setType(kind))
		}
	}
	if s.options.has(flagRateSkip) && !t.best.intra {
		s.trySkip()
	}

	bestIndex := t.index ^ 1
	s.macroblock, s.codingState = t.best, t.bestState
	s.coefficients = &t.coefficients[bestIndex]
	for i := range output {
		output[i].Join(&t.writers[bestIndex][i])
	}
	s.bits = output
	s.lastBits = s.bits[0].Len()
	s.updateMotion()
	if bestIndex == 1 {
		copyBlock(s.output.pixels(0, 0), t.pixels, s.stride, 16, 16)
		// In FFmpeg, this copies only the first 8 rows of the chroma for all formats.
		copyBlock(s.output.pixels(1, 0), t.pixels[16*s.stride:], s.chromaStride, 8, 8)
		copyBlock(s.output.pixels(2, 0), t.pixels[16*s.stride+8:], s.chromaStride, 8, 8)
	}
	if s.options.decision == decideBits {
		s.reconstruct()
	}
}

// copyBlock copies pixels.
//
// Parameters:
//   - dst, src: the pixels.
//   - stride: the distance between two rows.
//   - width, height: the size of the block.
func copyBlock(dst, src []byte, stride, width, height int) {
	for y := range height {
		copy(dst[y*stride:][:width], src[y*stride:])
	}
}

// tryQuantizers tries the best type again with quantizers near the current one.
func (s *slice) tryQuantizers() {
	t := s.trials
	keepsMeans := s.intra && s.predictedMeans != nil
	s.directions, s.vectorType, s.intra = t.best.directions, motion16x16, t.best.intra
	s.mv[0][0], s.mv[1][0] = t.best.mv[0][0], t.best.mv[1][0]
	changes := []int{-1, 1, -2, 2}
	if s.kind == avutil.PictureB {
		changes = changes[2:]
	}
	direction := 0
	if t.best.directions&moveBackward != 0 {
		direction = 1
	}
	last := t.before.qscale
	for _, change := range changes {
		qscale := last + change
		if qscale < s.options.smallestQuantizer || qscale > s.options.largestQuantizer {
			continue
		}
		t.before.change = change
		var means [6]int16
		var edges [6][16]int16
		if keepsMeans {
			for i, block := range s.blocks {
				means[i], edges[i] = s.predictedMeans[block], s.predictedEdges[block]
			}
		}
		s.try(s.mv[direction][0])
		if keepsMeans && t.bestState.qscale != qscale {
			for i, block := range s.blocks {
				s.predictedMeans[block], s.predictedEdges[block] = means[i], edges[i]
			}
		}
	}
}

// trySkip tries the best type without coefficients.
func (s *slice) trySkip() {
	t := s.trials
	coded := 0
	for _, last := range s.lastIndex[:6] {
		coded |= last
	}
	if coded == 0 {
		return
	}
	s.mv = t.best.mv
	v := point{}
	switch {
	case t.best.directions&moveDirect != 0:
		s.setDirectVectors(v)
	case t.best.directions&moveBackward != 0:
		v = s.mv[1][0]
	default:
		v = s.mv[0][0]
	}
	s.directions, s.vectorType, s.intra = t.best.directions, t.best.vectorType, false
	t.before.change = 0
	s.skipAll = true
	s.try(v)
	s.skipAll = false
}

// updateMotion saves the vectors of the macroblock. The other macroblocks and the direct mode use them.
func (s *slice) updateMotion() {
	if s.family != familyH263 || s.kind == avutil.PictureB {
		return
	}
	xy := s.xy
	s.current.skipped[xy] = s.skipped
	s.current.types[xy] = s.vectorType
	s.current.isIntra[xy] = s.intra
	switch {
	case s.vectorType == motion8x8:
	case s.intra:
		s.setBlockVectors(vector{})
	case s.vectorType == motion16x16:
		s.setBlockVectors(s.mv[0][0].vector())
	default:
		sum := s.mv[0][0].add(s.mv[0][1])
		s.setBlockVectors(point{sum.x>>1 | sum.x&1, sum.y}.vector()) // The unit of y is one row of a field.
		for i := range 2 {
			s.vectors.interFields[i][0][xy] = s.mv[0][i].vector()
		}
	}
}

// startRow moves to the first macroblock of a row.
//
// Parameters:
//   - y: the row.
func (s *slice) startRow(y int) {
	s.mbY = y
	s.setPosition(0)
}

// setPosition moves to a macroblock in the current row.
//
// Parameters:
//   - x: the column.
func (s *slice) setPosition(x int) {
	s.mbX = x
	s.xy = s.mbIndex(x, s.mbY)
	s.blocks = s.blockIndexes(x, s.mbY)
}

// setPixels moves the input and the output to the current macroblock.
func (s *slice) setPixels() {
	at := func(planes *[3]plane) (w window) {
		for i := range planes {
			w.planes[i] = planes[i].pixels
			x, y := 16*s.mbX, 16*s.mbY
			if i > 0 {
				x, y = x>>s.chromaColumnShift, y>>s.chromaShift
			}
			w.at[i] = planes[i].index(x, y)
		}
		return w
	}
	s.input, s.output = at(&s.current.source), at(&s.current.planes)
}

// startPacketIfNeeded writes the header of a packet before the current macroblock if the format or the user wants one.
func (s *slice) startPacketIfNeeded() {
	if !s.hasPackets {
		return
	}
	w := &s.bits[0]
	isFirst := s.startY == s.mbY && s.mbX == 0
	size, limit := (w.Len()+7)/8-s.packetStart, s.options.packetSize
	starts := limit > 0 && size >= limit && s.mbY+s.mbX > 0 || isFirst && s.mbY > 0
	if !s.format.startsPacket(s, starts) {
		return
	}
	if !isFirst {
		s.endPacket()
	}
	end := w.Len() / 8
	number := s.pictureNumber
	if s.startY != 0 {
		number = 0 // In FFmpeg, only the first slice knows the number.
	}
	if s.options.errorRate != 0 && s.packetX+s.packetY > 0 && (end+number+16+s.mbX+s.mbY)%(100/s.options.errorRate) == 0 {
		w.Truncate(s.packetStart) // The user wants a bitstream with errors.
		end = s.packetStart
	}
	s.format.startPacket(s)
	s.otherBits += s.takeBits()
	s.packetStart = end
	s.firstLine, s.packetX, s.packetY = true, s.mbX, s.mbY
}

// takeBits returns the number of bits since the last call.
func (s *slice) takeBits() int {
	last := s.lastBits
	s.lastBits = s.bits[0].Len()
	return s.lastBits - last
}

// endPacket completes a packet or a slice.
func (s *slice) endPacket() {
	s.format.endPacket(s)
	s.bits[0].Align()
	if !s.partitioned {
		s.otherBits += s.takeBits()
	}
}

// encode writes all macroblocks of the slice.
func (s *slice) encode() {
	s.lastBits = s.bits[0].Len()
	s.statistics, s.errors = statistics{}, [3]int{}
	s.lastMeans = [3]int{s.firstMean, s.firstMean, s.firstMean}
	s.skipRun, s.lastVectors, s.lastDirections = 0, [2][2]point{}, 0
	s.packetStart, s.packetX, s.packetY, s.firstLine = 0, 0, 0, true
	if s.partitioned {
		s.bits[1], s.bits[2] = bitio.NewWriter(s.bits[1].Bytes()), bitio.NewWriter(s.bits[2].Bytes())
	}
	for y := s.startY; y < s.endY; y += s.rowStep {
		s.startRow(y)
		s.setQuantizer(s.qscale)
		for x := range s.mbWidth {
			s.mbY = y // The format can change the position of the last macroblock.
			s.setPosition(x)
			s.setPixels()
			s.startPacketIfNeeded()
			if s.packetX == x && s.packetY+1 == y {
				s.firstLine = false
			}
			s.skipped, s.change = false, 0
			s.format.startMacroblock(s)
			s.encodeSelected(s.candidates[s.xy])
			s.finishMacroblock()
		}
	}
	s.format.endSlice(s)
	s.endPacket()
}

// encodeSelected writes the current macroblock.
//
// Parameters:
//   - kinds: the types to select from.
func (s *slice) encodeSelected(kinds candidates) {
	if kinds&(kinds-1) != 0 || s.options.has(flagRateQuantizer) {
		s.encodeBest(kinds)
		return
	}
	s.encodeMacroblock(s.setType(kinds))
	s.lastDirections = s.directions
	s.updateMotion()
	s.reconstruct()
}

// finishMacroblock updates the tables after a macroblock.
func (s *slice) finishMacroblock() {
	s.qscales[s.xy] = s.qscale
	if s.intra {
		s.vectors.inter[s.xy] = vector{}
	} else if s.wasIntra != nil && s.wasIntra[s.xy] {
		s.resetPrediction()
	}
	if s.options.flags.Has(avcodec.FlagPSNR) {
		for i, v := range s.measureSquares() {
			s.errors[i] += v
		}
	}
	if s.filtersEdges && s.keepsPicture {
		s.filterEdges()
	}
}

// resetPrediction removes the values that an intra macroblock wrote for the prediction of its neighbors.
func (s *slice) resetPrediction() {
	for _, i := range s.blocks {
		s.predictedMeans[i], s.predictedEdges[i] = 1024, [16]int16{}
	}
	if s.predictedPattern != nil {
		for _, i := range s.blocks[:4] {
			s.predictedPattern[i] = 0
		}
	}
	s.wasIntra[s.xy] = false
}
