// MPEG-4 video encoder
// Copyright (c) 2000,2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videoenc.c and libavcodec/mpeg4video.c in FFmpeg 9.1.

package mpegenc

import (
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

// largestClock is the largest number of time units in one second.
const largestClock = math.MaxUint16

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "mpeg4", LongName: "MPEG-4 part 2", ID: avcodec.MPEG4, Type: avcodec.Video,
			Options: append(slices.Clone(optionNames), "profile", "level", "data_partitioning", "alternate_scan", "mpeg_quant"),
		},
		VideoSupport: avcodec.VideoSupport{
			PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P}, RateLimit: largestClock,
			Ranges: []avutil.ColorRange{avutil.RangeLimited}, Location: avutil.ChromaLeft,
		},
		New: newMPEG4,
	})
}

// These are the start codes that only MPEG-4 has.
const (
	startObject       = 0x100
	startLayer        = 0x120
	startSession      = 0x1B0
	startVideoGroup   = 0x1B3
	startVisualObject = 0x1B5
	startVideoPicture = 0x1B6
	startStuffing     = 0x1C3
)

// These values are between the partitions of a packet.
const (
	markMeans, markMeansSize   = 0x6B001, 19 // In an I-picture.
	markMotion, markMotionSize = 0x1F001, 17
)

// These are the types of video objects and the versions of the standard.
const (
	objectSimple, versionSimple     = 1, 1
	objectAdvanced, versionAdvanced = 17, 5
)

// The code of a coefficient that does not have a different code starts with these 9 bits. It has 30 bits.
const (
	escapeStart  = 0b0000011_11
	escapeLength = 30
)

// mpeg4 is the [format] of MPEG-4.
type mpeg4 struct {
	plainFormat
	usesMatrix    bool // The quantizer uses a matrix.
	hasPartitions bool // The packets of I-pictures and P-pictures have three partitions.
	profile       avcodec.Grade
	level         avcodec.Grade
	timeBits      int // The number of bits for the time in a second.

	time, lastTime       int64 // The time of the current picture and of the last picture that is not a B-picture.
	seconds, lastSeconds int64 // The full seconds of these times.
}

// runCodes has the codes for the coefficients. Refer to [lengthTable] for the index in a table. The first tables are for a
// coefficient that is not the last one in its block, and the second tables are for the last one.
type runCodes struct {
	bits    [2][maxLevel * 2 * maxLevel]uint32
	lengths [2]lengthTable
	escape  escapeFunc // Returns the code for a coefficient that is too large for the tables.

	// This is the start of the code for a coefficient with the length zero. Only the formats of Microsoft use it.
	escapeBits   uint32
	escapeLength uint8
}

// escapeFunc returns the code for a coefficient that has no shorter code, and the length of the code.
//
// Parameters:
//   - last: 1 for the last coefficient of a block, or 0.
//   - run: the number of zeros before the coefficient.
//   - level: the coefficient.
type escapeFunc func(last, run, level int) (code uint64, length int)

// These are the tables with the codes.
var (
	mpeg4Intra, mpeg4Inter runCodes
	lumaMeanLengths        [512]uint8 // The number of bits for each difference of the mean value. The index is the difference plus 256.
)

// makeMPEG4Tables calculates the tables of the format.
var makeMPEG4Tables = sync.OnceFunc(func() {
	makeH263Tables()
	mpeg4Intra.fill(&mpegtables.IntraRunCodes, &mpegtables.IntraRuns, &mpegtables.IntraLevels, 67)
	mpeg4Inter.fill(&mpegtables.InterRunCodes, &mpegtables.InterRuns, &mpegtables.InterLevels, 58)
	for i := range lumaMeanLengths {
		size := bits.Len(uint(absolute(i - 256)))
		length := int(mpegtables.LumaMeanCodes[size].Length) + size
		if size > 8 {
			length++ // There is an additional bit after a large difference.
		}
		lumaMeanLengths[i] = uint8(length)
	}
})

