// The syntax of a macroblock in H.264
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264_cavlc.c, h264_cabac.c and h264_parse.c in FFmpeg 9.1.

package h264

import "github.com/avsuite-go/ffmpeg/avcodec/intra"

// coefficientKind is the use of a block of coefficients.
type coefficientKind uint8

const (
	lumaFirsts   coefficientKind = iota // The first coefficients of the 16 blocks in a macroblock.
	lumaOthers                          // The other 15 coefficients of these blocks.
	lumaAll                             // 16 coefficients.
	lumaLarge                           // 64 coefficients.
	chromaFirsts                        // The first coefficients of the blocks in a plane of chroma.
	chromaOthers
)

// symbols reads the elements of a macroblock. H.264 has two entropy coders, and both use the same order of the elements.
type symbols interface {
	// skipped tells if the stream has no data for the macroblock.
	skipped() (bool, error)
	// fieldFlag tells if a pair of macroblocks is from fields.
	fieldFlag() bool
	// kind reads the type of a macroblock. The number of an intra type is -1 for a macroblock with motion.
	kind() (inter interKind, intra int, err error)
	// rawSamples returns the samples of a macroblock without compression.
	rawSamples(size int) ([]byte, error)
	// largeTransform tells if the blocks have 64 coefficients.
	largeTransform() bool
	// mode reads a prediction mode. The parameter is its prediction.
	mode(predicted int8) int8
	// chromaMode reads the prediction mode of the chroma planes.
	chromaMode() int
	// quarterKind reads the type of a quarter of a macroblock.
	quarterKind() (interKind, error)
	// reference reads the number of a reference for the part at a position in the cache. The count is more than one.
	reference(list, at, count int) int
	// difference reads the difference between a vector and its prediction, and its size.
	difference(list, at int) (x, y int32, size difference, err error)
	// codedBlocks reads which parts of the macroblock contain coefficients.
	codedBlocks(t blockType) (int, error)
	// changeQP reads the change of the quantizer and prepares the decoder for the coefficients.
	changeQP(t blockType) error
	// coefficients reads one block. The number of the block selects its position in the cache. The function multiplies the
	// coefficients by the scales, if there are any.
	coefficients(kind coefficientKind, plane, index int, block []int32, scan []uint8, scales []int32) error
}

// readMacroblock reads one macroblock from the stream. It does not make the samples.
func (s *slice) readMacroblock() error {
	s.raw = nil
	s.mb = s.at(s.x, s.y)
	if s.kind != intraSlice {
		skipped, err := s.symbols.skipped()
		if err != nil {
			return err
		}
		if skipped {
			s.readSkipped()
			s.coded[s.mb], s.chromaModes[s.mb], s.lastChange, s.codedParts = 0, 0, 0, 0
			return nil
		}
	}
	if s.adaptive && s.y&1 == 0 {
		s.field = s.symbols.fieldFlag()
	}
	s.previousSkipped = false
	var field blockType
	if s.field {
		field = typeField
	}
	s.findNeighbors(field)

	kind, number, err := s.symbols.kind()
	if err != nil {
		return err
	}
	s.owner[s.mb] = s.number
	if number >= 0 {
		intra := intraKinds[number]
		return s.readIntra(intra.block|field, int(intra.mode), int(intra.coded))
	}
	return s.readInter(kind.block|field, kind.parts)
}

// readIntra reads the data of a macroblock without motion.
//
// Parameters:
//   - t: the type.
//   - mode: the prediction mode of a block with 16x16 samples.
//   - coded: the parts of such a block that contain coefficients.
func (s *slice) readIntra(t blockType, mode, coded int) error {
	if t.has(typeRaw) {
		raw, err := s.symbols.rawSamples(samplesInBlock[s.sps.ChromaFormat] * int(s.sps.BitDepth) >> 3)
		if err != nil {
			return err
		}
		s.raw = raw
		// The deblocking filter uses a quantizer of zero, and all blocks contain coefficients.
		s.coded[s.mb], s.chromaModes[s.mb], s.motion.qp[s.mb], s.lastChange = 0xF7EF, 0, 0, 0
		intra.Fill(s.counts[s.mb][:], 0, 48, 48, 1, 16)
		s.motion.types[s.mb] = t
		return nil
	}
	s.fillCaches(t)
	if t.has(typeIntra4x4) {
		var err error
		if t, err = s.readModes(t); err != nil {
			return err
		}
	} else {
		var ok bool
		if s.lumaMode, ok = s.usableMode(mode, false); !ok {
			return invalid("prediction mode")
		}
	}
	if s.hasSmallChroma() {
		mode := s.symbols.chromaMode()
		s.chromaModes[s.mb] = uint8(mode)
		var ok bool
		if s.chromaMode, ok = s.usableMode(mode, true); !ok {
			return invalid("prediction mode of the chroma")
		}
	}
	if t.has(typeIntra4x4) {
		var err error
		if coded, err = s.symbols.codedBlocks(t); err != nil {
			return err
		}
	} else if coded > 15 && !s.hasSmallChroma() {
		return invalid("type of a macroblock without chroma")
	}
	return s.readCoefficients(t, coded)
}

