// Parameters for MPEG Surround in USAC
// Copyright (c) 2025 Lynne <dev@lynne.ee>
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

// Ported to Go from libavcodec/aac/aacdec_usac.c and aacdec_usac_mps212.c in FFmpeg 9.1.

package aac

import (
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// surroundConfig describes the parameters of MPEG Surround, which can make two channels from one.
//
// FFmpeg does not have this conversion. It reads the parameters because more data can come after them, and it copies the one
// channel to the two outputs. Thus the functions in this file only find the size of the data.
type surroundConfig struct {
	bands      int // The number of parameters for all frequencies.
	phaseBands int // The number of phases.
	hasPhases  bool
	hasSets    bool // A frame can have a variable number of parameter sets, and data for a smoother change between them.
	shapeMode  int  // The method to give the difference signal a shape in time.
}

const (
	usualSets     = 2 // The number of parameter sets if the stream does not contain the number.
	mostSets      = 9
	surroundSlots = 32 // The number of time slots in a frame.
	slotBits      = 5  // The number of bits for the number of a time slot.
)

// These are the values of surroundConfig.shapeMode.
const (
	shapeNone      = 0
	shapeEnvelopes = 2 // The parameters contain envelopes.
	shapeSteering  = 3 // The parameters contain the positions of sudden sounds.
)

// These are the number of parameters and the usual number of phases for each frequency resolution in the stream, and the
// number of bands that have one parameter in common for each stride.
var (
	surroundBands   = [8]int{0, 28, 20, 14, 10, 7, 5, 4}
	surroundPhases  = [8]int{0, 10, 10, 7, 5, 3, 2, 2}
	surroundStrides = [4]int{1, 2, 5, 28}
)

// errSurround shows that the parameters are not correct.
var errSurround = fmt.Errorf("the parameters for MPEG Surround are not correct: %w", avutil.ErrInvalidData)

// readSurroundConfig reads the description of the parameters.
//
// Parameters:
//   - r: the stream.
//   - hasResidual: true if the stream also contains the difference signal.
func readSurroundConfig(r *bitio.Reader, hasResidual bool) (c surroundConfig, err error) {
	resolution := r.Bits(3)
	if resolution == 0 {
		return c, errSurround
	}
	c.bands, c.phaseBands = surroundBands[resolution], surroundPhases[resolution]
	r.Skip(3) // The gain of the one channel.
	c.shapeMode = int(r.Bits(2))
	r.Skip(2) // The type of the difference signal that the decoder makes.
	c.hasSets, c.hasPhases = r.Flag(), r.Flag()
	if r.Flag() {
		if c.phaseBands = int(r.Bits(5)); c.phaseBands > c.bands {
			return c, errSurround
		}
	}
	if hasResidual {
		residualBands := int(r.Bits(5))
		if residualBands > c.bands {
			return c, errSurround
		}
		c.phaseBands = max(c.phaseBands, residualBands)
		r.Skip(1)
	}
	if c.shapeMode == shapeEnvelopes {
		r.Skip(1) // The resolution of the envelopes.
	}
	return c, nil
}

// skip ignores the parameters of one frame.
//
// Parameters:
//   - r: the stream.
//   - isIndependent: true if the frame does not use the parameters of the last frame.
func (c *surroundConfig) skip(r *bitio.Reader, isIndependent bool) error {
	sets := usualSets
	if c.hasSets {
		hasSlots := r.Flag()
		if sets = int(r.Bits(3)) + 1; hasSlots {
			r.Skip(sets * slotBits)
		}
	}
	if !isIndependent {
		isIndependent = r.Flag()
	}
	for _, p := range [...]struct {
		kind  *surroundKind
		bands int
	}{{&surroundLevels, c.bands}, {&surroundCoherences, c.bands}, {&surroundAngles, c.phaseBands}} {
		if p.kind == &surroundAngles {
			if !c.hasPhases || !r.Flag() {
				break
			}
			r.Skip(1)
		}
		if err := p.kind.skip(r, p.bands, sets, isIndependent); err != nil {
			return err
		}
	}
	if c.hasSets {
		c.skipSmoothing(r, sets)
	}
	return c.skipShapes(r)
}

// skipSmoothing ignores the data for smooth changes of the parameters.
//
// Parameters:
//   - r: the stream.
//   - sets: the number of parameter sets.
func (c *surroundConfig) skipSmoothing(r *bitio.Reader, sets int) {
	for range sets {
		mode := r.Bits(2)
		if mode >= 2 {
			r.Skip(2)
		}
		if mode == 3 {
			stride := surroundStrides[r.Bits(2)]
			r.Skip((c.bands - 1) / (stride + 1))
		}
	}
}

// skipShapes ignores the data for the shape of the difference signal in time.
//
// Parameters:
//   - r: the stream.
func (c *surroundConfig) skipShapes(r *bitio.Reader) error {
	if c.shapeMode == shapeNone || !r.Flag() {
		return nil
	}
	if c.shapeMode == shapeSteering {
		skipSteering(r)
		return nil
	}
	r.Skip(2) // The channels that use the shape.
	if c.shapeMode == shapeEnvelopes {
		for left := 16; left > 0; { // The data contains one value for each two time slots.
			_, last, _ := envelopeShapes.pair(r)
			if left -= last + 1; left < 0 {
				return errSurround
			}
		}
	}
	return nil
}

// skipSteering ignores the positions and the phases of sudden sounds. The positions are one number, which is the index of a
// combination.
//
// Parameters:
//   - r: the stream.
func skipSteering(r *bitio.Reader) {
	left := int(r.Bits(slotBits-1)) + 1
	index := int(r.Bits(bits.Len(uint(surroundSlots/left)) - 1))
	sounds := 0
	for slot := surroundSlots - 1; slot >= 0 && left > 0; slot-- {
		if left > slot {
			sounds += slot + 1
			break
		}
		// This is the number of combinations that do not have a sound in this slot.
		count := slot - left + 1
		for i := 2; i <= left && count <= index; i++ {
			count += count * (slot - left) / i
		}
		if index >= count {
			index -= count
			sounds++
			left--
		}
	}
	r.Skip(3 * sounds)
}

// surroundTree is a binary tree with codes. A positive number is the index of a branch, and the other numbers are -1 minus
// the value.
type surroundTree [][2]int16

// next reads a code.
//
// Parameters:
//   - r: the stream.
//
// The result is a value, or -1 for an escape code.
func (t surroundTree) next(r *bitio.Reader) int {
	for i := int16(0); ; {
		if i = t[i][r.Bit()]; i <= 0 {
			return -1 - int(i)
		}
	}
}

// pair reads a code for two values.
//
// Parameters:
//   - r: the stream.
//
// The result isEscape shows that the values are at a different position.
func (t surroundTree) pair(r *bitio.Reader) (first, second int, isEscape bool) {
	v := t.next(r)
	if v < 0 {
		return 0, 1, true
	}
	return v >> 4, v & 15, false
}

// surroundKind describes the codes for one type of parameters.
type surroundKind struct {
	first          surroundTree          // The codes for the first band.
	steps          [2]surroundTree       // The codes for one difference. Refer to usactables.go for the indexes.
	pairs          [4][2][2]surroundTree // The codes for two differences.
	limits         [4]int                // The largest value for each entry of pairs.
	levels         [2]int                // The number of fine and coarse values.
	hasSigns       bool
	hasSeparateBit bool // The lowest bit of the fine values is not a part of the codes.
}

// These are the types of the parameters.
var (
	surroundLevels = surroundKind{
		first: firstLevels, steps: levelSteps, pairs: levelPairs, limits: [4]int{3, 5, 7, 9}, levels: [2]int{31, 15}, hasSigns: true,
	}
	surroundCoherences = surroundKind{
		first: firstCoherences, steps: [2]surroundTree{coherenceSteps, coherenceSteps}, pairs: coherencePairs,
		limits: [4]int{1, 3, 5, 7}, levels: [2]int{8, 4}, hasSigns: true,
	}
	surroundAngles = surroundKind{
		first: firstPhases, steps: phaseSteps, pairs: phasePairs, limits: [4]int{7, 1, 3, 5}, levels: [2]int{16, 8},
		hasSeparateBit: true,
	}
)

// skip ignores all sets of one type of parameters.
//
// Parameters:
//   - r: the stream.
//   - bands: the number of parameters in a set.
//   - sets: the number of sets.
//   - isIndependent: true if the first set does not use the last frame.
func (k *surroundKind) skip(r *bitio.Reader, bands, sets int, isIndependent bool) error {
	const (
		modeKeep        = 1 // Use the last set again.
		modeInterpolate = 2 // Calculate the set from the sets before it and after it.
		modeNew         = 3
	)
	var memory [mostSets]uint32
	modes := memory[:sets]
	for i := range modes {
		modes[i] = r.Bits(2)
		if i == 0 && isIndependent && (modes[i] == modeKeep || modes[i] == modeInterpolate) ||
			i == sets-1 && modes[i] == modeInterpolate {
			return errSurround
		}
	}
	isSecond, count := false, 0
	for i, mode := range modes {
		if mode != modeNew {
			continue
		}
		if isSecond { // The data was in the last set.
			isSecond = false
			continue
		}
		isSecond = r.Flag()
		coarse := r.Bit()
		r.Skip(2) // The stride.
		size := 1
		if isSecond {
			size = 2
		}
		if count+size > mostSets {
			return errSurround
		}
		k.skipSets(r, bands, size, coarse, !isIndependent || i > 0 || count > 0)
		count += size
	}
	return nil
}

// skipSets ignores one set, or two sets that are together.
//
// Parameters:
//   - r: the stream.
//   - bands: the number of parameters in a set.
//   - sets: the number of sets.
//   - coarse: 1 for the coarse values, or 0.
//   - hasLast: true if the data can contain differences from the set before.
func (k *surroundKind) skipSets(r *bitio.Reader, bands, sets int, coarse uint32, hasLast bool) {
	if r.Flag() {
		skipNumbers(r, bands*sets, k.levels[coarse])
		return
	}
	// If an entry is 1, the data has the differences between the bands. If it is 0, the data has the differences between sets.
	isPair, overBands := sets == 2, [2]int{1, 1}
	if isPair || hasLast {
		overBands[0] = 1 - int(r.Bit())
	}
	if isPair && (overBands[0] == 1 || hasLast) {
		overBands[1] = 1 - int(r.Bit())
	}
	k.skipCodes(r, bands, overBands[:sets])
	if isPair && overBands == [2]int{0, 1} && hasLast {
		r.Skip(1) // The direction of the differences.
	}
	if k.hasSeparateBit && coarse == 0 {
		r.Skip(bands * sets)
	}
}

// skipCodes ignores the codes of one or two sets.
//
// Parameters:
//   - r: the stream.
//   - bands: the number of parameters in a set.
//   - overBands: refer to skipSets. It has one entry for each set.
func (k *surroundKind) skipCodes(r *bitio.Reader, bands int, overBands []int) {
	if !r.Flag() { // Each code has one value.
		for _, isOver := range overBands {
			if isOver == 1 {
				k.first.next(r)
			}
			k.skipSteps(r, bands-isOver, isOver, bands)
		}
		return
	}
	if len(overBands) == 2 && r.Flag() { // Each code has one value for each set.
		firsts := 0
		if overBands[0]|overBands[1] == 1 {
			firsts = 2
		}
		k.skipPairs(r, firsts, bands-firsts/2, 0, overBands[0]&overBands[1])
		return
	}
	for _, isOver := range overBands { // As in FFmpeg, an error does not stop the decoder.
		if count := bands - isOver; count < 0 {
			return
		}
	}
	for _, isOver := range overBands {
		count := bands - isOver
		k.skipPairs(r, isOver, count/2, 1, isOver)
		if count%2 == 1 && isOver == 1 {
			// The last value is a difference between sets, for which the table has the opposite index.
			k.skipSteps(r, 1, 0, 1)
		}
	}
}

// skipSteps ignores codes with one value.
//
// Parameters:
//   - r: the stream.
//   - count: the number of codes.
//   - isOver: refer to skipSets.
//   - bands: the number of values of the group.
func (k *surroundKind) skipSteps(r *bitio.Reader, count, isOver, bands int) {
	if !k.hasSigns && bands == 1 {
		isOver = 1 - isOver
	}
	tree := k.steps[isOver]
	for range max(count, 0) {
		if v := tree.next(r); v != 0 && k.hasSigns {
			r.Skip(1)
		}
	}
}

// skipPairs ignores codes with two values.
//
// Parameters:
//   - r: the stream.
//   - firsts: the number of values for the first band.
//   - count: the number of codes.
//   - isFrequency: 1 if the values are for two bands, or 0 if they are for two sets.
//   - isOver: refer to skipSets.
func (k *surroundKind) skipPairs(r *bitio.Reader, firsts, count, isFrequency, isOver int) {
	index := largestValues.next(r)
	tree, limit := k.pairs[index][isFrequency][isOver], k.limits[index]
	for range firsts {
		k.first.next(r)
	}
	escapes := 0
	for range count {
		first, second, isEscape := tree.pair(r)
		if isEscape {
			escapes++
			continue
		}
		sum, difference := first+second, first-second
		if sum > limit {
			sum, difference = 2*limit+1-sum, -difference
		}
		if k.hasSigns && sum+difference != 0 {
			r.Skip(1)
		}
		if sum != difference {
			r.Skip(1) // The order of the values.
		}
	}
	if escapes > 0 {
		skipNumbers(r, 2*escapes, 2*limit+1)
	}
}

// numberGroups contains the number of values in one group for each number of different values.
var numberGroups = map[int]int{3: 5, 4: 1, 7: 6, 8: 1, 11: 2, 15: 1, 16: 1, 19: 4, 31: 1}

// skipNumbers ignores values without a code. A group of values is one number.
//
// Parameters:
//   - r: the stream.
//   - count: the number of values.
//   - levels: the number of different values.
func skipNumbers(r *bitio.Reader, count, levels int) {
	group := numberGroups[levels]
	for ; count > 0; count -= group {
		combinations := 1
		for range min(group, count) {
			combinations *= levels
		}
		r.Skip(bits.Len(uint(combinations - 1)))
	}
}
