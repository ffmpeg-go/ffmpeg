// Encoders for H.263, H.263+, Flash video, and RealVideo 1 and 2
// Copyright (c) 2000, 2001 Fabrice Bellard
// H.263+ support
// Copyright (c) 2001 Juan J. Sierralta P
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

// Ported to Go from libavcodec/ituh263enc.c, libavcodec/flvenc.c, libavcodec/rv10enc.c, and libavcodec/rv20enc.c in FFmpeg 9.1.

package mpegenc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/h263"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	for _, d := range []struct {
		name, longName string
		id             avcodec.ID
		options        []string
		new            func(*avcodec.Parameters, *avutil.Options) (avcodec.Encoder, error)
	}{
		{"h263", "H.263 / H.263-1996", avcodec.H263, []string{"obmc", "mb_info"}, newH263},
		{"h263p", "H.263+ / H.263-1998 / H.263 version 2", avcodec.H263P, []string{"umv", "aiv", "obmc", "structured_slices"}, newH263Plus},
		{"flv", "FLV / Sorenson Spark / Sorenson H.263 (Flash Video)", avcodec.FLV1, nil, newFlash},
		{"rv10", "RealVideo 1.0", avcodec.RV10, nil, newReal1},
		{"rv20", "RealVideo 2.0", avcodec.RV20, nil, newReal2},
	} {
		avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
			Descriptor: avcodec.Descriptor{
				Name: d.name, LongName: d.longName, ID: d.id, Type: avcodec.Video, Options: append(slices.Clone(optionNames), d.options...),
			},
			VideoSupport: avcodec.VideoSupport{
				PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P}, Ranges: []avutil.ColorRange{avutil.RangeLimited},
			},
			New: d.new,
		})
	}
}

// h263EscapeLength is the length of the code for a coefficient that is not in the tables and that has 8 bits.
const h263EscapeLength = 22

// These are the tables with the codes. H.263 does not have a different table for intra blocks.
var (
	h263Codes, advancedCodes, flashCodes runCodes
	advancedWrongRuns                    [2]lengthTable // The values of mpegtables.WrongRuns. Refer to [lengthTable] for the index.
)

// makeH263Codes calculates the tables with the codes for the coefficients.
var makeH263Codes = sync.OnceFunc(func() {
	makeH263Tables()
	h263Codes.fillPlain(&mpegtables.InterRunCodes, &mpegtables.InterRuns, &mpegtables.InterLevels, h263Escape)
	flashCodes.fillPlain(&mpegtables.InterRunCodes, &mpegtables.InterRuns, &mpegtables.InterLevels, flashEscape)
	advancedCodes.fillPlain(&mpegtables.AdvancedRunCodes, &mpegtables.AdvancedRuns, &mpegtables.AdvancedLevels, h263Escape)
	for last := range advancedWrongRuns {
		for i := range advancedWrongRuns[last] {
			advancedWrongRuns[last][i] = uint8(i/(2*maxLevel) + 1)
		}
	}
	for i, wrong := range mpegtables.WrongRuns {
		last, index := 0, int(mpegtables.AdvancedRuns[i])*2*maxLevel+maxLevel
		if i >= firstLastCode {
			last = 1
		}
		level := int(mpegtables.AdvancedLevels[i])
		advancedWrongRuns[last][index+level], advancedWrongRuns[last][index-level] = wrong, wrong
	}
})

// firstLastCode is the index of the first code for the last coefficient of a block in the tables of H.263.
const firstLastCode = 58

// fillPlain calculates the tables for a format in which all coefficients without a code have the same type of escape code.
//
// Parameters:
//   - codes, runs, levels: refer to [runCodes.fill].
//   - escape: makes the escape codes.
func (t *runCodes) fillPlain(codes *[mpegtables.H263CodeCount]mpegtables.Code, runs, levels *[mpegtables.H263CodeCount]uint8, escape escapeFunc) {
	t.fillEscapes(escape)
	for i, c := range codes {
		last, index, level := 0, int(runs[i])*2*maxLevel+maxLevel, int(levels[i])
		if i >= firstLastCode {
			last = 1
		}
		value := uint32(c.Bits) << 1 // The last bit is the sign.
		t.bits[last][index+level], t.bits[last][index-level] = value, value|1
		t.lengths[last][index+level], t.lengths[last][index-level] = c.Length+1, c.Length+1
	}
}