// hasSmallChroma tells if the chroma planes are smaller than the luma plane. Planes of the same size use the syntax of the
// luma plane.
func (s *slice) hasSmallChroma() bool { return s.sps.ChromaFormat == 1 || s.sps.ChromaFormat == 2 }

// readModes reads the prediction modes of the blocks with 4x4 or 8x8 samples.
//
// Parameters:
//   - t: the type. The function returns it with the correct size of the transform.
func (s *slice) readModes(t blockType) (blockType, error) {
	modes := &s.cache.modes
	if s.pps.Transform8x8 && s.symbols.largeTransform() {
		t |= typeLarge
		for i := 0; i < 16; i += 4 {
			at := int(cacheIndex[i])
			fillCache(modes[at:], 2, 2, s.symbols.mode(s.predictMode(at)))
		}
	} else {
		for i := range 16 {
			at := int(cacheIndex[i])
			modes[at] = s.symbols.mode(s.predictMode(at))
		}
	}
	s.storeModes()

	// The first blocks can use a mode for blocks without a neighbor.
	if s.hasTop&0x8000 == 0 {
		for i := range 4 {
			mode := &modes[cacheFirst+i]
			switch *mode {
			case intra.Mean:
				*mode = intra.MeanLeft
			case intra.Horizontal, intra.HorizontalUp:
			default:
				return t, invalid("prediction mode of a block at the top")
			}
		}
	}
	for i, bit := range [4]int{0x8000, 0x2000, 0x80, 0x20} {
		if s.hasLeft&bit != 0 {
			continue
		}
		mode := &modes[cacheFirst+i*cacheWidth]
		switch *mode {
		case intra.Mean:
			*mode = intra.MeanTop
		case intra.MeanLeft:
			*mode = intra.Middle
		case intra.Vertical, intra.DownLeft, intra.VerticalLeft:
		default:
			return t, invalid("prediction mode of a block at the left side")
		}
	}
	return t, nil
}

// usableMode changes the mode for the mean of the neighbors if some neighbors are not available. It returns false if the
// mode is not correct.
//
// Parameters:
//   - mode: the mode for a block of 16x16 samples or for the chroma.
//   - chroma: the mode is for the chroma.
func (s *slice) usableMode(mode int, chroma bool) (int, bool) {
	if mode < 0 || mode > intra.WholePlane {
		return 0, false
	}
	if s.hasTop&0x8000 == 0 {
		switch mode {
		case intra.WholeMean:
			mode = intra.WholeMeanLeft
		case intra.WholeHorizontal:
		default:
			return 0, false
		}
	}
	if s.hasLeft&0x8080 != 0x8080 {
		switch mode {
		case intra.WholeMean:
			mode = intra.WholeMeanTop
		case intra.WholeVertical:
		case intra.WholeMeanLeft:
			mode = intra.WholeMiddle
		default:
			return 0, false
		}
		if chroma && s.hasLeft&0x8080 != 0 {
			// Only one half of the left column is available. This occurs if one of the two macroblocks has motion.
			index := 0
			if s.hasLeft&0x8000 == 0 {
				index = 1
			}
			if mode == intra.WholeMiddle {
				index += 2
			}
			mode = intra.WholeMeanL0T + index
		}
	}
	return mode, true
}

// readInter reads the data of a macroblock with motion.
//
// Parameters:
//   - t: the type.
//   - parts: the number of parts.
func (s *slice) readInter(t blockType, parts int) error {
	s.fillCaches(t)
	large := s.pps.Transform8x8
	switch {
	case parts == 4:
		var err error
		if t, large, err = s.readQuarters(t); err != nil {
			return err
		}
	case t.has(typeDirect):
		t = s.predictDirect(t)
		for list := range s.cache.differences {
			fillCache(s.cache.differences[list][cacheFirst:], 4, 4, difference{})
		}
		large = large && s.sps.Direct8x8
	default:
		if err := s.readParts(t, parts); err != nil {
			return err
		}
	}
	s.chromaModes[s.mb] = 0
	s.storeMotion(t)
	coded, err := s.symbols.codedBlocks(t)
	if err != nil {
		return err
	}
	if large && coded&15 != 0 && s.symbols.largeTransform() {
		t |= typeLarge
	}
	return s.readCoefficients(t, coded)
}

