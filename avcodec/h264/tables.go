// Tables for the H.264 decoder
// Copyright (c) 2003-2011 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/h264data.c, h264_ps.c and h264_slice.c in FFmpeg 9.1.

package h264

import "github.com/avsuite-go/ffmpeg/avcodec/intra"

// blockType tells how the decoder makes a macroblock or one of its quarters. Each bit is one property.
type blockType uint32

const (
	typeIntra4x4   blockType = 1 << 0 // Prediction from neighbors for each block of 4x4 or 8x8 samples.
	typeIntra16x16 blockType = 1 << 1
	typeRaw        blockType = 1 << 2 // The stream contains the samples (PCM).
	type16x16      blockType = 1 << 3 // One block with motion. For a quarter, it is a block of 8x8 samples.
	type16x8       blockType = 1 << 4
	type8x16       blockType = 1 << 5
	type8x8        blockType = 1 << 6
	typeField      blockType = 1 << 7
	typeDirect     blockType = 1 << 8 // The decoder calculates the vectors from other vectors.
	typeFirstOnly  blockType = 1 << 9 // All parts use the first reference.
	typePart0List0 blockType = 1 << 12
	typePart1List0 blockType = 1 << 13
	typePart0List1 blockType = 1 << 14
	typePart1List1 blockType = 1 << 15
	typeSkip       blockType = 1 << 17
	typeLarge      blockType = 1 << 24 // The transform has 8x8 coefficients.

	typeIntra = typeIntra4x4 | typeIntra16x16 | typeRaw
	typeInter = type16x16 | type16x8 | type8x16 | type8x8
	typeList0 = typePart0List0 | typePart1List0
	typeList1 = typePart0List1 | typePart1List1
	typeLists = typeList0 | typeList1
)

// has tells if a type has at least one of the properties.
//
// Parameters:
//   - properties: the properties.
func (t blockType) has(properties blockType) bool { return t&properties != 0 }

// uses tells if a macroblock contains vectors of a list.
//
// Parameters:
//   - list: the list.
func (t blockType) uses(list int) bool { return t&(typeList0<<(2*uint(list))) != 0 }

// partUses tells if a part uses a list.
//
// Parameters:
//   - part: the first or the second part.
//   - list: the list.
func (t blockType) partUses(part, list int) bool {
	return t&(typePart0List0<<(uint(part)+2*uint(list))) != 0
}

// intraKind is a type of a macroblock without motion.
type intraKind struct {
	block blockType
	mode  int8 // The mode of the prediction of 16x16 samples.
	coded uint8
}

// intraKinds has the 26 types without motion in the order of the numbers in the stream.
var intraKinds = func() (kinds [26]intraKind) {
	kinds[0] = intraKind{block: typeIntra4x4}
	kinds[25] = intraKind{block: typeRaw}
	for i := range 24 {
		k := intraKind{typeIntra16x16, [4]int8{intra.WholeVertical, intra.WholeHorizontal, intra.WholeMean, intra.WholePlane}[i%4], uint8(i/4%3) << 4}
		if i >= 12 {
			k.coded |= 15
		}
		kinds[i+1] = k
	}
	return kinds
}()

// interKind is a type of a macroblock with motion, or of one of its quarters.
type interKind struct {
	block blockType
	parts int
}

const (
	part00, part10 = typePart0List0, typePart1List0
	part01, part11 = typePart0List1, typePart1List1
)