// h263Escape is the [escapeFunc] of H.263. A coefficient with more than 8 bits has 11 additional bits.
func h263Escape(last, run, level int) (code uint64, length int) {
	code = 3<<7 | uint64(last)<<6 | uint64(run)
	if absolute(level) < 128 {
		return code<<8 | uint64(level)&0xFF, h263EscapeLength
	}
	return code<<19 | 128<<11 | uint64(level)&0x1F<<6 | uint64(level>>5)&0x3F, h263EscapeLength + 11
}

// flashEscape is the [escapeFunc] of Flash video.
func flashEscape(last, run, level int) (code uint64, length int) {
	const start = 3
	if absolute(level) < 64 {
		return start<<15 | uint64(last)<<13 | uint64(run)<<7 | uint64(level)&0x7F, 22
	}
	return start<<19 | 1<<18 | uint64(last)<<17 | uint64(run)<<11 | uint64(level)&0x7FF, 26
}

// h263Video is the [format] of H.263. The types of the similar formats contain it.
type h263Video struct {
	plainFormat
	codes       *runCodes // The codes of the coefficients.
	rowsInGroup int       // The number of macroblock rows in a group of blocks. A packet can start only with a group.

	infoSize          int // The largest number of bytes between two positions in the information about macroblocks, or zero.
	lastInfo, newInfo int // The positions of the last two entries of the information.
	infoCount         int
}

// newH263Properties returns the properties that H.263 and the similar formats have.
//
// Parameters:
//   - f: the format.
func newH263Properties(f format) properties {
	makeH263Codes()
	p := properties{
		format: f, family: familyH263, lowDelay: true, progressive: true,
		lumaMeanScales: &mpeg12MeanScales[0], chromaMeanScales: &mpeg12MeanScales[0],
		vectorCosts: &h263VectorCosts, smallestRange: 16, scan: newScan(mpegtables.ZigzagOrder), unquantize: unquantizeH263,
		lengths: codeLengths{intra: h263Codes.runLengths(), inter: h263Codes.runLengths(), escape: h263EscapeLength},
		tables:  quantizerTables{minLevel: -127, maxLevel: 127},
	}
	p.tables.setFlatMatrices()
	return p
}

// newH263 makes an encoder for H.263.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newH263(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{options: readOptions(o), remake: newH263}
	h := &h263Video{codes: &h263Codes, infoSize: o.Int("mb_info", 0, 0, math.MaxInt32)}
	e.properties = newH263Properties(h)
	e.hasFourVectors, e.overlapsMotion = true, o.Bool("obmc", false)
	if err := checkH263Size(frames); err != nil {
		return nil, err
	}
	if h263.SizeCode(frames.Width, frames.Height) == 0 {
		return nil, fmt.Errorf("The specified picture size of %dx%d is not valid for the H.263 codec. "+
			"Valid sizes are 128x96, 176x144, 352x288, 704x576, and 1408x1152. Try H.263+.", frames.Width, frames.Height)
	}
	h.setGroups(frames.Height)
	e.parameters.ID = avcodec.H263
	if err := e.setUp(frames, o); err != nil {
		return nil, err
	}
	e.reduceAspect()
	return e, nil
}

// checkH263Size finds sizes that H.263 and H.263+ do not support.
//
// Parameters:
//   - frames: the format of the frames.
func checkH263Size(frames *avcodec.Parameters) error {
	if frames.Width > 2048 || frames.Height > 1152 {
		return errors.New("H.263 does not support resolutions above 2048x1152")
	}
	return checkMultiple(frames, 4)
}

// checkMultiple finds sizes that are not a multiple of a number.
//
// Parameters:
//   - frames: the format of the frames.
//   - number: the number. It must be a power of two.
func checkMultiple(frames *avcodec.Parameters, number int) error {
	if (frames.Width|frames.Height)&(number-1) != 0 {
		return fmt.Errorf("width and height must be a multiple of %d", number)
	}
	return nil
}

// setGroups selects the number of rows in a group of blocks.
//
// Parameters:
//   - height: the height of the pictures.
func (h *h263Video) setGroups(height int) {
	switch {
	case height <= 400:
		h.rowsInGroup = 1
	case height <= 800:
		h.rowsInGroup = 2
	default:
		h.rowsInGroup = 4
	}
}

