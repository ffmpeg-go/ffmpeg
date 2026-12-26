// Copyright (C) 2016 foo86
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

// Ported to Go from libavcodec/dca_core.c and libavcodec/dca_core.h in FFmpeg 9.1.

package dca

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These numbers are the limits of the core.
const (
	maxChannels       = 7 // With the additional channels.
	maxSubbands       = 64
	maxSubframes      = 16
	maxExtraChannels  = 2 // In the extension XXCH.
	historySize       = 4 // The number of samples of a subband that a predictor uses.
	lowHistorySize    = 8 // The number of samples of the low-frequency channel that its filter uses.
	largestAllocation = 26
)

// modeSpeakers contains the speakers for each audio mode in the order of the channels.
var modeSpeakers = [modeCount][]speaker{
	modeMono:          {center},
	modeDualMono:      {left, right},
	modeStereo:        {left, right},
	modeSumDifference: {left, right},
	modeMatrix:        {left, right},
	mode3F:            {center, left, right},
	mode2F1R:          {left, right, surroundCenter},
	mode3F1R:          {center, left, right, surroundCenter},
	mode2F2R:          {left, right, surroundLeft, surroundRight},
	mode3F2R:          {center, left, right, surroundLeft, surroundRight},
}

// mask returns the speakers of a mode.
func (m audioMode) mask() (mask speakerMask) {
	for _, s := range modeSpeakers[m] {
		mask |= s.mask()
	}
	return mask
}

// components is the set of the extensions that a decoder uses. The values are those of the field "extension mask" in an
// extension substream.
type components uint16

// These are the values of components. The names with "core" are the extensions in a core frame.
const (
	coreChannels components = 1 << (iota + 1)
	coreWideBand
	coreChannel
	hasCore
	hasResolution
	hasChannels
	hasWideBand
	hasExpress
	hasLossless
	hasReserved1
	hasReserved2

	anyChannels  = coreChannels | hasChannels
	anyWideBand  = coreWideBand | hasWideBand
	anySubstream = hasCore | hasResolution | hasChannels | hasWideBand | hasExpress | hasLossless | hasReserved1 | hasReserved2
)

// channel contains the properties of the present frame or subframe for one channel.
type channel struct {
	subbands       int
	vectorStart    int // The first subband that uses highBandVectors.
	joint          int // The number of the channel with the samples of the other subbands, plus 1. Zero means no channel.
	transitionBook int
	scaleBook      int
	allocationBook int
	jointBook      int
	books          [10]uint8 // The codebook for each quantizer.
	adjustments    [10]int32

	isPredicted [maxSubbands]bool
	predictor   [maxSubbands]uint16
	allocation  [maxSubbands]uint8
	transitions [maxSubframes][coreSubbands]uint8
	scales      [coreSubbands][2]int32 // Before and after a transient. The extension X96 has one number for each subband.
	jointScales [maxSubbands]int32
}

// scale returns the scale factor of a subband in the extension X96.
//
// Parameters:
//   - band: the subband.
func (c *channel) scale(band int) *int32 { return &c.scales[band>>1][band&1] }

// extraMix contains the levels with which the encoder mixed the channels of the extension XXCH into the other channels.
type extraMix struct {
	inverse int32 // The inverse of the scale of the other channels, with 16 bits after the point.
	targets [maxExtraChannels]speakerMask
	levels  [maxExtraChannels][speakerCount]int32
}