// readReference reads the number of a reference.
//
// Parameters:
//   - t: the type of the macroblock.
//   - list: the list of references.
//   - at: the position of the part in the cache.
func (s *slice) readReference(t blockType, list, at int) (int8, error) {
	count := s.referenceCounts[list]
	if s.adaptive && s.field {
		count *= 2
	}
	if count <= 1 || t.has(typeFirstOnly) {
		return 0, nil
	}
	reference := s.symbols.reference(list, at, count)
	if uint(reference) >= uint(count) {
		return 0, invalid("number of a reference")
	}
	return int8(reference), nil
}

// readParts reads the vectors of one part or two parts.
//
// Parameters:
//   - t: the type.
//   - parts: the number of parts.
func (s *slice) readParts(t blockType, parts int) error {
	width, height, step := 4, 4, 0
	if t.has(type16x8) {
		height, step = 2, 2*cacheWidth
	} else if t.has(type8x16) {
		width, step = 2, 2
	}
	for list := range s.listCount {
		for part := range parts {
			at := cacheFirst + part*step
			reference := int8(listNotUsed)
			if t.partUses(part, list) {
				var err error
				if reference, err = s.readReference(t, list, at); err != nil {
					return err
				}
			} else if parts == 1 {
				continue
			}
			fillCache(s.cache.references[list][at:], width, height, reference)
		}
	}
	for list := range s.listCount {
		for part := range parts {
			at := cacheFirst + part*step
			var v vector
			var size difference
			if t.partUses(part, list) {
				reference := int(s.cache.references[list][at])
				if parts == 1 {
					v = s.predictVector(at, 4, list, reference)
				} else {
					v = s.predictHalf(height == 2, part, list, reference)
				}
				x, y, read, err := s.symbols.difference(list, at)
				if err != nil {
					return err
				}
				v, size = vector{v.x + int16(x), v.y + int16(y)}, read
			} else if parts == 1 {
				continue
			}
			fillCache(s.cache.vectors[list][at:], width, height, v)
			fillCache(s.cache.differences[list][at:], width, height, size)
		}
	}
	return nil
}

// readQuarters reads the types and the vectors of the four quarters. It returns the type of the macroblock, and if the
// transform can have 64 coefficients.
//
// Parameters:
//   - t: the type.
func (s *slice) readQuarters(t blockType) (blockType, bool, error) {
	var kinds [4]interKind
	var all blockType
	for i := range kinds {
		var err error
		if kinds[i], err = s.symbols.quarterKind(); err != nil {
			return t, false, err
		}
		s.quarters[i] = kinds[i].block
		all |= kinds[i].block
	}
	if all.has(typeDirect) {
		t = s.predictDirect(t)
		for list := range s.cache.references {
			s.cache.references[list][cacheFirst+2] = partNotKnown
			s.cache.references[list][cacheFirst+2+2*cacheWidth] = partNotKnown
		}
		for i, quarter := range s.quarters {
			fillCache(s.cache.directs[cacheIndex[4*i]:], 2, 2, uint8(quarter>>1))
		}
	}
	for list := range s.listCount {
		references := &s.cache.references[list]
		for i, kind := range kinds {
			if kind.block.has(typeDirect) {
				continue
			}
			at := int(cacheIndex[4*i])
			reference := int8(listNotUsed)
			if kind.block.partUses(0, list) {
				var err error
				if reference, err = s.readReference(t, list, at); err != nil {
					return t, false, err
				}
			}
			// The first block of the quarter gets its reference later, because the prediction for the quarters before it must not use
			// it.
			references[at+1], references[at+cacheWidth], references[at+cacheWidth+1] = reference, reference, reference
		}
	}
	small := all.has(type16x8 | type8x16 | type8x8)
	for i := range s.quarters {
		small = small || !s.sps.Direct8x8 && s.quarters[i].has(typeDirect)
	}
	for list := range s.listCount {
		for i, kind := range kinds {
			at := int(cacheIndex[4*i])
			s.cache.references[list][at] = s.cache.references[list][at+1]
			if kind.block.has(typeDirect) {
				fillCache(s.cache.differences[list][at:], 2, 2, difference{})
				continue
			}
			if !kind.block.partUses(0, list) {
				fillCache(s.cache.vectors[list][at:], 2, 2, vector{})
				fillCache(s.cache.differences[list][at:], 2, 2, difference{})
				continue
			}
			if err := s.readQuarter(kind, list, 4*i); err != nil {
				return t, false, err
			}
		}
	}
	return t, s.pps.Transform8x8 && !small, nil
}

