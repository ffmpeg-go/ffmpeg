// Headers of VC-1 pictures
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

// Ported to Go from libavcodec/vc1.c in FFmpeg 9.1.

package vc1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// coding tells how a picture has its rows.
type coding uint8

// These are the values of [coding]. The values in the bitstream are the same.
const (
	progressive     coding = iota
	interlacedFrame        // A macroblock can have separate vectors and transforms for the two fields.
	twoFields              // The two fields are separate pictures.
)

// changeProfile tells which macroblocks have a different quantizer.
type changeProfile uint8

// These are the values of [changeProfile]. The values in the bitstream are the same.
const (
	changeFourEdges changeProfile = iota
	changeTwoEdges
	changeOneEdge
	changeAll
)

// overlapMode tells for which blocks of an I-picture the decoder makes the edges smooth.
type overlapMode uint8

// These are the values of [overlapMode]. The values in the bitstream are the same.
const (
	overlapNone overlapMode = iota
	overlapAll
	overlapSelected
)

// vectorMode is the precision of the vectors of a picture.
type vectorMode uint8

// These are the values of [vectorMode].
const (
	vectorHalfBilinear vectorMode = iota // Half pixels, with the average of the adjacent pixels.
	vectorQuarter
	vectorHalf
	vectorMixed        // Quarters of a pixel. A macroblock can have four vectors.
	vectorCompensation // A different code for the mode follows, and then a change of the brightness.
)

// vectorModes has the modes for the codes in the header. The first index is 1 for a small quantizer. The last two modes are only
// for P-pictures.
var vectorModes = [2][5]vectorMode{
	{vectorHalfBilinear, vectorQuarter, vectorHalf, vectorCompensation, vectorMixed},
	{vectorQuarter, vectorMixed, vectorHalf, vectorCompensation, vectorHalfBilinear},
}

// shortVectorModes is vectorModes for B-fields and for the second code of a P-picture.
var shortVectorModes = [2][4]vectorMode{
	{vectorHalfBilinear, vectorQuarter, vectorHalf, vectorMixed},
	{vectorQuarter, vectorMixed, vectorHalf, vectorHalfBilinear},
}

// header has the properties of a picture. In the advanced profile, a slice and the second field can have a header, too. The
// properties without a new value keep the old one.
type header struct {
	sequence
	codes *codeTables

	// The caller sets these fields before it reads a header.
	mbWidth, mbHeight, mbStride int // The height is a result in the advanced profile.
	isSecondField               bool
	hasFullHeader               bool // The header of the second field or of the slice repeats the header of the picture.
	isFirst                     bool // The header is the first one of the picture.
	stopsEarly                  bool // Only the first part of the header is necessary.

	kind             avutil.PictureType // This is [avutil.PictureBI] for a B-picture that has only intra macroblocks.
	coding           coding
	isSkipped        bool // The picture is a copy of the picture before it.
	isTopFirst       bool
	repeatsField     bool
	repeats          int // The number of times to show the picture again.
	fieldKinds       uint32
	isBottom         bool // The present field has the bottom rows.
	isReducedRange   bool
	roundsDown       bool // The prediction rounds down.
	timeFraction     int  // Refer to timeFractions.
	distance         int  // The number of pictures between a field and its reference.
	forwardDistance  int
	backwardDistance int
	isComplete       bool // There is no error in the header after the type of the picture. This is for the advanced profile.
	isX8             bool // The package intrax8 decodes the picture.

	quantizerIndex   int
	quantizer        int
	hasHalfStep      bool // The quantizer is larger by a half.
	isUniform        bool
	changesQuantizer bool // The quantizer can change in the picture.
	changeProfile    changeProfile
	changeEdge       int
	hasTwoLevels     bool // The macroblocks select one of two quantizers.
	otherQuantizer   int

	hasTwoReferences    bool // The vectors of a field can point to two fields.
	referenceIsOpposite bool // The one reference field has the other rows than the present field.
	rangeBitsX          int  // The number of bits of a vector.
	rangeBitsY          int
	rangeX, rangeY      int
	differenceRange     int  // Bit 0 is for longer horizontal differences, and bit 1 for vertical ones.
	hasMixedVectors     bool // A macroblock can have four vectors.
	hasQuarters         bool // The unit of vectors is a quarter of a pixel, and not a half.
	hasLongFilter       bool // The prediction uses a filter with four taps.
	hasFourVectors      bool // This is hasMixedVectors for interlaced frames.

	// These planes have the properties of the macroblocks.
	fourVectors  plane
	skipped      plane
	direct       plane
	forward      plane
	fieldBlocks  plane
	predictsRows plane // The prediction includes the first row or column of coefficients.
	smoothEdges  plane
	overlap      overlapMode

	vectorVLC      *bitio.VLC
	fieldVectorVLC *bitio.VLC
	patternVLC     *bitio.VLC
	modeVLC        *bitio.VLC
	twoPatternVLC  *bitio.VLC
	fourPatternVLC *bitio.VLC
	splitTable     int
	hasOneSplit    bool // All blocks of the picture have the same shape of the transforms.
	split          split
	chromaTable    int // The number of the table for the coefficients of chroma blocks and of all inter blocks.
	lumaTable      int
	meanTable      int

	brightness
}

