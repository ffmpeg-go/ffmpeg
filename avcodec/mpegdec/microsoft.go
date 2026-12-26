// Decoders for the MPEG-4 of Microsoft and Windows Media Video 7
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

// Ported to Go from libavcodec/msmpeg4dec.c and libavcodec/msmpeg4.c in FFmpeg 9.1.

package mpegdec

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// microsoftVersion is a version of the format of Microsoft. Windows Media Video 7 and 8 are the versions after MS MPEG-4 version 3.
type microsoftVersion int

const (
	versionMS1 microsoftVersion = iota + 1
	versionMS2
	versionMS3
	versionWMV7
	versionWMV8
)

// These bit rates select features of Windows Media Video 7.
const (
	largestPixelRate   = 128 * 1024 // The prediction of the mean values can use pixels up to this bit rate.
	smallestSwitchRate = 50 * 1024  // The bitstream tells if the macroblocks select tables if the bit rate is larger.
)

// meanEscape is the code for all large differences of the mean value.
const meanEscape = 119

// These are the codes of the formats of Microsoft.
var (
	microsoftRuns = sync.OnceValue(func() (tables [6]*runTable) {
		for i := range tables {
			t := &mpegtables.MicrosoftLevels[i]
			tables[i] = newRunTable(mpegtables.List(t.Codes), t.Runs, t.Levels, t.FirstLast)
		}
		return tables
	})
	// The first index is the number of the table, and the second one is 1 for the chroma.
	microsoftMeans = sync.OnceValue(func() (tables [2][2]*bitio.VLC) {
		for i, codes := range [2]*[2][120]mpegtables.LongCode{&mpegtables.FirstMeanCodes, &mpegtables.MicrosoftMeanCodes} {
			for j := range codes {
				tables[i][j] = bitio.MustVLC(firstBits, mpegtables.ListLong(codes[j][:]))
			}
		}
		return tables
	})
	oldMeans = sync.OnceValue(func() [2]*bitio.VLC {
		return [2]*bitio.VLC{makeOldMeans(mpegtables.LumaMeanCodes[:]), makeOldMeans(mpegtables.ChromaMeanCodes[:])}
	})
	microsoftVectors = sync.OnceValue(func() [2]*bitio.VLC {
		return [2]*bitio.VLC{
			makeVectors(mpegtables.FirstVectors[:], mpegtables.FirstVectorLengths[:]),
			makeVectors(mpegtables.MicrosoftVectors[:], mpegtables.MicrosoftVectorLengths[:]),
		}
	})
	// The first three tables are only for Windows Media Video 8.
	changedPatterns = sync.OnceValue(func() (tables [4]*bitio.VLC) {
		for i := range mpegtables.Wmv2PatternCodes {
			tables[i] = bitio.MustVLC(firstBits, mpegtables.ListLong(mpegtables.Wmv2PatternCodes[i][:]))
		}
		tables[3] = bitio.MustVLC(firstBits, mpegtables.ListLong(mpegtables.ChangedPatternCodes[:]))
		return tables
	})
	intraPatterns  = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(firstBits, mpegtables.List(mpegtables.IntraPatternCodes[:])) })
	version2Types  = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(7, mpegtables.List(mpegtables.V2TypeCodes[:])) })
	version2Intra  = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(3, mpegtables.List(mpegtables.V2IntraCodes[:])) })
	meanDirections = sync.OnceValue(func() *bitio.VLC { return bitio.MustVLC(3, mpegtables.List(mpegtables.MeanDirectionCodes[:])) })
)