// readQuarter reads the vectors of one quarter.
//
// Parameters:
//   - kind: the type of the quarter.
//   - list: the list of references.
//   - first: the number of the first block.
func (s *slice) readQuarter(kind interKind, list, first int) error {
	width, height := 1, 1
	if kind.block.has(type16x16 | type16x8) {
		width = 2
	}
	if kind.block.has(type16x16 | type8x16) {
		height = 2
	}
	for part := range kind.parts {
		at := int(cacheIndex[first+width*part])
		v := s.predictVector(at, width, list, int(s.cache.references[list][at]))
		x, y, size, err := s.symbols.difference(list, at)
		if err != nil {
			return err
		}
		v = vector{v.x + int16(x), v.y + int16(y)}
		fillCache(s.cache.vectors[list][at:], width, height, v)
		fillCache(s.cache.differences[list][at:], width, height, size)
	}
	return nil
}

// setQP changes the quantizer. It returns false if the quantizer is not in the permitted range.
//
// Parameters:
//   - change: the difference from the quantizer of the previous macroblock.
func (s *slice) setQP(change int) bool {
	count := s.quantizers.most + 1
	qp := s.qp + change
	if qp < 0 {
		qp += count
	} else if qp >= count {
		qp -= count
	}
	if qp < 0 || qp >= count {
		s.qp = count - 1
		return false
	}
	s.qp = qp
	s.updateChromaQP()
	return true
}

// updateChromaQP calculates the quantizers of the chroma planes.
func (s *slice) updateChromaQP() {
	for plane := range s.chromaQP {
		s.chromaQP[plane] = int(s.quantizers.chroma[plane][s.qp])
	}
}

// readCoefficients reads all coefficients of the macroblock and stores the data for the subsequent macroblocks.
//
// Parameters:
//   - t: the type.
//   - coded: the parts that contain coefficients. The lowest four bits are for luma, and the next two bits are for chroma.
func (s *slice) readCoefficients(t blockType, coded int) error {
	s.coded[s.mb], s.codedParts = uint16(coded), coded
	s.motion.types[s.mb] = t
	counts := &s.cache.counts
	if coded == 0 && !t.has(typeIntra16x16) {
		s.lastChange = 0
		s.counts[s.mb] = [48]uint8{}
		// The deblocking filter and the subsequent macroblocks need only the stored numbers.
		s.motion.qp[s.mb] = int8(s.qp)
		for plane := range 3 {
			fillCache(counts[cacheFirst+plane*5*cacheWidth:], 4, 4, 0)
		}
		return nil
	}
	if s.pps.Arithmetic && s.sps.ChromaFormat == 3 && t.has(typeLarge) {
		s.fixLargeCounts(t)
	}
	if err := s.symbols.changeQP(t); err != nil {
		return err
	}
	scan := &allScans[boolInt(s.qp == 0 && s.sps.TransformBypass)][boolInt(t.has(typeField))]
	if err := s.readLuma(t, coded, 0, scan); err != nil {
		return err
	}
	if s.sps.ChromaFormat == 3 {
		for plane := 1; plane < 3; plane++ {
			if err := s.readLuma(t, coded, plane, scan); err != nil {
				return err
			}
		}
	} else if err := s.readChroma(t, coded, scan); err != nil {
		return err
	}
	s.motion.qp[s.mb] = int8(s.qp)
	s.storeCounts()
	return nil
}