// fill calculates the tables.
//
// A coefficient without a code has one of three other codes. The first one subtracts the largest level that has a code for the
// same run. The second one subtracts the longest run that has a code for the same level. The third one can write all values.
//
// Parameters:
//   - codes, runs, levels: the codes with their numbers of zeros and their coefficients.
//   - firstLast: the index of the first code for the last coefficient of a block.
func (t *runCodes) fill(codes *[mpegtables.H263CodeCount]mpegtables.Code, runs, levels *[mpegtables.H263CodeCount]uint8, firstLast int) {
	// set writes the code of a coefficient and of its negative value. The last bit of a code is the sign.
	set := func(last, run, level int, code uint32, length int) {
		index := run*2*maxLevel + maxLevel
		t.bits[last][index+level], t.bits[last][index-level] = code, code|1
		t.lengths[last][index+level], t.lengths[last][index-level] = uint8(length), uint8(length)
	}
	t.fillEscapes(mpeg4Escape)

	const escapeLevel, escapeRun = 0b0000011_0, 0b0000011_10
	var longest [2][maxLevel]int // For each level.
	largest, current := 0, 0     // The largest level for the current run.
	// The codes with the same run have increasing levels, and the codes with the same level have increasing runs.
	for i := mpegtables.H263CodeCount - 1; i >= 0; i-- {
		last, run, level := 0, int(runs[i]), int(levels[i])
		if i >= firstLast {
			last = 1
		}
		code, length := uint32(codes[i].Bits)<<1, int(codes[i].Length)+1
		set(last, run, level, code, length)
		if longest[last][level] == 0 {
			longest[last][level] = run + 1
		}
		long := run + longest[last][level]
		if long < 64 && length+9 < int(t.lengths[last][long*2*maxLevel+maxLevel+level]) {
			set(last, long, level, escapeRun<<length|code, length+9)
		}
		if run != current || largest == 0 {
			largest, current = level, run
		}
		set(last, run, level+largest, escapeLevel<<length|code, length+8)
	}
}

// fillEscapes writes the codes for the coefficients that have no shorter code to the tables.
//
// Parameters:
//   - escape: makes the codes.
func (t *runCodes) fillEscapes(escape escapeFunc) {
	t.escape = escape
	for last := range 2 {
		for i := range t.lengths[last] {
			if run, level := i/(2*maxLevel), i%(2*maxLevel)-maxLevel; level != 0 {
				code, length := escape(last, run, level)
				t.bits[last][i], t.lengths[last][i] = uint32(code), uint8(length)
			}
		}
	}
}

// runLengths returns the lengths of the codes.
func (t *runCodes) runLengths() runLengths { return runLengths{&t.lengths[0], &t.lengths[1]} }

// mpeg4Escape is the [escapeFunc] of MPEG-4.
func mpeg4Escape(last, run, level int) (code uint64, length int) {
	return escapeStart<<21 | uint64(last)<<20 | uint64(run)<<14 | 1<<13 | uint64(level)&0xFFF<<1 | 1, escapeLength
}

// newMPEG4 makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
func newMPEG4(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
	if frames.Width >= 1<<13 || frames.Height >= 1<<13 {
		return nil, errors.New("dimensions too large for MPEG-4")
	}
	makeMPEG4Tables()
	e := &encoder{options: readOptions(o), remake: newMPEG4}
	m := &mpeg4{usesMatrix: o.Bool("mpeg_quant", false), hasPartitions: o.Bool("data_partitioning", false)}
	flags := e.options.flags
	e.properties = properties{
		format: m, family: familyH263, isMPEG4: true, hasB: true, hasRanges: true, predictsNextPacket: true,
		hasSlices: true, hasFourVectors: true, hasPrediction: true, usualBuffer: usualMPEG4Buffer,
		mpegMatrix: m.usesMatrix, unrestricted: true, alternatesRounding: true, hasDirect: true,
		lowDelay:       e.options.bPictures == 0,
		progressive:    !flags.Has(avcodec.FlagFieldTransform) && !flags.Has(avcodec.FlagFieldMotion),
		lumaMeanScales: &mpegtables.MPEG4LumaScales, chromaMeanScales: &mpegtables.MPEG4ChromaScales,
		vectorCosts: &h263VectorCosts, smallestRange: 16, scan: newScan(mpegtables.ZigzagOrder), unquantize: unquantizeH263,
		lengths: codeLengths{
			intra: mpeg4Intra.runLengths(), inter: mpeg4Inter.runLengths(),
			lumaDC: &lumaMeanLengths, escape: escapeLength,
		},
	}
	t := &e.tables
	t.minLevel, t.maxLevel = -2048, 2047
	t.setFlatMatrices()
	if m.usesMatrix {
		t.intraMatrix, t.interMatrix = mpegtables.MPEG4IntraMatrix, mpegtables.MPEG4InterMatrix
		if e.unquantize = unquantizeMPEG2; flags.Has(avcodec.FlagBitExact) {
			e.unquantize = unquantizeExact
		}
	}
	if o.Bool("alternate_scan", false) {
		e.alternateScan, e.progressive, e.scan = true, false, newScan(mpegtables.AlternateOrder)
	}
	m.setGrade(e, o)
	e.parameters.ID = avcodec.MPEG4
	if err := e.setUp(frames, o); err != nil {
		return nil, err
	}
	e.reduceAspect()
	if e.timeBase.Den > largestClock {
		return nil, fmt.Errorf("timebase %d/%d not supported by MPEG 4 standard, the maximum admitted value for the timebase denominator is %d",
			e.timeBase.Num, e.timeBase.Den, largestClock)
	}
	m.timeBits = max(bits.Len(uint(e.timeBase.Den-1)), 1)
	if flags.Has(avcodec.FlagGlobalHeader) {
		var w bitio.Writer
		m.writeVisualObject(e, &w)
		m.writeLayer(e, &w)
		e.parameters.Extradata = w.Bytes()
	}
	return e, nil
}

