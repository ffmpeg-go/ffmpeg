// The parts that the two codes for macroblocks share
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from encoder/cabac.c, encoder/cavlc.c and encoder/rdo.c in x264 core 165, commit b35605ac.

package x264

// entropyCoder codes the parts of a macroblock with one of the two codes of the standard. The coder writes the codes, or it
// counts the bits for the mode decision.
type entropyCoder interface {
	// startCount sets the number of bits to zero.
	startCount()

	// counted returns the number of bits, with 8 bits for the fraction.
	counted() int

	// macroblock codes the complete macroblock.
	macroblock()

	// vector codes the difference between the vector of a block and its prediction. The parameters are the list, the index of
	// the block, and the size of the block in units of four pixels.
	vector(list, index, width, height int)

	// subPartitionP codes the partition of a block of 8x8 pixels in a P slice.
	subPartitionP(part partition)

	// luma8 codes the coefficients of a block of 8x8 pixels in all planes with the size of the luma.
	luma8(index int, intra bool)

	// residual codes the levels of a block. The parameters are the category, the index of the block, and the levels.
	residual(category, index int, levels []int32, intra bool)

	// blockMode codes the mode of an intra block of 4x4 or 8x8 pixels.
	blockMode(index int, mode int8)

	// intraPattern codes the pattern of the macroblock if the type is intra.
	intraPattern()

	// chromaPrediction codes the mode and the pattern of the chroma in an intra macroblock.
	chromaPrediction()
}

// codeSubVectors codes the vectors of a block of 8x8 pixels in a P slice.
//
// Parameters:
//   - e: the coder.
//   - part: the partition of the block.
//   - index: the index of the block, from 0 to 3.
func codeSubVectors(e entropyCoder, part partition, index int) {
	at := 4 * index
	switch part {
	case partL08x8:
		e.vector(0, at, 2, 2)
	case partL08x4:
		e.vector(0, at, 2, 1)
		e.vector(0, at+2, 2, 1)
	case partL04x8:
		e.vector(0, at, 1, 2)
		e.vector(0, at+1, 1, 2)
	case partL04x4:
		for i := range 4 {
			e.vector(0, at+i, 1, 1)
		}
	}
}

// codeVectorsB codes the vectors of a macroblock of the type [typeB8x8].
//
// Parameters:
//   - e: the coder.
//   - parts: the partitions of the four blocks.
func codeVectorsB(e entropyCoder, parts *[4]partition) {
	for list := range 2 {
		for i, part := range parts {
			if partitionUsesList[list][part] {
				e.vector(list, 4*i, 2, 2)
			}
		}
	}
}

// codePartVectors codes the vectors of a macroblock that has one or two partitions.
//
// Parameters:
//   - e: the coder.
//   - part: the partition of the macroblock.
//   - uses: tells which lists the partitions use.
func codePartVectors(e entropyCoder, part partition, uses *[2][2]bool) {
	for list := range 2 {
		switch part {
		case part16x16:
			if uses[list][0] {
				e.vector(list, 0, 4, 4)
			}
		case part16x8:
			for i, used := range uses[list] {
				if used {
					e.vector(list, 8*i, 4, 2)
				}
			}
		default:
			for i, used := range uses[list] {
				if used {
					e.vector(list, 4*i, 2, 4)
				}
			}
		}
	}
}

// codeChroma codes the coefficients of the chroma planes in the formats 4:2:0 and 4:2:2.
//
// Parameters:
//   - e: the coder.
//   - intra: the type of the macroblock is intra.
func (h *coder[P]) codeChroma(e entropyCoder, intra bool) {
	if h.mb.chromaPattern == 0 {
		return
	}
	for i := range 2 {
		e.residual(catChromaDC, chromaDC+i, h.dct.chromaMeans[i][:8>>h.chromaShiftY], intra)
	}
	if h.mb.chromaPattern == 2 {
		for i := 16; i < 48; i += 8 << h.chromaShiftY {
			for j := i; j < i+4; j++ {
				e.residual(catChromaAC, j, h.dct.small[j][1:], intra)
			}
		}
	}
}

// partitionSize returns the number of bits of a partition for the mode decision, with 8 bits for the fraction. The result does
// not have the bits of the pattern, of the mean values of the chroma, and of the references. It has the partition of a block
// only for the type [typeP8x8].
//
// Parameters:
//   - e: the coder. It must count the bits.
//   - index: the first block of 8x8 pixels.
//   - size: the size of the partition. It must be smaller than 16x16.
func (h *coder[P]) partitionSize(e entropyCoder, index int, size blockSize) int {
	e.startCount()
	width, height := 4, 2
	if h.mb.partition == part8x16 {
		width, height = 2, 4
	}
	switch kind := h.mb.kind; {
	case kind == typeP8x8:
		codeSubVectors(e, h.mb.subPartitions[index], index)
		e.subPartitionP(h.mb.subPartitions[index])
	case kind == typePL0:
		e.vector(0, 4*index, width, height)
	case kind > typeBDirect && kind < typeB8x8:
		for list := range 2 {
			if usesList[kind][list][min(index, 1)] {
				e.vector(list, 4*index, width, height)
			}
		}
	default:
		for list := range 2 {
			if partitionUsesList[list][h.mb.subPartitions[index]] {
				e.vector(list, 4*index, 2, 2)
			}
		}
	}

	for range 1 + toInt(size < size8x8) {
		e.luma8(index, false)
		if h.mb.chromaPattern != 0 {
			if h.chromaFormat() == chroma422 {
				first := 5 * index & 9
				for _, i := range [4]int{16, 18, 32, 34} {
					e.residual(catChromaAC, first+i, h.dct.small[first+i][1:], false)
				}
			} else {
				e.residual(catChromaAC, 16+index, h.dct.small[16+index][1:], false)
				e.residual(catChromaAC, 32+index, h.dct.small[32+index][1:], false)
			}
		}
		index += blockHeights[size] >> 3
	}
	return e.counted()
}