// core decodes the core and its extensions to samples of the subbands.
type core struct {
	Header
	coreOnly   bool // The decoder must ignore all extensions.
	noChannels bool // The decoder must ignore the extensions with more channels.

	bits  bitio.Reader
	frame []byte
	size  int // The number of bytes of the frame, but not more than the size of the packet.

	subframes int
	parts     [maxSubframes]int // The number of parts with 8 samples in each subframe.
	count     int               // The number of channels without the low-frequency channel.
	mask      speakerMask
	channels  [maxChannels]channel

	hasMix    bool // There are levels to mix the channels.
	mix       mixType
	mixLevels [4 * 6]int32

	used components // The extensions without errors.

	// These are the positions of the extensions in the core frame in bits, or zero.
	channelPosition, channelsPosition, widePosition int

	extra struct {
		maskBits    int
		core, extra speakerMask // The speakers of the core and those of the extension.
		hasMix      bool
		mix         extraMix
	}
	wide struct {
		version  int
		channels int
		isHigh   bool // The quantizers have a high resolution.
		start    int  // The first subband.
		noise    uint32
	}

	samples     subbands
	wideSamples subbands
	lowSamples  []int32 // The samples of the low-frequency channel after lowHistorySize samples of the last frame.
}

// mixType is the arrangement of the channels after a mix.
type mixType uint8

// These are the values of mixType that the decoder can use.
const (
	mixLoRo  mixType = 1
	mixLtRt  mixType = 2
	mixTypes mixType = 7
)

// subbands contains the samples of all subbands of all channels.
type subbands struct {
	data   []int32
	stride int // The distance between two subbands.
	count  int // The number of subbands in each channel.
}

// resize makes memory for the samples of a frame.
//
// Parameters:
//   - count: the number of subbands in each channel.
//   - blocks: the number of samples in each subband.
func (s *subbands) resize(count, blocks int) {
	if stride := historySize + blocks; stride > s.stride {
		*s = subbands{make([]int32, maxChannels*count*stride), stride, count}
	}
}

// band returns the samples of a subband. The first ones are the last historySize samples of the last frame.
//
// Parameters:
//   - channel, band: the channel and the subband.
func (s *subbands) band(channel, band int) []int32 {
	start := (channel*s.count + band) * s.stride
	return s.data[start : start+s.stride]
}

// clearHistory removes the samples of the last frame.
func (s *subbands) clearHistory() {
	for start := 0; start < len(s.data); start += s.stride {
		clear(s.data[start : start+historySize])
	}
}

// finish keeps the last samples of the subbands for the next frame, and clears the subbands that the frame does not use.
//
// Parameters:
//   - channel: the channel.
//   - first, end: the first subband with data and the subband after the last one.
//   - blocks: the number of samples in each subband.
func (s *subbands) finish(channel, first, end, blocks int) {
	for band := range s.count {
		samples := s.band(channel, band)
		if band >= first && band < end {
			copy(samples[:historySize], samples[blocks:])
		} else {
			clear(samples[:historySize+blocks])
		}
	}
}

// flush removes the samples of the last frame.
func (c *core) flush() {
	c.samples.clearHistory()
	c.wideSamples.clearHistory()
	if len(c.lowSamples) > 0 {
		clear(c.lowSamples[:lowHistorySize])
	}
}

// parse reads a core frame without its extensions.
//
// Parameters:
//   - data: the packet.
func (c *core) parse(data []byte) (err error) {
	c.used, c.channelPosition, c.channelsPosition, c.widePosition = 0, 0, 0, 0
	c.frame, c.bits = data, bitio.NewReader(data)
	if c.Header, err = readHeader(&c.bits); err != nil {
		return err
	}
	c.samples.resize(coreSubbands, c.Blocks)
	if n := lowHistorySize + c.Blocks/2; n > len(c.lowSamples) {
		c.lowSamples = make([]int32, n)
	}
	if !c.keepsHistory {
		c.samples.clearHistory()
	}
	if err = c.parseChannels(partCore, 0); err != nil {
		return err
	}
	c.parseOptional()
	c.size = min(c.FrameSize, len(data)) // The size in the header can be too large for DTS in WAV files.
	return nil
}

// corePart is a group of channels.
type corePart uint8

// These are the values of corePart.
const (
	partCore corePart = iota
	partExtraChannel
	partExtraChannels
)