// These tables have the types with motion in the order of the numbers in the stream.
var (
	forwardKinds = [5]interKind{
		{type16x16 | part00, 1},
		{type16x8 | part00 | part10, 2},
		{type8x16 | part00 | part10, 2},
		{type8x8 | part00 | part10, 4},
		{type8x8 | part00 | part10 | typeFirstOnly, 4},
	}
	forwardQuarters = [4]interKind{
		{type16x16 | part00, 1},
		{type16x8 | part00, 2},
		{type8x16 | part00, 2},
		{type8x8 | part00, 4},
	}
	bidirectionalKinds = [23]interKind{
		{typeDirect | typeLists, 1},
		{type16x16 | part00, 1},
		{type16x16 | part01, 1},
		{type16x16 | part00 | part01, 1},
		{type16x8 | part00 | part10, 2},
		{type8x16 | part00 | part10, 2},
		{type16x8 | part01 | part11, 2},
		{type8x16 | part01 | part11, 2},
		{type16x8 | part00 | part11, 2},
		{type8x16 | part00 | part11, 2},
		{type16x8 | part01 | part10, 2},
		{type8x16 | part01 | part10, 2},
		{type16x8 | part00 | part10 | part11, 2},
		{type8x16 | part00 | part10 | part11, 2},
		{type16x8 | part01 | part10 | part11, 2},
		{type8x16 | part01 | part10 | part11, 2},
		{type16x8 | part00 | part01 | part10, 2},
		{type8x16 | part00 | part01 | part10, 2},
		{type16x8 | part00 | part01 | part11, 2},
		{type8x16 | part00 | part01 | part11, 2},
		{type16x8 | typeLists, 2},
		{type8x16 | typeLists, 2},
		{type8x8 | typeLists, 4},
	}
	bidirectionalQuarters = [13]interKind{
		{typeDirect, 1},
		{type16x16 | part00, 1},
		{type16x16 | part01, 1},
		{type16x16 | part00 | part01, 1},
		{type16x8 | part00 | part10, 2},
		{type8x16 | part00 | part10, 2},
		{type16x8 | part01 | part11, 2},
		{type8x16 | part01 | part11, 2},
		{type16x8 | typeLists, 2},
		{type8x16 | typeLists, 2},
		{type8x8 | part00 | part10, 4},
		{type8x8 | part01 | part11, 4},
		{type8x8 | typeLists, 4},
	}
)

// A cache has the values of the current macroblock and of the nearest blocks around it. It has 8 columns. The first block
// is in the row 1 and the column 4. The planes of chroma start 5 rows below the plane before them.
const (
	cacheWidth = 8
	cacheFirst = 4 + 1*cacheWidth
)

// The numbers of the blocks that contain the first coefficients of a macroblock.
const (
	lumaMeans   = 48 // One for each plane.
	chromaMeans = 49 // One for each plane of chroma.
)

// cacheIndex is the position of each block in a cache. The last three positions are for the first coefficients.
var cacheIndex = func() (index [51]uint8) {
	for i := range 48 {
		x, y := i&1+i>>1&2, i>>1&1+i>>2&2
		index[i] = uint8(cacheFirst + x + (y+5*(i/16))*cacheWidth)
	}
	index[48], index[49], index[50] = 0, 5*cacheWidth, 10*cacheWidth
	return index
}()

// The fields of a picture use different orders for the coefficients.
var (
	fieldScan = [16]uint8{0, 4, 1, 8, 12, 5, 9, 13, 2, 6, 10, 14, 3, 7, 11, 15}

	largeFieldScan = [64]uint8{
		0, 8, 16, 1, 9, 24, 32, 17, 2, 25, 40, 48, 56, 33, 10, 3,
		18, 41, 49, 57, 26, 11, 4, 19, 34, 42, 50, 58, 27, 12, 5, 20,
		35, 43, 51, 59, 28, 13, 6, 21, 36, 44, 52, 60, 29, 14, 22, 37,
		45, 53, 61, 30, 7, 15, 38, 46, 54, 62, 23, 31, 39, 47, 55, 63,
	}
)

// scans has the orders of the coefficients for one type of picture.
type scans struct {
	small [16]uint8
	large [64]uint8
	// parts is the order for a block of 8x8 coefficients that has the form of four blocks with 16 coefficients.
	parts [64]uint8
}

