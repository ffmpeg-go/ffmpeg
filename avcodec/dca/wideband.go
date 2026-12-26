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

// parseWideCore reads the extension X96 of a core frame.
func (c *core) parseWideCore() error {
	if err := c.parseWideVersion(); err != nil {
		return err
	}
	c.wide.channels = c.count
	c.resizeWide()
	if err := c.parseWideChannels(false, 0); err != nil {
		return err
	}
	if !seek(&c.bits, c.size*8) {
		return invalid("size of the X96 frame")
	}
	return nil
}

// parseWideVersion reads the version of the extension X96.
func (c *core) parseWideVersion() error {
	if c.wide.version = int(c.bits.Bits(4)); c.wide.version < 1 || c.wide.version > 8 {
		return invalid("version of the X96 frame")
	}
	return nil
}

// resizeWide makes the memory for the extension X96.
func (c *core) resizeWide() {
	c.wideSamples.resize(maxSubbands, c.Blocks)
	if !c.keepsHistory {
		c.wideSamples.clearHistory()
	}
}

// parseWideSubstream reads the extension X96 of an extension substream.
func (c *core) parseWideSubstream() error {
	r := &c.bits
	start := r.Position()
	if r.Bits(32) != syncWideBand {
		return invalid("X96 frame")
	}
	size := int(r.Bits(6)) + 1
	if err := c.parseWideVersion(); err != nil {
		return err
	}
	r.Skip(1) // The header of the channels has a checksum.
	groups := int(r.Bits(2)) + 1
	var sizes, counts [4]int
	for i := range groups {
		sizes[i] = int(r.Bits(12)) + 1
	}
	for i := range groups {
		counts[i] = int(r.Bits(3)) + 1
	}
	if !seek(r, start+size*8) {
		return invalid("header of the X96 frame")
	}
	c.resizeWide()

	c.wide.channels = 0
	first := 0
	for i := range groups {
		start = r.Position()
		end := first + counts[i]
		if end <= c.count {
			c.wide.channels = end
			if err := c.parseWideChannels(true, first); err != nil {
				return err
			}
		}
		first = end
		if !seek(r, start+sizes[i]*8) {
			return invalid("size of the X96 frame")
		}
	}
	return nil
}

// parseWideChannels reads a group of channels of the extension X96.
//
// Parameters:
//   - hasSize: true if the header contains its size.
//   - first: the first channel of the group.
func (c *core) parseWideChannels(hasSize bool, first int) error {
	if err := c.parseWideHeader(hasSize, first); err != nil {
		return err
	}
	position := historySize
	for i := range c.subframes {
		if err := c.parseWideSubframeHeader(first); err != nil {
			return err
		}
		if err := c.parseWideSamples(i, first, position); err != nil {
			return err
		}
		position += c.parts[i] * subbandBlock
	}
	for i := first; i < c.wide.channels; i++ {
		c.wideSamples.finish(i, c.wide.start, c.activeSubbands(i), c.Blocks)
	}
	return nil
}

// parseWideHeader reads the properties of a group of channels for the full frame.
//
// Parameters:
//   - hasSize, first: refer to parseWideChannels.
func (c *core) parseWideHeader(hasSize bool, first int) error {
	r, x := &c.bits, &c.wide
	start, size := r.Position(), 0
	if r.Left() < 0 {
		return invalid("size of the X96 frame")
	}
	if hasSize {
		size = int(r.Bits(7)) + 1
	}
	x.isHigh = r.Flag()
	x.start = coreSubbands
	if x.version < 8 {
		if x.start = int(r.Bits(5)); x.start > 27 {
			return invalid("first X96 subband")
		}
	}
	channels := c.channels[first:x.channels]
	for i := range channels {
		if channels[i].subbands = int(r.Bits(6)) + 1; channels[i].subbands < coreSubbands {
			return invalid("number of X96 subbands")
		}
	}
	for i := range channels {
		n := int(r.Bits(3))
		if n > 0 && first > 0 {
			n += first - 1
		}
		if n > x.channels {
			return invalid("number of the joint X96 channel")
		}
		channels[i].joint = n
	}
	for i := range channels {
		if channels[i].scaleBook = int(r.Bits(3)); channels[i].scaleBook >= 6 {
			return invalid("codebook for the X96 scale factors")
		}
	}
	for i := range channels {
		channels[i].allocationBook = int(r.Bits(3))
	}
	books := 6
	if x.isHigh {
		books = 10
	}
	for n, size := range selectorBits[:books] {
		for i := range channels {
			channels[i].books[n] = uint8(r.Bits(int(size)))
		}
	}
	if hasSize {
		if !seek(r, start+size*8) {
			return invalid("size of the X96 header")
		}
	} else if c.HasChecksum {
		r.Skip(16)
	}
	return nil
}