// parseChannels reads a group of channels.
//
// Parameters:
//   - part: the group.
//   - first: the first channel of the group.
func (c *core) parseChannels(part corePart, first int) error {
	if err := c.parseCodingHeader(part, first); err != nil {
		return err
	}
	position, low := historySize, lowHistorySize
	for i := range c.subframes {
		if err := c.parseSubframeHeader(i, part, first); err != nil {
			return err
		}
		if err := c.parseSubframeSamples(i, part, first, position, low); err != nil {
			return err
		}
		position += c.parts[i] * subbandBlock
		low += 2 * c.low64s(part) * c.parts[i]
	}
	for i := first; i < c.count; i++ {
		c.samples.finish(i, 0, c.activeSubbands(i), c.Blocks)
	}
	return nil
}

// low64s returns the number of samples of the low-frequency channel for 128 samples of the output.
//
// Parameters:
//   - part: the group of channels. Only the first one contains the low-frequency channel.
func (c *core) low64s(part corePart) int {
	if part == partCore {
		return c.low
	}
	return 0
}

// activeSubbands returns the number of subbands of a channel with samples, including those of a joint channel.
//
// Parameters:
//   - i: the channel.
func (c *core) activeSubbands(i int) int {
	ch := &c.channels[i]
	if ch.joint > 0 {
		return max(ch.subbands, c.channels[ch.joint-1].subbands)
	}
	return ch.subbands
}

// parseCodingHeader reads the properties of a group of channels for the full frame.
//
// Parameters:
//   - part, first: refer to parseChannels.
func (c *core) parseCodingHeader(part corePart, first int) error {
	r := &c.bits
	start, size := r.Position(), 0
	if r.Left() < 0 {
		return invalid("size of the DTS frame")
	}
	base := int(modeChannels[c.mode])
	switch part {
	case partCore:
		c.subframes, c.count = int(r.Bits(4))+1, int(r.Bits(3))+1
		if c.count != base {
			return invalid("number of channels")
		}
		c.setCoreMask()
	case partExtraChannel:
		c.count = base + 1
		c.mask |= surroundCenter.mask()
	case partExtraChannels:
		size = int(r.Bits(7)) + 1
		if err := c.parseExtraSpeakers(base); err != nil {
			return err
		}
	}

	channels := c.channels[first:c.count]
	for i := range channels {
		if channels[i].subbands = int(r.Bits(5)) + 2; channels[i].subbands > coreSubbands {
			return invalid("number of subbands")
		}
	}
	for i := range channels {
		channels[i].vectorStart = int(r.Bits(5)) + 1
	}
	if err := c.parseJointChannels(first, part == partExtraChannels); err != nil {
		return err
	}
	for i := range channels {
		channels[i].transitionBook = int(r.Bits(2))
	}
	for i := range channels {
		if channels[i].scaleBook = int(r.Bits(3)); channels[i].scaleBook == 7 {
			return invalid("codebook for the scale factors")
		}
	}
	for i := range channels {
		if channels[i].allocationBook = int(r.Bits(3)); channels[i].allocationBook == 7 {
			return invalid("codebook for the bit allocation")
		}
	}
	for n, size := range selectorBits {
		for i := range channels {
			channels[i].books[n] = uint8(r.Bits(int(size)))
		}
	}
	for n, count := range selectorBooks {
		for i := range channels {
			if channels[i].books[n] < count {
				channels[i].adjustments[n] = scaleAdjustments[r.Bits(2)]
			}
		}
	}

	if part == partExtraChannels {
		if !seek(r, start+size*8) {
			return invalid("size of the XXCH header")
		}
	} else if c.HasChecksum {
		r.Skip(16)
	}
	return nil
}

// setCoreMask sets the speakers to those of the core without extensions.
func (c *core) setCoreMask() {
	c.mask = c.mode.mask()
	if c.low != lowNone {
		c.mask |= lowFrequency.mask()
	}
}

