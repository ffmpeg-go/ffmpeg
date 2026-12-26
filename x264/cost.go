// The cost of macroblocks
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

// Ported to Go from encoder/rdo.c in x264 core 165, commit b35605ac.

package x264

// sourceTexture returns the measure of the detail in a block of the source.
//
// Parameters:
//   - size: the size of the block.
//   - x, y: the position of the block in the macroblock.
func (h *coder[P]) sourceTexture(size blockSize, x, y int) texture {
	pic := &h.mb.pic
	at := 0
	switch size {
	case size16x8:
		at = 1 + y>>3
	case size8x16:
		at = 3 + x>>3
	case size8x8:
		at = 5 + x>>3 + y>>3*2
	}
	if !pic.haveTexture[at] {
		pic.haveTexture[at] = true
		pic.sourceTexture[at] = h.k.texture[size](h.mb.source(0, x+y*sourceStride), sourceStride)
	}
	return pic.sourceTexture[at]
}

// detail returns a measure of the detail in a small block without its mean value.
//
// Parameters:
//   - size: the size of the block.
//   - pix, stride: the block and the distance between its rows.
func (h *coder[P]) detail(size blockSize, pix []P, stride int) int {
	return h.k.satd[size](pix, stride, h.black[:], 0) - h.k.sad[size](pix, stride, h.black[:], 0)>>1
}

// sourceDetail returns [coder.detail] for a block of the source.
//
// Parameters: refer to [coder.sourceTexture].
func (h *coder[P]) sourceDetail(size blockSize, x, y int) int {
	pic := &h.mb.pic
	at := 0
	switch size {
	case size8x4:
		at = x>>3 + y>>2*2
	case size4x8:
		at = 8 + x>>2 + y>>3*4
	default:
		at = 16 + x>>2 + y>>2*4
	}
	if !pic.haveSATD[at] {
		pic.haveSATD[at] = true
		pic.sourceSATD[at] = uint32(h.detail(size, h.mb.source(0, x+y*sourceStride), sourceStride))
	}
	return int(int32(pic.sourceSATD[at]))
}

// planeError returns the error of a block. For the luma, the result includes the change of the detail if the program selected
// this. Then the encoder prefers blocks that look like the source.
//
// Parameters:
//   - size: the size of the block.
//   - plane: the plane.
//   - x, y: the position of the block in the macroblock.
func (h *coder[P]) planeError(size blockSize, plane, x, y int) int {
	source, output := h.mb.source(plane, x+y*sourceStride), h.mb.output(plane, x+y*outputStride)
	change := 0
	if plane == 0 && h.mb.psyRD != 0 {
		if size <= size8x8 {
			a, b := h.k.texture[size](output, outputStride), h.sourceTexture(size, x, y)
			change = (abs(int(a.sum4)-int(b.sum4)) + abs(int(a.sum8)-int(b.sum8))) >> 1
		} else {
			change = abs(h.detail(size, output, outputStride) - h.sourceDetail(size, x, y))
		}
		change = min((change*h.mb.psyRD*h.mb.psyLambda+128)>>8, mostCost)
	}
	return h.k.ssd[size](source, sourceStride, output, outputStride) + change
}

// chromaError returns the error of a block in the two chroma planes.
//
// Parameters: refer to [coder.planeError]. The size and the position are for the chroma planes.
func (h *coder[P]) chromaError(size blockSize, x, y int) int {
	return h.planeError(size, 1, x, y) + h.planeError(size, 2, x, y)
}

// weighChroma changes the error of the chroma to the units of the luma.
//
// Parameters:
//   - v: the error.
func (h *coder[P]) weighChroma(v int) int { return (v*h.mb.chromaLambdaOffset + 128) >> 8 }

// blockError returns the error of a block in all planes that have the size of the luma.
//
// Parameters: refer to [coder.planeError].
func (h *coder[P]) blockError(size blockSize, x, y int) int {
	v := h.planeError(size, 0, x, y)
	if h.chromaFormat() == chroma444 {
		v += h.weighChroma(h.chromaError(size, x, y))
	}
	return v
}

// scaleBits returns the cost of the bits in units of the squared error, with 8 bits for the fraction.
//
// Parameters:
//   - size: the number of bits, with 8 bits for the fraction.
//   - lambda: the cost of a bit.
func scaleBits(size, lambda int) int { return (size*lambda + 128) >> 8 }

// macroblockError returns the error of the macroblock.
func (h *coder[P]) macroblockError() int {
	v := h.planeError(size16x16, 0, 0, 0)
	if h.chromaFormat() != chroma400 {
		v += h.weighChroma(h.chromaError(h.chromaSizes[size16x16], 0, 0))
	}
	return v
}