// makeOldMeans returns the codes for the differences of the mean values in the versions 1 and 2. The symbol is the difference plus
// 256. The codes are similar to those of MPEG-4, but the bits of the size are inverted.
//
// Parameters:
//   - sizes: the codes for the sizes of the differences in MPEG-4.
func makeOldMeans(sizes []mpegtables.Code) *bitio.VLC {
	codes := make([]bitio.Code, 0, 2*256)
	for v := -256; v < 256; v++ {
		size := bits.Len(uint(max(v, -v)))
		code, length := uint32(sizes[size].Bits)^(1<<sizes[size].Length-1), int(sizes[size].Length)+size
		number := uint32(v)
		if v < 0 {
			number = uint32(-v) ^ (1<<size - 1)
		}
		if code = code<<size | number; size > 8 {
			code, length = code<<1|1, length+1
		}
		codes = append(codes, bitio.Code{Bits: code, Length: length, Symbol: int32(v + 256)})
	}
	return bitio.MustVLC(firstBits, codes)
}

// makeVectors returns the codes for the differences of vectors. The value 0 is the escape code.
//
// Parameters:
//   - vectors: the values. Refer to [mpegtables.MicrosoftVectors].
//   - lengths: the lengths of their codes.
func makeVectors(vectors []uint16, lengths []uint8) *bitio.VLC {
	codes, next := make([]bitio.Code, len(vectors)), uint32(0) // The next code has 32 bits.
	for i, v := range vectors {
		codes[i] = bitio.Code{Bits: next >> (32 - lengths[i]), Length: int(lengths[i]), Symbol: int32(v)}
		next += 1 << (32 - lengths[i])
	}
	return bitio.MustVLC(firstBits, codes)
}

// microsoft is the decoder for the MPEG-4 of Microsoft and for Windows Media Video 7. The decoder for version 8 embeds it.
type microsoft struct {
	decoder
	version microsoftVersion

	// These are the properties of the picture.
	bitRate     int
	alternates  bool // The rounding of the motion compensation alternates.
	rows        int  // The number of macroblock rows in a slice.
	hasSkip     bool // A bit before each macroblock tells if it has data.
	selects     bool // The macroblocks select the tables for the coefficients.
	lumaTable   int
	chromaTable int // The table for the chroma blocks and for inter blocks. The first one has the index 3 in microsoftRuns.
	meanTable   int
	vectorTable int
	usesPixels  bool // The prediction of the mean values uses the pixels of the adjacent blocks.

	meanDirection      int    // The code for the direction of this prediction.
	runBits, levelBits int    // The size of the numbers in the third type of escape code, or zero before the first one.
	intraStep          int    // The second type of escape code adds this number to the zeros of an intra block.
	interStep          int    // The same for an inter block.
	hasCoefficients    []bool // For each luma block of an I-picture, the bitstream has coefficients.

	// These are the orders of the coefficients. For an intra block, the order depends on the prediction.
	interOrder, intraOrder, horizontalOrder, verticalOrder *[64]uint8
}

// openMicrosoft returns a function that makes a decoder.
//
// Parameters:
//   - version: the version of the format.
func openMicrosoft(version microsoftVersion) func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
		d := new(microsoft)
		return d, d.initializeMicrosoft(stream, d, version)
	}
}

// initializeMicrosoft prepares the parts for the formats of Microsoft.
//
// Parameters:
//   - stream, self: refer to [decoder.initialize].
//   - version: the version of the format.
func (d *microsoft) initializeMicrosoft(stream *avcodec.Parameters, self format, version microsoftVersion) error {
	if avutil.CheckImageSize(stream.Width, stream.Height) != nil {
		return picture.Invalid("size")
	}
	d.initialize(stream, self)
	d.version, d.followsMPEG4 = version, true
	d.interOrder, d.intraOrder = &mpegtables.ZigzagOrder, &mpegtables.ZigzagOrder
	d.horizontalOrder, d.verticalOrder = &mpegtables.HorizontalOrder, &mpegtables.AlternateOrder
	if version == versionMS3 {
		d.lumaMeans, d.chromaMeans = &mpegtables.Version3LumaScales, &mpegtables.WMVChromaScales
	}
	if version != versionMS2 {
		d.interStep = 1
	}
	if version >= versionWMV7 {
		d.intraStep = 1
		d.lumaMeans, d.chromaMeans = &mpegtables.WMVLumaScales, &mpegtables.WMVChromaScales
		d.interOrder, d.intraOrder = &mpegtables.WMVInterOrder, &mpegtables.WMVIntraOrder
		d.horizontalOrder, d.verticalOrder = &mpegtables.WMVHorizontalOrder, &mpegtables.WMVVerticalOrder
	}
	if err := d.resize(); err != nil {
		return err
	}
	d.hasCoefficients = make([]bool, d.blockCount())
	d.rows = d.mbHeight
	return nil
}