// setGrade reads the profile and the level from the options.
//
// Parameters:
//   - e: the encoder.
//   - o: the options.
func (m *mpeg4) setGrade(e *encoder, o *avutil.Options) {
	const unknown = -99
	profile := avutil.Choice(o, "profile", unknown, map[string]int{
		"unknown": unknown, "mpeg4_sp": 0, "mpeg4_core": 2, "mpeg4_main": 3, "mpeg4_asp": 15,
	})
	level := o.NamedInt("level", unknown, math.MinInt32, math.MaxInt32, map[string]int{"unknown": unknown})
	if profile != unknown {
		m.profile = avcodec.KnownGrade(profile)
	}
	if level != unknown {
		m.level = avcodec.KnownGrade(level)
	}
	e.parameters.Profile, e.parameters.Level = m.profile, m.level
}

// isAdvanced tells if the video needs the advanced simple profile.
//
// Parameters:
//   - e: the encoder.
func (m *mpeg4) isAdvanced(e *encoder) bool { return e.options.bPictures != 0 || e.quarter }

// startPicture implements [format].
func (m *mpeg4) startPicture(e *encoder) {
	m.time = e.current.pts * int64(e.timeBase.Num)
	if e.kind == avutil.PictureB {
		e.pastDistance = int(uint16(int64(e.referenceDistance) - (m.lastTime - m.time)))
	} else {
		e.referenceDistance = int(uint16(m.time - m.lastTime))
		m.lastTime = m.time
		m.lastSeconds, m.seconds = m.seconds, floorDivide(m.time, int64(e.timeBase.Den))
	}
	e.partitioned = m.hasPartitions && e.kind != avutil.PictureB
}

// restorePicture implements [format].
func (m *mpeg4) restorePicture(e *encoder) {
	m.seconds = m.lastSeconds
	m.lastTime = m.time - int64(e.referenceDistance)
}

// floorDivide divides two numbers and rounds down.
//
// Parameters:
//   - a, b: the numbers. The parameter b must be positive.
func floorDivide(a, b int64) int64 {
	if a < 0 {
		a -= b - 1
	}
	return a / b
}

// limitQuantizers implements [format]. The quantizer cannot change in all types of macroblocks. In a B-picture, the quantizer
// can change only by 2, and not in the direct mode.
func (m *mpeg4) limitQuantizers(e *encoder) {
	e.limitChanges()
	e.replaceIfChanged(candidateInter4, candidateInter)
	if e.kind != avutil.PictureB {
		return
	}
	count := 0
	for i := range e.mbCount {
		count += e.qscales[e.h263Position(i)] & 1
	}
	odd := 0
	if 2*count > e.mbCount {
		odd = 1
	}
	for i := range e.mbCount {
		q := &e.qscales[e.h263Position(i)]
		if *q&1 != odd {
			*q++
		}
		*q = min(*q, 31)
	}
	e.replaceIfChanged(candidateDirect, candidateBoth)
}

// alignMPEG4 fills the last byte with a zero and ones. If the last byte is full, it adds a byte.
//
// Parameters:
//   - w: the output.
func alignMPEG4(w *bitio.Writer) {
	size := 8 - w.Len()&7
	w.Bits(size, 1<<(size-1)-1)
}

// writeVisualObject writes the header with the profile and the level.
//
// Parameters:
//   - e: the encoder.
//   - w: the output.
func (m *mpeg4) writeVisualObject(e *encoder, w *bitio.Writer) {
	const advancedProfile, videoObject = 15, 1
	profile := 0
	if m.isAdvanced(e) {
		profile = advancedProfile
	}
	grade := m.profile.Or(profile)<<4 | m.level.Or(1)
	version := uint32(versionSimple)
	if grade>>4 == advancedProfile {
		version = versionAdvanced
	}
	w.Bits(32, startSession)
	w.Bits(8, uint32(grade))
	w.Bits(32, startVisualObject)
	w.Flag(true)
	w.Bits(4, version)
	w.Bits(3, 1) // The priority.
	w.Bits(4, videoObject)
	w.Flag(false) // There is no information about the video signal.
	alignMPEG4(w)
}

