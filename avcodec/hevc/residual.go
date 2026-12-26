// HEVC transform blocks
// Copyright (C) 2012 - 2013 Guillaume Martres
// Copyright (C) 2012 - 2013 Mickael Raulet
// Copyright (C) 2012 - 2013 Gildas Cocherel
// Copyright (C) 2012 - 2013 Wassim Hamidouche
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

// Ported to Go from libavcodec/hevc/cabac.c and hevc/hevcdec.c in FFmpeg 9.1.

package hevc

import "math/bits"

// transformUnit has the data of the current transform block.
type transformUnit struct {
	lumaMode   uint8
	chromaMode uint8
	usesLuma   bool  // The mode of chroma is the same as that of luma.
	scale      int32 // The part of the residual of luma that chroma also has, in eighths. It is zero if chroma does not use it.
}

// residual has the coefficients of a transform block.
type residual struct {
	luma, other [32 * 32]int16 // The residual of luma, and that of the current plane of chroma.
}

// mostTransformDepth returns the largest number of divisions of the transform.
func (t *tree) mostTransformDepth() int {
	if !t.intra {
		return t.sps.MaxTransformHierarchyDepthInter
	}
	if t.partition == partQuarters {
		return t.sps.MaxTransformHierarchyDepthIntra + 1
	}
	return t.sps.MaxTransformHierarchyDepthIntra
}

// transformBlock decodes the residual of the current coding block.
func (t *tree) transformBlock() error {
	return t.divideTransform(transformPart{x: t.x, y: t.y, bits: t.bits})
}

// transformPart is a part of a coding block that has one transform for luma.
type transformPart struct {
	x, y, baseX, baseY int // The position of the part, and that of the block that contains the four parts.
	bits               uint
	depth              int
	index              int        // The number of the part.
	coded              [2][2]bool // The planes of chroma that have a residual. In 4:2:2, each plane has two blocks.
}

// hasChroma tells if a part has a residual in chroma.
func (p *transformPart) hasChroma() bool {
	return p.coded[0][0] || p.coded[0][1] || p.coded[1][0] || p.coded[1][1]
}

// divideTransform decodes the residual of a part. The function calls itself for the four quarters of a part.
//
// Parameters:
//   - p: the part. The flags for chroma are those of the larger part.
func (t *tree) divideTransform(p transformPart) error {
	isQuartered := t.intra && t.partition == partQuarters
	if p.depth == 0 || p.depth == 1 && isQuartered {
		chroma := 0
		if t.chroma == 3 {
			chroma = p.index
		}
		t.unit.lumaMode, t.unit.chromaMode, t.unit.usesLuma = t.lumaModes[p.index], t.chromaModes[chroma], t.usesLuma[chroma]
	}

	var divided bool
	if p.bits <= t.transformBits[1] && p.bits > t.transformBits[0] && p.depth < t.mostTransformDepth() && (p.depth > 0 || !isQuartered) {
		divided = t.symbol(contextSplitTransform + 5 - int(p.bits))
	} else {
		parts := !t.intra && t.partition != partWhole && t.sps.MaxTransformHierarchyDepthInter == 0
		divided = p.bits > t.transformBits[1] || p.depth == 0 && (isQuartered || parts)
	}

	if t.chroma == 3 || t.chroma != 0 && p.bits > 2 {
		for plane := range p.coded {
			coded := &p.coded[plane]
			if p.depth > 0 && !coded[0] && !coded[1] {
				continue
			}
			coded[0], coded[1] = t.symbol(contextCodedChroma+p.depth), false
			if t.chroma == 2 && (!divided || p.bits == 3) {
				coded[1] = t.symbol(contextCodedChroma + p.depth)
			}
		}
	}

	if divided {
		half := 1 << (p.bits - 1)
		for i := range 4 {
			part := transformPart{p.x + i&1*half, p.y + i>>1*half, p.x, p.y, p.bits - 1, p.depth + 1, i, p.coded}
			if err := t.divideTransform(part); err != nil {
				return err
			}
		}
		return nil
	}

	hasLuma := true
	if t.intra || p.depth != 0 || p.hasChroma() {
		context := contextCodedLuma
		if p.depth == 0 {
			context++
		}
		hasLuma = t.symbol(context)
	}
	if err := t.decodeUnit(&p, hasLuma); err != nil {
		return err
	}
	if hasLuma {
		fillSquare(t.coded, t.unitColumns, p.y>>2*t.unitColumns+p.x>>2, 1<<(p.bits-2), true)
	}
	t.findEdges(p.x, p.y, 1<<p.bits)
	return nil
}

