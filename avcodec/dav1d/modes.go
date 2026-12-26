// dav1d, syntax of the blocks
// Copyright © 2018-2021, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/decode.c in dav1d 1.6.0.

package dav1d

// isOneOf tells if a size of a block is in a set.
//
// Parameters:
//   - size: the size.
//   - set: the set. It has one bit for each size.
func isOneOf(size uint8, set uint32) bool { return set>>size&1 != 0 }

const (
	// interIntraSizes has the sizes for a mix of a prediction from another frame with a prediction from adjacent samples.
	interIntraSizes = 1<<block32x32 | 1<<block32x16 | 1<<block16x32 | 1<<block16x16 | 1<<block16x8 | 1<<block8x16 | 1<<block8x8

	// wedgeSizes has the sizes for a mix of two predictions with a mask that has the shape of a wedge.
	wedgeSizes = interIntraSizes | 1<<block32x8 | 1<<block8x32

	// fromLumaSizes has the sizes for a prediction of the chroma samples from the luma samples.
	fromLumaSizes = wedgeSizes | 1<<block16x4 | 1<<block8x4 | 1<<block4x16 | 1<<block4x8 | 1<<block4x4
)

// readBlock reads a block at the current position. The result is false if the data is not correct.
//
// Parameters:
//   - size: the size of the block.
//   - edges: the available samples.
func (t *tileReader) readBlock(size uint8, edges edgeFlags) bool {
	extent := &blockExtents[size]
	t.width, t.height = int(extent.width), int(extent.height)
	t.visibleX, t.visibleY = min(t.width, t.columns-t.x), min(t.height, t.rows-t.y)
	t.row.blocks = append(t.row.blocks, block{x: int16(t.x), y: int16(t.y), size: size, edges: edges})
	b := &t.row.blocks[len(t.row.blocks)-1]
	t.block = b
	b.hasChroma = t.layout != 0 && (t.width > t.smallX || t.x&1 != 0) && (t.height > t.smallY || t.y&1 != 0)

	line, x, y := t.at()
	var near surroundings
	above, left := &line.units[x], &t.left.units[y]
	if t.y > t.vectors.rows.start {
		near.above = above
	}
	if t.x > t.vectors.columns.start {
		near.left = left
	}
	state := unitState{references: [2]int8{-1, -1}, filters: [2]uint8{tapsUnknown, tapsUnknown}}
	segments := &t.header.segments
	if segments.enabled && (!segments.updatesMap || segments.data.beforeAll) && !t.readSegment(&state, above, left, false) {
		return false
	}
	segment := &segments.data.segments[b.segment]
	if !segment.global && segment.reference == -1 && !segment.skip && t.header.skipModes && min(t.width, t.height) > 1 &&
		t.symbols.adaptiveBit(&t.model.inter.skipModes[above.skipMode+left.skipMode]) {
		state.skipMode = 1
	}
	b.skip = state.skipMode != 0 || segment.skip || t.symbols.adaptiveBit(&t.model.modes.skips[above.skip+left.skip])
	if segments.enabled && segments.updatesMap && !segments.data.beforeAll {
		if !t.readSegment(&state, above, left, b.skip) {
			return false
		}
		segment = &segments.data.segments[b.segment]
	}
	state.skip = uint8(number(b.skip))
	if !b.skip {
		t.readDirectionalIndex()
	}
	if (t.x|t.y)&(t.square-1) == 0 {
		t.readChanges()
	}

	switch {
	case state.skipMode != 0:
	case !t.header.isIntra():
		if segment.reference >= 0 || segment.global {
			b.intra = segment.reference == 0
		} else {
			b.intra = !t.symbols.adaptiveBit(&t.model.inter.isInter[near.intra()])
		}
	case t.header.copiesFrame:
		b.intra = !t.symbols.adaptiveBit(&t.model.intra.copiesFrame)
	default:
		b.intra = true
	}
	switch {
	case b.intra:
		t.readIntra(&state, above, left)
	case t.header.isIntra():
		if !t.readCopy(&state) {
			return false
		}
	default:
		t.readInter(&state, near, segment)
	}

	// Keep the state for later blocks.
	across, down := int8(extent.log2Width), int8(extent.log2Height)
	if b.intra {
		across, down = int8(transformDimensions[b.transform].log2Width), int8(transformDimensions[b.transform].log2Height)
	}
	state.transform = across
	fill(line.units[x:x+t.width], state)
	state.transform = down
	fill(t.left.units[y:y+t.height], state)
	if b.hasChroma {
		mode := uint8(modeMean)
		if b.intra {
			mode = b.chromaMode
		}
		fill(line.chromaModes[x>>uint(t.smallX):][:(t.width+t.smallX)>>uint(t.smallX)], mode)
		fill(t.left.chromaModes[y>>uint(t.smallY):][:(t.height+t.smallY)>>uint(t.smallY)], mode)
	}
	if segments.enabled && segments.updatesMap {
		for i := range t.visibleY {
			fill(t.segments[(t.y+i)*t.stride+t.x:][:t.visibleX], b.segment)
		}
	}
	if !b.skip {
		t.area(t.x, t.y).markCoded(x, y, t.width, t.height)
	}
	return true
}