// writeLayer writes the header with the format of the pictures.
//
// Parameters:
//   - e: the encoder.
//   - w: the output.
func (m *mpeg4) writeLayer(e *encoder, w *bitio.Writer) {
	object, version := uint32(objectSimple), uint32(versionSimple)
	if m.isAdvanced(e) {
		object, version = objectAdvanced, versionAdvanced
	}
	w.Bits(32, startObject)
	w.Bits(32, startLayer)
	w.Flag(false) // Some pictures refer to other pictures.
	w.Bits(8, object)
	w.Flag(true)
	w.Bits(4, version)
	w.Bits(3, 1) // The priority.
	h263.WriteAspect(w, e.parameters.SampleAspect)
	w.Flag(true)
	w.Bits(2, 1) // The format of the chroma.
	w.Flag(e.lowDelay)
	w.Flag(false) // There is no information about the buffer of the decoder.
	w.Bits(2, 0)  // The shape is a rectangle.
	w.Flag(true)
	w.Bits(16, uint32(e.timeBase.Den))
	w.Flag(true)
	w.Flag(false) // The frame rate is not constant.
	w.Flag(true)
	w.Bits(13, uint32(e.width))
	w.Flag(true)
	w.Bits(13, uint32(e.height))
	w.Flag(true)
	w.Flag(!e.progressive)
	w.Flag(true) // Macroblocks do not overlap.
	if version == versionSimple {
		w.Flag(false) // There are no sprites.
	} else {
		w.Bits(2, 0)
	}
	w.Flag(false) // The pixels have 8 bits.
	w.Flag(m.usesMatrix)
	if m.usesMatrix {
		writeMatrix(w, e.options.intraMatrix)
		writeMatrix(w, e.options.interMatrix)
	}
	if version != versionSimple {
		w.Flag(e.quarter)
	}
	w.Flag(true) // There is no estimate of the complexity.
	w.Flag(!e.hasPackets)
	w.Flag(m.hasPartitions)
	if m.hasPartitions {
		w.Flag(false) // A decoder cannot read the codes in the opposite direction.
	}
	if version != versionSimple {
		w.Bits(2, 0) // There are no messages from the decoder, and all pictures have the same size.
	}
	w.Flag(false) // There is only one layer.
	alignMPEG4(w)
	if !e.options.flags.Has(avcodec.FlagBitExact) {
		w.Bits(32, startUserData)
		w.Append([]byte(avcodec.Version))
	}
}

// writeGroup writes the header of a group of pictures.
//
// Parameters:
//   - e: the encoder.
//   - w: the output.
func (m *mpeg4) writeGroup(e *encoder, w *bitio.Writer) {
	first := e.current.pts
	if next := e.reordered[1]; next != nil {
		first = min(first, next.pts)
	}
	seconds := avutil.Rescale(first, int64(e.timeBase.Num), int64(e.timeBase.Den), avutil.RoundDown)
	m.lastSeconds = seconds

	minutes := floorDivide(seconds, 60)
	hours := floorDivide(minutes, 60)
	w.Bits(32, startVideoGroup)
	w.Bits(5, uint32(hours-24*floorDivide(hours, 24)))
	w.Bits(6, uint32(minutes-60*hours))
	w.Flag(true)
	w.Bits(6, uint32(seconds-60*minutes))
	w.Flag(e.options.flags.Has(avcodec.FlagClosedGroup))
	w.Flag(false) // The link to the pictures before the group is not broken.
	alignMPEG4(w)
}

// writePictureHeader implements [format].
func (m *mpeg4) writePictureHeader(s *slice) error {
	const secondsPerDay = 24 * 60 * 60
	w, e := &s.bits[0], s.encoder
	if s.kind == avutil.PictureI {
		if !s.options.flags.Has(avcodec.FlagGlobalHeader) {
			isLoose := s.options.compliance < avutil.ComplianceVeryStrict // The reference decoder has an error.
			if isLoose {
				m.writeVisualObject(e, w)
			}
			if isLoose || s.pictureNumber == 0 {
				m.writeLayer(e, w)
			}
		}
		m.writeGroup(e, w)
	}

	w.Bits(32, startVideoPicture)
	w.Bits(2, uint32(kindIndex(s.kind)-1))
	clock := int64(s.timeBase.Den)
	seconds := floorDivide(m.time, clock)
	passed := seconds - m.lastSeconds
	if passed < 0 || passed > secondsPerDay {
		return fmt.Errorf("time_incr %d too large", uint64(passed))
	}
	for range passed {
		w.Flag(true)
	}
	w.Flag(false)
	w.Flag(true)
	w.Bits(m.timeBits, uint32(m.time-seconds*clock))
	w.Flag(true)
	w.Flag(true) // The picture has data.
	if s.kind == avutil.PictureP {
		w.Flag(s.noRounding)
	}
	w.Bits(3, 0) // The mean values always have their own codes.
	if !s.progressive {
		w.Flag(s.topFieldFirst)
		w.Flag(s.alternateScan)
	}
	w.Bits(5, uint32(s.qscale))
	if s.kind != avutil.PictureI {
		w.Bits(3, uint32(s.forwardCode))
	}
	if s.kind == avutil.PictureB {
		w.Bits(3, uint32(s.backwardCode))
	}
	return nil
}