// allScans has the orders. The first index is one for blocks without a transform, and the second one is one for fields.
// The transforms expect the coefficients in columns.
var allScans = func() (all [2][2]scans) {
	for raw := range 2 {
		for field := range 2 {
			small, large := smallScan, largeScan
			if field == 1 {
				small, large = fieldScan[:], largeFieldScan[:]
			}
			s := &all[raw][field]
			for i, at := range small {
				if raw == 0 {
					at = at>>2 | at<<2&15
				}
				s.small[i] = at
			}
			for i, at := range large {
				if raw == 0 {
					at = at>>3 | at&7<<3
				}
				s.large[i] = at
				s.parts[i>>2+i&3*16] = at
			}
		}
	}
	return all
}()

// chromaScan and tallChromaScan are the orders of the first coefficients in a plane of chroma.
var (
	chromaScan     = [4]uint8{0, 16, 32, 48}
	tallChromaScan = [8]uint8{0, 32, 16, 64, 96, 48, 80, 112}
)

// samplesInBlock is the number of samples in a macroblock for each format of the chroma.
var samplesInBlock = [4]int{256, 384, 512, 768}

// mostQP is the largest quantizer for a depth of 14 bits.
const mostQP = 51 + 6*6

// quantizers has the scales of the coefficients for a picture parameter set.
type quantizers struct {
	small  [6][mostQP + 1][16]int32 // The first index is the plane, plus 3 for blocks with motion.
	large  [6][mostQP + 1][64]int32
	chroma [2][mostQP + 1]uint8 // The quantizer of a plane of chroma for each quantizer of luma.
	most   int                  // The largest quantizer.
	differ bool                 // The two planes of chroma have different quantizers.
}

// smallSteps and largeSteps are the basic scales for the six quantizers that are not a multiple of each other.
var (
	smallSteps = [6][3]uint8{{10, 13, 16}, {11, 14, 18}, {13, 16, 20}, {14, 18, 23}, {16, 20, 25}, {18, 23, 29}}
	largeSteps = [6][6]uint8{
		{20, 18, 32, 19, 25, 24}, {22, 19, 35, 21, 28, 26}, {26, 23, 42, 24, 33, 31},
		{28, 25, 45, 26, 35, 33}, {32, 28, 51, 30, 40, 38}, {36, 32, 58, 34, 46, 43},
	}
	largeStepAt = [16]uint8{0, 3, 4, 3, 3, 1, 5, 1, 4, 5, 2, 5, 3, 1, 5, 1}
)

// highChromaQP is the quantizer of chroma for the quantizers of luma from 30.
var highChromaQP = [22]uint8{29, 30, 31, 32, 32, 33, 34, 34, 35, 35, 36, 36, 37, 37, 37, 38, 38, 38, 39, 39, 39, 39}

// newQuantizers calculates the scales.
//
// Parameters:
//   - p: the picture parameter set.
func newQuantizers(p *PPS) *quantizers {
	extra := 6 * (int(p.SPS.BitDepth) - 8)
	q := &quantizers{most: 51 + extra, differ: p.ChromaOffsets[0] != p.ChromaOffsets[1]}
	for qp := range q.most + 1 {
		step, shift := qp%6, uint(qp/6)
		for list := range 6 {
			for i := range 16 {
				basic := smallSteps[step][i&1+i>>2&1]
				q.small[list][qp][i>>2|i<<2&15] = int32(basic) * int32(p.Scaling.Small[list][i]) << (shift + 2)
			}
			for i := range 64 {
				basic := largeSteps[step][largeStepAt[i>>1&12|i&3]]
				q.large[list][qp][i>>3|i&7<<3] = int32(basic) * int32(p.Scaling.Large[list][i]) << shift
			}
		}
		for plane, offset := range p.ChromaOffsets {
			v := min(max(qp+offset, 0), q.most) - extra
			if v >= 30 {
				v = int(highChromaQP[v-30])
			}
			q.chroma[plane][qp] = uint8(v + extra)
		}
	}
	if p.SPS.TransformBypass {
		for list := range 6 {
			for i := range q.small[list][0] {
				q.small[list][0][i] = 1 << 6
			}
			for i := range q.large[list][0] {
				q.large[list][0][i] = 1 << 6
			}
		}
	}
	return q
}