// readTernary reads a number from 0 to 2.
//
// Parameters:
//   - r: the bitstream.
func readTernary(r *bitio.Reader) int {
	if !r.Flag() {
		return 0
	}
	return 1 + int(r.Bit())
}

// readHeader implements [format].
func (d *microsoft) readHeader() error {
	const startCode, startCodeBits, frameNumberBits = 0x100, 32, 5
	r := &d.r
	if d.isTooSmall() {
		return errHeader
	}
	if d.version == versionMS1 {
		if r.Bits(startCodeBits) != startCode {
			return errHeader
		}
		r.Skip(frameNumberBits)
	}
	switch r.Bits(2) {
	case 0:
		d.picture = avutil.PictureI
	case 1:
		d.picture = avutil.PictureP
	default:
		return errHeader
	}
	if d.quantizer = int(r.Bits(5)); d.quantizer == 0 {
		return errHeader
	}
	if d.picture == avutil.PictureI {
		if err := d.readSlices(); err != nil {
			return err
		}
	} else {
		d.hasSkip = d.version == versionMS1 || r.Flag()
	}
	d.readTables()
	d.levelBits, d.runBits = 0, 0
	return nil
}

// isTooSmall tells if the packet has less than one bit for 8 macroblocks. Such a picture has no usable data, but it needs much time.
func (d *microsoft) isTooSmall() bool { return d.r.Left()*8 < d.mbWidth*d.mbHeight }

// readSlices reads the size of the slices of an I-picture.
func (d *microsoft) readSlices() error {
	const first = 0x16 // The code minus this number is the number of slices.
	code := int(d.r.Bits(5))
	if d.version == versionMS1 {
		if code == 0 || code > d.mbHeight {
			return errHeader
		}
		d.rows = code
		return nil
	}
	if code <= first {
		return errHeader
	}
	d.rows = d.mbHeight / (code - first)
	return nil
}

// readTables reads the numbers of the tables from the header of a picture, and selects the rounding.
func (d *microsoft) readTables() {
	const headerBits = 32 // The size of the header with the rates in Windows Media Video 7.
	r, isIntra := &d.r, d.picture == avutil.PictureI
	if isIntra && d.version == versionWMV7 {
		d.readRates(headerBits)
	}
	if d.version <= versionMS2 {
		d.lumaTable, d.chromaTable, d.vectorTable = 2, 2, 0
	} else {
		if d.selects = d.version == versionWMV7 && d.bitRate > smallestSwitchRate && r.Flag(); !d.selects {
			d.readRunTables(isIntra)
		}
		d.meanTable = int(r.Bit())
		if !isIntra {
			d.vectorTable = int(r.Bit())
		}
	}
	d.usesPixels = !isIntra && d.version == versionWMV7 && d.width*d.height < 320*240 && d.bitRate <= largestPixelRate
	d.roundsDown = isIntra || d.alternates && !d.roundsDown
}

// readRunTables reads the numbers of the tables for the coefficients.
//
// Parameters:
//   - hasChroma: the chroma has its own number.
func (d *microsoft) readRunTables(hasChroma bool) {
	d.chromaTable = readTernary(&d.r)
	if d.lumaTable = d.chromaTable; hasChroma {
		d.lumaTable = readTernary(&d.r)
	}
}

