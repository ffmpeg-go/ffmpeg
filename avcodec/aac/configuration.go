// Output configuration of the AAC decoder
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

// Ported to Go from libavcodec/aac/aacdec.c in FFmpeg 9.1.

package aac

import (
	"fmt"
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// certainty tells where a configuration comes from. A larger value is more reliable.
type certainty int

const (
	unknown      certainty = iota
	trialProgram           // From a program configuration in a frame.
	trialFrame             // From the header of a frame.
	globalHeader           // From the extradata.
	locked                 // The decoder made samples with it.
)

// outputConfig is the configuration of the output of a decoder.
type outputConfig struct {
	streamConfig
	outputLayout avutil.ChannelLayout
	certainty    certainty
}

// clone returns a copy that has its own list of elements.
func (c *outputConfig) clone() outputConfig {
	copied := *c
	copied.placements = slices.Clone(c.placements)
	return copied
}

// save keeps the present configuration if the decoder used it. The new configuration has no certainty.
//
// The result is true if the function kept the configuration.
func (d *decoder[T]) save() bool {
	isSaved := d.present.certainty == locked || d.last.certainty == unknown
	if isSaved {
		d.last = d.present.clone()
	}
	d.present.certainty = unknown
	return isSaved
}

// goBack replaces the present configuration with the last one if the decoder did not use the present one.
func (d *decoder[T]) goBack() {
	if d.present.certainty != locked && d.last.certainty != unknown {
		d.present = d.last.clone()
		d.arrange(d.present.placements, d.present.certainty) // This gave no error before.
	}
}

// configure sets the elements of the stream and the layout of the output.
//
// Parameters:
//   - list: the elements. The function can change their order.
//   - c: the source of the configuration.
func (d *decoder[T]) configure(list []placement, c certainty) error {
	d.present.placements = slices.Clone(list)
	return d.arrange(list, c)
}

// arrange is the part of [decoder.configure] that makes the elements.
//
// Parameters: refer to configure.
func (d *decoder[T]) arrange(list []placement, c certainty) error {
	// The elements of each type have new numbers without gaps.
	var numbers, counts [couplingElement + 2][maxElements]int
	for _, p := range list {
		numbers[p.kind][p.id] = counts[p.kind][0]
		counts[p.kind][0]++
	}
	mask := uint64(0)
	if !d.isCoded {
		mask = findLayout(list)
	}
	hasStereo := d.present.config.PS == mpeg4audio.Present
	d.outputs = d.outputs[:0]
	for _, p := range list {
		number := numbers[p.kind][p.id]
		slot := &d.elements[p.kind][number]
		if *slot == nil {
			*slot = new(element[T])
		}
		d.byTag[p.kind][p.id] = *slot
		if p.kind == couplingElement {
			continue
		}
		d.outputs = append(d.outputs, &(*slot).channels[0])
		if p.kind == pairElement || p.kind == singleElement && hasStereo {
			d.outputs = append(d.outputs, &(*slot).channels[1])
		}
		if len(d.outputs) > maxChannels {
			return fmt.Errorf("there are more than %d channels: %w", maxChannels, avutil.ErrInvalidData)
		}
	}
	if hasStereo && len(d.outputs) == 2 {
		if mask == frontCenter {
			mask = avutil.Stereo.Mask
		} else {
			mask = 0
		}
	}
	d.present.outputLayout = avutil.ChannelLayout{Channels: len(d.outputs), Mask: mask}
	d.present.certainty = c
	d.parameters.Layout = d.present.outputLayout
	return nil
}

// readExtradata reads the configuration of the stream.
//
// Parameters:
//   - data: the configuration.
func (d *decoder[T]) readExtradata(data []byte) error {
	r := bitio.NewReader(data)
	c, err := readStreamConfig(&r, 0, true, d.isStrict)
	if c.config.Object != mpeg4audio.None {
		d.present.config = c.config
	}
	d.present.usac = nil
	if err != nil {
		return err
	}
	if err := d.configure(c.placements, globalHeader); err != nil || c.usac == nil {
		return err
	}
	d.present.usac, d.parameters.SampleRate = c.usac, c.config.ExtensionRate
	d.resetUSAC()
	return nil
}

// rateLimits contains the lowest sample rate for each table of bands.
var rateLimits = [...]int{92017, 75132, 55426, 46009, 37566, 27713, 23004, 18783, 13856, 11502, 9391}

// nearestRate returns the number of the table of bands for a sample rate.
//
// Parameters:
//   - rate: the sample rate.
func nearestRate(rate int) int {
	if index := slices.IndexFunc(rateLimits[:], func(limit int) bool { return rate >= limit }); index >= 0 {
		return index
	}
	return len(rateLimits)
}

// guessConfig makes a configuration from the information in the file format.
func (d *decoder[T]) guessConfig() {
	p := &d.parameters
	c := &d.present.config
	c.RateIndex, c.Channels, c.SBR, c.PS = nearestRate(p.SampleRate), p.Layout.Channels, mpeg4audio.Unknown, mpeg4audio.Unknown
	c.ChannelConfig = mpeg4audio.ChannelConfig(p.Layout.Channels)
	if list, err := defaultPlacement(c.ChannelConfig, d.isStrict); err == nil {
		d.configure(list, globalHeader) // The channel configurations have few channels, so there is no error.
	}
}

// find returns an element of the present frame, or nil if the configuration does not have it.
//
// Parameters:
//   - kind, id: the type and the number of the element.
//
// If the configuration has a number, the element depends on the number of elements before it, because many streams have
// incorrect numbers.
func (d *decoder[T]) find(kind elementType, id int) *element[T] {
	configuration := &d.present.config.ChannelConfig
	if *configuration == 0 {
		return d.byTag[kind][id]
	}
	if d.found == 0 && !d.correctStereo(kind) {
		return nil
	}

	source, number := kind, -1 // The element for this position.
	isLast := d.found == len(defaultPlacements[*configuration])-1 && (kind == lowElement || kind == singleElement)
	switch *configuration {
	case 14:
		if d.found > 2 && (kind == pairElement && id < 3 || kind == lowElement && id < 1) {
			number = id
			break
		}
		fallthrough
	case 13:
		if d.found > 3 && (kind == pairElement && id < 8 || kind == singleElement && id < 6 || kind == lowElement && id < 2) {
			number = id
			break
		}
		fallthrough
	case 12, 7:
		if d.found == 3 && kind == pairElement {
			number = 2
			break
		}
		fallthrough
	case 11:
		if d.found == 3 && kind == singleElement {
			number = 1
			break
		}
		fallthrough
	case 6:
		if isLast { // Some streams have a usual channel in the place of the low-frequency channel.
			source, number = lowElement, 0
			break
		}
		fallthrough
	case 5:
		if d.found == 2 && kind == pairElement {
			number = 1
			break
		}
		fallthrough
	case 4:
		if isLast || d.found == 2 && *configuration == 4 && kind == singleElement {
			source, number = singleElement, 1 // The opposite of the error above can also occur.
			break
		}
		fallthrough
	case 3, 2:
		if kind == pairElement && (d.found == 0) == (*configuration == 2) && d.found < 2 {
			number = 0
			break
		}
		if d.found == 1 && *configuration == 2 && kind == singleElement {
			number = 1
			break
		}
		fallthrough
	case 1:
		if d.found == 0 && kind == singleElement {
			number = 0
		}
	}
	if number < 0 {
		return nil
	}
	d.found++
	d.byTag[kind][id] = d.elements[source][number]
	return d.byTag[kind][id]
}

// correctStereo changes the configuration if the first element shows that the number of channels is not correct.
//
// Parameters:
//   - kind: the type of the first element.
//
// The result is false after an error.
func (d *decoder[T]) correctStereo(kind elementType) bool {
	c := &d.present.config
	switch {
	case kind == pairElement && c.ChannelConfig == 1:
		d.save()
		list, _ := defaultPlacement(2, d.isStrict)
		if d.configure(list, trialFrame) != nil {
			return false
		}
		c.ChannelConfig, c.PS = 2, mpeg4audio.Absent
	case kind == singleElement && c.ChannelConfig == 2:
		d.save()
		if d.configure(twoSingles(), trialFrame) != nil {
			return false
		}
		if c.SBR != mpeg4audio.Absent {
			c.PS = mpeg4audio.Unknown
		}
	}
	return true
}