// readSegment reads the number of the segment.
//
// Parameters:
//   - state: receives the state for later blocks.
//   - above, left: the adjacent blocks.
//   - skip: true if the block has no coefficients. The segment then comes from the adjacent blocks.
func (t *tileReader) readSegment(state, above, left *unitState, skip bool) bool {
	h := &t.header.segments
	if h.updatesMap && !skip && h.temporal && t.symbols.adaptiveBit(&t.model.inter.isPredicted[above.predicted+left.predicted]) {
		state.predicted = 1
	}
	if !h.updatesMap || state.predicted != 0 {
		segment := uint8(0)
		if t.oldSegments != nil {
			segment = maxSegments
			for y := range t.visibleY {
				for _, v := range t.oldSegments[(t.y+y)*t.stride+t.x:][:t.visibleX] {
					segment = min(segment, v)
				}
			}
		}
		t.block.segment = segment
		return segment < maxSegments
	}

	// Predict the number from the adjacent blocks.
	context, predicted := 0, 0
	isLeft, isAbove := t.x > t.vectors.columns.start, t.y > t.vectors.rows.start
	position := t.y*t.stride + t.x
	switch {
	case isLeft && isAbove:
		l, a, corner := t.segments[position-1], t.segments[position-t.stride], t.segments[position-t.stride-1]
		switch {
		case l == a && corner == l:
			context = 2
		case l == a || corner == l || a == corner:
			context = 1
		}
		if predicted = int(l); a == corner {
			predicted = int(a)
		}
	case isLeft:
		predicted = int(t.segments[position-1])
	case isAbove:
		predicted = int(t.segments[position-t.stride])
	}
	if !skip {
		difference := t.symbols.symbol(t.model.modes.segments[context][:], maxSegments-1)
		last := h.data.last
		if predicted = segmentNear(difference, predicted, last+1); predicted > last || predicted < 0 {
			predicted = 0
		}
	}
	if predicted >= maxSegments {
		predicted = 0
	}
	t.block.segment = uint8(predicted)
	return true
}

// segmentNear finds the number of a segment from a prediction.
//
// Parameters:
//   - difference: the number from the bitstream. Small numbers are for segments near the prediction.
//   - predicted: the prediction.
//   - count: the number of segments.
func segmentNear(difference, predicted, count int) int {
	switch {
	case predicted == 0:
		return difference
	case predicted >= count-1:
		return count - difference - 1
	case difference <= 2*min(predicted, count-predicted-1):
		if difference&1 != 0 {
			return predicted + (difference+1)>>1
		}
		return predicted - difference>>1
	case 2*predicted < count:
		return difference
	}
	return count - (difference + 1)
}

// readDirectionalIndex reads the index of the directional filter for an area of 64x64 samples, if it is not known.
func (t *tileReader) readDirectionalIndex() {
	i := 0
	if t.sequence.largeSquares {
		i = t.x&16>>4 + t.y&16>>3
	}
	if t.directionalIndex[i] != -1 {
		return
	}
	v := int8(t.symbols.bits(t.header.directional.bits))
	t.directionalIndex[i] = v
	if t.width > 16 {
		t.directionalIndex[i+1] = v
	}
	if t.height > 16 {
		t.directionalIndex[i+2] = v
	}
	if t.width > 16 && t.height > 16 {
		t.directionalIndex[i+3] = v
	}
}

// readChange reads the change of a property.
//
// Parameters:
//   - list: the probabilities.
//   - shift: the logarithm of the unit of the change.
func (r *symbolReader) readChange(list *[4]uint16, shift int) int {
	v := r.symbol(list[:], 3)
	if v == 3 {
		n := 1 + r.bits(3)
		v = r.bits(n) + 1 + 1<<uint(n)
	}
	if v != 0 && r.evenBit() {
		v = -v
	}
	return v << uint(shift)
}