// macroblockCost encodes the macroblock and returns its cost.
//
// Parameters:
//   - lambda: the cost of a bit in units of the squared error.
func (h *coder[P]) macroblockCost(lambda int) int {
	mb := &h.mb
	transform, kind := mb.largeTransform, mb.kind
	h.encodeMacroblock()
	if mb.deblock {
		h.deblockCandidate()
	}
	distortion := h.macroblockError()
	var size int
	if mb.kind.skip() {
		size = scaleBits(1, lambda)
	} else {
		h.sizer.startCount()
		h.sizer.macroblock()
		size = (h.sizer.counted()*lambda + 1<<15) >> 16
	}
	mb.largeTransform, mb.kind = transform, kind
	return min(distortion+size, mostCost)
}

// partCost encodes a part of an inter macroblock and returns its cost. The cost of a complete macroblock has no bits for the
// fraction. The other costs have 8 bits, because small quantizers need a better precision.
//
// Parameters:
//   - lambda: the cost of a bit in units of the squared error.
//   - index: the first block of 4x4 pixels.
//   - size: the size of the part.
func (h *coder[P]) partCost(lambda, index int, size blockSize) uint64 {
	mb := &h.mb
	x, y := 4*blockX[index], 4*blockY[index]
	if size == size16x16 {
		return uint64(h.macroblockCost(lambda))
	}
	if size > size8x8 {
		h.encodeInter4(index)
		if size != size4x4 {
			h.encodeInter4(index + pick(size == size8x4, 1, 2))
		}
		distortion := h.blockError(size, x, y)
		if !h.param.CABAC {
			// The reference encoder does not multiply this number of bits by the cost of a bit.
			return uint64(distortion<<8 + h.subPartitionSize(h.sizer, index, size)>>8)
		}
		return uint64(distortion<<8 + scaleBits(h.subPartitionSize(h.sizer, index, size), lambda))
	}

	part := index >> 2
	mb.lumaPattern = 0
	h.encodeInter8(part)
	if size != size8x8 {
		h.encodeInter8(part + pick(size == size16x8, 1, 2))
	}
	distortion := h.planeError(size, 0, x, y)
	if h.chromaFormat() != chroma400 {
		distortion += h.weighChroma(h.chromaError(h.chromaSizes[size], x>>h.chromaShiftX, y>>h.chromaShiftY))
	}
	return uint64(distortion<<8 + scaleBits(h.partitionSize(h.sizer, part, size), lambda))
}

// intra8Cost encodes an intra block of 8x8 pixels and returns its cost, with 8 bits for the fraction.
//
// Parameters:
//   - lambda: the cost of a bit in units of the squared error.
//   - index: the index of the block, from 0 to 3.
//   - mode: the mode.
//   - edges: the filtered neighbors for each plane.
func (h *coder[P]) intra8Cost(lambda, index int, mode int8, edges *[3]edges8[P]) uint64 {
	h.mb.lumaPattern &^= 1 << index
	h.mb.largeTransform = true
	for plane := range h.lumaPlanes() {
		h.encodeIntra8(plane, index, mode, &edges[plane], true)
	}
	distortion := h.blockError(size8x8, index&1*8, index>>1*8)
	return uint64(distortion<<8 + scaleBits(h.intra8Size(h.sizer, index, mode), lambda))
}

// intra4Cost encodes an intra block of 4x4 pixels and returns its cost, with 8 bits for the fraction.
//
// Parameters:
//   - lambda: the cost of a bit in units of the squared error.
//   - index: the index of the block, from 0 to 15.
//   - mode: the mode.
func (h *coder[P]) intra4Cost(lambda, index int, mode int8) uint64 {
	for plane := range h.lumaPlanes() {
		h.encodeIntra4(plane, index, mode, true)
	}
	distortion := h.blockError(size4x4, 4*blockX[index], 4*blockY[index])
	return uint64(distortion<<8 + scaleBits(h.intra4Size(h.sizer, index, mode), lambda))
}

// chromaCost returns the cost of the chroma in an intra macroblock, with 8 bits for the fraction.
//
// Parameters:
//   - lambda: the cost of a bit in units of the squared error.
//   - mode: the mode.
//   - encode: encode the chroma. If it is false, the caller did this.
func (h *coder[P]) chromaCost(lambda, mode int, encode bool) uint64 {
	if encode {
		h.encodeChroma(false, h.mb.chromaQuantizer)
	}
	distortion := h.chromaError(h.chromaSizes[size16x16], 0, 0)
	h.mb.chromaMode = mode
	return uint64(distortion<<8 + scaleBits(h.chromaSize(h.sizer), lambda))
}
