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

// Ported to Go from libavcodec/dca_core.c in FFmpeg 9.1.

package dca

// resolution contains the properties of the extension XBR, which adds bits to the samples of the core.
type resolution struct {
	subbands       [4 * 8]int // The number of subbands with more bits, for each channel.
	hasTransitions bool       // The scale factors have two values if there is a transient.
}

// parseResolution reads the extension XBR.
func (c *core) parseResolution() error {
	r := &c.bits
	start := r.Position()
	if r.Bits(32) != syncResolution {
		return invalid("XBR frame")
	}
	size := int(r.Bits(6)) + 1
	groups := int(r.Bits(2)) + 1
	var sizes, counts [4]int
	for i := range groups {
		sizes[i] = int(r.Bits(14)) + 1
	}
	var x resolution
	x.hasTransitions = r.Flag()
	channels := 0
	for i := range groups {
		counts[i] = int(r.Bits(3)) + 1
		width := int(r.Bits(2)) + 5
		for range counts[i] {
			if x.subbands[channels] = int(r.Bits(width)) + 1; x.subbands[channels] > coreSubbands {
				return invalid("number of XBR subbands")
			}
			channels++
		}
	}
	if !seek(r, start+size*8) {
		return invalid("header of the XBR frame")
	}

	first := 0
	for i := range groups {
		start = r.Position()
		if end := first + counts[i]; end <= c.count {
			position := historySize
			for j := range c.subframes {
				if err := c.parseResolutionSubframe(&x, j, first, end, position); err != nil {
					return err
				}
				position += c.parts[j] * subbandBlock
			}
		}
		first += counts[i]
		if !seek(r, start+sizes[i]*8) {
			return invalid("size of the XBR frame")
		}
	}
	return nil
}

// parseResolutionSubframe reads one subframe of the extension XBR and adds its samples.
//
// Parameters:
//   - x: the properties of the extension.
//   - index: the number of the subframe.
//   - first, end: the first channel of the group and the channel after the last one.
//   - position: the position of the samples in the subbands.
func (c *core) parseResolutionSubframe(x *resolution, index, first, end, position int) error {
	r, parts := &c.bits, c.parts[index]
	if position+parts*subbandBlock > historySize+c.Blocks {
		return invalid("number of samples")
	}
	if r.Left() < 0 {
		return invalid("size of the XBR frame")
	}
	var sizes [maxChannels]int
	var allocation [maxChannels][coreSubbands]uint8
	var scales [maxChannels][coreSubbands][2]int32
	for i := first; i < end; i++ {
		sizes[i] = int(r.Bits(2)) + 2
	}
	for i := first; i < end; i++ {
		for band := range x.subbands[i] {
			if allocation[i][band] = uint8(r.Bits(sizes[i])); allocation[i][band] > largestAllocation {
				return invalid("XBR bit allocation")
			}
		}
	}
	for i := first; i < end; i++ {
		if sizes[i] = int(r.Bits(3)); sizes[i] == 0 {
			return invalid("size of the XBR scale factors")
		}
	}
	// transition returns the first part after a transient, or zero.
	transition := func(i, band int) int {
		if x.hasTransitions {
			return int(c.channels[i].transitions[index][band])
		}
		return 0
	}
	for i := first; i < end; i++ {
		table := scaleFactors6[:]
		if c.channels[i].scaleBook > 5 {
			table = scaleFactors7[:]
		}
		for band := range x.subbands[i] {
			if allocation[i][band] == 0 {
				continue
			}
			count := 1
			if transition(i, band) > 0 {
				count = 2
			}
			for j := range count {
				n := int(r.Bits(sizes[i]))
				if n >= len(table) {
					return invalid("XBR scale factor")
				}
				scales[i][band][j] = table[n]
			}
		}
	}

	var codes [subbandBlock]int32
	for part := range parts {
		start := position + part*subbandBlock
		for i := first; i < end; i++ {
			if r.Left() < 0 {
				return invalid("size of the XBR frame")
			}
			for band := range x.subbands[i] {
				quantizer := int(allocation[i][band])
				if quantizer == 0 {
					continue
				}
				if quantizer > 7 {
					c.parsePlain(&codes, quantizer)
				} else if err := c.parseBlockCodes(&codes, quantizer); err != nil {
					return err
				}
				scale := scales[i][band][0]
				if t := transition(i, band); t > 0 && part >= t {
					scale = scales[i][band][1]
				}
				d := newDequantizer(losslessSteps[quantizer], scale)
				samples := (*[subbandBlock]int32)(c.samples.band(i, band)[start:])
				for j, code := range codes {
					samples[j] += d.sample(code)
				}
			}
		}
		if err := c.parseSync(part == parts-1); err != nil {
			return err
		}
	}
	return nil
}
