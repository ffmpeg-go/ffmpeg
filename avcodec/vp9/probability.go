// Probabilities of the VP9 decoder
// Copyright (C) 2013 Ronald S. Bultje <rsbultje gmail com>
// Copyright (C) 2013 Clément Bœsch <u pkh me>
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

// Ported to Go from libavcodec/vp9.c, vp9data.c and vp9prob.c in FFmpeg 9.1.

package vp9

import "unsafe"

// The modes of the blocks. The modes from modeNearest use the motion.
const (
	modeVertical = iota
	modeHorizontal
	modeMean
	modeDownLeft
	modeDownRight
	modeVerticalRight
	modeHorizontalDown
	modeVerticalLeft
	modeHorizontalUp
	modeGradient
	modeNearest // The vector of a neighbor.
	modeNear    // The second vector that is found in the neighbors.
	modeZero
	modeNew // The vector of a neighbor and a difference.
)

// The partitions of a square block.
const (
	partitionNone = iota
	partitionHorizontal
	partitionVertical
	partitionSplit
)

// The trees for the method Tree of [vpx.Coder].
var (
	partitionTree = [][2]int8{{-partitionNone, 1}, {-partitionHorizontal, 2}, {-partitionVertical, -partitionSplit}}
	segmentTree   = [][2]int8{{1, 2}, {3, 4}, {5, 6}, {0, -1}, {-2, -3}, {-4, -5}, {-6, -7}}
	intraTree     = [][2]int8{
		{-modeMean, 1}, {-modeGradient, 2}, {-modeVertical, 3}, {4, 6}, {-modeHorizontal, 5}, {-modeDownRight, -modeVerticalRight},
		{-modeDownLeft, 7}, {-modeVerticalLeft, 8}, {-modeHorizontalDown, -modeHorizontalUp},
	}
	motionTree   = [][2]int8{{-modeZero, 1}, {-modeNearest, 2}, {-modeNear, -modeNew}}
	filterTree   = [][2]int8{{0, 1}, {-1, -2}}
	jointTree    = [][2]int8{{0, 1}, {-1, 2}, {-2, -3}}
	classTree    = [][2]int8{{0, 1}, {-1, 2}, {3, 4}, {-2, -3}, {5, 6}, {-4, -5}, {-6, 7}, {8, 9}, {-7, -8}, {-9, -10}}
	fractionTree = [][2]int8{{0, 1}, {-1, 2}, {-2, -3}}
)

// componentProbabilities has the probabilities for one component of a vector.
type componentProbabilities struct {
	sign           uint8
	classes        [10]uint8
	small          uint8 // For the class 0.
	bits           [10]uint8
	smallFractions [2][3]uint8
	fractions      [3]uint8
	smallEighth    uint8
	eighth         uint8
}

// probabilities has all probabilities that a stream can change, without those of the coefficients.
type probabilities struct {
	luma        [4][9]uint8 // The modes of blocks without motion, for each size.
	chroma      [10][9]uint8
	filters     [4][2]uint8
	motionModes [7][3]uint8
	inter       [4]uint8 // For the flag that a block uses motion.
	compound    [5]uint8 // For the flag that a block uses two references.
	single      [5][2]uint8
	pair        [5]uint8
	transform32 [2][3]uint8
	transform16 [2][2]uint8
	transform8  [2]uint8
	skip        [3]uint8
	joint       [3]uint8
	components  [2]componentProbabilities // First the vertical component.
	partitions  [4][4][3]uint8
}

// coefficientProbabilities has the probabilities that the stream contains for the coefficients. The indexes are the size of the
// transform, luma or chroma, blocks without and with motion, the band and the context.
type coefficientProbabilities [4][2][2][6][6][3]uint8

// tokenProbabilities has all probabilities for the coefficients.
type tokenProbabilities [4][2][2][6][6][11]uint8

// model is a set of probabilities that a frame can keep for subsequent frames.
type model struct {
	probabilities
	coefficients coefficientProbabilities
}

