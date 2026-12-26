// Encoders for MS MPEG-4 and Windows Media Video
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/msmpeg4enc.c, libavcodec/msmpeg4.c, and libavcodec/wmv2enc.c in FFmpeg 9.1.

package mpegenc

import (
	"errors"
	"math"
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// microsoftVersion is a version of the format of Microsoft. Windows Media Video 7 and 8 are the versions after MS MPEG-4 version 3.
type microsoftVersion int

// These are the versions that have an encoder.
const (
	versionMS2 microsoftVersion = iota + 2
	versionMS3
	versionWMV7
	versionWMV8
)

func init() {
	for _, d := range []struct {
		name, longName string
		id             avcodec.ID
		version        microsoftVersion
	}{
		{"msmpeg4v2", "MPEG-4 part 2 Microsoft variant version 2", avcodec.MSMPEG4V2, versionMS2},
		{"msmpeg4", "MPEG-4 part 2 Microsoft variant version 3", avcodec.MSMPEG4V3, versionMS3},
		{"wmv1", "Windows Media Video 7", avcodec.WMV1, versionWMV7},
		{"wmv2", "Windows Media Video 8", avcodec.WMV2, versionWMV8},
	} {
		avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
			Descriptor: avcodec.Descriptor{Name: d.name, LongName: d.longName, ID: d.id, Type: avcodec.Video, Options: slices.Clone(optionNames)},
			VideoSupport: avcodec.VideoSupport{
				PixelFormats: []avutil.PixelFormat{avutil.PixelFormatYUV420P}, Ranges: []avutil.ColorRange{avutil.RangeLimited},
			},
			New: func(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
				return newMicrosoft(frames, o, d.id, d.version)
			},
		})
	}
}

// These values are for the coefficients that do not have a code.
const (
	thirdEscape       = 0 // The code that selects the third type of escape code. It has two bits.
	thirdEscapeLength = 2
	thirdEscapeSize   = 17 // FFmpeg uses this length to select the tables.
)

// microsoftCodes has the codes for each table in [mpegtables.MicrosoftLevels]. The length is zero for coefficients that need the third type of
// escape code.
type microsoftCodes [6]runCodes

// makeMicrosoftCodes calculates the codes of one version.
//
// Parameters:
//   - difference: the second type of escape code subtracts this number from the run.
//   - isStrict: true if the second type also needs a code for the subsequent run. Windows Media Video 7 has this rule.
func makeMicrosoftCodes(difference int, isStrict bool) *microsoftCodes {
	result := new(microsoftCodes)
	for i := range mpegtables.MicrosoftLevels {
		result[i].fillMicrosoft(&mpegtables.MicrosoftLevels[i], difference, isStrict)
	}
	return result
}

// These functions return the codes of the versions. The first one is for version 2 and for the intra blocks of version 3.
var (
	oldCodes      = sync.OnceValue(func() *microsoftCodes { return makeMicrosoftCodes(0, false) })
	usualCodes    = sync.OnceValue(func() *microsoftCodes { return makeMicrosoftCodes(1, false) })
	wmv7Codes     = sync.OnceValue(func() *microsoftCodes { return makeMicrosoftCodes(1, true) })
	vectorCodesMS = sync.OnceValue(makeMicrosoftVectors)
)