// parseWideSubframeHeader reads the properties of a group of channels for one subframe.
//
// Parameters:
//   - first: the first channel of the group.
func (c *core) parseWideSubframeHeader(first int) error {
	r, x := &c.bits, &c.wide
	if r.Left() < 0 {
		return invalid("size of the X96 frame")
	}
	channels := c.channels[first:x.channels]
	c.parsePredictors(channels, x.start)

	book, width, largest := books().samples[5], 3, int32(7)
	if x.isHigh {
		book, width, largest = books().samples[7], 4, 15
	}
	for i := range channels {
		ch := &channels[i]
		bits := int32(0)
		for band := x.start; band < ch.subbands; band++ {
			if ch.allocationBook < 7 {
				bits += r.VLC(book[ch.allocationBook])
			} else {
				bits = int32(r.Bits(width))
			}
			if bits < 0 || bits > largest {
				return invalid("X96 bit allocation")
			}
			ch.allocation[band] = uint8(bits)
		}
	}
	for i := range channels {
		ch := &channels[i]
		last := int32(0)
		for band := x.start; band < ch.subbands; band++ {
			scale, err := c.parseScale(&last, ch.scaleBook)
			if err != nil {
				return err
			}
			*ch.scale(band) = scale
		}
	}
	if err := c.parseJointBooks(channels); err != nil {
		return err
	}
	if err := c.parseJointScales(channels); err != nil {
		return err
	}
	if c.HasChecksum {
		r.Skip(16)
	}
	return nil
}

// random returns a pseudorandom number from -1<<30 to 1<<30 - 1.
func (c *core) random() int32 {
	c.wide.noise = 1103515245*c.wide.noise + 12345
	return int32(c.wide.noise&0x7FFFFFFF) - 0x40000000
}

// parseWideSamples reads the samples of a group of channels for one subframe.
//
// Parameters:
//   - index: the number of the subframe.
//   - first: the first channel of the group.
//   - position: the position of the samples in the subbands.
func (c *core) parseWideSamples(index, first, position int) error {
	r, x, parts := &c.bits, &c.wide, c.parts[index]
	count := parts * subbandBlock
	if position+count > historySize+c.Blocks {
		return invalid("number of samples")
	}
	if r.Left() < 0 {
		return invalid("size of the X96 frame")
	}
	for i := first; i < x.channels; i++ {
		ch := &c.channels[i]
		for band := x.start; band < ch.subbands; band++ {
			samples := c.wideSamples.band(i, band)[position:][:count]
			scale := *ch.scale(band)
			switch ch.allocation[band] {
			case 0: // The subband contains noise.
				if scale <= 1 {
					clear(samples)
					continue
				}
				for j := range samples {
					samples[j] = multiply(c.random(), scale, 31)
				}
			case 1:
				for ; len(samples) > 0; samples = samples[min(len(samples), 16):] {
					vector := &highBandVectors[r.Bits(10)]
					for j := range min(len(samples), 16) {
						samples[j] = limit((int32(vector[j])*scale + 1<<3) >> 4)
					}
				}
			}
		}
	}

	var codes [subbandBlock]int32
	for part := range parts {
		for i := first; i < x.channels; i++ {
			if r.Left() < 0 {
				return invalid("size of the X96 frame")
			}
			ch := &c.channels[i]
			for band := x.start; band < ch.subbands; band++ {
				quantizer := int(ch.allocation[band]) - 1
				if quantizer < 1 {
					continue
				}
				if _, err := c.parseSamples(&codes, quantizer, ch); err != nil {
					return err
				}
				d := newDequantizer(c.stepSize(quantizer), *ch.scale(band))
				samples := (*[subbandBlock]int32)(c.wideSamples.band(i, band)[position+part*subbandBlock:])
				for j, code := range codes {
					samples[j] = d.sample(code)
				}
			}
		}
		if err := c.parseSync(part == parts-1); err != nil {
			return err
		}
	}
	for i := first; i < x.channels; i++ {
		c.predict(&c.wideSamples, i, x.start, position, count)
	}
	for i := first; i < x.channels; i++ {
		c.joinSubbands(&c.wideSamples, i, position, count)
	}
	return nil
}
