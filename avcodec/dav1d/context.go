// dav1d, contexts from the adjacent blocks
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// Copyright © 2018-2021, VideoLAN and dav1d authors
// The file COPYING has the licence.

// Ported to Go from src/env.h and src/decode.c in dav1d 1.6.0.

package dav1d

// unitState has the properties of the block that covers a unit with 4x4 samples. Later blocks use it to select probabilities.
type unitState struct {
	intra, skip, skipMode uint8 // The value is 1 if the property is true.
	predicted             uint8 // The value is 1 if the segment comes from the previous segment map.
	mode                  uint8
	mix                   uint8
	references            [2]int8 // The value is -1 if there is no reference.
	filters               [2]uint8
	transform             int8     // The logarithm of the size of the transform, or of the block if it has motion.
	paletteSizes          [2]uint8 // For the luma samples and for the chroma samples.
}

// isLater tells if a reference of the block is in the group of the later frames.
//
// Parameters:
//   - i: the index of the reference in the block.
func (u *unitState) isLater(i int) bool { return u.references[i] >= laterReferences }

// isOneSided tells if the two references of the block are in the same group.
func (u *unitState) isOneSided() bool { return u.isLater(0) == u.isLater(1) }

// isSmooth tells if the block has a smooth mode.
func (u *unitState) isSmooth() bool { return u.intra != 0 && isSmooth(u.mode) }

// isSmooth tells if a mode is one of the smooth modes.
//
// Parameters:
//   - mode: the mode.
func isSmooth(mode uint8) bool { return mode >= modeSmooth && mode <= modeSmoothHorizontal }

// laterReferences is the first reference in the group of the later frames.
const laterReferences = 4

// lineState has the properties of the blocks above a superblock or at the left of it. Each list has one element for each unit of 4
// samples, but the list partitions has one element for 8 samples.
type lineState struct {
	units       [32]unitState
	luma        [32]uint8    // The sizes of the coefficients. The two bits with the largest values contain the sign of the mean.
	chroma      [2][32]uint8 // The same data for the two planes.
	transforms  [32]uint8    // The logarithm of the size of the transform.
	lumaEdges   [32]uint8    // The class of the size of the transform for the filter of the edges.
	chromaEdges [32]uint8
	chromaModes [32]uint8
	partitions  [16]uint8
}

// noCoefficients is the value for a transform without coefficients.
const noCoefficients = 0x40

// fill sets all elements of a list to the same value.
//
// Parameters:
//   - list: the list.
//   - v: the value.
func fill[T any](list []T, v T) {
	for i := range list {
		list[i] = v
	}
}

// reset sets the values for the start of a tile.
//
// Parameters:
//   - intra: true if the frame has no motion.
func (l *lineState) reset(intra bool) {
	unit := unitState{
		references: [2]int8{-1, -1}, filters: [2]uint8{tapsUnknown, tapsUnknown}, transform: -1,
		mode: vectorNearest, intra: uint8(number(intra)),
	}
	if intra {
		unit.mode = modeMean
	}
	*l = lineState{}
	fill(l.units[:], unit)
	fill(l.luma[:], noCoefficients)
	fill(l.chroma[0][:], noCoefficients)
	fill(l.chroma[1][:], noCoefficients)
	fill(l.transforms[:], size64x64)
	fill(l.lumaEdges[:], 2)
	fill(l.chromaEdges[:], 1)
	fill(l.chromaModes[:], modeMean)
}

// surroundings has the adjacent blocks above a block and at the left of it. A pointer is nil if the block is not in the same tile.
type surroundings struct{ above, left *unitState }

// intra returns the context for the element that tells if a block has motion.
func (s surroundings) intra() int {
	switch {
	case s.above != nil && s.left != nil:
		n := int(s.left.intra + s.above.intra)
		return n + n>>1
	case s.left != nil:
		return int(s.left.intra) * 2
	case s.above != nil:
		return int(s.above.intra) * 2
	}
	return 0
}

// pair returns the context for the element that tells if a block has two references.
func (s surroundings) pair() int {
	a, l := s.above, s.left
	if a == nil || l == nil {
		if a == nil {
			a = l
		}
		switch {
		case a == nil:
			return 1
		case a.mix != mixNone:
			return 3
		}
		return number(a.isLater(0))
	}
	if a.mix == mixNone {
		a, l = l, a
	}
	switch {
	case a.mix == mixNone:
		return number(a.isLater(0) != l.isLater(0))
	case l.mix == mixNone:
		return 2 + number(l.isLater(0) || l.references[0] < 0)
	}
	return 4
}