// fillMicrosoft calculates the codes for one table.
//
// Parameters:
//   - table: the table.
//   - difference, isStrict: refer to [makeMicrosoftCodes].
func (t *runCodes) fillMicrosoft(table *mpegtables.LevelTable, difference int, isStrict bool) {
	type position struct{ last, run, level int }
	known := map[position]uint32{} // The code and, in the lowest 8 bits, its length.
	var largest [2][maxLevel]int   // The largest coefficient for each run.
	var longest [2][maxLevel]int   // The longest run for each coefficient.
	for i, run := range table.Runs {
		p := position{0, int(run), int(table.Levels[i])}
		if i >= table.FirstLast {
			p.last = 1
		}
		known[p] = uint32(table.Codes[i].Bits)<<8 | uint32(table.Codes[i].Length)
		largest[p.last][p.run] = max(largest[p.last][p.run], p.level)
		longest[p.last][p.level] = max(longest[p.last][p.level], p.run)
	}
	escape := table.Codes[len(table.Codes)-1]
	t.escapeBits, t.escapeLength = uint32(escape.Bits), escape.Length

	// find returns the code after its prefix and before the sign. The length is zero if a coefficient has no short code.
	find := func(p position) (value uint32, length int) {
		if c, ok := known[p]; ok {
			return c >> 8, int(c & 0xFF)
		}
		if c, ok := known[position{p.last, p.run, p.level - largest[p.last][p.run]}]; ok {
			length = int(c & 0xFF)
			return (uint32(escape.Bits)<<1|1)<<length | c>>8, int(escape.Length) + 1 + length
		}
		run := p.run - longest[p.last][p.level] - difference
		_, hasNext := known[position{p.last, run + 1, p.level}]
		if c, ok := known[position{p.last, run, p.level}]; ok && (hasNext || !isStrict) {
			length = int(c & 0xFF)
			return (uint32(escape.Bits)<<2|1)<<length | c>>8, int(escape.Length) + 2 + length
		}
		return 0, 0
	}
	for last := range 2 {
		for run := range 64 {
			for level := 1; level < maxLevel; level++ {
				value, length := find(position{last, run, level})
				if length == 0 {
					continue
				}
				index := run*2*maxLevel + maxLevel
				t.bits[last][index+level], t.bits[last][index-level] = value<<1, value<<1|1
				t.lengths[last][index+level], t.lengths[last][index-level] = uint8(length+1), uint8(length+1)
			}
		}
	}
}

// makeMicrosoftVectors calculates the codes for the differences of vectors. The index is 64*x + y.
func makeMicrosoftVectors() *[4096]mpegtables.LongCode {
	const escape, escapeLength = 0xB, 4
	codes := new([4096]mpegtables.LongCode)
	for i := range codes {
		codes[i] = mpegtables.LongCode{Bits: uint32(escape<<12 | i), Length: escapeLength + 12}
	}
	next := uint32(0) // The next code, with 32 bits.
	for i, v := range mpegtables.MicrosoftVectors {
		length := mpegtables.MicrosoftVectorLengths[i]
		if v != 0 {
			codes[v>>8<<6|v&0xFF] = mpegtables.LongCode{Bits: next >> (32 - length), Length: length}
		}
		next += 1 << (32 - length)
	}
	return codes
}

// levelCounts has the number of coefficients of a type of block. The indexes are the level, the run, and 1 for the last coefficient.
type levelCounts [maxLevel + 1][64][2]int

// microsoft is the [format] of MS MPEG-4 and Windows Media Video.
type microsoft struct {
	plainFormat
	version      microsoftVersion
	intraCodes   *microsoftCodes
	interCodes   *microsoftCodes
	patternCodes *[128]mpegtables.LongCode // The codes for the type and the pattern in a P-picture. Version 2 does not use them.
	hasSkip      bool                      // A bit before each macroblock of a P-picture tells if the macroblock has data.
	usesPixels   bool                      // The prediction of the mean values uses the decoded pixels.

	lumaTable, chromaTable int // The tables for the coefficients in [mpegtables.MicrosoftLevels]. The second number is for all other blocks.

	// These are the numbers of coefficients in the last picture: inter blocks, intra luma blocks, and intra chroma blocks.
	inter, luma, chroma levelCounts
}

// newMicrosoft makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - o: the options.
//   - id: the codec.
//   - version: the version of the format.
func newMicrosoft(frames *avcodec.Parameters, o *avutil.Options, id avcodec.ID, version microsoftVersion) (avcodec.Encoder, error) {
	makeH263Codes()
	e := &encoder{options: readOptions(o), remake: func(frames *avcodec.Parameters, o *avutil.Options) (avcodec.Encoder, error) {
		return newMicrosoft(frames, o, id, version)
	}}
	m := &microsoft{version: version, patternCodes: &mpegtables.ChangedPatternCodes, hasSkip: version != versionWMV8}
	e.properties = newH263Properties(m)
	e.unrestricted, e.hasPrediction, e.predictsNextPacket = true, true, true
	e.smallestRange = 8
	e.alternatesRounding, e.startsRoundingDown = version >= versionMS3, version >= versionMS3
	e.predictsPattern = version >= versionMS3
	switch version {
	case versionMS2:
		m.intraCodes, m.interCodes = oldCodes(), oldCodes()
		e.usualBuffer = usualMPEG4Buffer
	case versionMS3:
		m.intraCodes, m.interCodes = oldCodes(), usualCodes()
		e.usualBuffer = usualMPEG4Buffer
		e.lumaMeanScales, e.chromaMeanScales = &mpegtables.MPEG4LumaScales, &mpegtables.MPEG4ChromaScales
	case versionWMV7:
		m.intraCodes, m.interCodes = wmv7Codes(), wmv7Codes()
	case versionWMV8:
		m.intraCodes, m.interCodes = usualCodes(), usualCodes()
		e.inverse = blocks.InverseWMV
	}
	if version >= versionWMV7 {
		if frames.Width&1 != 0 {
			return nil, errors.New("width must be multiple of 2")
		}
		e.lumaMeanScales, e.chromaMeanScales = &mpegtables.WMVLumaScales, &mpegtables.WMVChromaScales
		e.scan, e.interScan = newScan(mpegtables.WMVIntraOrder), newScan(mpegtables.WMVInterOrder)
		e.tables.minLevel, e.tables.maxLevel = -255, 255
	}
	if version == versionWMV8 {
		e.format = &wmv2{microsoft: m}
	}
	e.parameters.ID = id
	if err := e.setUp(frames, o); err != nil {
		return nil, err
	}
	if version == versionWMV8 {
		e.parameters.Extradata = makeWMV2Header(e)
	}
	return e, nil
}