// startPacket implements [format].
func (*mpeg4) startPacket(s *slice) {
	size := 16 // The number of zeros in the start code.
	switch s.kind {
	case avutil.PictureP:
		size = s.forwardCode + 15
	case avutil.PictureB:
		size = max(s.forwardCode, s.backwardCode, 2) + 15
	}
	w := &s.bits[0]
	w.Bits(size, 0)
	w.Flag(true)
	w.Bits(max(bits.Len(uint(s.mbCount-1)), 1), uint32(s.mbX+s.mbY*s.mbWidth))
	w.Bits(5, uint32(s.qscale))
	w.Flag(false) // The packet does not repeat the header of the picture.

	s.lastVectors[0][0], s.lastVectors[1][0] = point{}, point{}
	s.resetNeighbors()
}

// endPacket implements [format].
func (m *mpeg4) endPacket(s *slice) {
	w := &s.bits[0]
	if s.partitioned {
		motion, others, coefficients := w.Len()-s.lastBits, s.bits[1].Len(), s.bits[2].Len()
		if s.kind == avutil.PictureI {
			w.Bits(markMeansSize, markMeans)
			s.otherBits += markMeansSize + others + motion
			s.intraBits += coefficients
		} else {
			w.Bits(markMotionSize, markMotion)
			s.otherBits += markMotionSize + others
			s.vectorBits += motion
			s.interBits += coefficients
		}
		for i := 1; i < len(s.bits); i++ {
			w.Join(&s.bits[i])
			s.bits[i] = bitio.NewWriter(s.bits[i].Bytes())
		}
		s.lastBits = w.Len()
	}
	alignMPEG4(w)
}

// writeStuffing implements [format].
func (*mpeg4) writeStuffing(w *bitio.Writer, count int) bool {
	w.Bits(32, startStuffing)
	for range count - 4 {
		w.Bits(8, 0xFF)
	}
	return true
}

// count adds the bits since the last call to a statistic. If the packets have partitions, the end of the packet does this.
//
// Parameters:
//   - s: the state of the slice.
//   - sum: the statistic.
func (m *mpeg4) count(s *slice, sum *int) {
	if !m.hasPartitions {
		*sum += s.takeBits()
	}
}

// countSkipped adds the bit of a macroblock without data to the statistics.
//
// Parameters:
//   - s: the state of the slice.
func (m *mpeg4) countSkipped(s *slice) {
	if !m.hasPartitions {
		s.otherBits++
		s.lastBits++
	}
}

// writeMacroblock implements [format].
func (m *mpeg4) writeMacroblock(s *slice, v point) {
	switch {
	case s.intra:
		m.writeIntra(s)
	case s.kind == avutil.PictureB:
		m.writeB(s, v)
	default:
		m.writeInter(s, v)
	}
}

// writeB writes a macroblock of a B-picture.
//
// Parameters:
//   - s: the state of the slice.
//   - v: the vector of the macroblock.
func (m *mpeg4) writeB(s *slice, v point) {
	if s.mbX == 0 {
		s.lastVectors = [2][2]point{}
	}
	if s.next.skipped[s.xy] {
		// The decoder also skips the macroblock at this position in the B-pictures.
		s.mv[0][0], s.mv[1][0] = point{}, point{}
		s.directions = moveForward
		s.qscale -= s.change
		return
	}
	mode := 4 - int(s.directions) // 0 for the direct mode, 1 for both directions, 2 for backward, and 3 for forward.
	if s.directions&moveDirect != 0 {
		mode = 0
	}
	pattern := m.selectPatternB(s, v, mode)
	w := &s.bits[0]
	if pattern == 0 && v == (point{}) && mode == 0 {
		w.Flag(true)
		m.countSkipped(s)
		return
	}
	w.Flag(false)
	w.Flag(pattern == 0)
	w.Bits(mode+1, 1)
	if pattern != 0 {
		w.Bits(6, uint32(pattern))
	}
	switch {
	case pattern == 0 || mode == 0:
		s.qscale -= s.change
	case s.change != 0:
		w.Bits(2, uint32(s.change>>2+3))
	default:
		w.Flag(false)
	}
	if !s.progressive {
		if pattern != 0 {
			w.Flag(s.interlaced)
		}
		if mode != 0 {
			w.Flag(s.vectorType == motionFields)
		}
	}
	m.count(s, &s.otherBits)

	if mode == 0 {
		writeVector(w, v, 1, h263VectorBits)
	} else {
		m.writeVectorsB(s, w)
	}
	m.count(s, &s.vectorBits)
	m.writeInterBlocks(s, w)
	m.count(s, &s.interBits)
}

