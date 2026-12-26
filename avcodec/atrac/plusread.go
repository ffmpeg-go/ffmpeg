// ATRAC3+ compatible decoder
//
// Copyright (c) 2010-2013 Maxim Poliakovski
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

// Ported to Go from libavcodec/atrac3plus.c in FFmpeg 9.1.

package atrac

import (
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	plusBands    = 16
	plusBandSize = 128
	plusSamples  = plusBands * plusBandSize
	plusGroupMax = 32
	noNoise      = 15 // The volume number of a band without noise.
)

// coefficientKind describes the codes for a type of coefficients.
type coefficientKind struct {
	vectors  uint8 // The number of codes after a bit that tells if the codes are there. If it is 1, there is no such bit.
	values   uint8 // The number of coefficients in a code.
	bits     uint8 // The number of bits for each coefficient in the symbol.
	isSigned uint8 // If it is 0, a bit for the sign follows each code.
}

// plusBooks contains all codes of ATRAC3+.
type plusBooks struct {
	sizes, kinds [4]*bitio.VLC
	scales       [8]*bitio.VLC
	coefficients [112]*bitio.VLC
	envelopes    [11]*bitio.VLC
	tones        [7]*bitio.VLC
}

// getPlusBooks returns the codes. The first call makes the tables, because most programs do not need them.
var getPlusBooks = sync.OnceValue(func() (b *plusBooks) {
	b = new(plusBooks)
	symbols := sizeSymbols[:]
	for i := range b.sizes {
		b.sizes[i] = nextBook(sizeCounts[i][:], &symbols)
		b.kinds[i] = nextBook(kindCounts[i][:], &symbols)
	}
	symbols = scaleSymbols[:]
	for i := range b.scales {
		b.scales[i] = nextBook(scaleCounts[i][:], &symbols)
	}
	symbols = coefficientSymbols[:]
	for i, counts := range coefficientCounts {
		if counts[0] < 0 {
			b.coefficients[i] = b.coefficients[-counts[0]]
		} else {
			b.coefficients[i] = nextBook(counts, &symbols)
		}
	}
	symbols = envelopeSymbols[:]
	for i := range b.envelopes {
		b.envelopes[i] = nextBook(envelopeCounts[i][:], &symbols)
	}
	symbols = toneSymbols[:]
	for i := range b.tones {
		b.tones[i] = nextBook(toneCounts[i][:], &symbols)
	}
	return b
})

// nextBook makes the table for some codes in ascending order.
//
// Parameters:
//   - counts: the number of codes for each length, from 1 bit.
//   - symbols: the symbols. The function removes the symbols that it uses.
func nextBook[C int16 | uint8](counts []C, symbols *[]uint8) *bitio.VLC {
	var lengths []int8
	for i, n := range counts {
		for range int(n) {
			lengths = append(lengths, int8(i+1))
		}
	}
	used := (*symbols)[:len(lengths)]
	*symbols = (*symbols)[len(lengths):]
	return bitio.MustVLC(10, bitio.CodesFromLengths(lengths, used))
}

// signed changes a number with some bits to a number with a sign.
//
// Parameters:
//   - v: the number.
//   - size: the number of bits.
func signed(v int32, size uint) int { return int(v << (32 - size) >> (32 - size)) }

// plusFrame contains the data of one frame that the decoder needs again for the next frame.
type plusFrame struct {
	isSteep   [plusBands]bool // The window has a steep slope.
	envelopes [plusBands]envelope
	tones     [plusBands]toneGroup
}

// plusChannel contains the state of a channel.
type plusChannel struct {
	number       int
	sizes        [plusGroupMax]int // The size of the coefficients in each group. Zero is for a group without coefficients.
	scales       [plusGroupMax]int
	kinds        [plusGroupMax]int
	hasOtherSet  bool // The channel uses the second set of types.
	coefficients [plusSamples]int16
	noise        [5]uint8 // The number of the volume of the noise, for each group of bands.

	now, last *plusFrame
	overlap   [plusSamples]float32
	filter    filterBank
}

// plusUnit decodes one channel or two channels.
type plusUnit struct {
	books    *plusBooks
	channels []plusChannel

	groups     int // The number of groups in the data.
	bands      int
	usedGroups int // The number of groups that have coefficients.
	usedBands  int
	isMute     bool
	allKinds   bool // Each group can have one of eight types, and not only one of four types.
	isSwapped  [plusBands]bool
	isNegative [plusBands]bool

	tones, lastTones *toneData
}