// initialModel has the probabilities at the start of a stream.
var initialModel = model{probabilities: probabilities{
	luma: [4][9]uint8{
		{65, 32, 18, 144, 162, 194, 41, 51, 98}, {132, 68, 18, 165, 217, 196, 45, 40, 78},
		{173, 80, 19, 176, 240, 193, 64, 35, 46}, {221, 135, 38, 194, 248, 121, 96, 85, 29},
	},
	chroma: [10][9]uint8{
		{48, 12, 154, 155, 139, 90, 34, 117, 119}, {67, 6, 25, 204, 243, 158, 13, 21, 96},
		{120, 7, 76, 176, 208, 126, 28, 54, 103}, {97, 5, 44, 131, 176, 139, 48, 68, 97},
		{83, 5, 42, 156, 111, 152, 26, 49, 152}, {80, 5, 58, 178, 74, 83, 33, 62, 145},
		{86, 5, 32, 154, 192, 168, 14, 22, 163}, {77, 7, 64, 116, 132, 122, 37, 126, 120},
		{85, 5, 32, 156, 216, 148, 19, 29, 73}, {101, 21, 107, 181, 192, 103, 19, 67, 125},
	},
	filters:     [4][2]uint8{{235, 162}, {36, 255}, {34, 3}, {149, 144}},
	motionModes: [7][3]uint8{{2, 173, 34}, {7, 145, 85}, {7, 166, 63}, {7, 94, 66}, {8, 64, 46}, {17, 81, 31}, {25, 29, 30}},
	inter:       [4]uint8{9, 102, 187, 225},
	compound:    [5]uint8{239, 183, 119, 96, 41},
	single:      [5][2]uint8{{33, 16}, {77, 74}, {142, 142}, {172, 170}, {238, 247}},
	pair:        [5]uint8{50, 126, 123, 221, 226},
	transform32: [2][3]uint8{{3, 136, 37}, {5, 52, 13}},
	transform16: [2][2]uint8{{20, 152}, {15, 101}},
	transform8:  [2]uint8{100, 66},
	skip:        [3]uint8{192, 128, 64},
	joint:       [3]uint8{32, 64, 96},
	components: [2]componentProbabilities{{
		sign: 128, classes: [10]uint8{224, 144, 192, 168, 192, 176, 192, 198, 198, 245}, small: 216,
		bits:           [10]uint8{136, 140, 148, 160, 176, 192, 224, 234, 234, 240},
		smallFractions: [2][3]uint8{{128, 128, 64}, {96, 112, 64}}, fractions: [3]uint8{64, 96, 64}, smallEighth: 160, eighth: 128,
	}, {
		sign: 128, classes: [10]uint8{216, 128, 176, 160, 176, 176, 192, 198, 198, 208}, small: 208,
		bits:           [10]uint8{136, 140, 148, 160, 176, 192, 224, 234, 234, 240},
		smallFractions: [2][3]uint8{{128, 128, 64}, {96, 112, 64}}, fractions: [3]uint8{64, 96, 64}, smallEighth: 160, eighth: 128,
	}},
	partitions: [4][4][3]uint8{
		{{222, 34, 30}, {72, 16, 44}, {58, 32, 12}, {10, 7, 6}}, {{177, 58, 59}, {68, 26, 63}, {52, 79, 25}, {17, 14, 12}},
		{{174, 73, 87}, {92, 41, 83}, {82, 99, 50}, {53, 39, 39}}, {{199, 122, 141}, {147, 63, 159}, {148, 133, 118}, {121, 104, 114}},
	},
}, coefficients: initialCoefficients}

// componentCounts has the numbers of the symbols of [componentProbabilities].
type componentCounts struct {
	sign           [2]uint32
	classes        [11]uint32
	small          [2]uint32
	bits           [10][2]uint32
	smallFractions [2][4]uint32
	fractions      [4]uint32
	smallEighth    [2]uint32
	eighth         [2]uint32
}

// modeCounts tells how many times each symbol of [probabilities] occurred.
type modeCounts struct {
	luma        [4][10]uint32
	chroma      [10][10]uint32
	filters     [4][3]uint32
	motionModes [7][4]uint32
	inter       [4][2]uint32
	compound    [5][2]uint32
	single      [5][2][2]uint32
	pair        [5][2]uint32
	transform32 [2][4]uint32
	transform16 [2][3]uint32
	transform8  [2][2]uint32
	skip        [3][2]uint32
	joint       [4]uint32
	components  [2]componentCounts
	partitions  [4][4][4]uint32
}