// readChanges reads the changes of the quantizer and of the filter levels at the start of a superblock.
func (t *tileReader) readChanges() {
	h := &t.header.changes
	if !h.quantizer || t.block.skip && t.width == t.square && t.height == t.square {
		return
	}
	last, lastLevels := t.quantizer, t.levelChanges
	t.quantizer = clip(last+t.symbols.readChange(&t.model.modes.quantizerChanges, h.quantizerShift), 1, 255)
	if h.filter {
		count, first := 1, 0
		if h.separate {
			count, first = 4, 1
			if t.layout == 0 {
				count = 2
			}
		}
		for i := range count {
			change := t.symbols.readChange(&t.model.modes.filterChanges[first+i], h.filterShift)
			t.levelChanges[i] = int8(clip(int(t.levelChanges[i])+change, -63, 63))
		}
	}
	switch t.quantizer {
	case t.header.quantizer.index:
		t.quantizers = &t.parsing.quantizers
	case last:
	default:
		t.ownQuantizers.set(t.sequence, t.header, t.quantizer)
		t.quantizers = &t.ownQuantizers
	}
	switch t.levelChanges {
	case [4]int8{}:
		t.levels = &t.frameLevels
	case lastLevels:
	default:
		t.ownLevels.set(t.header, t.levelChanges)
		t.levels = &t.ownLevels
	}
}

// readAngle reads the change of the direction for a mode.
//
// Parameters:
//   - mode: the mode.
func (t *tileReader) readAngle(mode uint8) int8 {
	extent := &blockExtents[t.block.size]
	if extent.log2Width+extent.log2Height < 2 || mode < modeVertical || mode > modeVerticalLeft {
		return 0
	}
	return int8(t.symbols.symbol(t.model.modes.angles[mode-modeVertical][:], 6) - 3)
}

// readIntra reads the elements of a block without motion.
//
// Parameters:
//   - state: receives the state for later blocks.
//   - above, left: the adjacent blocks.
func (t *tileReader) readIntra(state, above, left *unitState) {
	b, m, r := t.block, &t.model, &t.symbols
	extent := &blockExtents[b.size]
	var list *[intraModes + 3]uint16
	if t.header.isIntra() {
		list = &m.intra.keyModes[keyModeContexts[above.mode]][keyModeContexts[left.mode]]
	} else {
		list = &m.inter.lumaModes[modeContexts[b.size]]
	}
	b.mode = uint8(r.symbol(list[:], intraModes-1))
	b.angle = t.readAngle(b.mode)
	state.mode = b.mode
	state.intra = 1
	b.smooth[0] = above.isSmooth() || left.isSmooth()
	if b.hasChroma {
		line, x, y := t.at()
		x, y = x>>uint(t.smallX), y>>uint(t.smallY)
		b.smooth[1] = isSmooth(line.chromaModes[x]) || isSmooth(t.left.chromaModes[y])
		t.readChromaMode()
	}
	if t.header.screenTools && max(t.width, t.height) <= 16 && t.width+t.height >= 4 {
		t.readPalettes(int(extent.log2Width+extent.log2Height-2), number(above.paletteSizes[0] > 0)+number(left.paletteSizes[0] > 0))
		state.paletteSizes = b.paletteSizes
	}
	if b.mode == modeMean && b.paletteSizes[0] == 0 && max(extent.log2Width, extent.log2Height) <= 3 && t.sequence.filterMode &&
		r.adaptiveBit(&m.modes.isRecursive[b.size-block32x32]) {
		b.mode = modeFilter
		b.angle = int8(r.symbol(m.modes.recursiveModes[:], 4))
	}
	if n := b.paletteSizes[0]; n > 0 {
		t.readIndexes(0, int(n), t.visibleX, t.visibleY, t.width, t.height)
	}
	if n := b.paletteSizes[1]; n > 0 {
		small := func(v, isSmall int) int { return (v + isSmall) >> uint(isSmall) }
		t.readIndexes(1, int(n), small(t.visibleX, t.smallX), small(t.visibleY, t.smallY), small(t.width, t.smallX), small(t.height, t.smallY))
	}

	line, x, y := t.at()
	if t.header.segments.lossless[b.segment] {
		b.transform, b.chromaTransform = size4x4, size4x4
	} else {
		b.transform, b.chromaTransform = largestTransforms[b.size][0], largestTransforms[b.size][t.layout]
		if d := &transformDimensions[b.transform]; t.header.transforms == transformSwitchable && d.most > size4x4 {
			context := number(left.transform >= int8(d.log2Height)) + number(above.transform >= int8(d.log2Width))
			for range r.symbol(m.modes.transformSizes[d.most-1][context][:], min(int(d.most), 2)) {
				b.transform = transformDimensions[b.transform].part
			}
		}
	}
	d := &transformDimensions[b.transform]
	fill(line.transforms[x:x+t.width], d.log2Width)
	fill(t.left.transforms[y:y+t.height], d.log2Height)
	t.readResidues()
	if t.hasMasks {
		t.markIntra()
	}
	if !t.header.isIntra() || t.header.copiesFrame {
		n := neighbor{references: references2{0, -1}, vectors: [2]vector{invalidVector}, size: b.size}
		t.vectors.fill(n, t.x, t.y, t.width, t.height)
	}
}