// limitQuantizers implements [format].
func (h *h263Video) limitQuantizers(e *encoder) {
	e.limitChanges()
	e.replaceIfChanged(candidateInter4, candidateInter)
}

// writePictureHeader implements [format].
func (h *h263Video) writePictureHeader(s *slice) error {
	w := &s.bits[0]
	h.writeStart(s, frameTime(s.encoder, usualClock))
	w.Bits(3, uint32(h263.SizeCode(s.width, s.height)))
	w.Flag(s.kind == avutil.PictureP)
	w.Bits(2, 0) // Vectors do not point outside the picture, and there is no arithmetic coding.
	w.Flag(s.overlapsMotion)
	w.Flag(false) // There are no B-pictures.
	w.Bits(5, uint32(s.qscale))
	w.Flag(false) // There is only one stream.
	w.Flag(false) // There is no additional information.
	return nil
}

// pictureClock is the frame rate of the time in the header. The rate is 1800000 / ((1000 + code) * divisor).
type pictureClock struct{ code, divisor int }

// usualClock is the clock for 30000/1001 frames per second.
var usualClock = pictureClock{1, 60}

// frameTime returns the time of the current picture.
//
// Parameters:
//   - e: the encoder.
//   - clock: the unit of the time.
func frameTime(e *encoder, clock pictureClock) int64 {
	return avutil.Rescale(int64(e.pictureNumber), 1800000*int64(e.timeBase.Num),
		int64((1000+clock.code)*clock.divisor)*int64(e.timeBase.Den), avutil.RoundZero)
}

// writeStart writes the first part of the header of a picture.
//
// Parameters:
//   - s: the state of the slice.
//   - time: the time of the picture.
func (*h263Video) writeStart(s *slice, time int64) {
	w := &s.bits[0]
	w.Bits(22, 0x20)
	w.Bits(8, uint32(time))
	w.Flag(true)
	w.Bits(4, 0) // The header is not for H.261, and it has no commands for the screen.
}

// startsPacket implements [format].
func (h *h263Video) startsPacket(s *slice, wanted bool) bool {
	return wanted && s.mbX == 0 && s.mbY%h.rowsInGroup == 0
}

// startPacket implements [format].
func (h *h263Video) startPacket(s *slice) {
	h.startInfo(s)
	w := &s.bits[0]
	w.Bits(17, 1)
	w.Bits(5, uint32(s.mbY/h.rowsInGroup))
	h.writeGroupID(s)
	w.Bits(5, uint32(s.qscale))
	h.endInfo(s)
}

// writeGroupID writes the field that must be different if the headers of two pictures are different.
//
// Parameters:
//   - s: the state of the slice.
func (*h263Video) writeGroupID(s *slice) {
	id := uint32(0)
	if s.kind == avutil.PictureI {
		id = 1
	}
	s.bits[0].Bits(2, id)
}

// infoEntrySize is the size of an entry in the information about macroblocks.
const infoEntrySize = 12

// startInfo adds an entry to the information about macroblocks before a group of blocks if the last entry is not near.
//
// Parameters:
//   - s: the state of the slice.
func (h *h263Video) startInfo(s *slice) {
	if h.infoSize != 0 && s.bits[0].Len()/8-h.lastInfo >= h.infoSize {
		h.infoCount++
	}
}

// endInfo saves the position after the header of a group of blocks.
//
// Parameters:
//   - s: the state of the slice.
func (h *h263Video) endInfo(s *slice) { h.lastInfo = s.bits[0].Len() / 8 }