// selectPatternB is similar to [slice.selectPattern], but for a macroblock of a B-picture.
//
// Parameters:
//   - s: the state of the slice.
//   - v: the vector.
//   - mode: refer to writeB.
func (m *mpeg4) selectPatternB(s *slice, v point, mode int) (pattern int) {
	if !s.options.has(flagRatePattern) {
		return s.codedBlocks(0)
	}
	score := 0
	for _, blockScore := range s.codedScore[:6] {
		pattern <<= 1
		if blockScore < 0 {
			score += blockScore
			pattern |= 1
		}
	}
	saved := 6 // The number of bits that the pattern needs.
	if v == (point{}) && s.change == 0 && mode == 0 {
		saved += 4
	}
	if -saved*(s.lambda2>>(lambdaShift-6)) <= score {
		pattern = 0
	}
	s.removeBlocks(pattern)
	return pattern
}

// writeVectorsB writes the vectors of a macroblock of a B-picture that does not use the direct mode.
//
// Parameters:
//   - s: the state of the slice.
//   - w: the output.
func (*mpeg4) writeVectorsB(s *slice, w *bitio.Writer) {
	isField := s.vectorType == motionFields
	if isField {
		for direction, fields := range s.fieldSelect {
			if s.directions&(moveForward<<direction) != 0 {
				w.Bits(1, uint32(fields[0]))
				w.Bits(1, uint32(fields[1]))
			}
		}
	}
	for direction, code := range [2]int{s.forwardCode, s.backwardCode} {
		if s.directions&(moveForward<<direction) == 0 {
			continue
		}
		last, vectors := &s.lastVectors[direction], &s.mv[direction]
		if !isField {
			writeVector(w, vectors[0].sub(last[0]), code, h263VectorBits)
			last[0], last[1] = vectors[0], vectors[0]
			continue
		}
		for i, v := range vectors[:2] {
			writeVector(w, point{v.x - last[i].x, v.y - last[i].y/2}, code, h263VectorBits)
			last[i] = point{v.x, 2 * v.y}
		}
	}
}

// writeInter writes a macroblock of a P-picture that is not an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - v: the vector of the macroblock.
func (m *mpeg4) writeInter(s *slice, v point) {
	pattern := s.selectPattern(v)
	w, others, coefficients := &s.bits[0], &s.bits[0], &s.bits[0]
	if s.partitioned {
		others, coefficients = &s.bits[1], &s.bits[2]
	}
	if pattern == 0 && v == (point{}) && s.change == 0 && s.vectorType == motion16x16 {
		if s.skipped = m.canSkip(s); s.skipped {
			w.Flag(true)
			m.countSkipped(s)
			return
		}
	}

	w.Flag(false)
	kind := pattern & 3
	switch {
	case s.vectorType == motion8x8:
		kind += typeBlocks
	case s.change != 0:
		kind += typeChange
	}
	mpegtables.InterTypeCodes[kind].Write(w)
	mpegtables.LumaPatternCodes[pattern>>2^15].Write(others)
	if kind&typeChange != 0 {
		others.Bits(2, changeCodes[s.change+2])
	}
	if !s.progressive {
		if pattern != 0 {
			others.Flag(s.interlaced)
		}
		if s.vectorType != motion8x8 {
			others.Flag(s.vectorType == motionFields)
		}
	}
	m.count(s, &s.otherBits)

	switch s.vectorType {
	case motion16x16:
		writeVector(w, v.sub(s.predictVector(0)), s.forwardCode, h263VectorBits)
	case motionFields:
		predicted := s.predictVector(0)
		predicted.y /= 2
		w.Bits(1, uint32(s.fieldSelect[0][0]))
		w.Bits(1, uint32(s.fieldSelect[0][1]))
		for _, v := range s.mv[0][:2] {
			writeVector(w, v.sub(predicted), s.forwardCode, h263VectorBits)
		}
	case motion8x8:
		for i, block := range s.blocks[:4] {
			predicted := s.predictVector(i)
			writeVector(w, s.current.vectors[block].point().sub(predicted), s.forwardCode, h263VectorBits)
		}
	}
	m.count(s, &s.vectorBits)
	m.writeInterBlocks(s, coefficients)
	m.count(s, &s.interBits)
}