// parseJointChannels reads which channels use the high subbands of a different channel.
//
// Parameters:
//   - first: the first channel of the group.
//   - isRelative: true if the numbers start at the first channel of the group.
func (c *core) parseJointChannels(first int, isRelative bool) error {
	for i := first; i < c.count; i++ {
		n := int(c.bits.Bits(3))
		if n > 0 && isRelative {
			n += first - 1
		}
		if n > c.count {
			return invalid("number of the joint channel")
		}
		c.channels[i].joint = n
	}
	return nil
}

// parseExtraSpeakers reads the speakers of the extension XXCH, and the levels of its channels in the other channels.
//
// Parameters:
//   - base: the number of channels in the core.
func (c *core) parseExtraSpeakers(base int) error {
	r, x := &c.bits, &c.extra
	count := int(r.Bits(3)) + 1
	if count > maxExtraChannels {
		return unsupported("more than two XXCH channels")
	}
	c.count = base + count
	x.extra = speakerMask(r.Bits(x.maskBits-int(surroundCenter))) << surroundCenter
	if x.extra.count() != count || x.extra&x.core != 0 {
		return invalid("mask of the XXCH speakers")
	}
	c.mask = x.core | x.extra
	if !r.Flag() {
		x.hasMix = false
		return nil
	}

	x.hasMix = r.Flag()
	index := int(r.Bits(6))*4 - (len(mixLevels) - len(inverseMixLevels)) - 3
	if index < 0 || index >= len(inverseMixLevels) {
		return invalid("scale of the XXCH mix")
	}
	x.mix.inverse = inverseMixLevels[index]
	for i := range count {
		mask := speakerMask(r.Bits(x.maskBits))
		if mask&^x.core != 0 {
			return invalid("mask of the XXCH mix")
		}
		x.mix.targets[i] = mask
	}
	for i := range count {
		for s := range x.mix.targets[i].speakers {
			code := r.Bits(7)
			level := int32(0)
			if n := int(code & 63); n > 0 {
				if n = n*4 - 3; n >= len(mixLevels) {
					return invalid("level of the XXCH mix")
				}
				level = signedLevel(n, code>>6 != 0)
			}
			x.mix.levels[i][s] = level
		}
	}
	return nil
}

// signedLevel returns a level for a mix.
//
// Parameters:
//   - index: the index in mixLevels.
//   - isPositive: false if the level is negative.
func signedLevel(index int, isPositive bool) int32 {
	if isPositive {
		return mixLevels[index]
	}
	return -mixLevels[index]
}

// parseScale reads a scale factor.
//
// Parameters:
//   - index: the last index. With a codebook, the stream contains the difference.
//   - book: the codebook or the number of bits.
func (c *core) parseScale(index *int32, book int) (int32, error) {
	table := scaleFactors6[:]
	if book > 5 {
		table = scaleFactors7[:]
	}
	if book < 5 {
		*index += c.bits.VLC(books().scaleFactors[book])
	} else {
		*index = int32(c.bits.Bits(book + 1))
	}
	if uint32(*index) >= uint32(len(table)) {
		return 0, invalid("scale factor")
	}
	return table[*index], nil
}

// parseJointBooks reads the codebooks for the scale factors of the joint channels.
//
// Parameters:
//   - channels: the channels of the group.
func (c *core) parseJointBooks(channels []channel) error {
	for i := range channels {
		if ch := &channels[i]; ch.joint > 0 {
			if ch.jointBook = int(c.bits.Bits(3)); ch.jointBook == 7 {
				return invalid("codebook for the joint scale factors")
			}
		}
	}
	return nil
}

