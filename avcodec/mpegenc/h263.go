// Parts of the encoders that are the same for H.263 and MPEG-4
// Copyright (c) 2000,2001 Fabrice Bellard
// Copyright (c) 2001 Juan J. Sierralta P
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

// Ported to Go from libavcodec/ituh263enc.c, libavcodec/h263enc.h, and libavcodec/h263.c in FFmpeg 9.1.

package mpegenc

import (
	"fmt"
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// h263VectorBits is the size of the differences of vectors. Refer to [writeVector].
const h263VectorBits = 6

// These values select a code in [mpegtables.InterTypeCodes]. The sum of typeIntra or typeBlocks and typeChange is also valid.
const (
	typeIntra  = 4
	typeChange = 8 // The quantizer changes.
	typeBlocks = 16
)

// changeCodes has the codes with two bits for the change of the quantizer. The index is the change plus 2.
var changeCodes = [5]uint32{1, 0, 0, 2, 3}

// h263VectorCosts has the costs of vectors in H.263 and MPEG-4.
var h263VectorCosts vectorCostTable

// makeH263Tables calculates the tables for H.263 and MPEG-4.
var makeH263Tables = sync.OnceFunc(func() {
	setVectorCosts(&h263VectorCosts, h263VectorBits, func(index int) int { return 13 + bits.Len(uint(index>>5)) })
})

// h263Position returns the index of a macroblock in the tables.
//
// Parameters:
//   - i: the position of the macroblock in the bitstream.
func (e *encoder) h263Position(i int) int { return e.mbIndex(i%e.mbWidth, i/e.mbWidth) }

// limitChanges changes the quantizers of the macroblocks, because a macroblock can increase or decrease the quantizer by only 2.
func (e *encoder) limitChanges() {
	last := e.qscales[e.h263Position(0)]
	for i := 1; i < e.mbCount; i++ {
		q := &e.qscales[e.h263Position(i)]
		*q = min(*q, last+2)
		last = *q
	}
	for i := e.mbCount - 2; i >= 0; i-- {
		q := &e.qscales[e.h263Position(i)]
		*q = min(*q, last+2)
		last = *q
	}
}

// replaceIfChanged adds a type to the macroblocks that have a different quantizer than the macroblock before them.
//
// Parameters:
//   - kind: a type that cannot change the quantizer.
//   - other: the type to add to the macroblocks that have this type.
func (e *encoder) replaceIfChanged(kind, other candidates) {
	for i := 1; i < e.mbCount; i++ {
		xy := e.h263Position(i)
		if e.qscales[xy] != e.qscales[e.h263Position(i-1)] && e.candidates[xy]&kind != 0 {
			e.candidates[xy] |= other
		}
	}
}

// predictVector returns the prediction for the vector of a block from the blocks to the left, above, and above on the right.
//
// Parameters:
//   - n: the number of the block. It is 0 if the macroblock has only one vector.
func (s *slice) predictVector(n int) point {
	vectors, at := s.current.vectors, s.blocks[n]
	left := &vectors[at-1]
	top, right := &vectors[at-s.blockStride], &vectors[at-s.blockStride+[4]int{2, 1, 1, -1}[n]]
	if !s.firstLine || n == 3 {
		return medianPoint(left.point(), top.point(), right.point())
	}
	// The macroblocks above are in a different packet, but the macroblock above on the right can be in the same packet. Do not
	// read the others, because a different thread can write them.
	switch {
	case n == 2:
		if s.mbX == s.packetX {
			*left = vector{} // The direct mode of B-pictures also uses this value.
		}
		return medianPoint(left.point(), top.point(), right.point())
	case n == 0 && s.mbX == s.packetX:
		return point{}
	case s.mbX+1 != s.packetX || !s.predictsNextPacket:
		return left.point()
	case n == 0 && s.mbX == 0:
		return right.point()
	}
	return medianPoint(left.point(), point{}, right.point())
}

// selectPattern finds the blocks of an inter macroblock that have coefficients. The first block has the highest bit. If the
// user permits it, the function also removes blocks that cost too many bits.
//
// Parameters:
//   - v: the vector.
func (s *slice) selectPattern(v point) (pattern int) {
	if !s.options.has(flagRatePattern) {
		return s.codedBlocks(0)
	}
	first := 0
	if s.vectorType != motion16x16 {
		first = typeBlocks
	}
	if s.change != 0 {
		first += typeChange
	}
	lambda := s.lambda2 >> (lambdaShift - 6)
	// best finds the pattern with the lowest score for a number of blocks. The last block has the lowest bit.
	best := func(codes []mpegtables.Code, inverse, last, count int) (pattern, score int) {
		score = math.MaxInt32
		for i := range 1 << count {
			current := int(codes[i^inverse].Length) * lambda
			for bit := range count {
				if i>>bit&1 != 0 {
					current += s.codedScore[last-bit]
				}
			}
			if current < score {
				pattern, score = i, current
			}
		}
		return pattern, score
	}
	chroma, chromaScore := best(mpegtables.InterTypeCodes[first:], 0, 5, 2)
	luma, lumaScore := best(mpegtables.LumaPatternCodes[:], 15, 3, 4)
	pattern = chroma + 4*luma
	if v == (point{}) && s.change == 0 && s.vectorType == motion16x16 && lumaScore+chromaScore+2*lambda >= 0 {
		pattern = 0
	}
	s.removeBlocks(pattern)
	return pattern
}

// codedBlocks returns the pattern of the blocks that have coefficients. The first block has the highest bit.
//
// Parameters:
//   - first: the position of the first coefficient that is important.
func (s *slice) codedBlocks(first int) (pattern int) {
	for _, last := range s.lastIndex[:6] {
		pattern <<= 1
		if last >= first {
			pattern |= 1
		}
	}
	return pattern
}

// removeBlocks removes the coefficients of the blocks that are not in a pattern.
//
// Parameters:
//   - pattern: the pattern.
func (s *slice) removeBlocks(pattern int) {
	for i := range 6 {
		if s.lastIndex[i] >= 0 && pattern>>(5-i)&1 == 0 {
			s.lastIndex[i] = -1
			s.coefficients[i] = block{}
		}
	}
}

// resetNeighbors removes the values that the prediction of the coefficients uses from the blocks above and on the left. The
// encoder calls it at the start of a packet.
func (s *slice) resetNeighbors() {
	// The first range is for the luma, and the other ranges are for the chroma.
	for _, limits := range [3][2]int{
		{s.blocks[2] - 2*s.blockStride - 1, s.blocks[2]}, {s.blocks[4] - s.mbStride - 1, s.blocks[4]}, {s.blocks[5] - s.mbStride - 1, s.blocks[5]},
	} {
		for i := limits[0]; i < limits[1]; i++ {
			s.predictedMeans[i] = 1024
		}
		clear(s.predictedEdges[limits[0]:limits[1]])
	}
}

// reduceAspect decreases the numbers of the shape of the pixels if they are too large for the header.
func (e *encoder) reduceAspect() {
	const largest = 255
	aspect := &e.parameters.SampleAspect
	if aspect.Num <= largest && aspect.Den <= largest {
		return
	}
	e.warn(fmt.Sprintf("Invalid pixel aspect ratio %d/%d, limit is 255/255 reducing", aspect.Num, aspect.Den))
	*aspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), largest)
}