// isIntra tells if the picture has only intra macroblocks.
func (h *header) isIntra() bool { return h.kind == avutil.PictureI || h.kind == avutil.PictureBI }

// isBackward tells if the picture is a B-picture, thus other pictures do not use it.
func (h *header) isBackward() bool { return h.kind == avutil.PictureB || h.kind == avutil.PictureBI }

// newPlanes makes the planes for a new size of the pictures.
func (h *header) newPlanes() {
	for _, p := range []*plane{
		&h.fourVectors, &h.skipped, &h.direct, &h.forward, &h.fieldBlocks, &h.predictsRows, &h.smoothEdges,
	} {
		*p = plane{bits: make([]uint8, h.mbStride*(h.mbHeight+1))}
	}
}

// The errors tell which part of a header is not correct.
var (
	errHeader    = picture.Invalid("picture header")
	errPlane     = picture.Invalid("plane of macroblock flags")
	errQuantizer = picture.Invalid("quantizer")
)

// readPlanes reads planes with a bit for each macroblock.
//
// Parameters:
//   - r: the header.
//   - planes: get the bits.
func (h *header) readPlanes(r *bitio.Reader, planes ...*plane) error {
	reader := planeReader{r: r, codes: h.codes, width: h.mbWidth, height: h.mbHeight, stride: h.mbStride}
	if h.coding == twoFields {
		reader.height >>= 1
	}
	for _, p := range planes {
		if !reader.read(p) {
			return errPlane
		}
	}
	return nil
}

// readFraction reads the position of a B-picture between its references.
//
// Parameters:
//   - r: the header.
func (h *header) readFraction(r *bitio.Reader) error {
	index := r.Bits(3)
	if index == 7 {
		index += r.Bits(4)
	}
	fraction := int(timeFractions[index])
	if fraction < 0 {
		return picture.Invalid("time of a B-picture")
	}
	h.timeFraction = fraction
	return nil
}

// readQuantizer reads the quantizer of the picture.
//
// Parameters:
//   - r: the header.
func (h *header) readQuantizer(r *bitio.Reader) error {
	const mostHalfSteps = 8
	h.quantizerIndex = int(r.Bits(5))
	if h.quantizerIndex == 0 {
		return errQuantizer
	}
	table := &quantizers[min(h.quantizerMode, 1)]
	h.quantizer = int(table[h.quantizerIndex])
	h.hasHalfStep = h.quantizerIndex <= mostHalfSteps && r.Flag()
	switch h.quantizerMode {
	case quantizerFromIndex:
		h.isUniform = h.quantizerIndex <= mostHalfSteps
	case quantizerFromHeader:
		h.isUniform = r.Flag()
	default:
		h.isUniform = h.quantizerMode == quantizerUniform
	}
	h.changesQuantizer = false
	return nil
}

// readQuantizerChanges reads which macroblocks have a different quantizer, and the difference.
//
// Parameters:
//   - r: the header.
func (h *header) readQuantizerChanges(r *bitio.Reader) {
	const onlyEdges, explicit = 2, 7
	if h.quantizerChanges == 0 {
		return
	}
	if h.quantizerChanges != onlyEdges {
		if h.changesQuantizer = r.Flag(); !h.changesQuantizer {
			return
		}
		switch h.changeProfile = changeProfile(r.Bits(2)); h.changeProfile {
		case changeOneEdge, changeTwoEdges:
			h.changeEdge = int(r.Bits(2))
		case changeAll:
			if h.hasTwoLevels = r.Flag(); !h.hasTwoLevels {
				h.hasHalfStep = false
				return
			}
		}
	}
	if difference := int(r.Bits(3)); difference == explicit {
		h.otherQuantizer = int(r.Bits(5))
	} else {
		h.otherQuantizer = h.quantizer + difference + 1
	}
}