// newPlusUnit makes a decoder.
//
// Parameters:
//   - channels: the number of channels, 1 or 2.
func newPlusUnit(channels int) *plusUnit {
	u := &plusUnit{books: getPlusBooks(), channels: make([]plusChannel, channels), tones: new(toneData), lastTones: new(toneData)}
	for i := range u.channels {
		u.channels[i].number, u.channels[i].now, u.channels[i].last = i, new(plusFrame), new(plusFrame)
	}
	return u
}

// read reads the data of a frame.
//
// Parameters:
//   - r: the data.
func (u *plusUnit) read(r *bitio.Reader) error {
	u.groups = int(r.Bits(5)) + 1
	if u.groups > 28 && u.groups < 32 {
		return audiodec.ErrPacket
	}
	u.isMute = r.Flag()
	if !u.readSizes(r) {
		return audiodec.ErrPacket
	}
	u.bands, u.usedBands = int(groupBands[u.groups-1])+1, 0
	if u.usedGroups > 0 {
		u.usedBands = int(groupBands[u.usedGroups-1]) + 1
		for i := range u.channels {
			if !u.readScales(r, &u.channels[i]) {
				return audiodec.ErrPacket
			}
		}
		u.allKinds = r.Flag()
		for i := range u.channels {
			if !u.readKinds(r, &u.channels[i]) {
				return audiodec.ErrPacket
			}
		}
	}
	for i := range u.channels {
		u.readCoefficients(r, &u.channels[i])
	}
	if len(u.channels) == 2 {
		readFlags(r, u.isSwapped[:u.usedBands])
		readFlags(r, u.isNegative[:u.usedBands])
	}
	for i := range u.channels {
		readFlags(r, u.channels[i].now.isSteep[:u.bands])
	}
	for i := range u.channels {
		if !u.readEnvelopes(r, &u.channels[i]) {
			return audiodec.ErrPacket
		}
	}
	if err := u.readTones(r); err != nil {
		return err
	}
	if r.Flag() { // The volume and the number of a general noise. FFmpeg does not use them.
		r.Skip(8)
	}
	return nil
}

// readFlags reads a flag for each frequency band.
//
// Parameters:
//   - r: the data.
//   - flags: the flags.
func readFlags(r *bitio.Reader, flags []bool) {
	isNotZero := r.Flag()
	hasBits := isNotZero && r.Flag()
	for i := range flags {
		flags[i] = isNotZero && (!hasBits || r.Flag())
	}
}

// Values for the groups that do not have data.
const (
	restIsZero  = 1
	restHasBits = 2 // The size is 1 for the first channel. The second channel has a bit for each size.
	restIsSplit = 3 // The size is 1 for some groups.
)

// rest describes the groups that do not have a size in the data.
type rest struct {
	mode  int
	count int // The number of groups that have a size in the data.
	split int
}

// readRest reads the number of groups that have a size. The result ok is false if the number is not possible.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
func (u *plusUnit) readRest(r *bitio.Reader, c *plusChannel) (v rest, ok bool) {
	if v.mode = int(r.Bits(2)); v.mode == 0 {
		return rest{count: u.groups}, true
	}
	v.count = int(r.Bits(5))
	if v.count <= u.groups && v.mode == restIsSplit {
		v.split = int(r.Bits(2)) + 2*c.number + 1
	}
	return v, v.count <= u.groups
}

// readSizes reads the sizes of the coefficients for all channels. The result is false if the data is not correct.
//
// Parameters:
//   - r: the data.
func (u *plusUnit) readSizes(r *bitio.Reader) bool {
	for i := range u.channels {
		c := &u.channels[i]
		c.sizes = [plusGroupMax]int{}
		weight, v, ok := u.readChannelSizes(r, c)
		if !ok {
			return false
		}
		switch v.mode {
		case restHasBits:
			for k := v.count; k < u.groups; k++ {
				c.sizes[k] = 1
				if i > 0 {
					c.sizes[k] = int(r.Bit())
				}
			}
		case restIsSplit:
			end := u.groups - v.split
			if i > 0 {
				end = v.count + v.split
			}
			for k := v.count; k < min(end, plusGroupMax); k++ {
				c.sizes[k] = 1
			}
		}
		if weight == 0 {
			continue
		}
		for k, add := range sizeWeights[3*i+weight-1][:u.groups] {
			if c.sizes[k] += int(add); c.sizes[k] < 0 || c.sizes[k] > 7 {
				return false
			}
		}
	}
	u.usedGroups = u.groups
	for u.usedGroups > 0 {
		last := u.usedGroups - 1
		if u.channels[0].sizes[last] != 0 || len(u.channels) == 2 && u.channels[1].sizes[last] != 0 {
			break
		}
		u.usedGroups--
	}
	return true
}