// tokenCounts tells how many times each symbol of the coefficients occurred in one band.
type tokenCounts [6][6]struct {
	values [3]uint32 // Zero, one and larger numbers.
	more   [2]uint32 // The coder shows if there are more coefficients.
}

// counts tells how many times each symbol of a frame occurred.
type counts struct {
	modeCounts
	coefficients [4][2][2]tokenCounts
}

// adaptation changes probabilities to those that occurred.
type adaptation struct {
	most uint32 // More symbols than this number do not have more influence.
	rate uint32 // The influence of the symbols of the frame, in units of 1/256.
}

// adapt changes one probability.
//
// Parameters:
//   - p: the probability.
//   - zeros, ones: the numbers of the symbols.
func (a adaptation) adapt(p *uint8, zeros, ones uint32) {
	count := zeros + ones
	if count == 0 {
		return
	}
	rate := a.rate * min(count, a.most) / a.most
	found := min(max(uint32((uint64(zeros)<<8+uint64(count>>1))/uint64(count)), 1), 255)
	*p += uint8(((found-uint32(*p))*rate + 128) >> 8)
}

// sequence changes the probabilities of a tree in which each node has one value and the next node.
//
// Parameters:
//   - p: the probabilities.
//   - counts: the numbers of the values.
func (a adaptation) sequence(p []uint8, counts []uint32) {
	rest := uint32(0)
	for i := len(p); i > 0; i-- {
		rest += counts[i]
		a.adapt(&p[i-1], counts[i-1], rest)
	}
}

// intraModes changes the probabilities of [intraTree].
//
// Parameters:
//   - p: the probabilities.
//   - c: the numbers of the modes.
func (a adaptation) intraModes(p *[9]uint8, c *[10]uint32) {
	// These are the values below the nodes of the tree.
	turned := c[modeDownRight] + c[modeVerticalRight]
	across := c[modeHorizontal] + turned
	steep := c[modeHorizontalDown] + c[modeHorizontalUp]
	left := c[modeVerticalLeft] + steep
	other := c[modeDownLeft] + left
	a.adapt(&p[0], c[modeMean], c[modeGradient]+c[modeVertical]+across+other)
	a.adapt(&p[1], c[modeGradient], c[modeVertical]+across+other)
	a.adapt(&p[2], c[modeVertical], across+other)
	a.adapt(&p[3], across, other)
	a.adapt(&p[4], c[modeHorizontal], turned)
	a.adapt(&p[5], c[modeDownRight], c[modeVerticalRight])
	a.adapt(&p[6], c[modeDownLeft], left)
	a.adapt(&p[7], c[modeVerticalLeft], steep)
	a.adapt(&p[8], c[modeHorizontalDown], c[modeHorizontalUp])
}

// component changes the probabilities for a component of the vectors.
//
// Parameters:
//   - p: the probabilities.
//   - c: the numbers of the symbols.
//   - eighths: the vectors can have units of 1/8 sample.
func (a adaptation) component(p *componentProbabilities, c *componentCounts, eighths bool) {
	a.adapt(&p.sign, c.sign[0], c.sign[1])
	n := &c.classes
	middle, last := n[7]+n[8], n[9]+n[10]
	rest := n[6] + middle + last
	a.adapt(&p.classes[6], n[6], middle+last)
	a.adapt(&p.classes[4], n[4]+n[5], rest)
	rest += n[4] + n[5]
	a.adapt(&p.classes[2], n[2]+n[3], rest)
	rest += n[2] + n[3]
	a.adapt(&p.classes[1], n[1], rest)
	a.adapt(&p.classes[0], n[0], rest+n[1])
	a.adapt(&p.classes[3], n[2], n[3])
	a.adapt(&p.classes[5], n[4], n[5])
	a.adapt(&p.classes[7], middle, last)
	a.adapt(&p.classes[8], n[7], n[8])
	a.adapt(&p.classes[9], n[9], n[10])

	a.adapt(&p.small, c.small[0], c.small[1])
	for i := range p.bits {
		a.adapt(&p.bits[i], c.bits[i][0], c.bits[i][1])
	}
	for i := range p.smallFractions {
		a.sequence(p.smallFractions[i][:], c.smallFractions[i][:])
	}
	a.sequence(p.fractions[:], c.fractions[:])
	if eighths {
		a.adapt(&p.smallEighth, c.smallEighth[0], c.smallEighth[1])
		a.adapt(&p.eighth, c.eighth[0], c.eighth[1])
	}
}