// These bit rates select features of Windows Media Video 7.
const (
	largestPixelRate   = 128 * 1024 // The prediction of the mean values uses pixels if the bit rate is not larger and the picture is small.
	smallestSwitchRate = 50 * 1024  // The bitstream tells if the macroblocks select tables if the bit rate is larger.
)

// writePictureHeader implements [format].
func (m *microsoft) writePictureHeader(s *slice) error {
	w, isIntra := &s.bits[0], s.kind == avutil.PictureI
	m.selectTables(s)
	w.Bits(2, uint32(kindIndex(s.kind)-1))
	w.Bits(5, uint32(s.qscale))
	hasSwitch := m.version == versionWMV7 && s.options.rates.bitRate > smallestSwitchRate
	m.usesPixels = m.version == versionWMV7 && s.width*s.height < 320*240 && s.options.rates.bitRate <= largestPixelRate && !isIntra
	if isIntra {
		w.Bits(5, 0x17) // There is one slice.
		if m.version == versionWMV7 {
			m.writeRates(s)
		}
	} else {
		w.Flag(m.hasSkip)
	}
	if hasSwitch {
		w.Flag(false) // The macroblocks do not select tables.
	}
	if m.version > versionMS2 {
		m.writeTables(s)
	}
	s.escapeSize = 0
	return nil
}

// writeTables writes the numbers of the tables that the picture uses.
//
// Parameters:
//   - s: the state of the slice.
func (m *microsoft) writeTables(s *slice) {
	w := &s.bits[0]
	if s.kind == avutil.PictureI {
		writeTableNumber(w, m.chromaTable)
	}
	writeTableNumber(w, m.lumaTable)
	w.Flag(true) // The second table for the mean values.
	if s.kind != avutil.PictureI {
		w.Flag(true) // The second table for the vectors.
	}
}

// writeTableNumber writes a number from 0 to 2.
//
// Parameters:
//   - w: the output.
//   - number: the number.
func writeTableNumber(w *bitio.Writer, number int) {
	if number == 0 {
		w.Flag(false)
		return
	}
	w.Bits(2, uint32(number+1))
}

// writeRates writes the frame rate and the bit rate.
//
// Parameters:
//   - s: the state of the slice.
func (m *microsoft) writeRates(s *slice) {
	w := &s.bits[0]
	w.Bits(5, uint32(min(s.frameRate.Num/s.frameRate.Den, 31)))
	w.Bits(11, uint32(min(s.options.rates.bitRate/1024, 2047)))
	if m.version >= versionMS3 {
		w.Flag(true) // The rounding of the motion compensation alternates.
	}
}

// endSlice implements [format].
func (m *microsoft) endSlice(s *slice) {
	if m.version < versionWMV7 && s.kind == avutil.PictureI {
		m.writeRates(s)
	}
}