// readChannelSizes reads the sizes of the coefficients for one channel.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
//
// The results are the number of the weights to add or zero, a description of the groups without data, and false if the data is not
// correct.
func (u *plusUnit) readChannelSizes(r *bitio.Reader, c *plusChannel) (weight int, v rest, ok bool) {
	const mask = 7
	sizes, first := &c.sizes, &u.channels[0].sizes
	mode, isSecond := r.Bits(2), c.number > 0
	if mode == 0 {
		for i := range u.groups {
			sizes[i] = int(r.Bits(3))
		}
		return 0, v, true
	}
	if mode == 3 || mode == 1 && !isSecond {
		weight = int(r.Bits(2))
	}
	if v, ok = u.readRest(r, c); !ok || v.count == 0 {
		return weight, v, ok
	}
	switch {
	case mode == 1 && isSecond: // The difference to the first channel.
		book := u.books.sizes[r.Bits(2)]
		for i := range v.count {
			sizes[i] = (first[i] + int(r.VLC(book))) & mask
		}
	case mode == 1:
		exact := int(r.Bits(5))
		if exact > v.count {
			return 0, v, false
		}
		size, least := int(r.Bits(2)), int(r.Bits(3))
		for i := range v.count {
			if i < exact {
				sizes[i] = int(r.Bits(3))
			} else {
				sizes[i] = (least + int(r.Bits(size))) & mask
			}
		}
	case mode == 2 && isSecond: // The slope has a difference to the first channel.
		book := u.books.sizes[r.Bits(2)]
		sizes[0] = (first[0] + int(r.VLC(book))) & mask
		for i := 1; i < v.count; i++ {
			sizes[i] = (sizes[i-1] + first[i] - first[i-1] + int(r.VLC(book))) & mask
		}
	case mode == 2: // The difference to a usual curve.
		hasPairs, book, start := r.Flag(), u.books.sizes[r.Bit()], int(r.Bits(3))
		useShape(sizes, start, &sizeShapes[start][r.Bits(4)], v.count)
		for i := 0; i < v.count; i++ {
			if hasPairs && i&1 == 0 && i+1 < v.count && r.Flag() {
				i++ // Two groups do not have a difference.
				continue
			}
			sizes[i] = (sizes[i] + int(r.VLC(book))) & mask
		}
	default: // The difference to the last group.
		book := u.books.sizes[r.Bits(2)]
		sizes[0] = int(r.Bits(3))
		for i := 1; i < v.count; i++ {
			sizes[i] = (sizes[i-1] + int(r.VLC(book))) & mask
		}
	}
	return weight, v, true
}

// useShape gives values from a usual curve to the groups.
//
// Parameters:
//   - dst: the values.
//   - start: the value of the first segment.
//   - shape: the differences to the first segment.
//   - count: the number of groups. It is not zero.
func useShape(dst *[plusGroupMax]int, start int, shape *[9]int8, count int) {
	for i := range max(count, 3) {
		dst[i] = start
		if segment := groupSegments[i]; segment > 0 {
			dst[i] -= int(shape[segment-1])
		}
	}
}