// canSkip tells if a macroblock without data is also almost the same in the subsequent B-pictures. A decoder skips it there too.
//
// Parameters:
//   - s: the state of the slice.
func (*mpeg4) canSkip(s *slice) bool {
	x, y := 16*s.mbX, 16*s.mbY
	width, height := min(16, s.width-x), min(16, s.height-y)
	pixels := s.input.pixels(0, 0)
	for _, p := range s.reordered[1 : s.options.bPictures+1] {
		if p == nil || p.kind != avutil.PictureB {
			break
		}
		other, difference := p.source[0].at(x, y), 0
		if width == 16 && height == 16 {
			difference = sad16.Best(pixels, other, s.stride, 16)
		} else {
			for row := range height {
				for i, v := range pixels[row*s.stride:][:width] {
					difference += absolute(int(v) - int(other[row*s.stride+i]))
				}
			}
			difference = difference * 256 / (width * height)
		}
		if difference > s.qscale*70 {
			return false
		}
	}
	return true
}

// writeInterBlocks writes the coefficients of a macroblock that is not an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - w: the output.
func (*mpeg4) writeInterBlocks(s *slice, w *bitio.Writer) {
	for i, last := range s.lastIndex[:6] {
		if last >= 0 {
			writeCoefficients(w, &s.coefficients[i], &s.scan.order, 0, last, &mpeg4Inter)
		}
	}
}

// writeCoefficients writes the coefficients of a block.
//
// Parameters:
//   - w: the output.
//   - b: the block.
//   - order: the order of the coefficients.
//   - first, last: the positions of the first and the last coefficient in this order.
//   - codes: the codes.
func writeCoefficients(w *bitio.Writer, b *block, order *[64]uint8, first, last int, codes *runCodes) {
	run, isLast := 0, 0
	for i := first; i <= last; i++ {
		level := int(b[order[i]&63])
		if i == last {
			isLast = 1
		} else if level == 0 {
			run++
			continue
		}
		if uint(level+maxLevel) < 2*maxLevel {
			index := run*2*maxLevel + level + maxLevel
			w.Bits(int(codes.lengths[isLast][index]), codes.bits[isLast][index])
		} else {
			code, length := codes.escape(isLast, run, level)
			w.Bits64(length, code)
		}
		run = 0
	}
}

// writeIntra writes an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
func (m *mpeg4) writeIntra(s *slice) {
	var differences [6]int  // The difference of each mean value and its prediction.
	var isFromAbove [6]bool // The prediction uses the block above, and not the block on the left.
	for i, block := range s.blocks {
		var predicted int
		predicted, isFromAbove[i] = m.predictMean(s, i)
		scale, mean := s.meanScale(i), int(s.coefficients[i][0])
		differences[i] = mean - (predicted+scale>>1)/scale
		s.predictedMeans[block] = int16(min(max(mean*scale, 0), 2047))
	}
	orders := [6]*[64]uint8{&s.scan.order, &s.scan.order, &s.scan.order, &s.scan.order, &s.scan.order, &s.scan.order}
	last := s.lastIndex
	if s.options.flags.Has(avcodec.FlagAdvancedIntra) {
		s.acPrediction = m.predictEdges(s, &isFromAbove, &orders)
	}

	w, others, means, coefficients := &s.bits[0], &s.bits[0], &s.bits[0], &s.bits[0]
	if s.partitioned {
		if others, coefficients = &s.bits[1], &s.bits[2]; s.kind != avutil.PictureI {
			means = others
		}
	}
	pattern := s.codedBlocks(1)
	kind, codes := pattern&3, mpegtables.IntraTypeCodes[:]
	if s.kind != avutil.PictureI {
		w.Flag(false)
		codes = mpegtables.InterTypeCodes[typeIntra:]
		if s.change != 0 {
			kind += typeChange
		}
	} else if s.change != 0 {
		kind += 4
	}
	codes[kind].Write(w)
	others.Flag(s.acPrediction)
	mpegtables.LumaPatternCodes[pattern>>2].Write(others)
	if s.change != 0 {
		means.Bits(2, changeCodes[s.change+2])
	}
	if !s.progressive {
		means.Flag(s.interlaced)
	}
	m.count(s, &s.otherBits)

	for i, difference := range differences {
		sizes := mpegtables.LumaMeanCodes[:]
		if i > 3 {
			sizes = mpegtables.ChromaMeanCodes[:]
		}
		if size := writeMean(means, sizes, difference); size > 8 {
			means.Flag(true)
		}
		if s.lastIndex[i] > 0 {
			writeCoefficients(coefficients, &s.coefficients[i], orders[i], 1, s.lastIndex[i], &mpeg4Intra)
		}
	}
	m.count(s, &s.intraBits)
	s.intraCount++
	if s.acPrediction {
		m.restoreEdges(s, &isFromAbove)
		s.lastIndex = last
	}
}

