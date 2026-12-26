// Arrangement of the elements in AAC
// Copyright (c) 2005-2006 Oded Shimon ( ods15 ods15 dyndns org )
// Copyright (c) 2006-2007 Maxim Gavrilov ( maxim.gavrilov gmail com )
// Copyright (c) 2008-2013 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aac/aacdec.c and libavcodec/aac/aacdec_tab.c in FFmpeg 9.1.

package aac

import (
	"cmp"
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// elementType is the type of a part of a frame.
type elementType uint8

const (
	singleElement   elementType = iota // One channel.
	pairElement                        // Two channels.
	couplingElement                    // A channel that the decoder adds to other channels.
	lowElement                         // A low-frequency channel.
	dataElement
	programElement // The configuration of the channels.
	fillElement
	endElement
)

// position is the place of the loudspeakers of an element.
type position uint8

const (
	front position = iota
	side
	back
	low
	coupled // The element has no loudspeaker.
)

// placement is the place of one element.
type placement struct {
	kind elementType
	id   int
	at   position
}

// maxElements is the largest number of elements of one type, and maxChannels is the largest number of channels.
const (
	maxElements = 64
	maxChannels = 64
)

// defaultPlacements contains the elements for each channel configuration.
var defaultPlacements = [15][]placement{
	1: {{singleElement, 0, front}},
	2: {{pairElement, 0, front}},
	3: {{singleElement, 0, front}, {pairElement, 0, front}},
	4: {{singleElement, 0, front}, {pairElement, 0, front}, {singleElement, 1, back}},
	5: {{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, back}},
	6: {{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, back}, {lowElement, 0, low}},
	7: {
		{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, front}, {pairElement, 2, back}, {lowElement, 0, low},
	},
	11: {
		{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, back}, {singleElement, 1, back}, {lowElement, 0, low},
	},
	12: {
		{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, back}, {pairElement, 2, back}, {lowElement, 0, low},
	},
	13: { // The layout 22.2.
		{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, front}, {pairElement, 2, back}, {pairElement, 3, back},
		{singleElement, 1, back}, {lowElement, 0, low}, {lowElement, 1, low},
		{singleElement, 2, front}, {pairElement, 4, front}, {pairElement, 5, side}, {singleElement, 3, side}, {pairElement, 6, back},
		{singleElement, 4, back}, {singleElement, 5, front}, {pairElement, 7, front},
	},
	14: {
		{singleElement, 0, front}, {pairElement, 0, front}, {pairElement, 1, back}, {lowElement, 0, low}, {pairElement, 2, front},
	},
}

// defaultPlacement returns the elements for a channel configuration.
//
// Parameters:
//   - configuration: the number of the configuration.
//   - isStrict: true to obey the standard for the configuration 7. If it is false, the second pair is at the sides, because
//     almost all streams with this configuration are incorrect.
func defaultPlacement(configuration int, isStrict bool) ([]placement, error) {
	if configuration < 0 || configuration >= len(defaultPlacements) || defaultPlacements[configuration] == nil {
		return nil, fmt.Errorf("invalid channel configuration %d: %w", configuration, avutil.ErrInvalidData)
	}
	list := slices.Clone(defaultPlacements[configuration])
	if configuration == 7 && !isStrict {
		list[2].at = back
	}
	return list, nil
}

// twoSingles contains the elements of a stereo stream whose channels are not a pair.
func twoSingles() []placement {
	return []placement{{singleElement, 0, front}, {singleElement, 1, front}}
}

// countChannels returns the number of channels in a list of elements.
func countChannels(list []placement) int {
	count := 0
	for _, p := range list {
		if p.at != coupled {
			count++
			if p.kind == pairElement {
				count++
			}
		}
	}
	return count
}

// These are the bits of loudspeakers in a [avutil.ChannelLayout] that the code uses by name.
const (
	none         = 0       // There is no loudspeaker. An element at this place makes the layout unknown.
	unused       = 1 << 63 // The elements of the group start with the next loudspeaker.
	frontCenter  = 1 << 2
	layout22Dot2 = 0x3FFFF | 0x3F<<35
)

// order22Dot2 contains the changes of the order of the elements for the layout 22.2. Each entry is two elements to exchange.
var order22Dot2 = [...][2]int{{2, 0}, {2, 1}, {6, 2}, {4, 3}, {6, 4}, {7, 6}, {9, 8}, {11, 10}, {12, 11}}

// speakers contains the bits of the loudspeakers for each layer and [position]. The layers are the middle, the top and the
// bottom. The first entry is for one channel, the next four are for two pairs, and the last one is for one more channel.
var speakers = [3][4][6]uint64{
	{
		front: {1 << 2, 1 << 6, 1 << 7, 1 << 0, 1 << 1, none},
		side:  {unused, 1 << 9, 1 << 10, none, none, none},
		back:  {unused, 1 << 9, 1 << 10, 1 << 4, 1 << 5, 1 << 8},
		low:   {1 << 3, 1 << 35, none, none, none, none},
	},
	{
		front: {1 << 13, none, none, 1 << 12, 1 << 14, none},
		side:  {unused, 1 << 36, 1 << 37, none, none, 1 << 11},
		back:  {unused, none, none, 1 << 15, 1 << 17, 1 << 16},
	},
	{
		front: {1 << 38, none, none, 1 << 39, 1 << 40, none},
	},
}

// placed is an element and its loudspeakers.
type placed struct {
	placement
	mask uint64
}

// arranger finds the loudspeakers for the elements in the order of the stream.
type arranger struct {
	list   []placement
	next   int // The number of elements that have loudspeakers.
	placed []placed
	mask   uint64
}

// place gives loudspeakers to the next elements.
//
// Parameters:
//   - masks: the loudspeakers of each element.
func (a *arranger) place(masks ...uint64) {
	for _, mask := range masks {
		a.placed = append(a.placed, placed{a.list[a.next], mask})
		a.mask |= mask
		a.next++
	}
}

// count returns the number of channels in the next elements at a position. It is negative if single channels and pairs are
// mixed in a way that has no known layout.
//
// Parameters:
//   - at: the position.
func (a *arranger) count(at position) int {
	count, hasPair, isOdd := 0, false, false
	for _, p := range a.list[a.next:] {
		if p.at != at {
			break
		}
		if p.kind != pairElement {
			count++
			isOdd = isOdd != (at != low)
			continue
		}
		if isOdd {
			if at != front || hasPair {
				return -1
			}
			isOdd = false
		}
		count += 2
		hasPair = true
	}
	if isOdd && at == front && hasPair {
		return -1
	}
	return count
}

// arrange finds the loudspeakers for the elements of one position.
//
// Parameters:
//   - masks: the loudspeakers for this position. Refer to speakers.
//   - at: the position.
//
// The result is false if there is no loudspeaker for an element.
func (a *arranger) arrange(masks *[6]uint64, at position) bool {
	count := a.count(at)
	if count < 0 || count > 5 {
		return true
	}
	if at == low {
		for i := range count {
			if masks[i] == none {
				return false
			}
			a.place(masks[i])
		}
		return true
	}
	if count&1 != 0 && masks[0] != unused {
		if masks[0] == none {
			return false
		}
		a.place(masks[0])
		count--
	}
	pair := 1
	if at != side && count <= 3 {
		pair = 3
	}
	for ; count >= 2; count -= 2 {
		left, right := masks[pair], masks[pair+1]
		if left == none || right == none {
			return false
		}
		if a.list[a.next].kind == pairElement {
			a.place(left | right)
		} else {
			a.place(left, right)
		}
		pair += 2
	}
	if count == 1 {
		if masks[5] == none {
			return false
		}
		a.place(masks[5])
	}
	return true
}

// findLayout finds the loudspeakers and sorts the elements in the order of the channels.
//
// Parameters:
//   - list: the elements. If the function finds a layout, it changes their order.
//
// The result is the mask of a [avutil.ChannelLayout], or zero.
func findLayout(list []placement) uint64 {
	a := arranger{list: slices.Clone(list)}
	for layer := 0; layer < len(speakers) && a.next < len(list); layer++ {
		for _, at := range [...]position{front, side, back, low} {
			if !a.arrange(&speakers[layer][at], at) {
				return 0
			}
		}
	}
	if a.mask == layout22Dot2 {
		for _, pair := range order22Dot2 {
			a.placed[pair[0]], a.placed[pair[1]] = a.placed[pair[1]], a.placed[pair[0]]
		}
	} else {
		slices.SortStableFunc(a.placed, func(x, y placed) int { return cmp.Compare(x.mask, y.mask) })
	}
	for i, p := range a.placed {
		list[i] = p.placement
	}
	return a.mask
}

// readProgram reads a program configuration, which describes the elements of a stream.
//
// Parameters:
//   - r: the stream. The function starts after the number of the element.
//   - alignment: the position in bits of a byte boundary.
func readProgram(r *bitio.Reader, alignment int) ([]placement, error) {
	r.Skip(6) // The profile and the sample rate, which the configuration of the stream also has.
	counts := [5]int{front: int(r.Bits(4)), side: int(r.Bits(4)), back: int(r.Bits(4)), low: int(r.Bits(2))}
	dataCount := int(r.Bits(3))
	counts[coupled] = int(r.Bits(4))
	for _, size := range [...]int{4, 4, 3} { // The information for a mix to mono, to stereo and with a matrix.
		if r.Flag() {
			r.Skip(size)
		}
	}
	large := counts[front] + counts[side] + counts[back]
	if r.Left() < 5*(large+counts[coupled])+4*(counts[low]+dataCount+counts[coupled]) {
		return nil, errPastEnd
	}
	var list []placement
	for at, count := range counts {
		if position(at) == coupled {
			r.Skip(4 * dataCount)
		}
		for range count {
			p := placement{kind: lowElement, at: position(at)}
			switch p.at {
			case coupled:
				r.Skip(1)
				p.kind = couplingElement
			case front, side, back:
				p.kind = elementType(r.Bit())
			}
			p.id = int(r.Bits(4))
			list = append(list, p)
		}
	}
	r.Skip((alignment - r.Position()) & 7)

	comment := int(r.Bits(8)) * 8
	if r.Left() < comment {
		return nil, errPastEnd
	}
	end := r.Position() + comment
	if comment >= 16+2*large && r.Peek(8) == 0xAC {
		r.Skip(8)
		list = readLayers(r, list, large)
	}
	r.SetPosition(end)
	return list, nil
}

// readLayers reads the height of each element and sorts the elements by it.
//
// Parameters:
//   - r: the stream.
//   - list: the elements.
//   - count: the number of elements at the start of the list that can have a height.
func readLayers(r *bitio.Reader, list []placement, count int) []placement {
	var layers [3][]placement // The middle, the top and the bottom.
	isCorrect := true
	for _, p := range list[:count] {
		if layer := r.Bits(2); layer < 3 {
			layers[layer] = append(layers[layer], p)
		} else {
			isCorrect = false
		}
	}
	if !isCorrect {
		return list
	}
	return slices.Concat(layers[0], list[count:], layers[1], layers[2])
}

// streamConfig is the configuration of a stream and the arrangement of its elements.
type streamConfig struct {
	config     mpeg4audio.Config
	placements []placement
	usac       *usacConfig // It is nil for the other formats.
}

// readStreamConfig reads the configuration of a stream.
//
// Parameters:
//   - r: the configuration.
//   - alignment: the position in bits of a byte boundary.
//   - isExtended: true to look for an extension after the configuration.
//   - isStrict: refer to defaultPlacement.
func readStreamConfig(r *bitio.Reader, alignment int, isExtended, isStrict bool) (s streamConfig, err error) {
	copied := *r
	if s.config, err = mpeg4audio.Read(&copied, isExtended); err != nil {
		return streamConfig{}, err
	}
	c := &s.config
	if c.RateIndex >= rateCount || c.Object == mpeg4audio.ERAACLD && (c.RateIndex < 3 || c.RateIndex > 7) {
		return streamConfig{}, fmt.Errorf("invalid number %d for the sample rate: %w", c.RateIndex, avutil.ErrInvalidData)
	}
	r.Skip(c.Size)
	switch c.Object {
	case mpeg4audio.AACMain, mpeg4audio.AACLC, mpeg4audio.AACSSR, mpeg4audio.AACLTP, mpeg4audio.ERAACLC, mpeg4audio.ERAACLD:
		err = s.readGeneral(r, alignment, isStrict)
		return s, err
	case mpeg4audio.ERAACELD:
		err = s.readEnhanced(r, isStrict)
		return s, err
	case mpeg4audio.USAC:
		err = s.readUSAC(r, isStrict)
		return s, err
	}
	return s, fmt.Errorf("the MPEG-4 audio object type %d is not supported: %w", c.Object, avutil.ErrUnsupported)
}

// readGeneral reads the part of the configuration for most formats.
//
// Parameters: refer to readStreamConfig.
func (s *streamConfig) readGeneral(r *bitio.Reader, alignment int, isStrict bool) (err error) {
	c := &s.config
	c.ShortFrames = r.Flag()
	if r.Flag() {
		r.Skip(14) // The delay of the core decoder in a scalable stream.
	}
	isExtended := r.Flag()
	if c.ChannelConfig == 0 {
		r.Skip(4)
		s.placements, err = readProgram(r, alignment)
	} else {
		s.placements, err = defaultPlacement(c.ChannelConfig, isStrict)
	}
	if err != nil {
		return err
	}
	if countChannels(s.placements) > 1 {
		c.PS = mpeg4audio.Absent
	} else if c.SBR == mpeg4audio.Present && c.PS == mpeg4audio.Unknown {
		c.PS = mpeg4audio.Present
	}

	isResilient := c.Object == mpeg4audio.ERAACLC || c.Object == mpeg4audio.ERAACLD
	if isExtended {
		if isResilient && r.Bits(3) != 0 {
			return errResilience
		}
		r.Skip(1)
	}
	if isResilient && r.Bits(2) != 0 {
		return errResilience
	}
	return nil
}

// errResilience shows that a stream uses tools for error resilience that FFmpeg does not have.
var errResilience = fmt.Errorf("the tools for error resilience are not supported: %w", avutil.ErrUnsupported)

// readEnhanced reads the part of the configuration for AAC-ELD.
//
// Parameters: refer to readStreamConfig.
func (s *streamConfig) readEnhanced(r *bitio.Reader, isStrict bool) (err error) {
	c := &s.config
	c.PS, c.SBR = mpeg4audio.Absent, mpeg4audio.Absent
	c.ShortFrames = r.Flag()
	if r.Bits(3) != 0 {
		return errResilience
	}
	if r.Flag() {
		return fmt.Errorf("the low delay SBR is not supported: %w", avutil.ErrUnsupported)
	}
	for r.Bits(4) != 0 { // These are the extensions.
		size := int(r.Bits(4))
		if size == 15 {
			size += int(r.Bits(8))
		}
		if size == 15+255 {
			size += int(r.Bits(16))
		}
		if r.Left() < size*8+4 {
			return errPastEnd
		}
		r.Skip(8 * size)
	}
	if s.placements, err = defaultPlacement(c.ChannelConfig, isStrict); err != nil {
		return err
	}
	if r.Bits(2) != 0 {
		return errResilience
	}
	return nil
}