// parseJointScales reads the scale factors of the joint channels.
//
// Parameters:
//   - channels: the channels of the group.
func (c *core) parseJointScales(channels []channel) error {
	for i := range channels {
		ch := &channels[i]
		if ch.joint == 0 {
			continue
		}
		for band := ch.subbands; band < c.channels[ch.joint-1].subbands; band++ {
			var index int32
			if ch.jointBook < 5 {
				index = c.bits.VLC(books().scaleFactors[ch.jointBook])
			} else {
				index = int32(c.bits.Bits(ch.jointBook + 1))
			}
			if index += 64; uint32(index) >= uint32(len(jointScaleFactors)) {
				return invalid("joint scale factor")
			}
			ch.jointScales[band] = jointScaleFactors[index]
		}
	}
	return nil
}

// parsePredictors reads the predictors of the subbands.
//
// Parameters:
//   - channels: the channels of the group.
//   - start: the first subband.
func (c *core) parsePredictors(channels []channel, start int) {
	for i := range channels {
		ch := &channels[i]
		for band := start; band < ch.subbands; band++ {
			ch.isPredicted[band] = c.bits.Flag()
		}
	}
	for i := range channels {
		ch := &channels[i]
		for band := start; band < ch.subbands; band++ {
			if ch.isPredicted[band] {
				ch.predictor[band] = uint16(c.bits.Bits(12))
			}
		}
	}
}

// parseSubframeHeader reads the properties of a group of channels for one subframe.
//
// Parameters:
//   - index: the number of the subframe.
//   - part, first: refer to parseChannels.
func (c *core) parseSubframeHeader(index int, part corePart, first int) error {
	r := &c.bits
	if r.Left() < 0 {
		return invalid("size of the DTS frame")
	}
	if part == partCore {
		c.parts[index] = int(r.Bits(2)) + 1
		r.Skip(3) // The number of samples in an incomplete part.
	}
	channels := c.channels[first:c.count]
	c.parsePredictors(channels, 0)

	for i := range channels {
		ch := &channels[i]
		for band := range ch.allocation[:ch.vectorStart] {
			bits := uint32(0)
			if ch.allocationBook < 5 {
				bits = uint32(r.VLC(books().allocation[ch.allocationBook]))
			} else {
				bits = r.Bits(ch.allocationBook - 1)
			}
			if bits > largestAllocation {
				return invalid("bit allocation")
			}
			ch.allocation[band] = uint8(bits)
		}
	}
	for i := range channels {
		ch := &channels[i]
		transitions := &ch.transitions[index]
		*transitions = [coreSubbands]uint8{}
		if c.parts[index] == 1 {
			continue // A transient is only possible between two parts.
		}
		for band := range ch.vectorStart {
			if ch.allocation[band] > 0 {
				transitions[band] = uint8(r.VLC(books().transitions[ch.transitionBook]))
			}
		}
	}
	for i := range channels {
		if err := c.parseScales(&channels[i], index); err != nil {
			return err
		}
	}
	if err := c.parseJointBooks(channels); err != nil {
		return err
	}
	if err := c.parseJointScales(channels); err != nil {
		return err
	}
	if c.hasRange && part == partCore {
		r.Skip(8)
	}
	if c.HasChecksum {
		r.Skip(16)
	}
	return nil
}

// parseScales reads the scale factors of a channel.
//
// Parameters:
//   - ch: the channel.
//   - index: the number of the subframe.
func (c *core) parseScales(ch *channel, index int) (err error) {
	last := int32(0)
	for band := range max(ch.vectorStart, ch.subbands) {
		scales := &ch.scales[band]
		if band < ch.vectorStart && ch.allocation[band] == 0 {
			scales[0] = 0
			continue
		}
		if scales[0], err = c.parseScale(&last, ch.scaleBook); err != nil {
			return err
		}
		if band < ch.vectorStart && ch.transitions[index][band] > 0 {
			if scales[1], err = c.parseScale(&last, ch.scaleBook); err != nil {
				return err
			}
		}
	}
	return nil
}