// selectTables finds the tables with the smallest number of bits for the coefficients of the last picture.
//
// Parameters:
//   - s: the state of the slice.
func (m *microsoft) selectTables(s *slice) {
	isIntra, bestSize, bestChromaSize := s.kind == avutil.PictureI, math.MaxInt32, math.MaxInt32
	codes := usualCodes()
	for i := range 3 {
		size, chromaSize := min(i, 1), min(i, 1)
		for level := range maxLevel + 1 {
			for run := range 64 {
				lastSize := size + chromaSize
				for last := range 2 {
					luma, chroma := m.luma[level][run][last], m.chroma[level][run][last]
					first, second := codes[i].countBits(level, run, last), codes[i+3].countBits(level, run, last)
					size += luma * first
					if isIntra {
						chromaSize += chroma * second
					} else {
						size += (chroma + m.inter[level][run][last]) * second
					}
				}
				if lastSize == size+chromaSize {
					break // FFmpeg does not include longer runs.
				}
			}
		}
		if size < bestSize {
			bestSize, m.lumaTable = size, i
		}
		if chromaSize < bestChromaSize {
			bestChromaSize, m.chromaTable = chromaSize, i
		}
	}
	m.inter, m.luma, m.chroma = levelCounts{}, levelCounts{}, levelCounts{}

	isNew := s.kind != s.lastReferenceKind // The numbers are for a different type of picture.
	if isNew || m.version == versionMS2 {
		m.lumaTable = 2
	}
	switch {
	case isIntra && isNew && m.version != versionMS2:
		m.chromaTable = 1
	case !isIntra || m.version == versionMS2:
		m.chromaTable = m.lumaTable
	}
}

// countBits returns the length of the code of a coefficient. It includes an estimate for the third type of escape code.
//
// Parameters:
//   - level, run, last: refer to [levelCounts].
func (t *runCodes) countBits(level, run, last int) int {
	if level == 0 {
		return 0
	}
	if level < maxLevel {
		if length := t.lengths[last][run*2*maxLevel+maxLevel+level]; length != 0 {
			return int(length)
		}
	}
	return int(t.escapeLength) + thirdEscapeSize
}

// writeMacroblock implements [format].
func (m *microsoft) writeMacroblock(s *slice, v point) {
	if s.mbX == 0 {
		s.firstLine = s.mbY == 0 // A packet does not change the prediction of the subsequent rows.
	}
	bits := &s.interBits
	if s.intra {
		m.writeIntraType(s, s.codedBlocks(1))
		if bits = &s.intraBits; m.version != versionWMV8 { // In FFmpeg, the statistics of version 8 do not have this number.
			s.intraCount++
		}
	} else {
		pattern := s.codedBlocks(0)
		if m.hasSkip && pattern == 0 && v == (point{}) {
			s.bits[0].Flag(true)
			s.lastBits++
			s.otherBits++
			return
		}
		m.writeInterType(s, pattern, v)
	}
	for i := range s.blockCount {
		m.writeBlock(s, i)
	}
	*bits += s.takeBits()
}

// writeInterType writes the type, the pattern and the vector of a macroblock that is not an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - pattern: refer to [slice.codedBlocks].
//   - v: the vector.
func (m *microsoft) writeInterType(s *slice, pattern int, v point) {
	w := &s.bits[0]
	if m.hasSkip {
		w.Flag(false)
	}
	if m.version > versionMS2 {
		m.patternCodes[pattern+64].Write(w)
		s.otherBits += s.takeBits()
		v = v.sub(s.predictVector(0))
		// Large differences continue at the other end of the range. Not all vectors have a correct code.
		vectorCodesMS()[(v.x%64+32)<<6|(v.y%64+32)].Write(w)
	} else {
		chroma, luma := pattern&3, pattern>>2
		if chroma != 3 {
			luma ^= 15
		}
		mpegtables.V2TypeCodes[chroma].Write(w)
		mpegtables.LumaPatternCodes[luma].Write(w)
		s.otherBits += s.takeBits()
		writeVector(w, v.sub(s.predictVector(0)), 1, h263VectorBits)
	}
	s.vectorBits += s.takeBits()
}

// writeIntraType writes the type and the pattern of an intra macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - pattern: refer to [slice.codedBlocks].
func (m *microsoft) writeIntraType(s *slice, pattern int) {
	w, isIntra := &s.bits[0], s.kind == avutil.PictureI
	if !isIntra && m.hasSkip {
		w.Flag(false)
	}
	switch {
	case m.version == versionMS2:
		if isIntra {
			mpegtables.V2IntraCodes[pattern&3].Write(w)
		} else {
			mpegtables.V2TypeCodes[pattern&3+4].Write(w)
		}
		w.Flag(false) // There is no prediction of the coefficients.
		mpegtables.LumaPatternCodes[pattern>>2].Write(w)
	case isIntra:
		mpegtables.IntraPatternCodes[s.predictPattern(pattern)].Write(w)
		w.Flag(false)
	default:
		m.patternCodes[pattern].Write(w)
		w.Flag(false)
	}
	if m.usesPixels {
		w.Flag(false) // The prediction uses the pixels on the left.
	}
	s.otherBits += s.takeBits()
}