// readSplit reads the shape of the transforms.
//
// Parameters:
//   - r: the header.
func (h *header) readSplit(r *bitio.Reader) {
	h.split = split8x8
	h.hasOneSplit = !h.hasSplits || r.Flag()
	if h.hasSplits && h.hasOneSplit {
		h.split = pictureSplits[r.Bits(2)]
	}
}

// setVectorRange sets the range of the vectors.
//
// Parameters:
//   - r: the header.
func (h *header) readVectorRange(r *bitio.Reader) {
	extra := 0
	if h.hasLongVectors {
		extra = readUnary(r, 0, 3)
	}
	h.rangeBitsX = extra + 9 + extra>>1
	h.rangeBitsY = extra + 8
	h.rangeX, h.rangeY = 1<<(h.rangeBitsX-1), 1<<(h.rangeBitsY-1)
}

// setVectorMode sets the precision of the vectors.
//
// Parameters:
//   - mode: the mode.
func (h *header) setVectorMode(mode vectorMode) {
	h.hasMixedVectors = mode == vectorMixed
	h.hasQuarters = mode == vectorQuarter || mode == vectorMixed
	h.hasLongFilter = mode != vectorHalfBilinear
}

// readShortMode reads the precision of the vectors of a B-picture, which has only two of the modes.
//
// Parameters:
//   - r: the header.
func (h *header) readShortMode(r *bitio.Reader) {
	mode := vectorHalfBilinear
	if r.Flag() {
		mode = vectorQuarter
	}
	h.setVectorMode(mode)
}

// isFine is 1 for a small quantizer, and 0 for others. It is the index of the tables for the modes of vectors.
func (h *header) isFine() int {
	if h.quantizer > 12 {
		return 0
	}
	return 1
}

// setSplitTable selects the table for the shape of the transforms.
func (h *header) setSplitTable() {
	h.splitTable = 0
	if h.quantizer > 4 {
		h.splitTable = 2 - h.isFine()
	}
}

// readProgressiveTables reads which tables the vectors and the patterns of a progressive picture have.
//
// Parameters:
//   - r: the header.
func (h *header) readProgressiveTables(r *bitio.Reader) {
	h.vectorVLC = h.codes.vector[r.Bits(2)]
	h.patternVLC = h.codes.pattern[r.Bits(2)]
}

// readFourVectors reads which macroblocks have four vectors.
//
// Parameters:
//   - r: the header.
func (h *header) readFourVectors(r *bitio.Reader) error {
	if h.hasMixedVectors {
		return h.readPlanes(r, &h.fourVectors)
	}
	h.fourVectors.isRaw = false
	clear(h.fourVectors.bits)
	return nil
}

// read reads the header of a picture of the simple and main profiles.
//
// Parameters:
//   - r: the header.
func (h *header) read(r *bitio.Reader) error {
	h.coding = progressive
	if h.hasInterpolation {
		r.Skip(1)
	}
	r.Skip(2) // The number of the picture.
	h.isReducedRange = h.hasReducedRange && r.Flag()
	switch {
	case r.Flag():
		h.kind = avutil.PictureP
	case h.mostBPictures > 0 && !r.Flag():
		h.kind = avutil.PictureB
		if err := h.readFraction(r); err != nil {
			return err
		}
		if h.timeFraction == 0 {
			h.kind = avutil.PictureBI
		}
	default:
		h.kind = avutil.PictureI
	}
	if h.isIntra() {
		r.Skip(7) // The quantity of data in the buffer of the decoder.
	}
	if h.stopsEarly {
		return nil
	}
	h.roundsDown = h.isIntra() || h.kind == avutil.PictureP && !h.roundsDown || h.kind == avutil.PictureB && h.roundsDown
	if r.Left() < 5 {
		return errHeader
	}
	if err := h.readQuantizer(r); err != nil {
		return err
	}
	h.readVectorRange(r)
	if h.hasSizeChanges && h.kind != avutil.PictureB {
		r.Skip(2) // The decoder does not use the smaller size, as FFmpeg.
	}
	h.isX8 = h.hasIntraX8 && h.isIntra() && r.Flag()
	if h.isFirst {
		h.brightness.next(h.isBackward())
	}
	if !h.isIntra() {
		if err := h.readInter(r); err != nil {
			return err
		}
	}
	if !h.isX8 {
		h.readCoefficientTables(r)
	}
	return nil
}