// predictMean returns the prediction for the mean value of a block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
//
// The second result tells if the value is from the block above, and not from the block on the left.
func (*mpeg4) predictMean(s *slice, n int) (mean int, isFromAbove bool) {
	at, stride := s.blocks[n], s.predictionStride(n)
	left, corner, above := int(s.predictedMeans[at-1]), int(s.predictedMeans[at-1-stride]), int(s.predictedMeans[at-stride])
	if absolute(left-corner) < absolute(corner-above) {
		return above, true
	}
	return left, false
}

// predictionStride returns the distance between a block and the block above in the tables for the prediction.
//
// Parameters:
//   - n: the number of the block.
func (s *slice) predictionStride(n int) int {
	if n > 3 {
		return s.mbStride
	}
	return s.blockStride
}

// measureBlock returns the number of bits for the coefficients of an intra block. The mean value is not included.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
//   - order: the order of the coefficients.
func (*mpeg4) measureBlock(s *slice, n int, order *[64]uint8) (sum int) {
	b, end, run := &s.coefficients[n], s.lastIndex[n], 0
	lengths := &s.lengths.intra
	table := lengths.normal
	for i := 1; i <= end; i++ {
		level := int(b[order[i]&63])
		if level == 0 {
			run++
			continue
		}
		if i == end {
			table = lengths.last
		}
		sum += lengths.bits(table, run, level, s.lengths.escape)
		run = 0
	}
	return sum
}

// predictEdges subtracts the prediction from the first row or the first column of each block if the macroblock then has fewer
// bits. It also saves these coefficients for the prediction of other blocks.
//
// Parameters:
//   - s: the state of the slice.
//   - isFromAbove: selects the block above or the block on the left.
//   - orders: gets the order of the coefficients for each block.
//
// It returns true if the coefficients have changed.
func (m *mpeg4) predictEdges(s *slice, isFromAbove *[6]bool, orders *[6]*[64]uint8) bool {
	score, last := 0, s.lastIndex
	usual := orders[0]
	for i, at := range s.blocks {
		score -= m.measureBlock(s, i, usual)
		// The first 8 values are the first column, and the other values are the first row.
		b, edge := &s.coefficients[i], &s.predictedEdges[at]
		var other *[16]int16
		var qscale int
		var isSame bool // The two blocks have the same quantizer.
		var step, base int
		if isFromAbove[i] {
			other, qscale = &s.predictedEdges[at-s.predictionStride(i)], s.qscales[s.xy-s.mbStride]
			isSame = s.firstLine || i == 2 || i == 3
			step, base, orders[i] = 1, 8, &mpegtables.HorizontalOrder
		} else {
			other, qscale = &s.predictedEdges[at-1], s.qscales[s.xy-1]
			isSame = s.mbX == 0 || i == 1 || i == 3
			step, base, orders[i] = 8, 0, &mpegtables.AlternateOrder
		}
		for j := 1; j < 8; j++ {
			edge[j], edge[j+8] = b[8*j], b[j]
			predicted := int(other[base+j])
			if !isSame && qscale != s.qscale {
				predicted = roundedDivide(predicted*qscale, s.qscale)
			}
			b[step*j] -= int16(predicted)
		}
		s.lastIndex[i] = 0
		for j := 63; j > 0; j-- {
			if b[orders[i][j]] != 0 {
				s.lastIndex[i] = j
				break
			}
		}
		score += m.measureBlock(s, i, orders[i])
	}
	if score < 0 {
		return true
	}
	m.restoreEdges(s, isFromAbove)
	s.lastIndex = last
	for i := range orders {
		orders[i] = usual
	}
	return false
}

// restoreEdges restores the coefficients that predictEdges changed.
//
// Parameters:
//   - s: the state of the slice.
//   - isFromAbove: refer to predictEdges.
func (*mpeg4) restoreEdges(s *slice, isFromAbove *[6]bool) {
	for i, at := range s.blocks {
		b, edge := &s.coefficients[i], &s.predictedEdges[at]
		for j := 1; j < 8; j++ {
			if isFromAbove[i] {
				b[j] = edge[j+8]
			} else {
				b[8*j] = edge[j]
			}
		}
	}
}

// roundedDivide divides two numbers and rounds to the nearest number.
//
// Parameters:
//   - a, b: the numbers. The parameter b must be positive.
func roundedDivide(a, b int) int {
	if a < 0 {
		return (a - b>>1) / b
	}
	return (a + b>>1) / b
}