// scanFor returns the sequence of the coefficients of a small block without motion.
//
// Parameters:
//   - mode: the mode of the prediction.
func scanFor(mode uint8) int {
	switch {
	case mode >= 6 && mode <= 14:
		return scanColumns
	case mode >= 22 && mode <= 30:
		return scanRows
	}
	return scanDiagonal
}

// decodeUnit makes the prediction from adjacent samples and adds the residual.
//
// Parameters:
//   - p: the part.
//   - hasLuma: true if luma has a residual.
func (t *tree) decodeUnit(p *transformPart, hasLuma bool) error {
	if t.intra {
		t.painter.paintIntra(t, 0, p.x, p.y, p.bits, t.unit.lumaMode)
	}
	hasChroma := p.hasChroma()
	if hasLuma || hasChroma {
		if err := t.readQuantizers(hasChroma); err != nil {
			return err
		}
	}
	scan, chromaScan := scanDiagonal, scanDiagonal
	if t.intra && p.bits < 4 {
		scan, chromaScan = scanFor(t.unit.lumaMode), scanFor(t.unit.chromaMode)
	}
	t.unit.scale = 0
	if hasLuma {
		t.decodeResidual(0, p.x, p.y, p.bits, scan, &t.luma)
	}
	if t.chroma == 0 {
		return nil
	}
	x, y, size := p.x, p.y, p.bits-t.shiftX[1]
	if p.bits == 2 && t.chroma != 3 {
		// The four smallest blocks of luma have one common block for each plane of chroma.
		if p.index != 3 {
			return nil
		}
		x, y, size = p.baseX, p.baseY, 2
	}
	usesResidual := t.pps.RangeExtension.CrossComponentPredictionEnabledFlag && hasLuma && (!t.intra || t.unit.usesLuma)
	for plane := 1; plane < 3; plane++ {
		if usesResidual {
			t.readScale(plane - 1)
		}
		blocks := 1
		if t.chroma == 2 {
			blocks = 2
		}
		for i := range blocks {
			top := y + i<<size
			if t.intra {
				t.painter.paintIntra(t, plane, x, top, size, t.unit.chromaMode)
			}
			switch {
			case p.coded[plane-1][i]:
				t.decodeResidual(plane, x, top, size, chromaScan, &t.other)
			case t.unit.scale != 0:
				clear(t.other[:1<<(2*size)])
				t.addLuma(size)
				t.painter.addResidual(t, plane, x, top, size, &t.other)
			}
		}
	}
	return nil
}

// readScale reads which part of the residual of luma a plane of chroma also has.
//
// Parameters:
//   - plane: 0 for the first plane of chroma.
func (t *tree) readScale(plane int) {
	t.unit.scale = 0
	n := 0
	for n < 4 && t.symbol(contextScale+4*plane+n) {
		n++
	}
	if n > 0 {
		t.unit.scale = 1 << uint(n-1)
		if t.symbol(contextScaleSign + plane) {
			t.unit.scale = -t.unit.scale
		}
	}
}

// addLuma adds a part of the residual of luma to that of chroma.
//
// Parameters:
//   - bits: the logarithm of the size of the block.
func (t *tree) addLuma(bits uint) {
	for i, v := range t.luma[:1<<(2*bits)] {
		t.other[i] += int16(t.unit.scale * int32(v) >> 3)
	}
}

// readQuantizers reads the differences of the quantizers if the stream has them at this position.
//
// Parameters:
//   - hasChroma: true if the current part has a residual in chroma.
func (t *tree) readQuantizers(hasChroma bool) error {
	if t.pps.CuQPDeltaEnabledFlag && !t.hasDelta {
		delta := t.countSymbols(contextQuantizer, 2, 5)
		if delta == 5 {
			n := t.countDirect(7)
			if n == 7 {
				return invalid("difference of the quantizer")
			}
			delta += 1<<uint(n) - 1 + int(t.coder.Bits(n))
		}
		if delta != 0 && t.coder.Direct() != 0 {
			delta = -delta
		}
		t.quantizerDelta, t.hasDelta = delta, true
		if half := t.depthOffset / 2; delta < -26-half || delta > 25+half {
			return invalid("difference of the quantizer")
		}
		t.setQuantizer()
	}
	if t.slice.hasChromaOffsets && hasChroma && !t.isBypassed && !t.hasChromaOffsets {
		t.chromaOffsets = [3]int{}
		if t.symbol(contextChromaOffset) {
			extension := &t.pps.RangeExtension
			index := 0
			if extension.ChromaQPOffsetListLenMinus1 > 0 {
				index = t.countSymbols(contextChromaOffsetIndex, 1, extension.ChromaQPOffsetListLenMinus1)
			}
			t.chromaOffsets = [3]int{0, int(extension.CbQPOffsetList[index]), int(extension.CrQPOffsetList[index])}
		}
		t.hasChromaOffsets = true
	}
	return nil
}