// adapt changes the kept probabilities to those that occurred in a frame.
//
// Parameters:
//   - h: the header of the frame.
//   - used: the probabilities of the frame.
//   - c: the numbers of the symbols in the frame.
func (m *model) adapt(h *header, used *probabilities, c *counts) {
	a := adaptation{24, 128}
	if h.withoutMotion() || !h.lastWasKey {
		a.rate = 112
	}
	for size := range m.coefficients {
		for plane := range m.coefficients[size] {
			for inter := range m.coefficients[size][plane] {
				n := &c.coefficients[size][plane][inter]
				for band := range n {
					for context := range contextsOf(band) {
						p, n := &m.coefficients[size][plane][inter][band][context], &n[band][context]
						a.adapt(&p[0], n.more[0], n.more[1])
						a.adapt(&p[1], n.values[0], n.values[1]+n.values[2])
						a.adapt(&p[2], n.values[1], n.values[2])
					}
				}
			}
		}
	}
	if h.withoutMotion() {
		m.skip, m.transform32, m.transform16, m.transform8 = used.skip, used.transform32, used.transform16, used.transform8
		return
	}

	a = adaptation{20, 128}
	pairs := func(p []uint8, c [][2]uint32) {
		for i := range p {
			a.adapt(&p[i], c[i][0], c[i][1])
		}
	}
	pairs(m.skip[:], c.skip[:])
	pairs(m.inter[:], c.inter[:])
	if h.compound == compoundPerBlock {
		pairs(m.compound[:], c.compound[:])
	}
	if h.compound != compoundNever {
		pairs(m.pair[:], c.pair[:])
	}
	if h.compound != compoundAlways {
		for i := range m.single {
			pairs(m.single[i][:], c.single[i][:])
		}
	}
	for level := range m.partitions {
		for context := range m.partitions[level] {
			a.sequence(m.partitions[level][context][:], c.partitions[level][context][:])
		}
	}
	if h.transform == transformPerBlock {
		pairs(m.transform8[:], c.transform8[:])
		for i := range m.transform16 {
			a.sequence(m.transform16[i][:], c.transform16[i][:])
			a.sequence(m.transform32[i][:], c.transform32[i][:])
		}
	}
	if h.filter == filterPerBlock {
		for i := range m.filters {
			a.sequence(m.filters[i][:], c.filters[i][:])
		}
	}
	for i := range m.motionModes {
		n := &c.motionModes[i]
		a.sequence(m.motionModes[i][:], []uint32{
			n[modeZero-modeNearest], n[modeNearest-modeNearest], n[modeNear-modeNearest], n[modeNew-modeNearest],
		})
	}
	a.sequence(m.joint[:], c.joint[:])
	for i := range m.components {
		a.component(&m.components[i], &c.components[i], h.eighths)
	}
	for i := range m.luma {
		a.intraModes(&m.luma[i], &c.luma[i])
	}
	for i := range m.chroma {
		a.intraModes(&m.chroma[i], &c.chroma[i])
	}
}

// contextsOf returns the number of contexts of a band.
//
// Parameters:
//   - band: the band. The first band has only the first coefficient of a block.
func contextsOf(band int) int {
	if band == 0 {
		return 3
	}
	return 6
}

// add adds the numbers from a different part of the frame.
//
// Parameters:
//   - other: the numbers.
func (c *counts) add(other *counts) {
	to, from := c.list(), other.list()
	for i, n := range from {
		to[i] += n
	}
}

// list returns all numbers.
func (c *counts) list() []uint32 {
	return unsafe.Slice((*uint32)(unsafe.Pointer(c)), unsafe.Sizeof(*c)/unsafe.Sizeof(uint32(0)))
}
