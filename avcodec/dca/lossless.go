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

// Ported to Go from libavcodec/dca_xll.c and libavcodec/dca_xll.h in FFmpeg 9.1.

package dca

import (
	"errors"
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These numbers are the limits of a lossless stream.
const (
	maxGroups          = 3
	groupChannels      = 8
	maxPredictor       = 16
	splitHistory       = 8 // The number of samples of the last frame that the filter for two frequency bands uses.
	largestLossless    = 240 << 10
	maxSegments        = 1024
	maxSegmentSamples  = 512
	maxLosslessSamples = 65536
)

// lossless decodes the lossless component of an extension substream (XLL). It has groups of channels. With the levels of a mix,
// each group can remove its channels from the channels of the groups before it.
type lossless struct {
	bits bitio.Reader

	frameSize      int
	segments       int // The number of segments in a frame.
	segmentBits    int // The base 2 logarithm of segmentSamples.
	segmentSamples int
	samples        int // The number of samples in a frame for each frequency band.
	sizeBits       int // The number of bits of the size of a segment.
	checksums      int // Tells which parts have a checksum.
	hasLowBits     bool
	maskBits       int
	lowBits        int // The number of low bits in all channels, or zero if each channel has its own number.

	groups     []group // The groups of the present frame.
	storage    [maxGroups]group
	active     int // The number of groups to decode.
	bands      int // The number of frequency bands.
	residuals  int // The number of groups that contain the difference to the core.
	sizes      []int
	downmix    speakerMask // The layout that the user wants, or zero.
	hasObjects bool        // The stream contains objects (DTS:X).
	hasIMAX    bool

	// The stream can contain the data of a frame earlier than the packet of the frame. Then this buffer contains the data.
	streamID int
	buffer   []byte
	delay    int // The number of frames to wait after an error.
}

// group is a group of channels.
type group struct {
	channels    int
	isComplete  uint32 // A bit is set for each channel that does not need the core.
	sourceBits  int
	storageBits int
	rate        int // The sample rate of each frequency band.

	isPrimary   bool
	hasMix      bool // The other channels contain a mix of this group.
	mix         mixType
	isDependent bool // The group is part of a hierarchy.
	before      int  // The number of channels in the hierarchy before this group.
	levels      [2 * groupChannels][groupChannels]int32
	scales      [2 * groupChannels]int32
	inverses    [2 * groupChannels]int32
	mask        speakerMask
	speakers    [groupChannels]speaker

	widthBits int // The number of bits for the width of a code.
	bands     []band
	storage   [2]band

	coding  segmentCoding
	history [groupChannels][splitHistory]int32 // The samples of the first frequency band from the last frame.
	joined  []int32
	output  [groupChannels][]int32
}

// segmentCoding tells how the samples of a segment are coded. A segment can use the values of the last segment.
type segmentCoding struct {
	isCommon bool // All channels use the first element.
	channels [groupChannels]struct {
		isRice      bool
		isolated    int // The width of the isolated samples, or zero.
		firstWidth  int // The width for the first samples of a frame, before the predictor has all its samples.
		width       int
		firstLength int
	}
}

// band contains the properties and the samples of a frequency band.
type band struct {
	hasPairs   bool // The channels contain the difference to a different channel.
	order      [groupChannels]int
	pairLevels [groupChannels / 2]int32

	predictorOrder [groupChannels]int
	longest        int // The highest predictor order.
	fixedOrder     [groupChannels]int
	reflections    [groupChannels][maxPredictor]int32

	hasMix   bool
	lowSize  int                // The number of bytes with low bits in each segment.
	lowWidth [groupChannels]int // The number of low bits.
	removed  [groupChannels]int // The number of bits that the author removed.

	data, lowData []int32
	high, low     [groupChannels][]int32
}

// errNoSync tells that the data does not start with a lossless frame.
var errNoSync = errors.New("no lossless DTS frame")

// residue tells if a channel contains the difference to the core.
//
// Parameters:
//   - i: the channel.
func (g *group) residue(i int) bool { return g.isComplete>>i&1 == 0 }

// hasResidue tells if at least one channel contains the difference to the core.
func (g *group) hasResidue() bool { return g.isComplete != 1<<g.channels-1 }

// isMixed tells if the channels of the groups before this one contain its mix.
func (g *group) isMixed() bool { return !g.isPrimary && g.hasMix && g.isDependent }

// nextMixed returns the next group whose mix is in the channels of a group, or nil.
//
// Parameters:
//   - i: the group.
func (l *lossless) nextMixed(i int) *group {
	if l.groups[i].isDependent {
		for j := i + 1; j < len(l.groups); j++ {
			if l.groups[j].isMixed() {
				return &l.groups[j]
			}
		}
	}
	return nil
}

// flush removes the data of the next frames.
func (l *lossless) flush() { l.buffer, l.delay = l.buffer[:0], 0 }

// parse reads the lossless component of a packet. The error is errNoSync if the decoder must wait for more packets.
//
// Parameters:
//   - data: the component.
//   - a: the description of the component.
func (l *lossless) parse(data []byte, a *asset) error {
	if l.streamID != a.streamID {
		l.flush()
		l.streamID = a.streamID
	}
	if len(l.buffer) == 0 {
		return l.parseDirect(data, a)
	}
	err := l.parseBuffered(data, a)
	if err != nil && l.delay <= 0 {
		l.flush()
	}
	return err
}

// parseDirect reads a frame from a packet.
//
// Parameters: refer to parse.
func (l *lossless) parseDirect(data []byte, a *asset) error {
	err := l.parseFrame(data, a)
	if errors.Is(err, errNoSync) && a.hasSync && a.syncOffset < len(data) {
		data = data[a.syncOffset:]
		if a.delay > 0 {
			if len(data) > largestLossless {
				return invalid("size of the lossless DTS frame")
			}
			l.buffer, l.delay = append(l.buffer[:0], data...), a.delay
			return errNoSync
		}
		err = l.parseFrame(data, a)
	}
	if err != nil {
		return err
	}
	if l.frameSize > len(data) || len(data)-l.frameSize > largestLossless {
		return invalid("size of the lossless DTS frame")
	}
	l.buffer, l.delay = append(l.buffer[:0], data[l.frameSize:]...), 0
	return nil
}

// parseBuffered adds a packet to the buffer and reads a frame from it.
//
// Parameters: refer to parse.
func (l *lossless) parseBuffered(data []byte, a *asset) error {
	if len(l.buffer)+len(data) > largestLossless {
		l.delay = 0
		return invalid("size of the lossless DTS frame")
	}
	l.buffer = append(l.buffer, data...)
	if l.delay > 0 {
		if l.delay--; l.delay > 0 {
			return errNoSync
		}
	}
	if err := l.parseFrame(l.buffer, a); err != nil {
		return err
	}
	if l.frameSize > len(l.buffer) {
		return invalid("size of the lossless DTS frame")
	}
	l.buffer = l.buffer[:copy(l.buffer, l.buffer[l.frameSize:])]
	return nil
}

// parseFrame reads one frame.
//
// Parameters:
//   - data: the frame, and the data after it.
//   - a: the description of the component.
func (l *lossless) parseFrame(data []byte, a *asset) error {
	l.bits = bitio.NewReader(data)
	r := &l.bits
	if err := l.parseHeader(); err != nil {
		return err
	}
	if err := l.parseGroups(a); err != nil {
		return err
	}
	if err := l.parseSizes(); err != nil {
		return err
	}
	if err := l.parseSegments(); err != nil {
		return err
	}
	if position := (r.Position() + 31) &^ 31; l.frameSize*8 > position {
		r.SetPosition(position)
		switch word := r.Peek(32); {
		case word == syncObjects:
			l.hasObjects = true
		case word>>1 == syncObjectsIMAX>>1:
			l.hasIMAX = true
		}
	}
	if !seek(r, l.frameSize*8) {
		return invalid("size of the lossless DTS frame")
	}
	return nil
}

// parseHeader reads the start of a frame.
func (l *lossless) parseHeader() error {
	r := &l.bits
	if r.Bits(32) != syncLossless {
		return errNoSync
	}
	if r.Bits(4) != 0 {
		return unsupported("a new version of the lossless format")
	}
	headerSize := int(r.Bits(8)) + 1
	size := r.Bits(int(r.Bits(5)) + 1)
	if size >= largestLossless {
		return invalid("size of the lossless DTS frame")
	}
	l.frameSize = int(size) + 1
	count := int(r.Bits(4)) + 1
	if count > maxGroups {
		return unsupported(fmt.Sprintf("%d groups of lossless channels", count))
	}
	l.groups = l.storage[:count]

	segmentsBits := int(r.Bits(4))
	l.segments, l.segmentBits = 1<<segmentsBits, int(r.Bits(4))
	l.segmentSamples = 1 << l.segmentBits
	l.samples = l.segments * l.segmentSamples
	if l.segments > maxSegments || l.segmentBits == 0 || l.segmentSamples > maxSegmentSamples || l.samples > maxLosslessSamples {
		return invalid("number of lossless samples")
	}
	l.sizeBits, l.checksums = int(r.Bits(5))+1, int(r.Bits(2))
	l.hasLowBits, l.maskBits, l.lowBits = r.Flag(), int(r.Bits(5))+1, 0
	if l.hasLowBits {
		l.lowBits = int(r.Bits(4))
	}
	if !seek(r, headerSize*8) {
		return invalid("header of the lossless DTS frame")
	}
	return nil
}

// parseGroups reads the properties of the groups.
//
// Parameters:
//   - a: the description of the component.
func (l *lossless) parseGroups(a *asset) error {
	l.bands, l.residuals = 0, 0
	channels := 0
	for i := range l.groups {
		g := &l.groups[i]
		g.before = channels
		if err := l.parseGroup(i, a); err != nil {
			return err
		}
		l.bands = max(l.bands, len(g.bands))
		if g.isDependent {
			channels += g.channels
		}
		if g.hasResidue() {
			l.residuals++
		}
	}
	for i := len(l.groups) - 1; i > 0; i-- {
		if g := &l.groups[i]; g.isMixed() {
			if next := l.nextMixed(i); next != nil {
				g.applyScales(next)
			}
		}
	}
	l.active = len(l.groups)
	switch l.downmix {
	case maskStereo:
		l.active = 1
	case mask50, mask51:
		if l.groups[0].channels >= 5 {
			l.active = 1
		}
		l.active = min(l.active, 2)
	}
	return nil
}

// applyScales changes the levels of a group for the scales of the next group. The next group is removed first.
//
// Parameters:
//   - next: the next group.
func (g *group) applyScales(next *group) {
	for i := range g.before {
		scale, inverse := next.scales[i], next.inverses[i]
		g.scales[i] = multiply(g.scales[i], scale, 15)
		g.inverses[i] = multiply(g.inverses[i], inverse, 16)
		for j := range g.channels {
			g.levels[i][j] = multiply(multiply(g.levels[i][j], inverse, 16), next.scales[g.before+j], 15)
		}
	}
}

// parseGroup reads the properties of a group.
//
// Parameters:
//   - index: the number of the group.
//   - a: the description of the component.
func (l *lossless) parseGroup(index int, a *asset) error {
	r, g, first := &l.bits, &l.groups[index], &l.groups[0]
	start := r.Position()
	size := int(r.Bits(10)) + 1
	if g.channels = int(r.Bits(4)) + 1; g.channels > groupChannels {
		return unsupported(fmt.Sprintf("%d lossless channels in a group", g.channels))
	}
	g.isComplete = r.Bits(g.channels)
	g.sourceBits, g.storageBits = int(r.Bits(5))+1, int(r.Bits(5))+1
	switch g.storageBits {
	case 16, 20, 24:
	default:
		return unsupported(fmt.Sprintf("lossless samples with %d bits", g.storageBits))
	}
	if g.sourceBits > g.storageBits {
		return invalid("resolution of the lossless samples")
	}
	if g.rate = substreamRates[r.Bits(4)]; g.rate > 192000 {
		return unsupported(fmt.Sprintf("a sample rate of %d Hz for lossless samples", g.rate))
	}
	if r.Bits(2) != 0 {
		return unsupported("a change of the sample rate")
	}
	if r.Bits(2) != 0 {
		return unsupported("a replacement for a group of channels")
	}
	if a.hasDirectSpeakers {
		if err := l.parseSpeakers(index); err != nil {
			return err
		}
	} else {
		if g.channels != 2 || len(l.groups) != 1 || r.Flag() {
			return unsupported("a list of speakers for the lossless channels")
		}
		g.isPrimary, g.hasMix, g.isDependent, g.mask = true, false, false, maskStereo
		g.mix = 0
	}
	n := 0
	for s := range g.mask.speakers {
		g.speakers[n] = s
		n++
	}

	g.bands = g.storage[:1]
	if g.rate > 96000 {
		if r.Flag() {
			return unsupported("more than two frequency bands")
		}
		g.bands = g.storage[:2]
		g.rate /= 2
	}
	if index > 0 && (len(g.bands) != len(first.bands) || g.rate != first.rate || g.sourceBits != first.sourceBits ||
		g.storageBits != first.storageBits) {
		return unsupported("groups of lossless channels with different formats")
	}
	g.widthBits = 4
	if g.storageBits > 16 || len(l.groups) > 1 || len(g.bands) > 1 {
		g.widthBits = 5
	}
	for i := range g.bands {
		if err := l.parseBand(g, i); err != nil {
			return err
		}
	}
	if !seek(r, start+size*8) {
		return invalid("header of a group of lossless channels")
	}
	return nil
}

// parseSpeakers reads the speakers of a group and the levels of its mix.
//
// Parameters:
//   - index: the number of the group.
func (l *lossless) parseSpeakers(index int) error {
	r, g := &l.bits, &l.groups[index]
	if g.isPrimary = r.Flag(); g.isPrimary != (index == 0) {
		return invalid("order of the groups of lossless channels")
	}
	hasLevels := r.Flag()
	g.hasMix = hasLevels && r.Flag()
	if hasLevels && g.isPrimary {
		if g.mix = mixType(r.Bits(3)); g.mix >= mixTypes {
			return invalid("type of the mix")
		}
	}
	if g.isDependent = r.Flag(); !g.isDependent && len(l.groups) != 1 {
		return unsupported("a lossless group outside of the hierarchy")
	}
	if hasLevels {
		if err := l.parseLevels(g); err != nil {
			return err
		}
	}
	if !r.Flag() {
		return unsupported("a lossless group without a mask")
	}
	if g.mask = speakerMask(r.Bits(l.maskBits)); g.mask.count() != g.channels {
		return invalid("mask of the lossless channels")
	}
	return nil
}

// parseLevels reads the levels of the mix of a group.
//
// Parameters:
//   - g: the group.
func (l *lossless) parseLevels(g *group) error {
	r, rows := &l.bits, g.before
	if g.isPrimary {
		rows = int(mixChannels[g.mix])
	}
	for i := range rows {
		inverse := int32(0)
		if !g.isPrimary {
			code := r.Bits(9)
			index := int(code & 0xFF)
			n := index - (len(mixLevels) - len(inverseMixLevels))
			if n < 0 || n >= len(inverseMixLevels) {
				return invalid("scale of the lossless mix")
			}
			inverse = inverseMixLevels[n]
			g.scales[i], g.inverses[i] = signedLevel(index, code>>8 != 0), inverse
			if code>>8 == 0 {
				g.inverses[i] = -inverse
			}
		}
		for j := range g.channels {
			code := r.Bits(9)
			index := int(code & 0xFF)
			if index >= len(mixLevels) {
				return invalid("level of the lossless mix")
			}
			level := mixLevels[index]
			if !g.isPrimary {
				level = multiply(inverse, level, 16)
			}
			if code>>8 == 0 {
				level = -level
			}
			g.levels[i][j] = level
		}
	}
	return nil
}

// linear reads a signed number with a constant number of bits.
//
// Parameters:
//   - r: the reader.
//   - n: the number of bits.
func linear(r *bitio.Reader, n int) int32 { return bitio.Unzigzag(r.Bits(n)) }

// parseBand reads the properties of a frequency band.
//
// Parameters:
//   - g: the group.
//   - index: the frequency band.
func (l *lossless) parseBand(g *group, index int) error {
	r, b := &l.bits, &g.bands[index]
	isFirst := index == 0
	channels := g.channels
	b.hasPairs = r.Flag()
	b.pairLevels = [groupChannels / 2]int32{}
	for i := range channels {
		b.order[i] = i
	}
	if b.hasPairs && channels > 1 {
		width := bits.Len(uint(channels - 1))
		for i := range channels {
			if b.order[i] = int(r.Bits(width)); b.order[i] >= channels {
				return invalid("order of the lossless channels")
			}
		}
		for i := range channels / 2 {
			if r.Flag() {
				b.pairLevels[i] = linear(r, 7)
			}
		}
	}

	b.longest = 0
	for i := range channels {
		b.predictorOrder[i] = int(r.Bits(4))
		b.longest = max(b.longest, b.predictorOrder[i])
	}
	if b.longest > l.segmentSamples {
		return invalid("order of the lossless predictor")
	}
	for i := range channels {
		b.fixedOrder[i] = 0
		if b.predictorOrder[i] == 0 {
			b.fixedOrder[i] = int(r.Bits(2))
		}
	}
	for i := range channels {
		for j := range b.predictorOrder[i] {
			switch code := linear(r, 8); {
			case code == -128:
				return invalid("coefficient of the lossless predictor")
			case code < 0:
				b.reflections[i][j] = -reflections[-code]
			default:
				b.reflections[i][j] = reflections[code]
			}
		}
	}

	b.hasMix = g.hasMix && (isFirst || r.Flag())
	b.lowSize, b.lowWidth, b.removed = 0, [groupChannels]int{}, [groupChannels]int{}
	if isFirst && l.hasLowBits || !isFirst && r.Flag() {
		size := r.Bits(l.sizeBits)
		if uint64(size) > uint64(l.frameSize) {
			return invalid("size of the low bits")
		}
		b.lowSize = int(size)
		if size > 0 && (l.checksums > 2 || isFirst && l.checksums > 1) {
			b.lowSize += 2
		}
		for i := range channels {
			if b.lowWidth[i] = int(r.Bits(4)); b.lowWidth[i] > 0 && size == 0 {
				return invalid("number of low bits")
			}
		}
	}
	if isFirst && l.hasLowBits || !isFirst && r.Flag() {
		for i := range channels {
			b.removed[i] = int(r.Bits(4))
		}
	}
	return nil
}

// parseSizes reads the sizes of the segments.
func (l *lossless) parseSizes() error {
	r := &l.bits
	if count := l.bands * l.segments * len(l.groups); count > 1024 {
		return invalid("number of lossless segments")
	}
	l.sizes = l.sizes[:0]
	for i := range l.bands {
		for range l.segments {
			for j := range l.groups {
				size := 0
				if i < len(l.groups[j].bands) {
					n := r.Bits(l.sizeBits)
					if uint64(n) >= uint64(l.frameSize) {
						return invalid("size of a lossless segment")
					}
					size = int(n) + 1
				}
				l.sizes = append(l.sizes, size)
			}
		}
	}
	r.Align()
	r.Skip(16) // The checksum.
	return nil
}

// resize makes the memory for the samples of a group.
//
// Parameters:
//   - samples: the number of samples in a frequency band.
func (g *group) resize(samples int) {
	stride := splitHistory + samples
	for i := range g.bands {
		b := &g.bands[i]
		b.data = grow(b.data, stride*g.channels)
		b.low = [groupChannels][]int32{}
		if b.lowSize > 0 {
			b.lowData = grow(b.lowData, samples*g.channels)
		}
		for j := range g.channels {
			b.high[j] = b.data[j*stride:][:stride]
			if b.lowSize > 0 {
				b.low[j] = b.lowData[j*samples:][:samples]
			}
		}
	}
}

// grow returns a slice with a minimum length. The contents are not important.
//
// Parameters:
//   - s: the slice.
//   - n: the length.
func grow[T any](s []T, n int) []T {
	if n > cap(s) {
		return make([]T, n)
	}
	return s[:n]
}

// parseSegments reads the samples of the active groups. A damaged segment gives silence.
func (l *lossless) parseSegments() error {
	for i := range l.active {
		l.groups[i].resize(l.samples)
	}
	r := &l.bits
	end, sizes := r.Position(), l.sizes
	for i := range l.bands {
		for segment := range l.segments {
			for j := range l.groups {
				g := &l.groups[j]
				size := sizes[0]
				sizes = sizes[1:]
				if i >= len(g.bands) {
					continue
				}
				if end += size * 8; end > r.Position()+r.Left() {
					return invalid("position of a lossless segment")
				}
				if j < l.active {
					if err := l.parseSegment(g, i, segment, end); err != nil {
						g.clear(i, segment*l.segmentSamples, l.segmentSamples)
						if segment == 0 && i > 0 {
							g.history = [groupChannels][splitHistory]int32{}
						}
					}
				}
				r.SetPosition(end)
			}
		}
	}
	return nil
}

// clear removes samples of a frequency band.
//
// Parameters:
//   - index: the frequency band.
//   - start, count: the position and the number of the samples.
func (g *group) clear(index, start, count int) {
	b := &g.bands[index]
	for i := range g.channels {
		clear(b.high[i][splitHistory+start:][:count])
		if b.lowSize > 0 {
			clear(b.low[i][start:][:count])
		}
	}
}

// parseSegment reads one segment of a frequency band.
//
// Parameters:
//   - g: the group.
//   - index, segment: the frequency band and the number of the segment.
//   - end: the position of the end in bits.
func (l *lossless) parseSegment(g *group, index, segment, end int) error {
	r, b := &l.bits, &g.bands[index]
	if segment == 0 || !r.Flag() {
		g.parseCoding(r, b, segment == 0)
	}
	for i := range g.channels {
		if err := l.parseChannel(g, b, i, segment); err != nil {
			return err
		}
	}
	if segment == 0 && index == 1 {
		width := int(r.Bits(5)) + 1
		for i := range g.channels {
			for j := 1; j < splitHistory; j++ {
				g.history[i][j] = r.Signed(width)
			}
		}
	}
	if b.lowSize > 0 {
		if !seek(r, end-b.lowSize*8) {
			return invalid("position of the low bits")
		}
		for i := range g.channels {
			if width := b.lowWidth[i]; width > 0 {
				samples := b.low[i][segment*l.segmentSamples:][:l.segmentSamples]
				for j := range samples {
					samples[j] = int32(r.Bits(width))
				}
			}
		}
	}
	if !seek(r, end) {
		return invalid("size of a lossless segment")
	}
	return nil
}

// parseCoding reads how the next segments are coded.
//
// Parameters:
//   - r: the reader.
//   - b: the frequency band.
//   - isFirst: true for the first segment of the frame.
func (g *group) parseCoding(r *bitio.Reader, b *band, isFirst bool) {
	s := &g.coding
	s.isCommon = r.Flag()
	channels := s.channels[:g.channels]
	if s.isCommon {
		channels = channels[:1]
	}
	for i := range channels {
		c := &channels[i]
		c.isRice, c.isolated = r.Flag(), 0
		if !s.isCommon && c.isRice && r.Flag() {
			c.isolated = int(r.Bits(g.widthBits)) + 1
		}
	}
	for i := range channels {
		c := &channels[i]
		width := func() int {
			n := int(r.Bits(g.widthBits))
			if !c.isRice && n > 0 {
				n++ // A code with one bit is not possible.
			}
			return n
		}
		c.firstWidth, c.firstLength = 0, 0
		if isFirst {
			c.firstWidth, c.firstLength = width(), b.longest
			if !s.isCommon {
				c.firstLength = b.predictorOrder[i]
			}
		}
		c.width = width()
	}
}

// parseChannel reads the samples of a channel in a segment.
//
// Parameters:
//   - g, b: the group and the frequency band.
//   - i, segment: the channel and the number of the segment.
func (l *lossless) parseChannel(g *group, b *band, i, segment int) error {
	r := &l.bits
	c := &g.coding.channels[0]
	if !g.coding.isCommon {
		c = &g.coding.channels[i]
	}
	if r.Left() < 0 {
		return invalid("size of a lossless segment")
	}
	samples := b.high[i][splitHistory+segment*l.segmentSamples:][:l.segmentSamples]
	first, rest := samples[:c.firstLength], samples[c.firstLength:]
	switch {
	case !c.isRice:
		parseLinear(r, first, c.firstWidth)
		parseLinear(r, rest, c.width)
		return nil
	case !parseRice(r, first, c.firstWidth):
	case c.isolated > 0:
		return l.parseIsolated(rest, c.width, c.isolated)
	case parseRice(r, rest, c.width):
		return nil
	}
	return invalid("Rice code")
}

// parseLinear reads signed numbers with a constant number of bits.
//
// Parameters:
//   - r: the reader.
//   - samples: the output.
//   - width: the number of bits. It can be zero.
func parseLinear(r *bitio.Reader, samples []int32, width int) {
	if width == 0 {
		clear(samples)
		return
	}
	for i := range samples {
		samples[i] = linear(r, width)
	}
}

// parseRice reads Rice codes. The result is false after an error.
//
// Parameters:
//   - r: the reader.
//   - samples: the output.
//   - width: the number of bits after the first part of a code.
func parseRice(r *bitio.Reader, samples []int32, width int) bool {
	const noLimit = 1 << 30
	return r.SignedGolombs(samples, width, noLimit, 0) && r.Left() >= 0
}

// parseIsolated reads Rice codes, but some isolated samples have a different code.
//
// Parameters:
//   - samples: the output.
//   - width: the number of bits after the first part of a Rice code.
//   - isolated: the number of bits of an isolated sample.
func (l *lossless) parseIsolated(samples []int32, width, isolated int) error {
	r := &l.bits
	var isIsolated [maxSegmentSamples]bool
	for range r.Bits(l.segmentBits) {
		i := int(r.Bits(l.segmentBits))
		if i >= len(samples) {
			return invalid("position of an isolated sample")
		}
		isIsolated[i] = true
	}
	for i := range samples {
		if isIsolated[i] {
			samples[i] = linear(r, isolated)
		} else if !parseRice(r, samples[i:i+1], width) {
			return invalid("Rice code")
		}
	}
	return nil
}