// startMacroblock implements [format]. It writes the position of the macroblock to the information for programs that divide the
// packet into smaller packets.
func (h *h263Video) startMacroblock(s *slice) {
	if h.infoSize == 0 {
		return
	}
	if s.macroblockInfo == nil {
		s.macroblockInfo = make([]byte, 0, s.mbCount*infoEntrySize)
		h.lastInfo, h.newInfo, h.infoCount = 0, 0, 0
	}
	position := s.bits[0].Len()
	if position/8-h.lastInfo >= h.infoSize {
		h.infoCount++
		h.lastInfo = h.newInfo
	}
	h.newInfo = position / 8
	h.infoCount = max(h.infoCount, 1)
	if size := h.infoCount * infoEntrySize; size <= cap(s.macroblockInfo) {
		s.macroblockInfo = s.macroblockInfo[:size]
	}
	predicted := s.predictVector(0)
	entry := binary.LittleEndian.AppendUint32(nil, uint32(position))
	entry = append(entry, byte(s.qscale), byte(s.mbY/h.rowsInGroup))
	entry = binary.LittleEndian.AppendUint16(entry, uint16(s.mbX+s.mbWidth*(s.mbY%h.rowsInGroup)))
	entry = append(entry, byte(predicted.x), byte(predicted.y), 0, 0)
	copy(s.macroblockInfo[len(s.macroblockInfo)-infoEntrySize:], entry)
}

// writeMacroblock implements [format].
func (h *h263Video) writeMacroblock(s *slice, v point) {
	if s.intra {
		h.writeIntra(s)
	} else {
		h.writeInter(s, v)
	}
}

// writeInter writes a macroblock that is not an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - v: the vector of the macroblock.
func (h *h263Video) writeInter(s *slice, v point) {
	h.writeInterWith(s, v, func(int) *runCodes { return h.codes }, func(w *bitio.Writer, v point) { writeVector(w, v, 1, h263VectorBits) }, false)
}

// writeInterWith writes a macroblock that is not an intra macroblock with the codes of a format.
//
// Parameters:
//   - s, v: refer to [h263Video.writeInter].
//   - selectCodes: returns the codes for the coefficients of a block. The parameter is the number of the block.
//   - writeVector: writes the difference of two vectors.
//   - keepsPattern: true if the pattern of the luma is not inverted when both chroma blocks have coefficients.
func (*h263Video) writeInterWith(s *slice, v point, selectCodes func(n int) *runCodes, writeVector func(w *bitio.Writer, v point), keepsPattern bool) {
	w, pattern := &s.bits[0], s.selectPattern(v)
	if pattern == 0 && v == (point{}) && s.change == 0 && s.vectorType == motion16x16 {
		w.Flag(true)
		s.otherBits++
		s.lastBits++
		return
	}
	w.Flag(false)
	chroma, luma := pattern&3, pattern>>2
	if !keepsPattern || chroma != 3 {
		luma ^= 15
	}
	kind := chroma
	if s.vectorType == motion8x8 {
		kind += typeBlocks
	}
	if s.change != 0 {
		kind += typeChange
	}
	mpegtables.InterTypeCodes[kind].Write(w)
	mpegtables.LumaPatternCodes[luma].Write(w)
	if s.change != 0 {
		w.Bits(2, changeCodes[s.change+2])
	}
	s.otherBits += s.takeBits()

	if s.vectorType == motion16x16 {
		writeVector(w, v.sub(s.predictVector(0)))
	} else {
		for i, block := range s.blocks[:4] {
			writeVector(w, s.current.vectors[block].point().sub(s.predictVector(i)))
		}
	}
	s.vectorBits += s.takeBits()
	for i, last := range s.lastIndex[:6] {
		if last >= 0 {
			writeCoefficients(w, &s.coefficients[i], &s.scan.order, 0, last, selectCodes(i))
		}
	}
	s.interBits += s.takeBits()
}

// writeIntra writes an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
func (h *h263Video) writeIntra(s *slice) {
	var means [6]int16
	pattern := 0
	if s.advancedIntra {
		pattern = h.predictMeans(s, &means)
	} else {
		pattern = s.codedBlocks(1)
	}
	w := &s.bits[0]
	h.writeIntraType(s, pattern)
	s.otherBits += s.takeBits()
	for i, last := range s.lastIndex[:6] {
		b := &s.coefficients[i]
		if s.advancedIntra {
			if last >= 0 && pattern>>(5-i)&1 != 0 {
				writeCoefficients(w, b, &s.scan.order, 0, last, &advancedCodes)
			}
			b[0] = means[i]
			continue
		}
		b[0] = min(max(b[0], 1), 254) // The other values are not possible in the bitstream.
		mean := uint32(b[0])
		if mean == 128 {
			mean = 255
		}
		w.Bits(8, mean)
		if last > 0 {
			writeCoefficients(w, b, &s.scan.order, 1, last, h.codes)
		}
	}
	s.intraBits += s.takeBits()
	s.intraCount++
}