// levelScale has the factors for the remainder of a quantizer.
var levelScale = [6]int32{40, 45, 51, 57, 64, 72}

// scaler changes the numbers in the stream to coefficients.
type scaler struct {
	factor, half int64
	shift        uint
	list         *[64]uint8 // It is nil if all coefficients have the same factor.
	first        uint8      // The factor of the first coefficient.
	bits         uint       // The logarithm of the size of the block.
}

// newScaler prepares the change of the coefficients.
//
// Parameters:
//   - plane: the plane.
//   - bits: the logarithm of the size of the block.
//   - skipsTransform: true if the block has no transform.
func (t *tree) newScaler(plane int, bits uint, skipsTransform bool) (s scaler) {
	q := t.currentQuantizer
	if plane > 0 {
		q = min(max(q+t.slice.chromaOffsets[plane]+t.chromaOffsets[plane], -t.depthOffset), 57)
		q = chromaQuantizer(q, t.chroma)
	}
	q += t.depthOffset
	s.bits, s.shift = bits, uint(t.depth)+bits-5
	s.half = 1 << (s.shift - 1)
	s.factor = int64(levelScale[q%6]) << uint(q/6)
	if t.lists != nil && !(skipsTransform && bits > 2) {
		matrix := plane
		if !t.intra {
			matrix += 3
		}
		s.list, s.first = &t.lists.factors[bits-2][matrix], t.lists.first[bits-2][matrix]
	} else {
		s.factor *= 16
	}
	return s
}

// scale returns a coefficient.
//
// Parameters:
//   - level: the number in the stream.
//   - x, y: the position in the block.
func (s *scaler) scale(level int64, x, y int) int16 {
	level *= s.factor
	if s.list != nil {
		factor := s.first
		switch {
		case s.bits == 2:
			factor = s.list[(y<<2+x)&63]
		case x|y != 0 || s.bits == 3:
			factor = s.list[(y>>(s.bits-3)<<3+x>>(s.bits-3))&63]
		}
		level *= int64(factor)
	}
	return int16(min(max((level+s.half)>>s.shift, -32768), 32767))
}

// nonzeroContexts gives the contexts for the flags of the coefficients in a block with 4x4 coefficients. The first index is the
// sequence of the coefficients. The second is 0 for a transform of 4x4, and 1 plus the flags of the adjacent blocks for the other
// sizes.
var nonzeroContexts = [3][5][16]uint8{
	{
		{0, 2, 1, 6, 3, 4, 7, 6, 4, 5, 7, 8, 5, 8, 8, 8},
		{1, 1, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0},
		{2, 1, 2, 0, 1, 2, 0, 0, 1, 2, 0, 0, 1, 0, 0, 0},
		{2, 2, 1, 2, 1, 0, 2, 1, 0, 0, 1, 0, 0, 0, 0, 0},
		{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2},
	},
	{
		{0, 1, 4, 5, 2, 3, 4, 5, 6, 6, 8, 8, 7, 7, 8, 8},
		{1, 1, 1, 0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},
		{2, 2, 2, 2, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0},
		{2, 1, 0, 0, 2, 1, 0, 0, 2, 1, 0, 0, 2, 1, 0, 0},
		{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2},
	},
	{
		{0, 2, 6, 7, 1, 3, 6, 7, 4, 4, 8, 8, 5, 5, 8, 8},
		{1, 1, 1, 0, 1, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0},
		{2, 1, 0, 0, 2, 1, 0, 0, 2, 1, 0, 0, 2, 1, 0, 0},
		{2, 2, 2, 2, 1, 1, 1, 1, 0, 0, 0, 0, 0, 0, 0, 0},
		{2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2, 2},
	},
}