// readScales reads the scale factors of a channel. The result is false if the data is not correct.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
func (u *plusUnit) readScales(r *bitio.Reader, c *plusChannel) bool {
	const mask, withShape = 63, 3
	c.scales = [plusGroupMax]int{}
	scales, first := &c.scales, &u.channels[0].scales
	used, mode, isSecond, weight := u.usedGroups, r.Bits(2), c.number > 0, 0
	switch {
	case mode == 0:
		for i := range used {
			scales[i] = int(r.Bits(6))
		}
	case mode == 1 && isSecond: // The difference to the first channel.
		book := u.books.scales[r.Bits(2)]
		for i := range used {
			scales[i] = (first[i] + int(r.VLC(book))) & mask
		}
	case mode == 1:
		if weight = int(r.Bits(2)); weight == withShape {
			u.readScaleShape(r, scales)
			exact, size, least := int(r.Bits(5)), int(r.Bits(2)), int(r.Bits(4))-7
			for i := range max(exact, used) {
				if i < exact {
					scales[i] = (scales[i] + int(r.Bits(4)) - 7) & mask
				} else {
					scales[i] = (scales[i] + least + int(r.Bits(size))) & mask
				}
			}
			break
		}
		exact, size, least := int(r.Bits(5)), int(r.Bits(3)), int(r.Bits(6))
		if exact > used || size == 7 {
			return false
		}
		for i := range used {
			if i < exact {
				scales[i] = int(r.Bits(6))
			} else {
				scales[i] = (least + int(r.Bits(size))) & mask
			}
		}
	case mode == 2 && isSecond: // The slope has a difference to the first channel.
		book := u.books.scales[r.Bits(2)]
		scales[0] = (first[0] + int(r.VLC(book))) & mask
		for i := 1; i < used; i++ {
			scales[i] = (scales[i-1] + first[i] - first[i-1] + int(r.VLC(book))) & mask
		}
	case mode == 2: // The difference to a usual curve.
		book := u.books.scales[4+r.Bits(2)]
		u.readScaleShape(r, scales)
		for i := range used {
			scales[i] = (scales[i] + signed(r.VLC(book), 4)) & mask
		}
	case isSecond:
		copy(scales[:used], first[:used])
	default:
		weight = int(r.Bits(2))
		number := r.Bits(2)
		if weight == withShape { // The difference to a usual curve, relative to the last group.
			book := u.books.scales[4+number]
			u.readScaleShape(r, scales)
			difference := int(r.Bits(4)) + 56
			scales[0] = (scales[0] + difference) & mask
			for i := 1; i < used; i++ {
				difference += signed(r.VLC(book), 4)
				scales[i] = (scales[i] + difference) & mask
			}
			break
		}
		book := u.books.scales[number]
		scales[0] = int(r.Bits(6))
		for i := 1; i < used; i++ {
			scales[i] = (scales[i-1] + int(r.VLC(book))) & mask
		}
	}
	if weight == 0 || weight == withShape {
		return true
	}
	for i, v := range scaleWeights[weight-1][:used] {
		if scales[i] -= int(v); scales[i] < 0 {
			return false
		}
	}
	return true
}

// readScaleShape reads the number of a usual curve for the scale factors.
//
// Parameters:
//   - r: the data.
//   - scales: the scale factors.
func (u *plusUnit) readScaleShape(r *bitio.Reader, scales *[plusGroupMax]int) {
	start := int(r.Bits(6))
	useShape(scales, start, &scaleShapes[r.Bits(6)], u.usedGroups)
}

// readKinds reads the types of the coefficients of a channel. The result is false if the data is not correct.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
func (u *plusUnit) readKinds(r *bitio.Reader, c *plusChannel) bool {
	c.kinds = [plusGroupMax]int{}
	kinds, first := &c.kinds, &u.channels[0]
	c.hasOtherSet = r.Flag()
	mode, isSecond := r.Bits(2), c.number > 0
	if mode == 3 && !isSecond {
		return true
	}
	size, mask, books := 2, 3, [3]*bitio.VLC{u.books.kinds[0], u.books.kinds[0], u.books.kinds[0]}
	if u.allKinds {
		size, mask, books = 3, 7, [3]*bitio.VLC(u.books.kinds[1:])
	}
	count := u.usedGroups
	if r.Flag() {
		if count = int(r.Bits(5)); count > u.usedGroups {
			return false
		}
	}
	last := 0
	for i := range count {
		switch {
		case c.sizes[i] == 0:
			if isSecond && first.sizes[i] != 0 { // The bit tells if the group is a copy from the first channel.
				kinds[i] = int(r.Bit())
			}
			continue
		case mode == 0:
			kinds[i] = int(r.Bits(size))
		case mode == 1 || mode == 2 && i == 0:
			kinds[i] = int(r.VLC(books[0]))
		case mode == 2:
			kinds[i] = (last + int(r.VLC(books[1]))) & mask
		default:
			kinds[i] = (first.kinds[i] + int(r.VLC(books[2]))) & mask
		}
		last = kinds[i]
	}
	return true
}