// readChromaMode reads the mode for the chroma samples.
func (t *tileReader) readChromaMode() {
	b, m, r := t.block, &t.model.modes, &t.symbols
	isAllowed := isOneOf(b.size, fromLumaSizes)
	if t.header.segments.lossless[b.segment] {
		isAllowed = t.width>>uint(t.smallX) <= 1 && t.height>>uint(t.smallY) <= 1
	}
	n := number(isAllowed)
	b.chromaMode = uint8(r.symbol(m.chromaModes[n][b.mode][:], chromaModes-2+n))
	if b.chromaMode != modeFromLuma {
		b.chromaAngle = t.readAngle(b.chromaMode)
		return
	}
	signs := r.symbol(m.lumaSigns[:], 7) + 1
	parts := [2]int{signs / 3, signs % 3}
	for i, sign := range parts {
		if sign == 0 {
			continue
		}
		v := r.symbol(m.lumaFactors[3*number(sign == 2)+parts[1-i]][:], 15) + 1
		if sign == 1 {
			v = -v
		}
		b.chromaFactors[i] = int8(v)
	}
}

// readResidues reads the coefficients of a block, or sets the contexts if the block has no coefficients.
func (t *tileReader) readResidues() {
	b := t.block
	line, x, y := t.at()
	chromaX, chromaY := x>>uint(t.smallX), y>>uint(t.smallY)
	if b.skip {
		fill(line.luma[x:x+t.width], noCoefficients)
		fill(t.left.luma[y:y+t.height], noCoefficients)
		if b.hasChroma {
			for plane := range 2 {
				fill(line.chroma[plane][chromaX:][:(t.width+t.smallX)>>uint(t.smallX)], noCoefficients)
				fill(t.left.chroma[plane][chromaY:][:(t.height+t.smallY)>>uint(t.smallY)], noCoefficients)
			}
		}
		return
	}
	luma, chroma := &transformDimensions[b.transform], &transformDimensions[b.chromaTransform]
	stepX, stepY := int(luma.width), int(luma.height)
	// A block with more than 64x64 samples has more than one part.
	for partY := 0; partY < t.visibleY; partY += 16 {
		for partX := 0; partX < t.visibleX; partX += 16 {
			endX, endY := min(t.visibleX, partX+16), min(t.visibleY, partY+16)
			for j := partY; j < endY; j += stepY {
				for i := partX; i < endX; i += stepX {
					if b.intra {
						t.readCoefficients(b.transform, 0, line.luma[x+i:], t.left.luma[y+j:], t.columns-t.x-i, t.rows-t.y-j, 0)
					} else {
						t.readTree(b.transform, 0, i, j, (i-partX)/stepX+number(partX > 0), (j-partY)/stepY+number(partY > 0))
					}
				}
			}
			if !b.hasChroma {
				continue
			}
			endX, endY = (endX+t.smallX)>>uint(t.smallX), (endY+t.smallY)>>uint(t.smallY)
			for plane := range 2 {
				for j := partY >> uint(t.smallY); j < endY; j += int(chroma.height) {
					for i := partX >> uint(t.smallX); i < endX; i += int(chroma.width) {
						kind := t.kinds[(y+j<<uint(t.smallY))*32+x+i<<uint(t.smallX)]
						t.readCoefficients(b.chromaTransform, 1+plane, line.chroma[plane][chromaX+i:], t.left.chroma[plane][chromaY+j:],
							(t.columns-t.x+t.smallX)>>uint(t.smallX)-i, (t.rows-t.y+t.smallY)>>uint(t.smallY)-j, kind)
					}
				}
			}
		}
	}
}