// writeIntraType writes the type of an intra macroblock, the pattern of its blocks, and the change of the quantizer.
//
// Parameters:
//   - s: the state of the slice.
//   - pattern: refer to [slice.codedBlocks].
func (*h263Video) writeIntraType(s *slice, pattern int) {
	w := &s.bits[0]
	kind, codes := pattern&3, mpegtables.IntraTypeCodes[:]
	switch {
	case s.kind != avutil.PictureI:
		w.Flag(false)
		codes = mpegtables.InterTypeCodes[typeIntra:]
		if s.change != 0 {
			kind += typeChange
		}
	case s.change != 0:
		kind += 4
	}
	codes[kind].Write(w)
	if s.advancedIntra {
		w.Flag(false) // There is no prediction of the coefficients.
	}
	mpegtables.LumaPatternCodes[pattern>>2].Write(w)
	if s.change != 0 {
		w.Bits(2, changeCodes[s.change+2])
	}
}

// predictMeans subtracts the prediction from the mean value of each block and quantizes the result. This is for the advanced
// intra mode.
//
// Parameters:
//   - s: the state of the slice.
//   - means: gets the mean values that the decoder calculates.
//
// It returns the pattern of the blocks that have coefficients.
func (*h263Video) predictMeans(s *slice, means *[6]int16) (pattern int) {
	const unknown = 1024 // There is no intra block at this position.
	for i, at := range s.blocks {
		left, above := int(s.predictedMeans[at-1]), int(s.predictedMeans[at-s.predictionStride(i)])
		predicted := above
		if left != unknown {
			if predicted = left; above != unknown {
				predicted = (left + above) >> 1
			}
		}
		b, scale := &s.coefficients[i], s.meanScale(i)
		level := roundedDivide(int(b[0])-predicted, scale)
		if s.chromaScales == nil {
			level = min(max(level, -127), 127)
		}
		b[0] = int16(level)
		means[i] = int16(min(max((scale*level+predicted)|1, 0), 2047))
		s.predictedMeans[at] = means[i]
		pattern <<= 1
		if s.lastIndex[i] > 0 || s.lastIndex[i] == 0 && level != 0 {
			pattern |= 1
		}
	}
	return pattern
}

// h263Plus is the [format] of H.263+.
type h263Plus struct {
	h263Video
	clock             pictureClock
	alternatesCodes   bool // An inter block can use the codes for intra blocks.
	hasStructuredRows bool // A packet has the position of its first macroblock, and it can start at each macroblock.
}

// newH263Plus makes an encoder for H.263+. The parameters are the same as for [newH263].
func newH263Plus(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{options: readOptions(o), remake: newH263Plus}
	h := &h263Plus{h263Video: h263Video{codes: &h263Codes}, alternatesCodes: o.Bool("aiv", false), hasStructuredRows: o.Bool("structured_slices", false)}
	e.properties = newH263Properties(h)
	e.hasFourVectors, e.hasSlices, e.alternatesRounding = true, true, true
	e.unlimitedVectors, e.overlapsMotion = o.Bool("umv", false), o.Bool("obmc", false)
	e.unrestricted = e.unlimitedVectors || e.overlapsMotion || e.options.flags.Has(avcodec.FlagLoopFilter)
	if e.options.flags.Has(avcodec.FlagAdvancedIntra) {
		e.useAdvancedIntra()
		e.chromaScales = &mpegtables.ModifiedChromaScales
		e.tables.minLevel, e.tables.maxLevel = -2047, 2047
	}
	if err := checkH263Size(frames); err != nil {
		return nil, err
	}
	h.setGroups(frames.Height)
	e.parameters.ID = avcodec.H263P
	if err := e.setUp(frames, o); err != nil {
		return nil, err
	}
	h.hasStructuredRows = h.hasStructuredRows || len(e.slices) > 1
	h.setClock(e.timeBase)
	e.reduceAspect()
	return e, nil
}