// parseOptional reads the data after the channels, and finds the extensions. An error in this data has no effect.
func (c *core) parseOptional() {
	if c.hasTime {
		c.bits.Skip(32)
	}
	c.hasMix = c.hasAuxiliary && c.parseAuxiliary() == nil && c.hasMix
	if !c.hasExtension || c.coreOnly {
		return
	}
	switch c.extension {
	case extensionChannel:
		if !c.noChannels {
			c.channelPosition = c.findExtension(syncExtraChannel, 49, func(word uint32, start int) bool {
				length, size := int(word>>22)+1, c.FrameSize-start
				return length >= 96 && (length == size || length-1 == size) && word>>15&0x7F == 8
			})
		}
	case extensionWideBand:
		c.widePosition = c.findExtension(syncWideBand, 44, func(word uint32, start int) bool {
			length := int(word>>20) + 1
			return length >= 96 && length == c.FrameSize-start
		})
	case extensionChannels:
		if !c.noChannels {
			c.channelsPosition = c.findExtension(syncExtraChannels, 0, func(word uint32, start int) bool {
				length := int(word>>26) + 1
				return length >= 11 && length <= len(c.frame)-start &&
					crc.CCITT16.Update(0xFFFF, c.frame[start+4:start+length]) == 0
			})
		}
	}
}

// findExtension finds an extension in the core frame. The usual data can contain the same word. Thus the search goes from the
// end to the start and examines the header of the extension.
//
// Parameters:
//   - sync: the synchronization word. Its position is a multiple of 4 bytes.
//   - skip: the number of bits to add to the position.
//   - isValid: a function that examines the word after the synchronization word. The number start is the position of the
//     synchronization word in bytes.
//
// The result is the position in bits, or zero if there is no extension.
func (c *core) findExtension(sync uint32, skip int, isValid func(word uint32, start int) bool) int {
	next := uint32(0)
	for i := min(c.FrameSize, len(c.frame))/4 - 1; i >= c.bits.Position()/32; i-- {
		word := binary.BigEndian.Uint32(c.frame[i*4:])
		if word == sync && isValid(next, i*4) {
			return i*32 + skip
		}
		next = word
	}
	return 0
}

// parseAuxiliary reads the levels to mix the channels.
func (c *core) parseAuxiliary() error {
	r := &c.bits
	if r.Left() < 0 {
		return invalid("size of the DTS frame")
	}
	r.Skip(6) // The number of bytes. It is not always correct.
	r.Skip(-r.Position() & 31)
	if r.Bits(32) != syncAuxiliary {
		return invalid("auxiliary data")
	}
	if r.Flag() {
		r.Skip(47) // The time stamp.
	}
	if c.hasMix = r.Flag(); c.hasMix {
		if c.mix = mixType(r.Bits(3)); c.mix >= mixTypes {
			return invalid("type of the mix")
		}
		count := int(modeChannels[c.mode])
		if c.low != lowNone {
			count++
		}
		for i := range int(mixChannels[c.mix]) * count {
			code := r.Bits(9)
			index := int(code & 0xFF)
			if index >= len(mixLevels) {
				return invalid("level of the mix")
			}
			c.mixLevels[i] = signedLevel(index, code>>8 != 0)
		}
	}
	r.Align()
	r.Skip(16) // The checksum.
	return nil
}