// readTree reads the coefficients for a part of a block with motion. The part can have more than one transform.
//
// Parameters:
//   - size: the size of the part.
//   - depth: the number of divisions.
//   - x, y: the position in the block, in units of 4 samples.
//   - column, row: the position in the block, in units of the size of the part.
func (t *tileReader) readTree(size uint8, depth, x, y, column, row int) {
	b := t.block
	d := &transformDimensions[size]
	if depth < 2 && b.splits[depth]>>uint(row*4+column)&1 != 0 {
		half := &transformDimensions[d.part]
		isRight := d.width >= d.height && t.x+x+int(half.width) < t.columns
		t.readTree(d.part, depth+1, x, y, column*2, row*2)
		if isRight {
			t.readTree(d.part, depth+1, x+int(half.width), y, column*2+1, row*2)
		}
		if d.height >= d.width && t.y+y+int(half.height) < t.rows {
			t.readTree(d.part, depth+1, x, y+int(half.height), column*2, row*2+1)
			if isRight {
				t.readTree(d.part, depth+1, x+int(half.width), y+int(half.height), column*2+1, row*2+1)
			}
		}
		return
	}
	line, atX, atY := t.at()
	atX, atY = atX+x, atY+y
	kind := t.readCoefficients(size, 0, line.luma[atX:], t.left.luma[atY:], t.columns-t.x-x, t.rows-t.y-y, 0)
	for i := range int(d.height) {
		fill(t.kinds[(atY+i)*32+atX:][:d.width], kind)
	}
}

// readTransforms reads the division of a block with motion into transforms.
func (t *tileReader) readTransforms() {
	b := t.block
	line, x, y := t.at()
	extent := &blockExtents[b.size]
	b.transform, b.chromaTransform = largestTransforms[b.size][0], largestTransforms[b.size][t.layout]
	isSwitchable := t.header.transforms == transformSwitchable
	across, down := extent.log2Width, extent.log2Height
	switch {
	case !b.skip && (t.header.segments.lossless[b.segment] || b.transform == size4x4):
		b.transform, b.chromaTransform = size4x4, size4x4
		across, down = 0, 0
	case isSwitchable && !b.skip:
		d := &transformDimensions[b.transform]
		for j := 0; j < t.height; j += int(d.height) {
			for i := 0; i < t.width; i += int(d.width) {
				t.readDivision(b.transform, 0, t.x+i, t.y+j, i/int(d.width), j/int(d.height))
			}
		}
		return
	}
	if isSwitchable {
		fill(line.transforms[x:x+t.width], across)
		fill(t.left.transforms[y:y+t.height], down)
	}
}

// readDivision reads the division of a part of a block.
//
// Parameters:
//   - size: the size of the part.
//   - depth: the number of divisions.
//   - x, y: the position in the frame, in units of 4 samples.
//   - column, row: the position in the block, in units of the size of the part.
func (t *tileReader) readDivision(size uint8, depth, x, y, column, row int) {
	d := &transformDimensions[size]
	above, left := t.above[t.x>>5].transforms[x&31:], t.left.transforms[y&31:]
	across, down := d.log2Width, d.log2Height
	if depth < 2 && size > size4x4 {
		context := number(above[0] < d.log2Width) + number(left[0] < d.log2Height)
		if t.symbols.adaptiveBit(&t.model.modes.transformSplits[2*(size64x64-int(d.most))-depth][context]) {
			t.block.splits[depth] |= 1 << uint(row*4+column)
			if d.most > size8x8 {
				half := &transformDimensions[d.part]
				right, bottom := x+int(half.width), y+int(half.height)
				isRight := d.width >= d.height && right < t.columns
				t.readDivision(d.part, depth+1, x, y, column*2, row*2)
				if isRight {
					t.readDivision(d.part, depth+1, right, y, column*2+1, row*2)
				}
				if d.height >= d.width && bottom < t.rows {
					t.readDivision(d.part, depth+1, x, bottom, column*2, row*2+1)
					if isRight {
						t.readDivision(d.part, depth+1, right, bottom, column*2+1, row*2+1)
					}
				}
				return
			}
			across, down = 0, 0
		}
	}
	fill(above[:d.width], across)
	fill(left[:d.height], down)
}