// useAdvancedIntra selects the advanced intra mode. In this mode, the mean values have a prediction and a different scale.
func (p *properties) useAdvancedIntra() {
	p.advancedIntra, p.hasPrediction = true, true
	p.lumaMeanScales, p.chromaMeanScales = &mpegtables.DoubledScales, &mpegtables.DoubledScales
	p.lengths.intra = advancedCodes.runLengths()
}

// setClock selects the clock that is nearest to the frame rate.
//
// Parameters:
//   - timeBase: the time between two pictures.
func (h *h263Plus) setClock(timeBase avutil.Rational) {
	num, den, best := int64(timeBase.Num)*1800000, int64(timeBase.Den), int64(math.MaxInt32)
	h.clock = usualClock
	for code := range int64(2) {
		divisor := min(max((num+500*den)/((1000+code)*den), 1), 127)
		distance := num - (1000+code)*den*divisor
		if distance = int64(int32(max(distance, -distance))); distance < best {
			best, h.clock = distance, pictureClock{int(code), int(divisor)}
		}
	}
}

// writePictureHeader implements [format].
func (h *h263Plus) writePictureHeader(s *slice) error {
	const customSize, extended, fullHeader = 6, 7, 1
	w, time := &s.bits[0], frameTime(s.encoder, h.clock)
	h.writeStart(s, time)
	size, isCustom := uint32(h263.SizeCode(s.width, s.height)), false
	if size == 0 {
		size, isCustom = customSize, true
	}
	w.Bits(3, extended)
	w.Bits(3, fullHeader)
	w.Bits(3, size)
	w.Flag(h.clock != usualClock)
	w.Flag(s.unlimitedVectors)
	w.Flag(false) // There is no arithmetic coding.
	w.Flag(s.overlapsMotion)
	w.Flag(s.advancedIntra)
	w.Flag(s.filtersEdges)
	w.Flag(h.hasStructuredRows)
	w.Bits(2, 0) // The pictures refer only to the last picture, and all packets are necessary.
	w.Flag(h.alternatesCodes)
	w.Flag(s.chromaScales != nil)
	w.Flag(true)
	w.Bits(3, 0)
	kind := uint32(0)
	if s.kind == avutil.PictureP {
		kind = 1
	}
	w.Bits(3, kind)
	w.Bits(2, 0) // The size does not change.
	w.Flag(s.noRounding)
	w.Bits(2, 0)
	w.Flag(true)
	w.Flag(false) // There is only one stream.
	if isCustom {
		h.writeSize(s)
	}
	if h.clock != usualClock {
		w.Bits(1, uint32(h.clock.code))
		w.Bits(7, uint32(h.clock.divisor))
		w.Bits(2, uint32(time>>8))
	}
	if s.unlimitedVectors {
		w.Bits(2, 1)
	}
	if h.hasStructuredRows {
		w.Bits(2, 0)
	}
	w.Bits(5, uint32(s.qscale))
	w.Flag(false) // There is no additional information.
	if h.hasStructuredRows {
		w.Flag(true)
		s.mbX, s.mbY = 0, 0
		writePosition(s)
		w.Flag(true)
	}
	return nil
}

// writeSize writes the size of the picture and the shape of the pixels.
//
// Parameters:
//   - s: the state of the slice.
func (*h263Plus) writeSize(s *slice) {
	var aspect bitio.Writer
	h263.WriteAspect(&aspect, s.parameters.SampleAspect)
	length := aspect.Len()
	r := bitio.NewReader(aspect.Bytes())
	w := &s.bits[0]
	w.Bits(4, r.Bits(4))
	w.Bits(9, uint32(s.width>>2-1))
	w.Flag(true)
	w.Bits(9, uint32(s.height>>2))
	if length > 4 { // The shape does not have a code.
		w.Bits(16, r.Bits(16))
	}
}

// writePosition writes the number of the current macroblock.
//
// Parameters:
//   - s: the state of the slice.
func writePosition(s *slice) {
	length := 14
	for _, size := range [5]struct{ largest, length int }{{47, 6}, {98, 7}, {395, 9}, {1583, 11}, {6335, 13}} {
		if s.mbCount-1 <= size.largest {
			length = size.length
			break
		}
	}
	s.bits[0].Bits(length, uint32(s.mbX+s.mbWidth*s.mbY))
}