// readInter reads the part of the header for P-pictures and B-pictures of the simple and main profiles.
//
// Parameters:
//   - r: the header.
func (h *header) readInter(r *bitio.Reader) error {
	h.setSplitTable()
	if h.kind == avutil.PictureP {
		mode := vectorModes[h.isFine()][readUnary(r, 1, 4)]
		if mode == vectorCompensation {
			mode = shortVectorModes[h.isFine()][readUnary(r, 1, 3)]
			change := readChange(r)
			h.last.add(0, change)
			h.last.add(1, change)
		}
		h.setVectorMode(mode)
		if err := h.readFourVectors(r); err != nil {
			return err
		}
	} else {
		h.readShortMode(r)
		if err := h.readPlanes(r, &h.direct); err != nil {
			return err
		}
	}
	if err := h.readPlanes(r, &h.skipped); err != nil {
		return err
	}
	if h.kind == avutil.PictureP && r.Left() < 4 {
		return errHeader
	}
	h.readProgressiveTables(r)
	h.readQuantizerChanges(r)
	h.readSplit(r)
	return nil
}

// readCoefficientTables reads which tables the coefficients have.
//
// Parameters:
//   - r: the header.
func (h *header) readCoefficientTables(r *bitio.Reader) {
	h.chromaTable = readTernary(r)
	if h.isIntra() {
		h.lumaTable = readTernary(r)
	}
	h.meanTable = int(r.Bit())
}

// readKind reads the coding and the type of a picture of the advanced profile.
//
// Parameters:
//   - r: the header.
func (h *header) readKind(r *bitio.Reader) error {
	rows := progressive
	if h.isInterlaced {
		rows = coding(readTernary(r))
	}
	if !h.isFirst && (h.coding == twoFields) != (rows == twoFields) {
		return errHeader
	}
	h.coding = rows
	h.mbHeight = (h.stream.Height + 15) >> 4
	if rows == twoFields {
		h.mbHeight = (h.mbHeight + 1) &^ 1
		h.fieldKinds = r.Bits(3)
		h.kind, h.isComplete = fieldKind(h.fieldKinds>>1), false
		return nil
	}
	kinds := [5]avutil.PictureType{avutil.PictureP, avutil.PictureB, avutil.PictureI, avutil.PictureBI, avutil.PictureP}
	code := readUnary(r, 0, 4)
	h.kind, h.isComplete = kinds[code], false
	h.isSkipped = code == 4
	return nil
}

// fieldKind returns the type of one of the two fields.
//
// Parameters:
//   - code: bit 0 is for the field, and bit 1 tells if the picture is a B-picture.
func fieldKind(code uint32) avutil.PictureType {
	return [4]avutil.PictureType{avutil.PictureI, avutil.PictureP, avutil.PictureB, avutil.PictureBI}[code&3]
}

// secondKind returns the type of the second field.
func (h *header) secondKind() avutil.PictureType {
	return fieldKind(h.fieldKinds>>1&2 | h.fieldKinds&1)
}

// readAdvanced reads the header of a picture, of a slice, or of the second field in the advanced profile.
//
// Parameters:
//   - r: the header.
func (h *header) readAdvanced(r *bitio.Reader) error {
	h.hasTwoReferences = false
	h.isSkipped = false
	if h.isSecondField {
		if h.coding != twoFields {
			return errHeader
		}
		h.kind, h.isComplete = h.secondKind(), false
	}
	if !h.isSecondField || h.hasFullHeader {
		if err := h.readPictureLayer(r); err != nil || h.isSkipped {
			return err
		}
	}
	if h.coding == twoFields {
		h.isBottom = h.isTopFirst == h.isSecondField
	}
	if err := h.readQuantizer(r); err != nil {
		return err
	}
	if h.hasPostProcessing {
		r.Skip(2)
	}
	if h.stopsEarly {
		return nil
	}
	if h.isFirst {
		h.brightness.next(h.isBackward())
	}
	var err error
	switch h.kind {
	case avutil.PictureP:
		err = h.readForwardAdvanced(r)
	case avutil.PictureB:
		err = h.readBackwardAdvanced(r)
	default:
		err = h.readIntraAdvanced(r)
	}
	if err != nil {
		return err
	}
	if !h.isIntra() {
		h.readQuantizerChanges(r)
		h.readSplit(r)
	}
	h.readCoefficientTables(r)
	if h.isIntra() {
		h.readQuantizerChanges(r)
	} else if h.coding != progressive && !h.hasQuarters {
		h.rangeX <<= 1
		h.rangeY <<= 1
	}
	h.isComplete = true
	return nil
}