// readLast reads one coordinate of the last coefficient.
//
// Parameters:
//   - plane: the plane.
//   - bits: the logarithm of the size of the block.
//   - context: the number of the first context of the coordinate.
func (t *tree) readLast(plane int, bits uint, context int) (prefix int) {
	shift := bits - 2
	if plane == 0 {
		context += int(3*(bits-2) + (bits-1)>>2)
		shift = (bits + 1) >> 2
	} else {
		context += 15
	}
	most := int(2*bits - 1)
	for prefix < most && t.symbol(context+prefix>>shift) {
		prefix++
	}
	return prefix
}

// completeLast reads the bits of a coordinate that have no context.
//
// Parameters:
//   - prefix: the result of [tree.readLast].
func (t *tree) completeLast(prefix int) int {
	if prefix <= 3 {
		return prefix
	}
	n := prefix>>1 - 1
	return (2+prefix&1)<<uint(n) + int(t.coder.Bits(n))
}

// readRemaining reads the part of a level that is more than its flags can show.
//
// Parameters:
//   - rice: the number of low bits that always have the same length.
func (t *tree) readRemaining(rice int) int {
	const most = 32
	prefix := 0
	for prefix < most {
		const n = 8
		flags := t.coder.Peek(n)
		ones := bits.LeadingZeros8(^uint8(flags))
		if ones < n {
			t.coder.Drop(flags>>uint(n-1-ones), ones+1)
			prefix += ones
			break
		}
		t.coder.Drop(flags, n)
		prefix += n
	}
	if prefix < 3 {
		return prefix<<uint(rice) + int(t.coder.Bits(rice))
	}
	length := prefix - 3 + rice
	if prefix == most || length > 22 {
		return 0
	}
	start := (1<<uint(prefix-3) + 2) << uint(rice)
	if length > 16 {
		high := int(t.coder.Bits(16)) << uint(length-16)
		return start + (high | int(t.coder.Bits(length-16)))
	}
	return start + int(t.coder.Bits(length))
}

// block has the properties of the coefficients of a transform block.
type block struct {
	plane          int
	bits           uint // The logarithm of the size.
	scan           int
	skipsTransform bool
	isSummed       bool // Each value of the residual is the difference from the adjacent value.
	sumsRows       bool // The adjacent value is in the row above.
	mode           uint8
	scaler         scaler

	first          int // The first context of the flags for coefficients that are not zero, for the blocks after the first one.
	contexts       *[5][16]uint8
	usesOneContext bool // All flags use the same context.
	hidesSigns     bool
}

// decodeResidual reads the coefficients of a block, does the inverse transform and adds the result to the picture.
//
// Parameters:
//   - plane: the plane.
//   - x, y: the position in samples of luma.
//   - bits: the logarithm of the size of the block.
//   - scan: the sequence of the coefficients.
//   - coefficients: the memory for the coefficients.
func (t *tree) decodeResidual(plane, x, y int, bits uint, scan int, coefficients *[32 * 32]int16) {
	b := block{plane: plane, bits: bits, scan: scan, mode: t.unit.lumaMode}
	if plane > 0 {
		b.mode = t.unit.chromaMode
	}
	t.readBlockFlags(&b)
	lastX, lastY := t.readCoefficients(&b, coefficients)
	t.invertBlock(&b, lastX, lastY, coefficients)
	if t.unit.scale != 0 {
		t.addLuma(bits)
	}
	t.painter.addResidual(t, plane, x, y, bits, coefficients)
}

// readBlockFlags reads the flags before the coefficients of a block.
//
// Parameters:
//   - b: the block.
func (t *tree) readBlockFlags(b *block) {
	isChroma := 0
	if b.plane > 0 {
		isChroma = 1
	}
	extension := &t.sps.RangeExtension
	if !t.isBypassed {
		if t.pps.TransformSkipEnabledFlag && int(b.bits) <= t.pps.RangeExtension.Log2MaxTransformSkipBlockSizeMinus2+2 {
			b.skipsTransform = t.symbol(contextSkipTransform + isChroma)
		}
		b.scaler = t.newScaler(b.plane, b.bits, b.skipsTransform)
	}
	b.hidesSigns = t.pps.SignDataHidingEnabledFlag && !t.isBypassed
	if b.skipsTransform || t.isBypassed {
		switch {
		case t.intra && extension.ImplicitRDPCMEnabledFlag:
			b.isSummed, b.sumsRows = b.mode == modeHorizontal || b.mode == modeVertical, b.mode == modeVertical
		case !t.intra && extension.ExplicitRDPCMEnabledFlag:
			b.isSummed = t.symbol(contextSum + isChroma)
			b.sumsRows = b.isSummed && t.symbol(contextSumDirection+isChroma)
		}
		b.hidesSigns = b.hidesSigns && !b.isSummed
	}

	b.contexts = &nonzeroContexts[b.scan]
	b.usesOneContext = extension.TransformSkipContextEnabledFlag && (b.skipsTransform || t.isBypassed)
	b.first = 27 * isChroma
	switch {
	case b.usesOneContext:
		b.first = 40 + isChroma
	case b.bits == 2:
	case b.bits == 3 && b.plane == 0 && b.scan != scanDiagonal:
		b.first += 15
	case b.bits == 3:
		b.first += 9
	case b.plane == 0:
		b.first += 21
	default:
		b.first += 12
	}
}

