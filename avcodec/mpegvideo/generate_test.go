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

package mpegvideo

import (
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// generator makes correct streams with random macroblocks. The encoder of FFmpeg does not make fields, all types of motion, and
// some other parts of the standard.
type generator struct {
	bitio.Writer
	*rand.Rand
	layout
	coding
	chroma int

	x, y  int // The position of the macroblock in the picture, which can be a field.
	last  [2][2][2]int
	means [3]int
	scale int
}

// randomStream makes a stream.
//
// Parameters:
//   - seed: selects the stream.
//   - isMPEG2: use the headers of MPEG-2.
//   - count: the number of frames.
func randomStream(seed uint64, isMPEG2 bool, count int) []byte {
	g := &generator{Rand: rand.New(rand.NewPCG(seed, 1)), chroma: 1}
	g.isMPEG2, g.coding.progressive, g.frameOnly, g.structure = isMPEG2, true, true, avcodec.StructureFrame
	g.columns, g.rows = 3+g.IntN(4), 2*(2+g.IntN(2))
	if isMPEG2 {
		g.chroma, g.layout.progressive = 1+g.IntN(3), g.IntN(4) == 0
	}
	g.writeSequence()
	for i := range count {
		kind := avutil.PictureB
		switch {
		case i == 0:
			kind = avutil.PictureI
		case i%3 != 2:
			kind = avutil.PictureP
		}
		g.writeFrame(kind)
	}
	g.writeCode(codeSequenceEnd)
	return g.Bytes()
}

// writeCode writes a start code.
//
// Parameters:
//   - code: the code.
func (g *generator) writeCode(code uint32) {
	g.Align()
	g.Bits(32, code)
}

// writeFields writes the parts of a header.
//
// Parameters:
//   - parts: the number of bits and the value of each part.
func (g *generator) writeFields(parts ...int) {
	for i := 0; i < len(parts); i += 2 {
		g.Bits(parts[i], uint32(parts[i+1]))
	}
}

// writeSequence writes the headers of the sequence.
func (g *generator) writeSequence() {
	g.writeCode(codeSequence)
	g.writeFields(12, 16*g.columns, 12, 16*g.rows, 4, 1, 4, 3, 18, 1000, 1, 1, 10, 20, 1, 0, 1, 0)
	if g.isMPEG2 {
		progressive := 0
		if g.layout.progressive {
			progressive = 1
		}
		g.writeCode(codeExtension)
		g.writeFields(4, extensionSequence, 8, 0x48, 1, progressive, 2, g.chroma, 4, 0, 12, 0, 1, 1, 8, 0, 1, 0, 7, 0)
	}
	g.writeCode(codeGroup)
	g.writeFields(25, 1<<12, 2, 0)
}

// writeFrame writes one frame or its two fields.
//
// Parameters:
//   - kind: the type of the frame.
func (g *generator) writeFrame(kind avutil.PictureType) {
	g.kind = kind
	g.topFieldFirst = g.isMPEG2 && !g.layout.progressive && g.IntN(2) == 0
	if g.isMPEG2 {
		g.coding.progressive = g.layout.progressive || g.IntN(4) == 0
		g.frameOnly = g.layout.progressive || g.IntN(3) == 0
	}
	if g.coding.progressive || g.IntN(3) == 0 {
		g.structure = avcodec.StructureFrame
		g.writePicture(g.rows)
		return
	}
	first, second := avcodec.StructureBottomField, avcodec.StructureTopField
	if g.topFieldFirst {
		first, second = second, first
	}
	g.frameOnly, g.structure = false, first
	g.writePicture(g.rows / 2)
	if kind == avutil.PictureI && g.IntN(2) == 0 {
		g.kind = avutil.PictureP
	}
	g.structure = second
	g.writePicture(g.rows / 2)
}

// writePicture writes the headers and the slices of a frame or of a field.
//
// Parameters:
//   - rows: the number of rows of macroblocks.
func (g *generator) writePicture(rows int) {
	kinds := map[avutil.PictureType]int{avutil.PictureI: 1, avutil.PictureP: 2, avutil.PictureB: 3}
	g.fullPixels = [2]bool{}
	for i := range g.ranges {
		g.ranges[i] = [2]int{1 + g.IntN(4), 1 + g.IntN(4)}
		if !g.isMPEG2 {
			g.ranges[i][1] = g.ranges[i][0]
			g.fullPixels[i] = g.IntN(3) == 0
		}
	}
	g.writeCode(codePicture)
	g.writeFields(10, 0, 3, kinds[g.kind], 16, 0xFFFF)
	for i := range kinds[g.kind] - 1 {
		g.Flag(g.fullPixels[i])
		g.Bits(3, uint32(g.ranges[i][0]))
	}
	g.Bits(1, 0)
	if g.isMPEG2 {
		g.writePictureExtension()
	}
	for y := range rows {
		for x := 0; x < g.columns; {
			g.writeCode(uint32(codeFirstSlice + y))
			end := g.columns
			if g.IntN(3) == 0 {
				end = x + 1 + g.IntN(g.columns-x)
			}
			g.writeSlice(x, y, end)
			x = end
		}
	}
}

// writePictureExtension writes the extension of a picture header, and sometimes new weights.
func (g *generator) writePictureExtension() {
	flip := func() bool { return g.IntN(2) == 0 }
	g.precision = g.IntN(3)
	g.concealmentVectors, g.usesNonLinearScales, g.usesIntraBook, g.alternateOrder = flip(), flip(), flip(), flip()
	g.writeCode(codeExtension)
	g.writeFields(4, extensionPicture, 4, g.ranges[0][0], 4, g.ranges[0][1], 4, g.ranges[1][0], 4, g.ranges[1][1])
	g.writeFields(2, g.precision, 2, int(g.structure))
	for _, flag := range []bool{
		g.topFieldFirst, g.frameOnly, g.concealmentVectors, g.usesNonLinearScales, g.usesIntraBook, g.alternateOrder, false,
		g.coding.progressive, g.coding.progressive, false,
	} {
		g.Flag(flag)
	}
	if g.IntN(3) == 0 {
		g.writeCode(codeExtension)
		g.writeFields(4, extensionQuantMatrix)
		for range 4 {
			if load := flip(); load {
				g.Flag(true)
				for range 64 {
					g.Bits(8, uint32(8+g.IntN(32)))
				}
			} else {
				g.Flag(false)
			}
		}
	}
}

// writeScale writes a random scale of the quantizer.
func (g *generator) writeScale() {
	code := 1 + g.IntN(15)
	g.Bits(5, uint32(code))
	if g.scale = 2 * code; g.usesNonLinearScales {
		g.scale = NonLinearScales[code]
	}
}

// writeCodeOf writes a code from a table.
//
// Parameters:
//   - codes: the table.
//   - i: the index.
func (g *generator) writeCodeOf(codes []Code, i int) {
	g.Bits(int(codes[i].Length), uint32(codes[i].Bits))
}

// resetMeans sets the mean values to the middle of the range.
func (g *generator) resetMeans() {
	for i := range g.means {
		g.means[i] = 128 << g.precision
	}
}

// writeSlice writes the macroblocks of a slice.
//
// Parameters:
//   - x, y: the position of the first macroblock.
//   - end: the position after the last macroblock.
func (g *generator) writeSlice(x, y, end int) {
	g.x, g.y = x, y
	g.writeScale()
	g.Bits(1, 0)
	g.resetMeans()
	g.last = [2][2][2]int{}
	skips, previous := x, typeIntra
	for ; g.x < end; g.x++ {
		if g.x > x && g.x < end-1 && g.canSkip(previous) && g.IntN(3) == 0 {
			if skips++; g.kind == avutil.PictureP {
				g.last[0] = [2][2]int{}
			}
			g.resetMeans()
			continue
		}
		g.writeCodeOf(SkipCodes[:], skips)
		previous, skips = g.writeMacroblock(), 0
	}
}

// canSkip tells if the current macroblock can be one without data. In a B picture, it uses the last vectors.
//
// Parameters:
//   - previous: the type of the last macroblock.
func (g *generator) canSkip(previous macroblockType) bool {
	switch g.kind {
	case avutil.PictureP:
		return true
	case avutil.PictureB:
		for i, bit := range [2]macroblockType{typeForward, typeBackward} {
			v, a := g.last[i][0], g.wholeSpan()
			// The decoder uses the last vectors without the change for complete pixels.
			if previous&bit != 0 && (g.fullPixels[i] || !g.across().contains(v[0]) || !a.contains(v[1])) {
				return false
			}
		}
		return previous&typeIntra == 0
	}
	return false
}

// span is the position of a macroblock in one direction, and the size of the picture.
type span struct{ first, size, total int }

// contains tells if a vector moves the macroblock to a position in the picture.
//
// Parameters:
//   - v: the vector. The unit is half a pixel.
func (s span) contains(v int) bool {
	at := s.first + v>>1
	return at >= 0 && at+s.size+v&1 <= s.total
}

// across returns the horizontal position.
func (g *generator) across() span { return span{16 * g.x, 16, 16 * g.columns} }

// wholeSpan returns the vertical position for one vector for the complete macroblock.
func (g *generator) wholeSpan() span {
	if g.structure == avcodec.StructureFrame {
		return span{16 * g.y, 16, 16 * g.rows}
	}
	return span{16 * g.y, 16, 8 * g.rows}
}

// writeComponent writes one component of a random vector, and returns its value.
//
// Parameters:
//   - s: the position.
//   - limit: the code of the largest vector.
//   - last: the last value.
//   - unit: 2 if the unit of the vectors is one pixel.
func (g *generator) writeComponent(s span, limit, last, unit int) int {
	size := limit - 1
	half := 16 << size
	v := 0
	for range 20 {
		if try := g.IntN(2*half) - half; s.contains(unit * try) {
			v = try
			break
		}
	}
	difference := (v-last+half)&(2*half-1) - half
	if difference == 0 {
		g.writeCodeOf(VectorCodes[:], 0)
		return v
	}
	magnitude := max(difference, -difference) - 1
	g.writeCodeOf(VectorCodes[:], magnitude>>size+1)
	g.Flag(difference < 0)
	g.Bits(size, uint32(magnitude&(1<<size-1)))
	return v
}

// writeType selects a type for the macroblock and writes its code.
func (g *generator) writeType() macroblockType {
	var codes []bitio.Code
	switch g.kind {
	case avutil.PictureP:
		codes = forwardTypeCodes
	case avutil.PictureB:
		codes = bidirectionalTypeCodes
	default:
		codes = []bitio.Code{
			{Bits: 1, Length: 1, Symbol: int32(typeIntra)}, {Bits: 1, Length: 2, Symbol: int32(typeIntra | typeQuantizer)},
		}
	}
	c := codes[g.IntN(len(codes))]
	g.Bits(c.Length, c.Bits)
	return macroblockType(c.Symbol)
}

// writeMacroblock writes a random macroblock and returns its type.
func (g *generator) writeMacroblock() macroblockType {
	kind := g.writeType()
	isFrame := g.structure == avcodec.StructureFrame
	usesFields := isFrame && !g.frameOnly && g.IntN(2) == 0
	blockCount := 4 + 1<<g.chroma
	if kind&typeIntra != 0 {
		if isFrame && !g.frameOnly {
			g.Flag(usesFields)
		}
		if kind&typeQuantizer != 0 {
			g.writeScale()
		}
		if g.concealmentVectors {
			if !isFrame {
				g.Bits(1, 0)
			}
			x := g.writeComponent(g.across(), g.ranges[0][0], g.last[0][0][0], 1)
			y := g.writeComponent(g.wholeSpan(), g.ranges[0][1], g.last[0][0][1], 1)
			g.last[0] = [2][2]int{{x, y}, {x, y}}
			g.Bits(1, 1)
		} else {
			g.last = [2][2][2]int{}
		}
		for i := range blockCount {
			g.writeIntraBlock(i)
		}
		return kind
	}

	const field, whole, dual = 1, 2, 3
	mode := whole
	if kind&typeZero == 0 && !(isFrame && g.frameOnly) {
		mode = 1 + g.IntN(2)
		isInside := g.x > 0 && g.x < g.columns-1 && g.wholeSpan().contains(-32) && g.wholeSpan().contains(32)
		if isInside && g.kind == avutil.PictureP && g.IntN(2) == 0 {
			mode = dual
		}
		g.Bits(2, uint32(mode))
	}
	if isFrame && !g.frameOnly && kind&typePattern != 0 {
		g.Flag(usesFields)
	}
	if kind&typeQuantizer != 0 {
		g.writeScale()
	}
	if kind&typeZero != 0 {
		g.last[0] = [2][2]int{}
	}
	for i, bit := range [2]macroblockType{typeForward, typeBackward} {
		if kind&bit == 0 || kind&typeZero != 0 {
			continue
		}
		switch {
		case mode == dual:
			g.writeDualVector(isFrame)
		case mode == whole && isFrame:
			g.writeWholeVector(i)
		default:
			g.writeFieldVectors(i, isFrame, mode == whole)
		}
	}
	g.resetMeans()
	if kind&typePattern != 0 {
		pattern := 1 + g.IntN(1<<blockCount-1)
		more := blockCount - 6
		g.writeCodeOf(PatternCodes[:], pattern>>more)
		g.Bits(more, uint32(pattern&(1<<more-1)))
		for i := range blockCount {
			if pattern>>(blockCount-1-i)&1 != 0 {
				g.writeBlock(-1, false)
			}
		}
	}
	return kind
}

// writeWholeVector writes one vector for a macroblock in a frame.
//
// Parameters:
//   - direction: 0 for the previous picture and 1 for the next picture.
func (g *generator) writeWholeVector(direction int) {
	unit := 1
	if g.fullPixels[direction] {
		unit = 2
	}
	last := g.last[direction][0]
	x := g.writeComponent(g.across(), g.ranges[direction][0], last[0], unit)
	y := g.writeComponent(g.wholeSpan(), g.ranges[direction][1], last[1], unit)
	g.last[direction] = [2][2]int{{x, y}, {x, y}}
}

// writeFieldVectors writes vectors that apply to fields.
//
// Parameters:
//   - direction: refer to [generator.writeWholeVector].
//   - inFrame: the picture is a frame.
//   - halves: in a field, there is a vector for each half of the macroblock.
func (g *generator) writeFieldVectors(direction int, inFrame, halves bool) {
	count, step := 1, 1
	if inFrame || halves {
		count = 2
	}
	for i := range count {
		s := g.wholeSpan()
		switch {
		case inFrame:
			s, step = span{8 * g.y, 8, 8 * g.rows}, 2
		case halves:
			s.first, s.size = s.first+8*i, 8
		}
		g.Flag(g.IntN(2) == 0)
		last := g.last[direction][i]
		x := g.writeComponent(g.across(), g.ranges[direction][0], last[0], 1)
		y := g.writeComponent(s, g.ranges[direction][1], last[1]>>(step-1), 1)
		g.last[direction][i] = [2]int{x, y * step}
	}
	if count == 1 {
		g.last[direction][1] = g.last[direction][0]
	}
}

// writeDualVector writes a small vector for fields with the same parity, and the difference for the opposite parity. The largest
// vector that the decoder calculates from it is less than 16 pixels.
//
// Parameters:
//   - inFrame: the picture is a frame.
func (g *generator) writeDualVector(inFrame bool) {
	step := 1
	if inFrame {
		step = 2
	}
	var v [2]int
	for i := range v {
		last := g.last[0][0][i]
		if i == 1 {
			last >>= step - 1
		}
		// The span permits only vectors from -4 to 4 pixels.
		v[i] = g.writeComponent(span{4, 16, 24}, g.ranges[0][i], last, 1)
		switch g.IntN(3) {
		case 0:
			g.Bits(1, 0)
		case 1:
			g.Bits(2, 2)
		default:
			g.Bits(2, 3)
		}
	}
	v[1] *= step
	g.last[0] = [2][2]int{v, v}
}

// writeIntraBlock writes a block that uses no other picture.
//
// Parameters:
//   - i: the number of the block in the macroblock.
func (g *generator) writeIntraBlock(i int) {
	component, codes := 0, LumaSizeCodes[:]
	if i >= 4 {
		component, codes = i&1+1, ChromaSizeCodes[:]
	}
	mean := g.IntN(256 << g.precision)
	difference := mean - g.means[component]
	g.means[component] = mean
	size := 0
	for magnitude := max(difference, -difference); magnitude>>size != 0; size++ {
	}
	g.writeCodeOf(codes, size)
	if difference < 0 {
		difference += 1<<size - 1
	}
	g.Bits(size, uint32(difference))
	g.writeBlock(0, g.usesIntraBook)
}

// writeBlock writes random coefficients.
//
// Parameters:
//   - at: the position of the last coefficient, or -1. The block then has one coefficient or more.
//   - usesIntraBook: use the special codes of MPEG-2.
func (g *generator) writeBlock(at int, usesIntraBook bool) {
	codes := CoefficientCodes[:]
	if usesIntraBook {
		codes = IntraCoefficientCodes[:]
	}
	count := g.IntN(6)
	if at < 0 {
		count++
	}
	for range count {
		if at == lastCoefficient {
			break
		}
		run := g.IntN(min(4+g.IntN(28), lastCoefficient-at))
		level := 1 + g.IntN(max(200/g.scale, 1))
		if g.IntN(2) == 0 {
			level = 1 + g.IntN(min(level, 3))
		}
		negative := g.IntN(2) == 0
		g.writeCoefficient(codes, at < 0, run, level, negative)
		at += run + 1
	}
	g.writeCodeOf(codes, CoefficientCount+1)
}

// writeCoefficient writes a coefficient.
//
// Parameters:
//   - codes: the codes.
//   - isFirst: it is the first coefficient of a block that has no mean value.
//   - run: the number of zeros before it.
//   - level: the absolute value.
//   - negative: its sign.
func (g *generator) writeCoefficient(codes []Code, isFirst bool, run, level int, negative bool) {
	if isFirst && run == 0 && level == 1 {
		g.Bits(1, 1)
		g.Flag(negative)
		return
	}
	for i := range CoefficientCount {
		if int(CoefficientRuns[i]) == run && int(CoefficientLevels[i]) == level {
			g.writeCodeOf(codes, i)
			g.Flag(negative)
			return
		}
	}
	g.writeCodeOf(codes, CoefficientCount)
	g.Bits(6, uint32(run))
	value := level
	if negative {
		value = -level
	}
	switch {
	case g.isMPEG2:
		g.Bits(12, uint32(value)&0xFFF)
	case level < 128:
		g.Bits(8, uint32(value)&0xFF)
	case negative:
		g.Bits(16, 0x8000|uint32(256-level))
	default:
		g.Bits(16, uint32(level))
	}
}