// readRates reads the frame rate and the bit rate. The versions before Windows Media Video 7 have them after an I-picture.
//
// Parameters:
//   - end: the position after the numbers. The function ignores them if they are not there.
func (d *microsoft) readRates(end int) {
	size := 5 + 11
	if d.version >= versionMS3 {
		size++
	}
	left := end - d.r.Position()
	if left >= size+8 {
		return
	}
	if d.alternates = false; left < size {
		return
	}
	d.r.Skip(5) // The frame rate.
	d.bitRate = int(d.r.Bits(11)) * 1024
	d.alternates = d.version >= versionMS3 && d.r.Flag()
}

// startRow implements [format].
func (d *microsoft) startRow() bool {
	if d.startY+d.rows == d.y {
		return true
	}
	d.lastMean = [3]int{128, 128, 128}
	return false
}

// nextSlice implements [format].
func (d *microsoft) nextSlice(failed bool) bool {
	if failed || d.rows == 0 || d.x != 0 || d.y%d.rows != 0 || d.r.Left() < 0 {
		return false
	}
	if d.version < versionWMV7 {
		d.clearEdges()
	}
	return true
}

// finish implements [format].
func (d *microsoft) finish(packet *avcodec.Packet) {
	if d.version < versionWMV7 && d.picture == avutil.PictureI {
		d.readRates(8 * len(packet.Data))
	}
	d.decoder.finish(packet)
}

// readMacroblock implements [format].
func (d *microsoft) readMacroblock() result {
	r := &d.r
	if d.version >= versionMS3 && r.Left() <= 0 {
		return resultError
	}
	if d.picture == avutil.PictureP && d.hasSkip && r.Flag() {
		d.skip(false)
		return resultNext
	}
	pattern, ok := 0, true
	if d.version < versionMS3 {
		pattern, ok = d.readOldType()
	} else {
		pattern = d.readType(changedPatterns()[3])
	}
	if !ok {
		return resultError
	}
	d.predictsAC = d.intra && d.version > versionMS1 && r.Flag()
	if d.version < versionMS3 {
		if pattern, ok = d.readLumaPattern(pattern); !ok {
			return resultError
		}
	}
	if d.intra {
		d.current.kinds[d.mb] = kindIntra
		if d.usesPixels {
			d.meanDirection = int(r.VLC(meanDirections()))
		}
	}
	d.selectTables(pattern)
	if !d.intra {
		v := d.predictVector(0, 0)
		if d.version < versionMS3 {
			v = point{d.readOldVectorPart(v.x), d.readOldVectorPart(v.y)}
		} else {
			v = d.readVector(v)
		}
		d.vectors[0][0], d.current.kinds[d.mb] = v, kindForward
	}
	d.clearBlocks()
	for n := range d.blocks {
		if !d.readBlock(&d.blocks[n], n, pattern<<n&32 != 0, d.interOrder) {
			return resultError
		}
	}
	return resultNext
}

// readOldType reads the type of a macroblock and the pattern of its chroma blocks in the versions 1 and 2. The result is false if
// the code is damaged.
func (d *microsoft) readOldType() (pattern int, ok bool) {
	const isIntra = 4
	table, most := intraTypes(), 3
	switch {
	case d.picture == avutil.PictureP && d.version == versionMS1:
		table, most = interTypes(), 7
	case d.picture == avutil.PictureP:
		table, most = version2Types(), 7
	case d.version == versionMS2:
		table = version2Intra()
	}
	code := int(d.r.VLC(table))
	if code < 0 || code > most {
		return 0, false
	}
	d.intra = d.picture == avutil.PictureI || code&isIntra != 0
	return code & 3, true
}