// readCoefficients reads the coefficients of a channel, and the volume of the noise.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
func (u *plusUnit) readCoefficients(r *bitio.Reader, c *plusChannel) {
	clear(c.coefficients[:])
	c.noise = [5]uint8{noNoise, noNoise, noNoise, noNoise, noNoise}
	set := 0
	if c.hasOtherSet {
		set = 1
	}
	first := &u.channels[0]
	for i := range u.usedGroups {
		start, end := plusGroups[i], plusGroups[i+1]
		size, number := c.sizes[i], c.kinds[i]
		if size > 0 {
			if !u.allKinds {
				number = int(shortKinds[set][size-1][number])
			}
			index := (8*set+number)*7 + size - 1
			readVectors(r, c.coefficients[start:end], &coefficientKinds[index], u.books.coefficients[index])
		} else if c != first && first.sizes[i] > 0 && number == 0 {
			copy(c.coefficients[start:end], first.coefficients[start:end])
			c.sizes[i] = first.sizes[i]
		}
	}
	if u.usedGroups > 2 { // The two lowest groups do not have noise.
		for i := range noiseCounts[u.usedBands-1] {
			c.noise[i] = uint8(r.Bits(4))
		}
	}
}

// readVectors reads the coefficients of a group.
//
// Parameters:
//   - r: the data.
//   - dst: the coefficients. All of them are zero before the call.
//   - k: the type of the coefficients.
//   - book: the codes.
func readVectors(r *bitio.Reader, dst []int16, k *coefficientKind, book *bitio.VLC) {
	values, size := int(k.values), uint(k.bits)
	for ; len(dst) > 0; dst = dst[int(k.vectors)*values:] {
		if k.vectors > 1 && !r.Flag() {
			continue
		}
		for i := range int(k.vectors) {
			symbol := uint32(r.VLC(book))
			vector := dst[i*values:][:values]
			for n := range vector {
				v := int32(symbol & (1<<size - 1))
				symbol >>= size
				if k.isSigned != 0 {
					v = int32(signed(v, size))
				} else if v != 0 && r.Flag() {
					v = -v
				}
				vector[n] = int16(v)
			}
		}
	}
}

// readEnvelopes reads the changes of the volume for a channel. The result is false if the data is not correct.
//
// Parameters:
//   - r: the data.
//   - c: the channel.
func (u *plusUnit) readEnvelopes(r *bitio.Reader, c *plusChannel) bool {
	c.now.envelopes = [plusBands]envelope{}
	if !r.Flag() {
		return true
	}
	coded := int(r.Bits(4)) + 1
	used := coded
	if r.Flag() {
		used = int(r.Bits(4)) + 1
	}
	e := envelopeReader{r, &u.books.envelopes, c.now.envelopes[:coded], nil}
	if c.number > 0 {
		e.first = u.channels[0].now.envelopes[:coded]
	}
	if !e.readCounts() || !e.readLevels() || !e.readPositions() {
		return false
	}
	for i := coded; i < used; i++ { // The higher bands have the same changes as the last band with data.
		c.now.envelopes[i] = c.now.envelopes[coded-1]
	}
	return true
}

// envelopeReader reads the changes of the volume for a channel.
type envelopeReader struct {
	*bitio.Reader
	books *[11]*bitio.VLC
	bands []envelope
	first []envelope // The changes of the first channel, or nil if this is the first channel.
}

// readCounts reads the number of changes in each band. The result is false if a number is not possible.
func (e *envelopeReader) readCounts() bool {
	mode, size, least := e.Bits(2), 0, 0
	if mode == 3 && e.first == nil {
		size, least = int(e.Bits(2)), int(e.Bits(3))
	}
	for i := range e.bands {
		var count int
		switch {
		case mode == 0:
			count = int(e.Bits(3))
		case mode == 1 || mode == 2 && e.first == nil && i == 0:
			count = int(e.VLC(e.books[0]))
		case mode == 2 && e.first == nil:
			count = (e.bands[i-1].count + int(e.VLC(e.books[1]))) & 7
		case mode == 2:
			count = (e.first[i].count + int(e.VLC(e.books[1]))) & 7
		case e.first == nil:
			count = least + int(e.Bits(size))
		default:
			count = e.first[i].count
		}
		if count > len(e.bands[i].points) {
			return false
		}
		e.bands[i].count = count
	}
	return true
}

// levelOr7 returns the level of a change, or 7 if the change is not there.
//
// Parameters:
//   - i: the number of the change.
func (e *envelope) levelOr7(i int) int {
	if i >= e.count {
		return 7
	}
	return e.points[i].level
}