// readCoefficients reads the coefficients of a block. It returns the position of the last one.
//
// Parameters:
//   - b: the block.
//   - coefficients: the output.
func (t *tree) readCoefficients(b *block, coefficients *[32 * 32]int16) (lastX, lastY int) {
	lastX, lastY = t.readLast(b.plane, b.bits, contextLastX), t.readLast(b.plane, b.bits, contextLastY)
	lastX, lastY = t.completeLast(lastX), t.completeLast(lastY)
	if b.scan == scanColumns {
		lastX, lastY = lastY, lastX
	}
	clear(coefficients[:1<<(2*b.bits)])

	groups := groupScans[b.scan][b.bits-2]
	order := blockScans[b.scan]
	lastGroup := int(groups.indexes[lastY>>2][lastX>>2])
	lastPosition := int(order.indexes[lastY&3][lastX&3])

	var coded [9]uint16 // For each row of blocks with 4x4 coefficients, the blocks that have a coefficient.
	aboveOne := 1
	for i := lastGroup; i >= 0; i-- {
		at := groups.places[i&63]
		right, below := coded[at.y&7]>>(at.x+1)&1, coded[at.y+1]>>at.x&1
		pattern := int(right + 2*below)
		isKnown := i == lastGroup || i == 0
		if !isKnown {
			context := contextGroup + min(pattern, 1)
			if b.plane > 0 {
				context += 2
			}
			if !t.symbol(context) {
				continue
			}
		}
		coded[at.y&7] |= 1 << at.x

		var list [16]uint8 // The positions of the coefficients.
		count, start := 0, 15
		if i == lastGroup {
			list[0], count, start = uint8(lastPosition), 1, lastPosition-1
		}
		count = t.readNonzero(b, i, pattern, start, count, isKnown, &list)
		if count == 0 {
			continue
		}
		t.readLevels(b, i, i == lastGroup, &aboveOne, list[:count], order, at, coefficients)
	}
	return lastX, lastY
}

// readNonzero reads the flags for the coefficients that are not zero, in a block with 4x4 coefficients. The result is their number.
//
// Parameters:
//   - b: the transform block.
//   - group: the number of the block with 4x4 coefficients.
//   - pattern: the flags of the adjacent blocks.
//   - start: the first position without a known flag.
//   - count: the number of the known coefficients.
//   - canBeEmpty: true if the block can have no coefficients.
//   - list: the output for the positions.
func (t *tree) readNonzero(b *block, group, pattern, start, count int, canBeEmpty bool, list *[16]uint8) int {
	if start < 0 {
		return count
	}
	contexts := &b.contexts[0]
	first := b.first
	switch {
	case b.usesOneContext:
		contexts = &b.contexts[4]
	case b.bits > 2:
		contexts = &b.contexts[1+pattern]
		if b.plane == 0 && group > 0 {
			first += 3
		}
	}
	states := t.states[contextNonzero+first:]
	states = states[:9]
	known := count
	for n := start; n > 0; n-- {
		list[count&15] = uint8(n)
		count += t.coder.Symbol(&states[contexts[n&15]])
	}
	list[count&15] = 0
	if count == known && !canBeEmpty {
		return count + 1 // The flag of the group shows that the last position has a coefficient.
	}
	context := first
	switch {
	case b.usesOneContext:
		context = first + 2
	case group == 0 && b.plane == 0:
		context = 0
	case group == 0:
		context = 27
	default:
		context += 2
	}
	return count + t.coder.Symbol(&t.states[contextNonzero+context])
}