// readLumaPattern reads the pattern of the luma blocks in the versions 1 and 2. It returns the pattern of all blocks, and false if
// the code is damaged.
//
// Parameters:
//   - chroma: the pattern of the chroma blocks.
func (d *microsoft) readLumaPattern(chroma int) (pattern int, ok bool) {
	luma := int(d.r.VLC(lumaPatterns()))
	if luma < 0 {
		return 0, false
	}
	isInverted := !d.intra && (d.version == versionMS1 || chroma != 3) || d.intra && d.version == versionMS1 && d.picture == avutil.PictureP
	if isInverted {
		luma ^= 15
	}
	return luma<<2 | chroma, true
}

// readType reads the type of a macroblock and the pattern of its blocks in version 3 and in Windows Media Video.
//
// Parameters:
//   - table: the codes for a P-picture.
func (d *microsoft) readType(table *bitio.VLC) (pattern int) {
	const isInter = 0x40
	if d.picture == avutil.PictureP {
		code := int(d.r.VLC(table))
		d.intra = code&isInter == 0
		return code & 63
	}
	d.intra = true
	pattern = int(d.r.VLC(intraPatterns())) & 63
	// The code has the difference to a prediction from the adjacent blocks.
	for n, at := range d.at[:4] {
		left, corner, above := d.hasCoefficients[at-1], d.hasCoefficients[at-1-d.blockStride], d.hasCoefficients[at-d.blockStride]
		prediction := above
		if corner == above {
			prediction = left
		}
		if prediction {
			pattern ^= 32 >> n
		}
		d.hasCoefficients[at] = pattern<<n&32 != 0
	}
	return pattern
}

// selectTables reads the number of the table for the coefficients, if the macroblocks select it.
//
// Parameters:
//   - pattern: the pattern of the blocks.
func (d *microsoft) selectTables(pattern int) {
	if d.selects && pattern != 0 {
		d.readRunTables(false)
	}
}

// readOldVectorPart reads one part of a vector in the versions 1 and 2.
//
// Parameters:
//   - prediction: the prediction.
func (d *microsoft) readOldVectorPart(prediction int) int {
	v := int(d.r.VLC(vectorCodes()))
	switch {
	case v < 0:
		return noVector
	case v == 0:
		return prediction
	case d.r.Flag():
		v = -v
	}
	return wrapVector(v + prediction)
}

// readVector reads a vector in version 3 and in Windows Media Video.
//
// Parameters:
//   - prediction: the prediction.
func (d *microsoft) readVector(prediction point) point {
	const middle = 32
	code := int(d.r.VLC(microsoftVectors()[d.vectorTable]))
	v := point{code >> 8, code & 0xFF}
	if code == 0 {
		v.x = int(d.r.Bits(6))
		v.y = int(d.r.Bits(6))
	}
	return point{wrapVector(v.x + prediction.x - middle), wrapVector(v.y + prediction.y - middle)}
}

// wrapVector limits one part of a vector to its range.
//
// Parameters:
//   - v: the number.
func wrapVector(v int) int {
	const size = 64
	if v <= -size {
		return v + size
	}
	if v >= size {
		return v - size
	}
	return v
}

// readBlock reads the coefficients of a block. The result is false if it is damaged.
//
// Parameters:
//   - b: gets the coefficients.
//   - n: the number of the block.
//   - isCoded: the block has coefficients.
//   - order: the order of the coefficients in an inter block.
func (d *microsoft) readBlock(b *blocks.Block, n int, isCoded bool, order *[64]uint8) bool {
	tables := microsoftRuns()
	if !d.intra {
		if d.last[n] = -1; !isCoded {
			return true
		}
		var ok bool
		d.last[n], ok = d.readLevels(tables[3+d.lumaTable], order, b, -1, 2*d.quantizer, (d.quantizer-1)|1)
		return ok
	}
	table := tables[d.lumaTable]
	if n > 3 {
		table = tables[3+d.chromaTable]
	}
	level, isAbove := d.readMean(n)
	if d.usesPixels {
		level = max(level, 0)
	} else if level > 256*d.meanScale(n) {
		return false
	}
	b[0] = int16(level)
	at, ok := 0, true
	if isCoded {
		order = d.intraOrder
		if d.predictsAC && isAbove {
			order = d.horizontalOrder
		} else if d.predictsAC {
			order = d.verticalOrder
		}
		if at, ok = d.readLevels(table, order, b, 0, 1, 0); !ok {
			return false
		}
	}
	d.predictAC(b, n, isAbove)
	if d.last[n] = at; d.predictsAC {
		d.last[n] = 63
	}
	d.scaleIntra(b, n)
	return true
}