// readLevels reads the levels. The result is false if a level is not possible.
func (e *envelopeReader) readLevels() bool {
	const most = 15
	mode, size, least := e.Bits(2), 0, 0
	if mode == 3 && e.first == nil {
		size, least = int(e.Bits(2)), int(e.Bits(4))
	}
	for i := range e.bands {
		b := &e.bands[i]
		isSlope := mode == 1 && e.first == nil || mode == 2 && e.first == nil && i == 0
		if mode == 2 && e.first != nil && b.count > 0 {
			isSlope = e.Flag()
		}
		for k := range b.count {
			level := &b.points[k].level
			switch {
			case mode == 0:
				*level = int(e.Bits(4))
			case isSlope && k == 0:
				*level = int(e.VLC(e.books[2]))
			case isSlope: // The difference to the last change.
				*level = (b.points[k-1].level + int(e.VLC(e.books[3]))) & most
			case mode == 1:
				*level = (e.first[i].levelOr7(k) + int(e.VLC(e.books[5]))) & most
			case mode == 2 && e.first == nil:
				*level = (e.bands[i-1].levelOr7(k) + int(e.VLC(e.books[4]))) & most
			case e.first != nil:
				*level = e.first[i].levelOr7(k)
			default:
				if *level = least + int(e.Bits(size)); *level > most {
					return false
				}
			}
		}
	}
	return true
}

// readPositions reads the positions. The result is false if the order of the positions is not possible.
func (e *envelopeReader) readPositions() bool {
	const most = 31
	mode, size, least := e.Bits(2), 0, 0
	if mode == 3 && e.first == nil {
		size, least = int(e.Bits(2))+1, int(e.Bits(5))
	}
	for i := range e.bands {
		b := &e.bands[i]
		switch {
		case b.count == 0:
		case mode == 0 || mode == 2 && e.first == nil && i == 0:
			for k := range b.count {
				e.readExact(b, k)
			}
		case mode == 1 && e.first == nil:
			e.readSlope(b)
		case mode == 1:
			e.readRelative(b, &e.first[i], true)
		case mode == 2 && e.first == nil:
			e.readRelative(b, &e.bands[i-1], false)
		case mode == 2:
			if b.count > e.first[i].count || e.Flag() {
				e.readSlope(b)
				break
			}
			for k := range b.count {
				b.points[k].position = e.first[i].points[k].position
			}
		case e.first != nil:
			for k := range b.count {
				if k < e.first[i].count {
					b.points[k].position = e.first[i].points[k].position
				} else {
					e.readExact(b, k)
				}
			}
		default:
			for k := range b.count {
				b.points[k].position = least + k + int(e.Bits(size))
			}
		}
	}
	for i := range e.bands {
		last := -1
		for _, p := range e.bands[i].points[:e.bands[i].count] {
			if p.position <= last || p.position > most {
				return false
			}
			last = p.position
		}
	}
	return true
}

// readExact reads a position. The number of bits becomes smaller near the end of the frame.
//
// Parameters:
//   - b: the changes in a band.
//   - k: the number of the change.
func (e *envelopeReader) readExact(b *envelope, k int) {
	last := 0
	if k > 0 {
		last = b.points[k-1].position
	}
	switch {
	case last < 15:
		b.points[k].position = int(e.Bits(5))
	case last >= 30:
		b.points[k].position = 31
	default:
		b.points[k].position = last + int(e.Bits(bits.Len(uint(30-last)))) + 1
	}
}

// Indexes of the codes for the difference between two positions.
const (
	bookBand       = 6  // The difference to the band below. The level becomes smaller, or it does not change.
	bookFalling    = 7  // The difference to the change before. The level becomes smaller, or it does not change.
	bookBandRising = 8  // The same as bookBand for a level that becomes larger.
	bookRising     = 9  // The same as bookFalling for a level that becomes larger.
	bookChannel    = 10 // The difference to the first channel.
)

// readSlope reads the positions of a band. Each position has a difference to the last one.
//
// Parameters:
//   - b: the changes in the band. There is one or more.
func (e *envelopeReader) readSlope(b *envelope) {
	b.points[0].position = int(e.Bits(5))
	for k := 1; k < b.count; k++ {
		book := bookFalling
		if b.points[k].level > b.points[k-1].level {
			book = bookRising
		}
		b.points[k].position = b.points[k-1].position + int(e.VLC(e.books[book]))
	}
}