// readPictureLayer reads the first part of the header in the advanced profile, which is for the two fields.
//
// Parameters:
//   - r: the header.
func (h *header) readPictureLayer(r *bitio.Reader) error {
	if err := h.readKind(r); err != nil {
		return err
	}
	if h.hasPictureCounter {
		r.Skip(8)
	}
	switch {
	case !h.hasDisplayFlags:
		h.isTopFirst = true
	case h.isInterlaced:
		h.isTopFirst = r.Flag()
		h.repeatsField = r.Flag()
	default:
		h.repeats = int(r.Bits(2))
	}
	if h.isSkipped {
		return nil
	}
	h.roundsDown = r.Flag()
	if h.isInterlaced {
		r.Skip(1) // The type of the chroma samples.
	}
	if h.coding == twoFields {
		return h.readDistance(r)
	}
	if h.coding == progressive {
		if h.hasInterpolation {
			r.Skip(1)
		}
		if h.kind == avutil.PictureB {
			if err := h.readFraction(r); err != nil {
				return err
			}
			if h.timeFraction == 0 {
				h.kind = avutil.PictureBI
			}
		}
	}
	return nil
}

// readDistance reads the distance between the two fields and their references.
//
// Parameters:
//   - r: the header.
func (h *header) readDistance(r *bitio.Reader) error {
	const escape, most = 3, 16
	if !h.hasDistance {
		h.distance = 0
	} else if !h.isBackward() {
		h.distance = int(r.Bits(2))
		if h.distance == escape {
			h.distance += readUnary(r, 0, 14)
		}
		if h.distance > most {
			return picture.Invalid("distance to the reference")
		}
	}
	if h.isBackward() {
		if err := h.readFraction(r); err != nil {
			return err
		}
		h.forwardDistance = h.timeFraction * h.distance >> 8
		h.backwardDistance = max(h.distance-h.forwardDistance-1, 0)
	}
	return nil
}

// readIntraAdvanced reads the part of the header for intra pictures of the advanced profile.
//
// Parameters:
//   - r: the header.
func (h *header) readIntraAdvanced(r *bitio.Reader) error {
	h.fieldBlocks.isRaw = false
	if h.coding == interlacedFrame {
		if err := h.readPlanes(r, &h.fieldBlocks); err != nil {
			return err
		}
	}
	if err := h.readPlanes(r, &h.predictsRows); err != nil {
		return err
	}
	h.overlap = overlapNone
	if h.hasOverlap && h.quantizer <= 8 {
		h.overlap = overlapMode(readTernary(r))
		if h.overlap == overlapSelected {
			return h.readPlanes(r, &h.smoothEdges)
		}
	}
	return nil
}

// readDifferenceRange reads which differences of vectors have a larger range.
//
// Parameters:
//   - r: the header.
func (h *header) readDifferenceRange(r *bitio.Reader) {
	if h.hasLongDifferences {
		h.differenceRange = readUnary(r, 0, 3)
	}
}

// readForwardAdvanced reads the part of the header for P-pictures of the advanced profile.
//
// Parameters:
//   - r: the header.
func (h *header) readForwardAdvanced(r *bitio.Reader) error {
	if h.coding == twoFields {
		h.hasTwoReferences = r.Flag()
		if !h.hasTwoReferences {
			h.referenceIsOpposite = !r.Flag()
		}
	}
	h.readVectorRange(r)
	if h.isInterlaced {
		h.differenceRange = 0
		h.readDifferenceRange(r)
	}
	h.setSplitTable()
	if h.coding == interlacedFrame {
		h.hasFourVectors = r.Flag()
		if r.Flag() {
			change := readChange(r)
			h.last.add(0, change)
			h.last.add(1, change)
		}
		if err := h.readPlanes(r, &h.skipped); err != nil {
			return err
		}
		h.readFrameTables(r)
		if h.hasFourVectors {
			h.fourPatternVLC = h.codes.fourPattern[r.Bits(2)]
		}
		h.hasQuarters, h.hasLongFilter = true, true
		return nil
	}
	mode := vectorModes[h.isFine()][readUnary(r, 1, 4)]
	if mode == vectorCompensation {
		mode = shortVectorModes[h.isFine()][readUnary(r, 1, 3)]
		h.readCompensation(r)
	}
	h.setVectorMode(mode)
	if h.coding == twoFields {
		h.readFieldTables(r)
		return nil
	}
	if err := h.readFourVectors(r); err != nil {
		return err
	}
	if err := h.readPlanes(r, &h.skipped); err != nil {
		return err
	}
	h.readProgressiveTables(r)
	return nil
}