// startsPacket implements [format].
func (h *h263Plus) startsPacket(s *slice, wanted bool) bool {
	return wanted && (h.hasStructuredRows || h.h263Video.startsPacket(s, wanted))
}

// startPacket implements [format].
func (h *h263Plus) startPacket(s *slice) {
	if s.hasPrediction {
		s.resetNeighbors()
	}
	if !h.hasStructuredRows {
		h.h263Video.startPacket(s)
		return
	}
	w := &s.bits[0]
	w.Bits(17, 1)
	w.Flag(true)
	writePosition(s)
	if s.mbCount > 1583 {
		w.Flag(true)
	}
	w.Bits(5, uint32(s.qscale))
	w.Flag(true)
	h.writeGroupID(s)
}

// limitQuantizers implements [format].
func (h *h263Plus) limitQuantizers(e *encoder) { e.limitChanges() }

// writeMacroblock implements [format].
func (h *h263Plus) writeMacroblock(s *slice, v point) {
	if s.intra {
		h.writeIntra(s)
		return
	}
	write := func(w *bitio.Writer, v point) { writeVector(w, v, 1, h263VectorBits) }
	if s.unlimitedVectors {
		write = writeUnlimitedVector
	}
	h.writeInterWith(s, v, func(n int) *runCodes { return h.selectCodes(s, n) }, write, h.alternatesCodes)
}

// selectCodes returns the codes with the smallest number of bits for an inter block. The encoder can use the codes for intra
// blocks only if the decoder can detect them: with the wrong table, the decoder gets too many coefficients.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
func (h *h263Plus) selectCodes(s *slice, n int) *runCodes {
	if !h.alternatesCodes {
		return h.codes
	}
	b, last := &s.coefficients[n], s.lastIndex[n]
	usual, other, position, run := 0, 0, -1, 0
	for i, j := range s.scan.order[:last+1] {
		level := int(b[j])
		if level == 0 {
			run++
			continue
		}
		isLast := 0
		if i == last {
			isLast = 1
		}
		usual += s.lengths.inter.bits(&h.codes.lengths[isLast], run, level, h263EscapeLength)
		other += s.lengths.inter.bits(&advancedCodes.lengths[isLast], run, level, h263EscapeLength)
		position += s.lengths.inter.bits(&advancedWrongRuns[isLast], run, level, run+1)
		run = 0
	}
	if other < usual && position > 63 {
		return &advancedCodes
	}
	return h.codes
}

// writeUnlimitedVector writes the difference of two vectors that do not have a limit.
//
// Parameters:
//   - w: the output.
//   - v: the difference.
func writeUnlimitedVector(w *bitio.Writer, v point) {
	for _, value := range [2]int{v.x, v.y} {
		if value == 0 {
			w.Flag(true)
			continue
		}
		// After each bit of the number, the value 1 tells that there is one more bit. The code does not have the highest bit.
		size := uint(absolute(value))
		w.Flag(false)
		for i := bits.Len(size) - 2; i >= 0; i-- {
			w.Bits(2, uint32(size>>i&1<<1|1))
		}
		w.Flag(value < 0)
		w.Flag(false)
	}
	if v == (point{1, 1}) {
		w.Flag(true) // This prevents bits that are the same as a start code.
	}
}

// flash is the [format] of Flash video. It is H.263 with a different header.
type flash struct{ h263Video }

// newFlash makes an encoder for Flash video. The parameters are the same as for [newH263].
func newFlash(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{options: readOptions(o), remake: newFlash}
	f := &flash{}
	e.properties = newH263Properties(f)
	f.codes = &flashCodes
	e.hasFourVectors, e.unrestricted = true, true
	e.tables.minLevel, e.tables.maxLevel = -1023, 1023
	if frames.Width > math.MaxUint16 || frames.Height > math.MaxUint16 {
		return nil, errors.New("FLV does not support resolutions above 16bit")
	}
	e.options.packetSize = 0 // The format does not have packets.
	e.parameters.ID = avcodec.FLV1
	return e, e.setUp(frames, o)
}