// readRelative reads the positions of a band. They have a difference to the positions of another band.
//
// Parameters:
//   - b: the changes in the band. There is one or more.
//   - other: the changes in the other band.
//   - isChannel: the other band is in the first channel. If it is false, the other band is below this one.
func (e *envelopeReader) readRelative(b, other *envelope, isChannel bool) {
	const mask = 31
	book := bookBand
	if isChannel {
		book = bookChannel
	}
	start := 0
	if other.count > 0 {
		start = other.points[0].position
	}
	b.points[0].position = (start + int(e.VLC(e.books[book]))) & mask
	for k := 1; k < b.count; k++ {
		isRising := b.points[k].level > b.points[k-1].level
		dst, last, same := &b.points[k].position, b.points[k-1].position, other.points[k].position
		switch {
		case k >= other.count && isRising:
			*dst = last + int(e.VLC(e.books[bookRising]))
		case k >= other.count:
			*dst = last + int(e.VLC(e.books[bookFalling]))
		case !isChannel && isRising:
			*dst = (same + int(e.VLC(e.books[bookBandRising]))) & mask
		case !isChannel || !isRising:
			*dst = (same + int(e.VLC(e.books[book]))) & mask
		case e.Flag():
			e.readExact(b, k)
		default:
			*dst = same
		}
	}
}

// Limits for the tones.
const (
	mostTones     = 48 // The maximum for all bands and channels.
	envelopeUnits = 32 // The number of steps in a frame at which a tone can start or stop.
	noStart       = -1
)

// tonePart describes the part of a frame in which there are tones.
type tonePart struct {
	hasStart, hasStop bool
	start, stop       int // The unit is 4 samples.
}

// toneGroup describes the tones of a frequency band.
type toneGroup struct {
	part  tonePart // The part from the data of this frame.
	full  tonePart // The part for the end of the last frame and for the start of this one.
	first int      // The index of the first tone in [toneData].
	count int
}

// oneTone describes a sine wave.
type oneTone struct {
	frequency int
	scale     int
	phase     int
}

// toneData contains the tones of a frame for one channel or two channels.
type toneData struct {
	isActive   bool
	isInverted [plusBands]bool // The tones of the second channel have the opposite sign.
	tones      [mostTones]oneTone
}

// readTones reads the tones of all channels.
//
// Parameters:
//   - r: the data.
func (u *plusUnit) readTones(r *bitio.Reader) error {
	for i := range u.channels {
		u.channels[i].now.tones = [plusBands]toneGroup{}
	}
	t := u.tones
	if t.isActive = r.Flag(); !t.isActive {
		return nil
	}
	t.tones = [mostTones]oneTone{}
	if !r.Flag() {
		return avutil.ErrUnsupported // Each band has only one amplitude.
	}
	var isShared, isSwapped [plusBands]bool
	bands := int(r.VLC(u.books.tones[0])) + 1
	if len(u.channels) == 2 {
		readFlags(r, isShared[:bands])
		readFlags(r, isSwapped[:bands])
		readFlags(r, t.isInverted[:bands])
	}
	reader := toneReader{Reader: r, books: &u.books.tones, data: t}
	first := &u.channels[0].now.tones
	for i := range u.channels {
		reader.groups, reader.other = reader.memory[:0], reader.otherMemory[:0]
		for band := range bands {
			if i == 0 || !isShared[band] {
				reader.groups = append(reader.groups, &u.channels[i].now.tones[band])
				reader.other = append(reader.other, &first[band])
			}
		}
		if !reader.read(i > 0) {
			return audiodec.ErrPacket
		}
	}
	if len(u.channels) == 2 {
		second := &u.channels[1].now.tones
		for i := range bands {
			if isShared[i] {
				second[i] = first[i]
			}
			if isSwapped[i] {
				first[i], second[i] = second[i], first[i]
			}
		}
	}
	return nil
}

// toneReader reads the tones of a channel.
type toneReader struct {
	*bitio.Reader
	books  *[7]*bitio.VLC
	data   *toneData
	used   int          // The number of tones for all channels up to now.
	groups []*toneGroup // The bands that have data.
	other  []*toneGroup // The same bands of the first channel.

	memory, otherMemory [plusBands]*toneGroup
}