// parseExtensions reads the extensions of the core.
//
// Parameters:
//   - substream: the extension substream. It is empty if there is none.
//   - a: the contents of the substream, or nil.
//   - ignoreWide: true if the decoder does not need the extension X96, because there is lossless audio.
func (c *core) parseExtensions(substream []byte, a *asset, ignoreWide bool) {
	var available components
	if a != nil {
		available = a.components
	}
	if !c.noChannels {
		err, found := error(nil), components(0)
		switch {
		case available&hasChannels != 0:
			c.bits, found = bitio.NewReader(a.channels.of(substream)), hasChannels
			err = c.parseExtraChannels()
		case c.channelsPosition > 0:
			c.restart(c.channelsPosition)
			err, found = c.parseExtraChannels(), coreChannels
		case c.channelPosition > 0:
			c.restart(c.channelPosition)
			err, found = c.parseExtraChannel(), coreChannel
		}
		if err != nil {
			c.count = int(modeChannels[c.mode])
			c.setCoreMask()
		} else {
			c.used |= found
		}
	}
	if available&hasResolution != 0 {
		c.bits = bitio.NewReader(a.resolution.of(substream))
		if c.parseResolution() == nil {
			c.used |= hasResolution
		}
	}
	switch {
	case ignoreWide:
	case available&hasWideBand != 0:
		c.bits = bitio.NewReader(a.wideBand.of(substream))
		if c.parseWideSubstream() == nil {
			c.used |= hasWideBand
		}
	case c.widePosition > 0:
		c.restart(c.widePosition)
		if c.parseWideCore() == nil {
			c.used |= coreWideBand
		}
	}
}

// restart moves the reader to a position in the core frame.
//
// Parameters:
//   - position: the position in bits.
func (c *core) restart(position int) {
	c.bits = bitio.NewReader(c.frame)
	c.bits.SetPosition(position)
}

// parseExtraChannel reads the extension XCH.
func (c *core) parseExtraChannel() error {
	if c.mask.has(surroundCenter) {
		return invalid("XCH channel")
	}
	if err := c.parseChannels(partExtraChannel, c.count); err != nil {
		return err
	}
	if !seek(&c.bits, c.size*8) {
		return invalid("size of the XCH frame")
	}
	return nil
}

// parseExtraChannels reads the extension XXCH.
func (c *core) parseExtraChannels() error {
	r, x := &c.bits, &c.extra
	start := r.Position()
	if r.Bits(32) != syncExtraChannels {
		return invalid("XXCH frame")
	}
	size := int(r.Bits(6)) + 1
	r.Skip(1) // The header of the channels has a checksum.
	if x.maskBits = int(r.Bits(5)) + 1; x.maskBits <= int(surroundCenter) {
		return invalid("mask of the XXCH speakers")
	}
	if r.Bits(2) != 0 {
		return unsupported("more than one group of XXCH channels")
	}
	length := int(r.Bits(14)) + 1
	x.core = speakerMask(r.Bits(x.maskBits))

	// The extension can change the surround channels of the core to side channels.
	mask := c.mask
	for from, to := range map[speaker]speaker{surroundLeft: sideLeft, surroundRight: sideRight} {
		if mask.has(from) && x.core.has(to) {
			mask = mask&^from.mask() | to.mask()
		}
	}
	if mask != x.core || !seek(r, start+size*8) {
		return invalid("header of the XXCH frame")
	}
	if err := c.parseChannels(partExtraChannels, c.count); err != nil {
		return err
	}
	if !seek(r, start+(size+length)*8) {
		return invalid("size of the XXCH frame")
	}
	return nil
}

// speakerOf returns the speaker of a channel. The result is false if there is none.
//
// Parameters:
//   - i: the channel.
func (c *core) speakerOf(i int) (speaker, bool) {
	base := int(modeChannels[c.mode])
	if i < base {
		s := modeSpeakers[c.mode][i]
		if c.used&anyChannels != 0 {
			return c.extra.core.find(s)
		}
		return s, true
	}
	if c.used&coreChannel != 0 && i == base {
		return surroundCenter, true
	}
	if c.used&anyChannels != 0 {
		for s := range c.extra.extra.speakers {
			if i == base {
				return s, true
			}
			i--
		}
	}
	return 0, false
}

// find returns the speaker in the set for a channel of the core. If the set does not have a surround speaker, it can be the
// side speaker.
//
// Parameters:
//   - s: the speaker in the core.
func (m speakerMask) find(s speaker) (speaker, bool) {
	if m.has(s) {
		return s, true
	}
	switch s {
	case surroundLeft:
		s = sideLeft
	case surroundRight:
		s = sideRight
	default:
		return 0, false
	}
	return s, m.has(s)
}