// readMean reads the mean value of a block. It returns the value without its scale, and tells if the prediction is from the block
// above.
//
// Parameters:
//   - n: the number of the block.
func (d *microsoft) readMean(n int) (level int, isAbove bool) {
	r := &d.r
	if d.version <= versionMS2 {
		if level = int(r.VLC(oldMeans()[n>>2])); level < 0 {
			// The table keeps its old value. After a repair, FFmpeg has a value from the pixels of the repaired picture there.
			return -1, false
		}
		level -= 256
	} else {
		level = int(r.VLC(microsoftMeans()[d.meanTable][n>>2]))
		hasSign := level != 0
		if level == meanEscape {
			level = int(r.Bits(8))
		}
		if hasSign && r.Flag() {
			level = -level
		}
	}
	if d.version == versionMS1 {
		last := &d.lastMean[max(n-3, 0)]
		*last += level
		return *last, false
	}
	var prediction int
	if d.usesPixels && (n == 0 || n > 3) {
		prediction, isAbove = d.predictFromPixels(n)
	} else {
		prediction, isAbove = d.predictMean(n)
	}
	level += prediction
	d.means[d.at[n]] = int16(level * d.meanScale(n))
	return level, isAbove
}

// predictMean returns the prediction for the mean value of a block without its scale, and tells if it is from the block above.
//
// Parameters:
//   - n: the number of the block.
func (d *microsoft) predictMean(n int) (mean int, isAbove bool) {
	at, step, scale := d.at[n], d.stepOf(n), d.meanScale(n)
	left, corner, above := int(d.means[at-1]), int(d.means[at-1-step]), int(d.means[at-step])
	if d.isFirstLine && n&2 == 0 && d.version < versionWMV7 {
		corner, above = 1024, 1024
	}
	left, corner, above = divideMean(left, scale), divideMean(corner, scale), divideMean(above, scale)
	horizontal, vertical := max(left-corner, corner-left), max(corner-above, above-corner)
	switch {
	case d.usesPixels && n < 3:
		isAbove = n == 2
	case d.version < versionWMV7:
		isAbove = horizontal <= vertical
	default:
		isAbove = horizontal < vertical
	}
	if isAbove {
		return above, true
	}
	return left, false
}

// predictFromPixels is [microsoft.predictMean] for the first block of a plane in small pictures of Windows Media Video 7. The
// bitstream gives the direction.
//
// Parameters:
//   - n: the number of the block.
func (d *microsoft) predictFromPixels(n int) (mean int, isAbove bool) {
	const lumaAbove, chromaAbove = 1, 2
	plane, x, y, bit := 0, 16*d.x, 16*d.y, lumaAbove
	if n > 3 {
		plane, x, y, bit = n-3, 8*d.x, 8*d.y, chromaAbove
	}
	isAbove = d.meanDirection&bit != 0
	if isAbove {
		y -= 8
	} else {
		x -= 8
	}
	scale := d.meanScale(n)
	if x < 0 || y < 0 {
		return (1024 + scale>>1) / scale, isAbove
	}
	p, sum := &d.current.planes[plane], 0
	for row := range 8 {
		for _, v := range p.Pix[(y+row)*p.Stride+x:][:8] {
			sum += int(v)
		}
	}
	return (sum + 4*scale) / (8 * scale), isAbove
}