// writePictureHeader implements [format].
func (*flash) writePictureHeader(s *slice) error {
	const byteSize, wordSize = 0, 1 // The size has two numbers with 8 or 16 bits.
	w := &s.bits[0]
	w.Bits(17, 1)
	w.Bits(5, 1) // The coefficients can have 11 bits.
	w.Bits(8, uint32(int64(s.pictureNumber)*30*int64(s.timeBase.Num)/int64(s.timeBase.Den)))
	size := byteSize
	if s.width > math.MaxUint8 || s.height > math.MaxUint8 {
		size = wordSize
	}
	for i, known := range [5][2]int{{352, 288}, {176, 144}, {128, 96}, {320, 240}, {160, 120}} {
		if known == [2]int{s.width, s.height} {
			size = 2 + i
		}
	}
	w.Bits(3, uint32(size))
	if size <= wordSize {
		w.Bits(8<<size, uint32(s.width))
		w.Bits(8<<size, uint32(s.height))
	}
	kind := uint32(0)
	if s.kind == avutil.PictureP {
		kind = 1
	}
	w.Bits(2, kind)
	w.Flag(true) // The decoder can use a filter after it.
	w.Bits(5, uint32(s.qscale))
	w.Flag(false) // There is no additional information.
	return nil
}

// real1 is the [format] of RealVideo 1. It is H.263 with a different header.
type real1 struct{ h263Video }

// newReal1 makes an encoder for RealVideo 1. The parameters are the same as for [newH263].
func newReal1(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{options: readOptions(o), remake: newReal1}
	e.properties = newH263Properties(&real1{h263Video{codes: &h263Codes}})
	if err := checkMultiple(frames, 16); err != nil {
		return nil, err
	}
	if size := frames.Width * frames.Height; size >= 1<<20 {
		return nil, fmt.Errorf("Encoding frames with %d (>= 4096) macroblocks: %w", size>>8, avutil.ErrUnsupported)
	}
	e.parameters.ID = avcodec.RV10
	return e, e.setUp(frames, o)
}

// writePictureHeader implements [format].
func (*real1) writePictureHeader(s *slice) error {
	w := &s.bits[0]
	w.Flag(true)
	w.Flag(s.kind == avutil.PictureP)
	w.Flag(false) // There are no B-pictures.
	w.Bits(5, uint32(s.qscale))
	w.Bits(12, 0) // The position of the first macroblock.
	w.Bits(12, uint32(s.mbCount))
	w.Bits(3, 0)
	return nil
}

// real2 is the [format] of RealVideo 2. It is H.263+ with a different header.
type real2 struct{ h263Video }

// newReal2 makes an encoder for RealVideo 2. The parameters are the same as for [newH263].
func newReal2(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{options: readOptions(o), remake: newReal2}
	e.properties = newH263Properties(&real2{h263Video{codes: &h263Codes}})
	e.useAdvancedIntra()
	e.chromaScales, e.filtersEdges = &mpegtables.ModifiedChromaScales, true
	if err := checkMultiple(frames, 4); err != nil {
		return nil, err
	}
	e.parameters.ID = avcodec.RV20
	return e, e.setUp(frames, o)
}

// writePictureHeader implements [format]. Only I-pictures use the advanced intra mode.
func (*real2) writePictureHeader(s *slice) error {
	w, e := &s.bits[0], s.encoder
	w.Bits(2, uint32(kindIndex(s.kind)))
	w.Flag(false)
	w.Bits(5, uint32(s.qscale))
	w.Bits(8, uint32(s.pictureNumber))
	s.mbX, s.mbY = 0, 0
	writePosition(s)
	w.Flag(s.noRounding)

	e.advancedIntra = s.kind == avutil.PictureI
	scales := &mpeg12MeanScales[0]
	if e.advancedIntra {
		scales = &mpegtables.DoubledScales
	}
	e.lumaMeanScales, e.chromaMeanScales = scales, scales
	return nil
}

// These formats have the usual packets of the encoder without a header.

// limitQuantizers implements [format].
func (*real1) limitQuantizers(*encoder) {}

// startsPacket implements [format].
func (*real1) startsPacket(_ *slice, wanted bool) bool { return wanted }

// startPacket implements [format].
func (*real1) startPacket(*slice) {}

// limitQuantizers implements [format].
func (*real2) limitQuantizers(*encoder) {}

// startsPacket implements [format].
func (*real2) startsPacket(_ *slice, wanted bool) bool { return wanted }

// startPacket implements [format].
func (*real2) startPacket(*slice) {}