// subPartitionSize returns the number of bits of a part of an 8x8 block for the mode decision, with 8 bits for the fraction.
//
// Parameters:
//   - e: the coder. It must count the bits.
//   - index: the first block of 4x4 pixels.
//   - size: the size of the part.
func (h *coder[P]) subPartitionSize(e entropyCoder, index int, size blockSize) int {
	e.startCount()
	e.vector(0, index, blockWidths[size]/4, blockHeights[size]/4)
	for plane := range h.lumaPlanes() {
		at := plane*16 + index
		e.residual(planeCategory[catLuma4x4][plane], at, h.dct.small[at][:], false)
		if size != size4x4 {
			at += 2 - toInt(size == size8x4)
			e.residual(planeCategory[catLuma4x4][plane], at, h.dct.small[at][:], false)
		}
	}
	return e.counted()
}

// intra8Size returns the number of bits of an intra block of 8x8 pixels for the mode decision, with 8 bits for the fraction.
//
// Parameters:
//   - e: the coder. It must count the bits.
//   - index: the index of the block, from 0 to 3.
//   - mode: the mode.
func (h *coder[P]) intra8Size(e entropyCoder, index int, mode int8) int {
	e.startCount()
	e.blockMode(4*index, mode)
	e.intraPattern()
	e.luma8(index, true)
	return e.counted()
}

// intra4Size returns the number of bits of an intra block of 4x4 pixels for the mode decision, with 8 bits for the fraction.
//
// Parameters:
//   - e: the coder. It must count the bits.
//   - index: the index of the block, from 0 to 15.
//   - mode: the mode.
func (h *coder[P]) intra4Size(e entropyCoder, index int, mode int8) int {
	e.startCount()
	e.blockMode(index, mode)
	for plane := range h.lumaPlanes() {
		at := plane*16 + index
		e.residual(planeCategory[catLuma4x4][plane], at, h.dct.small[at][:], true)
	}
	return e.counted()
}

// chromaSize returns the number of bits of the chroma in an intra macroblock, with 8 bits for the fraction.
//
// Parameters:
//   - e: the coder. It must count the bits.
func (h *coder[P]) chromaSize(e entropyCoder) int {
	e.startCount()
	e.chromaPrediction()
	h.codeChroma(e, true)
	return e.counted()
}

// rawMacroblock writes the samples of a macroblock without compression.
//
// Parameters:
//   - w: the writer. The position must be the start of a byte.
func (h *coder[P]) rawMacroblock(w *bitWriter) {
	depth := depthOf[P]()
	for plane := range h.lumaPlanes() {
		for _, v := range h.mb.source(plane, 0)[:256] {
			w.Bits(depth, uint32(v))
		}
	}
	if !h.hasSmallChroma() {
		return
	}
	for plane := 1; plane < 3; plane++ {
		for y := range 16 >> h.chromaShiftY {
			for _, v := range h.mb.source(plane, y*sourceStride)[:8] {
				w.Bits(depth, uint32(v))
			}
		}
	}
}

// quantizerDifference returns the difference between the quantizer and the quantizer of the macroblock before.
//
// Parameters:
//   - empty: the macroblock has no coefficients. If its type is [typeI16x16], the difference would add only bits. But a change
//     to a larger quantizer has an effect on the deblocking filter, thus the function permits the change to a smaller one.
//   - counting: the coder only counts the bits, thus the quantizer does not change.
func (h *coder[P]) quantizerDifference(empty, counting bool) int {
	if h.mb.kind == typeI16x16 && empty && h.mb.quantizer > h.mb.lastQuantizer {
		if !counting {
			h.mb.quantizer = h.mb.lastQuantizer
		}
		return 0
	}
	return h.mb.quantizer - h.mb.lastQuantizer
}

// needsFieldFlag tells if the macroblock has the flag for fields. Only the first macroblock of a pair that is not skipped has
// the flag.
func (h *coder[P]) needsFieldFlag() bool {
	return h.header.mbaff && (h.mb.y&1 == 0 || h.mb.types[h.mb.at-h.mb.stride].skip())
}

// chromaFormat returns the format of the chroma in the stream.
func (h *coder[P]) chromaFormat() chromaFormat { return h.sps.chroma }

// hasSmallChroma tells if the format of the chroma is 4:2:0 or 4:2:2.
func (h *coder[P]) hasSmallChroma() bool {
	return h.sps.chroma == chroma420 || h.sps.chroma == chroma422
}