// direction returns the context for the element that tells if the two references of a block are in different groups.
func (s surroundings) direction() int {
	a, l := s.above, s.left
	if a == nil || l == nil {
		if a == nil {
			a = l
		}
		if a == nil || a.intra != 0 || a.mix == mixNone {
			return 2
		}
		return 4 * number(a.isOneSided())
	}
	if a.intra != 0 || l.intra != 0 {
		if a.intra != 0 {
			a = l
		}
		if a.intra != 0 || a.mix == mixNone {
			return 2
		}
		return 1 + 2*number(a.isOneSided())
	}
	sameGroup := number(a.isLater(0) == l.isLater(0))
	switch isPair, isOther := a.mix != mixNone, l.mix != mixNone; {
	case !isPair && !isOther:
		return 1 + 2*sameGroup
	case !isPair || !isOther:
		if !isPair {
			a = l
		}
		if !a.isOneSided() {
			return 1
		}
		return 3 + sameGroup
	}
	switch isOne, isOther := a.isOneSided(), l.isOneSided(); {
	case !isOne && !isOther:
		return 0
	case !isOne || !isOther:
		return 2
	}
	return 3 + number((a.references[0] == laterReferences) == (l.references[0] == laterReferences))
}

// average returns the context for the element that selects the weights of two predictions.
//
// Parameters:
//   - sameDistance: true if the two references have the same distance.
func (s surroundings) average(sameDistance bool) int {
	n := 3 * number(sameDistance)
	for _, u := range [2]*unitState{s.above, s.left} {
		n += number(u != nil && (u.mix >= mixAverage || u.references[0] == references-1))
	}
	return n
}

// mask returns the context for the element that tells if a mix of two predictions uses a mask.
func (s surroundings) mask() int {
	n := 0
	for _, u := range [2]*unitState{s.above, s.left} {
		switch {
		case u == nil:
		case u.mix >= mixSegments:
			n++
		case u.references[0] == references-1:
			n += 3
		}
	}
	return min(n, 5)
}

// filter returns the context for the interpolation filter.
//
// Parameters:
//   - isPair: true if the block has two references.
//   - direction: 0 for the horizontal filter and 1 for the vertical filter.
//   - reference: the first reference of the block.
func (s surroundings) filter(isPair bool, direction int, reference int8) int {
	at := func(u *unitState) int {
		if u != nil && (u.references[0] == reference || u.references[1] == reference) {
			return int(u.filters[direction])
		}
		return tapsUnknown
	}
	a, l := at(s.above), at(s.left)
	switch {
	case a == l || l == tapsUnknown:
	case a == tapsUnknown:
		a = l
	default:
		a = tapsUnknown
	}
	return 4*number(isPair) + a
}

// referenceCounts has the number of times that the adjacent blocks use each reference.
type referenceCounts [references]uint8

// count finds the numbers for the references.
func (s surroundings) count() (c referenceCounts) {
	for _, u := range [2]*unitState{s.above, s.left} {
		if u == nil || u.intra != 0 {
			continue
		}
		c[u.references[0]]++
		if u.mix != mixNone {
			c[u.references[1]]++
		}
	}
	return c
}

// compare returns the context for an element that selects one of two groups.
//
// Parameters:
//   - a, b: the numbers for the two groups.
func compare(a, b uint8) int {
	switch {
	case a == b:
		return 1
	case a < b:
		return 0
	}
	return 2
}

// group returns the context for the selection of the later group.
func (c *referenceCounts) group() int { return compare(c[0]+c[1]+c[2]+c[3], c[4]+c[5]+c[6]) }

// earlier returns the context for the selection of the references 2 and 3 in the group of the earlier frames.
func (c *referenceCounts) earlier() int { return compare(c[0]+c[1], c[2]+c[3]) }

// earlier1 returns the context for the selection between the references 0 and 1.
func (c *referenceCounts) earlier1() int { return compare(c[0], c[1]) }

// earlier2 returns the context for the selection between the references 2 and 3.
func (c *referenceCounts) earlier2() int { return compare(c[2], c[3]) }

// later returns the context for the selection of the last reference.
func (c *referenceCounts) later() int { return compare(c[4]+c[5], c[6]) }

// later1 returns the context for the selection between the references 4 and 5.
func (c *referenceCounts) later1() int { return compare(c[4], c[5]) }

// second returns the context for the selection between the reference 1 and the references 2 and 3.
func (c *referenceCounts) second() int { return compare(c[1], c[2]+c[3]) }