// readLuma reads the coefficients of the luma plane, or of a chroma plane that has the same size.
//
// Parameters:
//   - t: the type.
//   - coded: the parts that contain coefficients.
//   - plane: the plane.
//   - scan: the orders of the coefficients.
func (s *slice) readLuma(t blockType, coded, plane int, scan *scans) error {
	qp, counts := s.qp, &s.cache.counts
	if plane > 0 {
		qp = s.chromaQP[plane-1]
	}
	first := 16 * plane
	if t.has(typeIntra16x16) {
		s.means[plane] = [16]int32{}
		if err := s.symbols.coefficients(lumaFirsts, plane, lumaMeans+plane, s.means[plane][:], scan.small[:], nil); err != nil {
			return err
		}
		if coded&15 == 0 {
			fillCache(counts[cacheIndex[first]:], 4, 4, 0)
			return nil
		}
		s.keepCoded(0xF, plane)
		scales := s.quantizers.small[plane][qp][:]
		for i := first; i < first+16; i++ {
			if err := s.symbols.coefficients(lumaOthers, plane, i, s.block(i, 16), scan.small[1:], scales); err != nil {
				return err
			}
		}
		return nil
	}

	list := plane
	if !t.has(typeIntra) {
		list += 3
	}
	used := 0
	for quarter := range 4 {
		index := first + 4*quarter
		at := int(cacheIndex[index])
		if coded>>quarter&1 == 0 {
			fillCache(counts[at:], 2, 2, 0)
			continue
		}
		if t.has(typeLarge) {
			err := s.symbols.coefficients(lumaLarge, plane, index, s.block(index, 64), scan.large[:], s.quantizers.large[list][qp][:])
			if err != nil {
				return err
			}
			if counts[at] != 0 {
				used |= 1 << quarter
			}
			continue
		}
		scales := s.quantizers.small[list][qp][:]
		for i := index; i < index+4; i++ {
			if err := s.symbols.coefficients(lumaAll, plane, i, s.block(i, 16), scan.small[:], scales); err != nil {
				return err
			}
			used |= int(counts[cacheIndex[i]]) << quarter
		}
	}
	s.keepCoded(used, plane)
	return nil
}

// keepCoded stores which quarters contain coefficients other than zero. The deblocking filter uses this for streams
// without arithmetic coding.
//
// Parameters:
//   - used: one bit for each quarter.
//   - plane: the plane. The function does nothing for a chroma plane.
func (s *slice) keepCoded(used, plane int) {
	if plane == 0 && !s.pps.Arithmetic {
		s.coded[s.mb] |= uint16(used << 12)
	}
}

// block returns the memory for the coefficients of one block.
//
// Parameters:
//   - index: the number of the block.
//   - size: the number of coefficients.
func (s *slice) block(index, size int) []int32 { return s.residue[16*index:][:size:size] }

// readChroma reads the coefficients of the chroma planes.
//
// Parameters:
//   - t: the type.
//   - coded: the parts that contain coefficients.
//   - scan: the orders of the coefficients.
func (s *slice) readChroma(t blockType, coded int, scan *scans) error {
	if coded&0x30 != 0 {
		order := chromaScan[:]
		if s.sps.ChromaFormat == 2 {
			order = tallChromaScan[:]
		}
		for plane := range 2 {
			err := s.symbols.coefficients(chromaFirsts, plane+1, chromaMeans+plane, s.block(16+16*plane, 256), order, nil)
			if err != nil {
				return err
			}
		}
	}
	if coded&0x20 == 0 {
		fillCache(s.cache.counts[cacheIndex[16]:], 4, 4, 0)
		fillCache(s.cache.counts[cacheIndex[32]:], 4, 4, 0)
		return nil
	}
	for plane := range 2 {
		list := plane + 1
		if !t.has(typeIntra) {
			list += 3
		}
		scales := s.quantizers.small[list][s.chromaQP[plane]][:]
		for i := range 4 * int(s.sps.ChromaFormat) {
			// The coefficients of the blocks are adjacent. The caches have two blocks in each row.
			err := s.symbols.coefficients(chromaOthers, plane+1, 16+16*plane+i&3+i>>2*8, s.block(16+16*plane+i, 16), scan.small[1:], scales)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

// fixLargeCounts changes the numbers of coefficients from neighbors that have a transform of a different size. This
// applies only to arithmetic coding with large chroma planes. Some versions of x264 used different numbers.
//
// Parameters:
//   - t: the type.
func (s *slice) fixLargeCounts(t blockType) {
	old := s.x264Build >= 0 && s.x264Build < 151
	value := func(neighbor blockType) uint8 {
		if old && t.has(typeIntra) || !old && neighbor.has(typeRaw) {
			return countNotKnown
		}
		return 0
	}
	for plane := range 3 {
		counts := s.cache.counts[plane*5*cacheWidth:]
		for i, left := range s.leftType {
			if left != 0 && !left.has(typeLarge) {
				fillCache(counts[3+cacheWidth*(1+2*i):], 1, 2, value(left))
			}
		}
		if s.topType != 0 && !s.topType.has(typeLarge) {
			fillCache(counts[4:], 4, 1, value(s.topType))
		}
	}
}