// readLevels reads the codes of a block. It returns the position of the last coefficient, and false if the block is damaged.
//
// Parameters:
//   - table: the codes.
//   - order: the position of each coefficient.
//   - b: gets the coefficients.
//   - at: the position of the last coefficient before the codes.
//   - multiplier, offset: refer to [scale].
func (d *microsoft) readLevels(table *runTable, order *[64]uint8, b *blocks.Block, at, multiplier, offset int) (int, bool) {
	r := &d.r
	hasData := r.Left() >= 0 // FFmpeg also finds this before the codes.
	for {
		code := int(r.VLC(table.VLC))
		run, level := code&(lastRun|runMask), code>>levelShift
		if level != 0 {
			if level = level*multiplier + offset; r.Flag() {
				level = -level
			}
		} else {
			run, level = d.readLongLevel(table, multiplier, offset)
		}
		at += run & runMask
		isLast := run&lastRun != 0
		if at > 63 || at > 62 && !isLast {
			// FFmpeg keeps the coefficients before this one. Some encoders write such blocks.
			return 63, hasData
		}
		if at >= 0 { // It is negative only for a damaged code without a coefficient.
			b[order[at]] = int16(level)
		}
		if isLast {
			return at, true
		}
	}
}

// readLongLevel reads the zeros and the coefficient after the escape code. The zeros have the format of a [runTable].
//
// Parameters: refer to [microsoft.readLevels].
func (d *microsoft) readLongLevel(table *runTable, multiplier, offset int) (run, level int) {
	r := &d.r
	if d.version == versionMS1 {
		return d.readFullLevel(multiplier, offset)
	}
	isFirst := r.Flag()
	if !isFirst && !r.Flag() {
		return d.readFullLevel(multiplier, offset)
	}
	code := int(r.VLC(table.VLC))
	run, level = code&(lastRun|runMask), code>>levelShift
	if level <= 0 { // Only a damaged stream has a code that is not in the table, or two escape codes.
		r.Skip(1)
		return runMask, 0 // This is too far for all blocks.
	}
	last := run >> 7
	if isFirst {
		level += int(table.mostLevel[last][(run-1)&63])
	} else {
		run += int(table.mostRun[last][level]) + d.step()
	}
	if level = level*multiplier + offset; r.Flag() {
		level = -level
	}
	return run, level
}

// step returns the number that the second type of escape code adds to the zeros.
func (d *microsoft) step() int {
	if d.intra {
		return d.intraStep
	}
	return d.interStep
}

// readFullLevel reads the zeros and the coefficient without a code. Refer to [microsoft.readLongLevel].
//
// Parameters: refer to [microsoft.readLevels].
func (d *microsoft) readFullLevel(multiplier, offset int) (run, level int) {
	r := &d.r
	last := int(r.Bit()) * lastRun
	if d.version <= versionMS3 {
		run, level = int(r.Bits(6)), int(r.Signed(8))
	} else {
		if d.levelBits == 0 {
			d.readSizes()
		}
		run = int(r.Bits(d.runBits))
		isNegative := r.Flag()
		if level = int(r.Bits(d.levelBits)); isNegative {
			level = -level
		}
	}
	if level > 0 {
		level = level*multiplier + offset
	} else {
		level = level*multiplier - offset
	}
	return last | (run + 1), level
}

// readSizes reads the size of the numbers in the third type of escape code. A picture has these sizes only one time.
func (d *microsoft) readSizes() {
	r := &d.r
	if d.quantizer < 8 {
		if d.levelBits = int(r.Bits(3)); d.levelBits == 0 {
			d.levelBits = 8 + int(r.Bit())
		}
	} else {
		d.levelBits = 2
		for d.levelBits < 8 && !r.Flag() {
			d.levelBits++
		}
	}
	d.runBits = 3 + int(r.Bits(2))
}