// predictPattern removes the prediction from the pattern of the luma blocks. The prediction uses the blocks near each block.
//
// Parameters:
//   - pattern: refer to [slice.codedBlocks].
func (s *slice) predictPattern(pattern int) int {
	result := pattern & 3
	for i, at := range s.blocks[:4] {
		value := uint8(pattern >> (5 - i) & 1)
		left, corner, above := s.predictedPattern[at-1], s.predictedPattern[at-1-s.blockStride], s.predictedPattern[at-s.blockStride]
		predicted := above
		if corner == above {
			predicted = left
		}
		s.predictedPattern[at] = value
		result |= int(value^predicted) << (5 - i)
	}
	return result
}

// predictMean returns the prediction for the quantized mean value of a block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
func (m *microsoft) predictMean(s *slice, n int) int {
	at, stride, scale := s.blocks[n], s.predictionStride(n), s.meanScale(n)
	left, corner, above := int(s.predictedMeans[at-1]), int(s.predictedMeans[at-1-stride]), int(s.predictedMeans[at-stride])
	if s.firstLine && n&2 == 0 && m.version < versionWMV7 {
		corner, above = 1024, 1024
	}
	left, corner, above = (left+scale>>1)/scale, (corner+scale>>1)/scale, (above+scale>>1)/scale
	if m.usesPixels {
		switch n {
		case 0, 4, 5:
			return m.measureLeft(s, n)
		case 1:
			return left
		case 2:
			return above
		}
	}
	horizontal, vertical := absolute(left-corner), absolute(corner-above)
	if horizontal < vertical || horizontal == vertical && m.version <= versionMS3 {
		return above
	}
	return left
}

// measureLeft returns the quantized mean value of the decoded pixels to the left of the macroblock.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block. It must be the first block of its plane.
func (*microsoft) measureLeft(s *slice, n int) int {
	scale, plane, x, y := s.meanScale(n), max(n-3, 0), 8*s.mbX, 8*s.mbY
	if s.mbX == 0 {
		return (1024 + scale>>1) / scale
	}
	if n == 0 {
		x, y = 2*x, 2*y
	}
	pixels, stride, sum := s.current.planes[plane].at(x-8, y), s.current.planes[plane].stride, 0
	for row := range 8 {
		for _, v := range pixels[row*stride:][:8] {
			sum += int(v)
		}
	}
	return (sum + 4*scale) / (8 * scale)
}

// writeMean writes the mean value of an intra block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
func (m *microsoft) writeMean(s *slice, n int) {
	w, mean, isChroma := &s.bits[0], int(s.coefficients[n][0]), n/4
	difference := mean - m.predictMean(s, n)
	s.predictedMeans[s.blocks[n]] = int16(mean * s.meanScale(n))
	if m.version == versionMS2 {
		// The codes are the same as in MPEG-4, but all bits of the code for the size are inverted.
		codes := &mpegtables.LumaMeanCodes
		if isChroma != 0 {
			codes = &mpegtables.ChromaMeanCodes
		}
		inverted := *codes
		for i := range inverted {
			inverted[i].Bits ^= 1<<inverted[i].Length - 1
		}
		if writeMean(w, inverted[:], difference) > 8 {
			w.Flag(true)
		}
		return
	}
	codes := &mpegtables.MicrosoftMeanCodes[isChroma]
	index := min(absolute(difference), len(codes)-1)
	codes[index].Write(w)
	if index == len(codes)-1 {
		w.Bits(8, uint32(absolute(difference)))
	}
	if difference != 0 {
		w.Flag(difference < 0)
	}
}