// readLevels reads the values of the coefficients in a block with 4x4 coefficients.
//
// Parameters:
//   - b: the transform block.
//   - group: the number of the block with 4x4 coefficients.
//   - isLast: true for the block with the last coefficient of the transform block.
//   - aboveOne: the context for the next flag. It is zero after a level of more than 1.
//   - list: the positions of the coefficients.
//   - order: the sequence of the positions.
//   - at: the position of the block with 4x4 coefficients.
//   - coefficients: the output.
func (t *tree) readLevels(b *block, group int, isLast bool, aboveOne *int, list []uint8, order *scanOrder, at place, coefficients *[32 * 32]int16) {
	set := 0
	if group > 0 && b.plane == 0 {
		set = 2
	}
	if !isLast && *aboveOne == 0 {
		set++
	}
	first, second := contextAboveOne+4*set, contextAboveTwo+set
	if b.plane > 0 {
		first, second = first+16, second+4
	}

	var levels [16]uint8 // The smallest possible values.
	context, large := 1, -1
	flagged := min(len(list), 8)
	for i := range flagged {
		levels[i] = 1
		if t.symbol(first + context) {
			levels[i], context = 2, 0
			if large < 0 {
				large = i
			}
		} else if context == 1 || context == 2 {
			context++
		}
	}
	*aboveOne = context
	if large >= 0 && t.symbol(second) {
		levels[large]++
	}

	count := len(list)
	hidden := b.hidesSigns && list[0]-list[count-1] >= 4
	if hidden {
		count--
	}
	signs := t.coder.Bits(count) << uint(32-count)

	rice, kind := 0, 0
	adapts := t.sps.RangeExtension.PersistentRiceAdaptationEnabledFlag
	if adapts {
		if b.plane == 0 {
			kind = 2
		}
		if b.skipsTransform || t.isBypassed {
			kind++
		}
		rice = int(t.rice[kind]) / 4
	}
	sum, isFirst := 0, true
	x, y := int(at.x)<<2, int(at.y)<<2
	for i, n := range list {
		level := int(levels[i&15])
		most := 2
		if i == large {
			most = 3
		}
		if i >= flagged || level == most {
			if i >= flagged {
				level = 1
			}
			remaining := t.readRemaining(rice)
			level += remaining
			if level > 3<<uint(rice) && (adapts || rice < 4) {
				rice++
			}
			if adapts && isFirst {
				t.adaptRice(kind, remaining)
				isFirst = false
			}
		}
		sum += level
		negative := signs>>31 != 0
		signs <<= 1
		if hidden && i == count {
			negative = sum&1 != 0
		}
		if negative {
			level = -level
		}
		p := order.places[n&15]
		column, row := x+int(p.x), y+int(p.y)
		value := int16(level)
		if !t.isBypassed {
			value = b.scaler.scale(int64(level), column, row)
		}
		coefficients[(row<<b.bits+column)&1023] = value
	}
}

// adaptRice changes the statistics for the sizes of the coefficients.
//
// Parameters:
//   - kind: the kind of the coefficient.
//   - remaining: the result of [tree.readRemaining].
func (t *tree) adaptRice(kind, remaining int) {
	statistic := &t.rice[kind]
	rice := uint(*statistic / 4)
	if remaining >= 3<<rice {
		*statistic++
	} else if 2*remaining < 1<<rice && *statistic > 0 {
		*statistic--
	}
}

// invertBlock changes the coefficients of a block to the residual.
//
// Parameters:
//   - b: the block.
//   - lastX, lastY: the position of the last coefficient.
//   - coefficients: the input and output.
func (t *tree) invertBlock(b *block, lastX, lastY int, coefficients *[32 * 32]int16) {
	size := 1 << b.bits
	list := coefficients[:size*size]
	switch {
	case t.isBypassed:
	case b.skipsTransform:
		if t.sps.RangeExtension.TransformSkipRotationEnabledFlag && size == 4 && t.intra {
			for i := range 8 {
				list[i], list[15-i] = list[15-i], list[i]
			}
		}
		scaleSkipped(list, 15-t.depth-int(b.bits))
	case t.intra && b.plane == 0 && size == 4:
		invertSine(list, uint(20-t.depth))
	case lastX == 0 && lastY == 0:
		shift := uint(14 - t.depth)
		v := (int32(list[0])+1)>>1 + 1<<(shift-1)
		fillValue(list, int16(v>>shift))
	default:
		// The stream has the blocks with 4x4 coefficients along the diagonals, thus all coefficients are in a triangle.
		reach := 4 * (lastX>>2 + lastY>>2 + 1)
		transformKernels.Best(coefficients, b.bits, reach, uint(20-t.depth), &t.memory)
	}
	if b.isSummed {
		sumDifferences(list, size, b.sumsRows)
	}
}