// readCompensation reads the change of the brightness of the references.
//
// Parameters:
//   - r: the header.
func (h *header) readCompensation(r *bitio.Reader) {
	if h.coding != twoFields {
		change := readChange(r)
		h.last.add(0, change)
		h.last.add(1, change)
		return
	}
	// Bit 0 is for the top field, and bit 1 for the bottom field.
	fields := 3
	if !r.Flag() {
		fields = 1 + int(r.Bit())
	}
	changes := [2]change{noChange, noChange}
	for field := range changes {
		if fields>>field&1 != 0 {
			changes[field] = readChange(r)
		}
	}
	if !h.isSecondField {
		h.last.add(0, changes[0])
		h.last.add(1, changes[1])
		return
	}
	// The reference with the other rows is the first field of the present picture.
	same, other := 0, 1
	if h.isBottom {
		same, other = 1, 0
	}
	h.current.set(other, changes[other])
	h.last.add(same, changes[same])
}

// readFrameTables reads which tables the macroblocks of an interlaced frame have.
//
// Parameters:
//   - r: the header.
func (h *header) readFrameTables(r *bitio.Reader) {
	hasFour := 0
	if h.hasFourVectors {
		hasFour = 1
	}
	h.modeVLC = h.codes.frameModes[hasFour][r.Bits(2)]
	h.fieldVectorVLC = h.codes.fieldVectors[0][r.Bits(2)]
	h.patternVLC = h.codes.interlacedPattern[r.Bits(3)]
	h.twoPatternVLC = h.codes.twoPattern[r.Bits(2)]
}

// readFieldTables reads which tables the macroblocks of a field have.
//
// Parameters:
//   - r: the header.
func (h *header) readFieldTables(r *bitio.Reader) {
	references, hasMixed := 0, 0
	if h.hasTwoReferences {
		references = 1
	}
	if h.hasMixedVectors {
		hasMixed = 1
	}
	h.modeVLC = h.codes.fieldModes[hasMixed][r.Bits(3)]
	h.fieldVectorVLC = h.codes.fieldVectors[references][r.Bits(2+references)]
	h.patternVLC = h.codes.interlacedPattern[r.Bits(3)]
	if h.hasMixedVectors {
		h.fourPatternVLC = h.codes.fourPattern[r.Bits(2)]
	}
}

// readBackwardAdvanced reads the part of the header for B-pictures of the advanced profile.
//
// Parameters:
//   - r: the header.
func (h *header) readBackwardAdvanced(r *bitio.Reader) error {
	if h.coding == interlacedFrame {
		if err := h.readFraction(r); err != nil {
			return err
		}
		if h.timeFraction == 0 {
			return errHeader
		}
	}
	h.readVectorRange(r)
	h.setSplitTable()
	switch h.coding {
	case twoFields:
		h.readDifferenceRange(r)
		h.setVectorMode(shortVectorModes[h.isFine()][readUnary(r, 1, 3)])
		if err := h.readPlanes(r, &h.forward); err != nil {
			return err
		}
		h.hasTwoReferences = true
		h.readFieldTables(r)
	case interlacedFrame:
		h.readDifferenceRange(r)
		r.Skip(1) // The flag for a change of the brightness, which is not permitted here.
		h.hasFourVectors = false
		h.setVectorMode(vectorQuarter)
		if err := h.readPlanes(r, &h.direct, &h.skipped); err != nil {
			return err
		}
		h.readFrameTables(r)
		h.fourPatternVLC = h.codes.fourPattern[r.Bits(2)]
	default:
		h.readShortMode(r)
		if err := h.readPlanes(r, &h.direct, &h.skipped); err != nil {
			return err
		}
		h.readProgressiveTables(r)
	}
	return nil
}