// writeBlock writes the coefficients of a block.
//
// Parameters:
//   - s: the state of the slice.
//   - n: the number of the block.
func (m *microsoft) writeBlock(s *slice, n int) {
	b, order := &s.coefficients[n], &s.interScan.order
	first, codes, counts := 0, &m.interCodes[3+m.lumaTable], &m.inter
	if s.intra {
		m.writeMean(s, n)
		order, first = &s.scan.order, 1
		if codes, counts = &m.intraCodes[m.lumaTable], &m.luma; n > 3 {
			codes, counts = &m.intraCodes[3+m.chromaTable], &m.chroma
		}
	}
	if m.version >= versionWMV7 && s.lastIndex[n] > 0 {
		last := 63
		for last >= 0 && b[order[last]] == 0 {
			last--
		}
		s.lastIndex[n] = last
	}
	w, run, isLast := &s.bits[0], 0, 0
	for i := first; i <= s.lastIndex[n]; i++ {
		level := int(b[order[i]])
		if level == 0 {
			run++
			continue
		}
		if i == s.lastIndex[n] {
			isLast = 1
		}
		if size := absolute(level); size <= maxLevel {
			counts[size][run][isLast]++
		}
		counts[40][63][0]++ // FFmpeg does this to include the escape codes.
		length := uint8(0)
		if index := run*2*maxLevel + maxLevel + level; absolute(level) < maxLevel {
			length = codes.lengths[isLast][index]
			w.Bits(int(length), codes.bits[isLast][index])
		}
		if length == 0 {
			w.Bits(int(codes.escapeLength), codes.escapeBits)
			m.writeEscape(s, isLast, run, level)
		}
		run = 0
	}
}

// writeEscape writes the second part of the code for a coefficient that has no short code.
//
// Parameters:
//   - s: the state of the slice.
//   - last: 1 for the last coefficient of a block, or 0.
//   - run: the number of zeros before the coefficient.
//   - level: the coefficient.
func (m *microsoft) writeEscape(s *slice, last, run, level int) {
	w := &s.bits[0]
	w.Bits(thirdEscapeLength, thirdEscape)
	w.Bits(1, uint32(last))
	if m.version < versionWMV7 {
		w.Bits(6, uint32(run))
		w.Bits(8, uint32(level))
		return
	}
	if s.escapeSize == 0 {
		s.escapeSize = 8
		// The first code of a picture contains the sizes of the two numbers. The number of bits depends on the quantizer.
		if s.qscale < 8 {
			w.Bits(6, 3)
		} else {
			w.Bits(8, 3)
		}
	}
	w.Bits(6, uint32(run))
	w.Flag(level < 0)
	w.Bits(s.escapeSize, uint32(absolute(level)))
}

// wmv2 is the [format] of Windows Media Video 8. The differences to version 7 are the headers, the codes for the types, and the
// inverse transform.
type wmv2 struct{ *microsoft }

// makeWMV2Header returns the header for the container.
//
// Parameters:
//   - e: the encoder.
func makeWMV2Header(e *encoder) []byte {
	var w bitio.Writer
	w.Bits(5, uint32(e.timeBase.Den/e.timeBase.Num)&31)
	w.Bits(11, uint32(min(e.options.rates.bitRate/1024, 2047)))
	w.Flag(true) // Each picture tells if it has a different filter for the motion compensation.
	w.Flag(e.options.flags.Has(avcodec.FlagLoopFilter))
	w.Flag(true)  // The transform can have different sizes.
	w.Flag(true)  // Each I-picture tells if it has a different type.
	w.Flag(false) // The prediction of vectors is the same for all macroblocks.
	w.Flag(true)  // Each picture tells if its macroblocks select tables.
	w.Bits(3, 1)  // There is one slice.
	return w.Bytes()
}

// writePictureHeader implements [format].
func (m *wmv2) writePictureHeader(s *slice) error {
	w, isIntra := &s.bits[0], s.kind == avutil.PictureI
	w.Flag(!isIntra)
	if isIntra {
		w.Bits(7, 0)
	}
	w.Bits(5, uint32(s.qscale))
	if isIntra {
		w.Flag(false) // The usual type of picture.
	} else {
		w.Bits(2, 0)           // There are no rows or columns without data.
		writeTableNumber(w, 0) // The first table for the patterns with this quantizer.
		w.Flag(false)          // The usual filter for the motion compensation.
		w.Flag(true)           // All macroblocks have the same size of the transform.
		writeTableNumber(w, 0) // The size is 8x8.
		m.patternCodes = &mpegtables.Wmv2PatternCodes[min(s.qscale-1, 29)/10]
	}
	w.Flag(false) // The macroblocks do not select tables.
	m.writeTables(s)
	s.escapeSize = 0
	return nil
}