// read reads all values of the tones. The result is false if there are too many tones.
//
// Parameters:
//   - isSecond: this is the second channel.
func (t *toneReader) read(isSecond bool) bool {
	isCopy := isSecond && t.Flag()
	for i, g := range t.groups {
		if isCopy {
			g.part = t.other[i].part
			continue
		}
		g.part = tonePart{start: noStart, stop: envelopeUnits}
		if g.part.hasStart = t.Flag(); g.part.hasStart {
			g.part.start = int(t.Bits(5))
		}
		if g.part.hasStop = t.Flag(); g.part.hasStop {
			g.part.stop = int(t.Bits(5))
		}
	}
	modeBits := 1
	if isSecond {
		modeBits = 2
	}
	if !t.readCounts(t.Bits(modeBits)) {
		return false
	}
	if isSecond && t.Flag() {
		t.readRelativeFrequencies()
	} else {
		t.readFrequencies()
	}
	t.readScales(isSecond, modeBits)
	for _, g := range t.groups {
		for i := range t.tones(g) {
			t.tones(g)[i].phase = int(t.Bits(5))
		}
	}
	return true
}

// tones returns the tones of a band.
//
// Parameters:
//   - g: the band.
func (t *toneReader) tones(g *toneGroup) []oneTone { return t.data.tones[g.first:][:g.count] }

// readCounts reads the number of tones in each band. The result is false if there are too many.
//
// Parameters:
//   - mode: the coding mode.
func (t *toneReader) readCounts(mode uint32) bool {
	for i, g := range t.groups {
		switch mode {
		case 0:
			g.count = int(t.Bits(4))
		case 1:
			g.count = int(t.VLC(t.books[1]))
		case 2:
			g.count = (t.other[i].count + signed(t.VLC(t.books[2]), 3)) & 15
		default:
			g.count = t.other[i].count
		}
	}
	for _, g := range t.groups {
		if t.used+g.count > mostTones {
			return false
		}
		g.first = t.used
		t.used += g.count
	}
	return true
}

// readFrequencies reads the frequencies. They have ascending or descending order, which decreases the number of bits.
func (t *toneReader) readFrequencies() {
	const size = 10
	for _, g := range t.groups {
		tones := t.tones(g)
		if len(tones) > 1 && t.Flag() {
			last := 1<<size - 1
			for i := len(tones) - 1; i >= 0; i-- {
				last = int(t.Bits(max(bits.Len(uint(last)), 1)))
				tones[i].frequency = last
			}
			continue
		}
		last := 0
		for i := range tones {
			count := size
			if last >= 1<<(size-1) {
				count = max(bits.Len(uint(1<<size-1-last)), 1)
			}
			last = int(t.Bits(count)) + 1<<size - 1<<count
			tones[i].frequency = last
		}
	}
}

// readRelativeFrequencies reads the differences to the frequencies of the first channel.
func (t *toneReader) readRelativeFrequencies() {
	for i, g := range t.groups {
		other := t.tones(t.other[i])
		for k := range t.tones(g) {
			start := 0
			if len(other) > 0 {
				start = other[min(k, len(other)-1)].frequency
			}
			t.tones(g)[k].frequency = (start + signed(t.VLC(t.books[6]), 8)) & 1023
		}
	}
}

// readScales reads the amplitudes.
//
// Parameters:
//   - isSecond: this is the second channel.
//   - modeBits: the number of bits for the coding mode.
func (t *toneReader) readScales(isSecond bool, modeBits int) {
	mode := t.Bits(modeBits)
	for i, g := range t.groups {
		tones := t.tones(g)
		for k := range tones {
			switch mode {
			case 0:
				tones[k].scale = int(t.Bits(6))
			case 1:
				tones[k].scale = int(t.VLC(t.books[3])) + 20
			case 2:
				tones[k].scale = (t.similarScale(t.other[i], &tones[k], k, 34) + signed(t.VLC(t.books[5]), 5)) & 63
			default:
				tones[k].scale = t.similarScale(t.other[i], &tones[k], k, 32)
			}
		}
	}
}

// similarScale returns the amplitude of the tone in the first channel that is most similar to a tone in the second channel.
//
// Parameters:
//   - other: the band of the first channel.
//   - tone: the tone in the second channel.
//   - number: the number of that tone.
//   - standard: the result if there is no similar tone.
func (t *toneReader) similarScale(other *toneGroup, tone *oneTone, number, standard int) int {
	tones, best, difference := t.tones(other), number, 8
	for i := range tones {
		if v := max(tone.frequency-tones[i].frequency, tones[i].frequency-tone.frequency); v < difference {
			best, difference = i, v
		}
	}
	if best < len(tones) {
		return tones[best].scale
	}
	return standard
}
