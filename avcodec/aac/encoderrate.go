// Bitstream and rate control of the AAC encoder
// Copyright (C) 2008 Konstantin Shishkov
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

// Ported to Go from libavcodec/aacenc.c in FFmpeg 9.1.

package aac

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// smallestLambda is the lowest weight of the distortion.
const smallestLambda = 0x1p-23

// configuration returns the AudioSpecificConfig.
//
// Parameters:
//   - hasHeights: true if some channels are at the top.
func (e *encoder) configuration(hasHeights bool) []byte {
	w := bitio.NewWriter(nil)
	w.Bits(5, uint32(mpeg4audio.AACLC))
	w.Bits(4, uint32(e.rateIndex))
	w.Bits(4, uint32(e.plan.number))
	w.Bits(3, 0) // The frames have 1024 samples, there is no core coder, and there is no extension.
	if e.plan.number == 0 {
		e.writeProgram(&w, hasHeights)
	}
	// The stream does not contain a spectral band replication.
	w.Bits(11, 0x2B7)
	w.Bits(5, uint32(mpeg4audio.SBR))
	w.Bits(1, 0)
	return w.Bytes()
}

// writeProgram writes the description of the channels.
//
// Parameters:
//   - w: the output.
//   - hasHeights: true to write the heights of the channels.
func (e *encoder) writeProgram(w *bitio.Writer, hasHeights bool) {
	program := &e.plan.program
	w.Bits(4, 0)
	w.Bits(2, uint32(mpeg4audio.AACLC)-1)
	w.Bits(4, uint32(e.rateIndex))
	for _, elements := range program[:3] {
		w.Bits(4, uint32(len(elements)))
	}
	w.Bits(2, uint32(len(program[3])))
	w.Bits(3+4+3, 0) // There are no other elements and no parameters for a mix.
	heights, count := uint32(0), 0
	for i, elements := range program {
		for _, p := range elements {
			if i < 3 {
				w.Flag(p.isPair)
				heights, count = heights<<2|uint32(p.height), count+2
			}
			w.Bits(4, uint32(p.id))
		}
	}
	w.Align()
	if !hasHeights {
		w.Bits(8, uint32(len(e.version())))
		w.Append([]byte(e.version()))
		return
	}
	h := bitio.NewWriter(nil)
	h.Bits(8, 0xAC) // This byte shows that heights follow.
	h.Bits(count, heights)
	data := h.Bytes()
	w.Bits(8, uint32(len(data)+1))
	w.Append(data)
	w.Bits(8, crc.ATM8.Update(0xFF, data))
}

// version returns the text that identifies the encoder in a program.
func (e *encoder) version() string {
	if e.hidesVersion {
		return "Lavc"
	}
	return avcodec.Version
}

// encodeWithRate encodes a frame until it has a correct size.
func (e *encoder) encodeWithRate() {
	largest := maxChannelBits*e.channels - 3
	switch {
	case e.hasQuality:
		e.encodeWithQuality(largest)
	case e.isStrict:
		e.encodeStrictly(largest)
	default:
		e.encodeWithReservoir(largest)
	}
}

// encodeWithQuality encodes a frame with a constant quality. Only a frame that is too large for the decoder needs one more
// attempt.
//
// Parameters:
//   - largest: the largest number of bits of a frame.
func (e *encoder) encodeWithQuality(largest int) {
	for range 16 {
		e.writeFrame()
		size := e.out.Len()
		if size < largest {
			break
		}
		e.lambda *= minimum(0.9, float32(largest)/float32(size))
		e.restore(2)
	}
	if e.out.Len() >= largest {
		e.writeFrame()
	}
	e.lambda = e.firstLambda()
}

// encodeStrictly encodes a frame that is not larger than the bit rate permits. If this is not possible, FFmpeg does not stop. This
// function stops at the smallest lambda and uses the last attempt.
//
// Parameters:
//   - largest: the largest number of bits of a frame.
func (e *encoder) encodeStrictly(largest int) {
	rate := min(e.bitRate*1024/e.sampleRate, largest)
	for e.writeFrame(); e.out.Len() > rate && e.lambda > smallestLambda; e.writeFrame() {
		e.lambda *= minimum(0.9, float32(rate)/float32(e.out.Len()))
	}
	e.lambda = e.firstLambda()
}

// encodeWithReservoir encodes a frame that can be larger or smaller than the bit rate permits, because the decoder has memory
// for some bits.
//
// Parameters:
//   - largest: the largest number of bits of a frame.
func (e *encoder) encodeWithReservoir(largest int) {
	rate := min(e.bitRate*1024/e.sampleRate, largest)
	for attempt := 0; ; attempt++ {
		target, isChanged := e.writeFrame()
		size := e.out.Len()
		if e.search == ratioSearch && size < largest {
			return // This search controls the bit rate.
		}
		most := min(max(target, rate), largest)
		least := min(max(rate-rate/4, target), most)
		isCorrect := size >= least-least/8 && size <= most+most/2
		if attempt > 0 && (attempt >= 5 || isCorrect) && size < largest {
			return
		}
		ratio := root(float32(rate) / float32(size))
		if isCorrect {
			// Slowly go to the usual bit rate. Large steps would be easy to hear.
			ratio = clip(root(ratio), 0.9, 1.1)
		}
		e.lambda = clip(e.lambda*ratio, smallestLambda, 65536)
		if ratio > 0.9 && ratio < 1.1 {
			return
		}
		if isChanged {
			// As in FFmpeg, the number of channels of the last element applies to all elements.
			e.restore(len(e.elements[len(e.elements)-1].channels))
		}
	}
}

// restore sets the coefficients to the output of the transform.
//
// Parameters:
//   - count: the largest number of channels of an element that the function changes.
func (e *encoder) restore(count int) {
	for i := range e.elements {
		channels := e.elements[i].channels
		for j := range channels[:min(count, len(channels))] {
			channels[j].coefficients = channels[j].original
		}
	}
}

// writeFrame encodes all elements of a frame.
//
// The first result is the number of bits that the psychoacoustic model wants. The second one is true if joint stereo or a filter
// changed the coefficients.
func (e *encoder) writeFrame() (target int, isChanged bool) {
	e.out = bitio.NewWriter(e.memory)
	if e.frame&0xFF == 1 && !e.hidesVersion {
		e.writeVersion()
	}
	first := 0
	var counts [fillElement]uint32
	for i := range e.elements {
		el := &e.elements[i]
		e.out.Bits(3, uint32(el.kind))
		e.out.Bits(4, counts[el.kind])
		counts[el.kind]++
		bits, changes := e.searchElement(el, first)
		target += bits
		isChanged = isChanged || changes
		e.writeElement(el)
		first += len(el.channels)
	}
	return target, isChanged
}

// writeVersion writes the name of the encoder in an element that a decoder ignores.
func (e *encoder) writeVersion() {
	w, size := &e.out, len(avcodec.Version)+2
	w.Bits(3, uint32(fillElement))
	w.Bits(4, uint32(min(size, 15)))
	if size >= 15 {
		w.Bits(8, uint32(size-14))
	}
	w.Bits(4, 0)
	padding := -w.Len() & 7
	w.Align()
	w.Append([]byte(avcodec.Version))
	w.Bits(12-padding, 0)
}

// searchElement selects all parameters of an element. Refer to [encoder.writeFrame] for the results.
//
// Parameters:
//   - el: the element.
//   - first: the number of its first channel.
func (e *encoder) searchElement(el *codedElement, first int) (target int, isChanged bool) {
	el.intensity, el.midSide = bandTable[bool]{}, bandTable[bool]{}
	for i := range el.channels {
		c := &el.channels[i]
		c.shaper = noiseShaper{}
		for j, kind := range c.kinds {
			if kind > bandReserved {
				c.kinds[j] = bandZero
			}
		}
	}
	m := e.model
	m.usedBits = e.lastBits / e.channels
	m.analyzeElement(first, el.channels, e.frame)
	if m.allocation > 0 {
		target = int(float32(m.allocation) * (e.lambda / e.usualQuality()))
		m.allocation /= len(el.channels)
	}
	el.isCommon = false
	if len(el.channels) == 2 {
		a, b := &el.channels[0], &el.channels[1]
		el.isCommon = a.sequence == b.sequence && a.kaiser == b.kaiser && a.groups == b.groups
	}
	if e.search == ratioSearch {
		e.searchWithRatio(el, first)
	} else {
		e.searchWithCost(el, first)
	}
	for i := range el.channels {
		isChanged = isChanged || el.channels[i].shaper.isUsed
	}
	el.setCodedBands()
	return target, isChanged || el.hasIntensity && e.usesIntensity || el.isCommon && el.midSideMode != 0
}

// searchWithCost selects the parameters of an element with the search methods that compare the cost of quantized bands.
//
// Parameters:
//   - el: the element.
//   - first: the number of its first channel.
func (e *encoder) searchWithCost(el *codedElement, first int) {
	for i := range el.channels {
		c := &el.channels[i]
		if e.usesNoise {
			e.markNoise(c, first+i)
		}
		if e.search == quickSearch {
			e.searchFast(c, first+i)
		} else {
			e.searchTwoLoops(c, first+i, len(el.channels) == 2)
		}
	}
	for i := range el.channels {
		c := &el.channels[i]
		if e.usesShaping {
			e.findFilters(c, first+i)
			e.applyFilters(c)
		}
		if e.usesNoise {
			e.findNoise(c, first+i)
		}
	}
	if !el.isCommon {
		return
	}
	if e.usesIntensity {
		e.findIntensity(el, first)
		el.applyIntensity()
	}
	if e.midSide != 0 {
		if e.midSide < 0 {
			e.findMidSide(el, first)
		} else {
			for i := range el.midSide {
				el.midSide[i] = true
			}
		}
		el.applyMidSide()
	}
}

// setCodedBands finds the last band with data in each channel, and the mode of the mid/side stereo.
func (el *codedElement) setCodedBands() {
	for i := range el.channels {
		c := &el.channels[i]
		c.coded = 0
		for w := range c.spans {
			coded := c.bands
			for coded > 0 && c.isEmpty[w*bandStride+coded-1] {
				coded--
			}
			c.coded = max(c.coded, coded)
		}
		// A band of a group is empty only if it is empty in all windows.
		for w, count := range c.spans {
			for b := range c.coded {
				isEmpty := true
				for j := range count {
					isEmpty = isEmpty && c.isEmpty[(w+j)*bandStride+b]
				}
				c.isEmpty[w*bandStride+b] = isEmpty
			}
		}
	}
	if !el.isCommon {
		return
	}
	a, b := &el.channels[0], &el.channels[1]
	a.coded = max(a.coded, b.coded)
	b.coded = a.coded
	count := 0
	for w := range a.windows {
		for _, isUsed := range el.midSide[w*bandStride:][:a.coded] {
			if isUsed {
				count++
			}
		}
	}
	switch count {
	case 0:
		el.midSideMode = 0
	case a.coded * a.windows:
		el.midSideMode = 2
	default:
		el.midSideMode = 1
	}
}

// writeElement writes the channels of an element.
//
// Parameters:
//   - el: the element.
func (e *encoder) writeElement(el *codedElement) {
	w := &e.out
	if len(el.channels) == 2 {
		w.Flag(el.isCommon)
		if el.isCommon {
			c := &el.channels[0]
			c.bandGrid.write(w)
			w.Bits(2, uint32(el.midSideMode))
			if el.midSideMode == 1 {
				for first := range c.spans {
					for b := range c.coded {
						w.Flag(el.midSide[first*bandStride+b])
					}
				}
			}
		}
	}
	for i := range el.channels {
		e.writeChannel(&el.channels[i], el.isCommon)
	}
}

// write writes the windows and the number of bands.
//
// Parameters:
//   - w: the output.
func (g *bandGrid) write(w *bitio.Writer) {
	w.Bits(1, 0)
	w.Bits(2, uint32(g.sequence))
	w.Flag(g.kaiser)
	if !g.isShort() {
		w.Bits(6, uint32(g.coded))
		w.Bits(1, 0) // There is no prediction from the last frame.
		return
	}
	w.Bits(4, uint32(g.coded))
	for _, size := range g.groups[1:] {
		w.Flag(size == 0)
	}
}

// writeChannel writes one channel.
//
// Parameters:
//   - c: the channel.
//   - hasGrid: true if the element already contains the grid of the channel.
func (e *encoder) writeChannel(c *codedChannel, hasGrid bool) {
	w := &e.out
	w.Bits(8, uint32(c.scales[0])&0xFF)
	if !hasGrid {
		c.bandGrid.write(w)
	}
	c.setSpecialScales()
	toPowers.Best(e.quantizer.powers[:], c.coefficients[:])
	for first := range c.spans {
		e.writeSections(c, first)
	}
	c.writeScales(w)
	w.Bits(1, 0) // There are no pulses.
	w.Flag(c.shaper.isUsed)
	if c.shaper.isUsed {
		c.shaper.write(w, c.windows)
	}
	w.Bits(1, 0) // There is no gain control.
	for first, count := range c.spans {
		for b := range c.coded {
			index := first*bandStride + b
			if c.isEmpty[index] {
				continue
			}
			for i := range count {
				at := (first+i)*shortStride + int(c.starts[b])
				e.quantizer.write(w, c.coefficients[at:][:c.width(b)], e.quantizer.powers[at:], c.scales[index], c.kinds[index], c.clips[first])
			}
		}
	}
}

// writeScales writes the scale factors as the differences to the previous ones. The bands with noise and with intensity stereo
// have their own order.
//
// Parameters:
//   - w: the output.
func (c *codedChannel) writeScales(w *bitio.Writer) {
	const (
		noiseOffset = 90  // The difference between the global gain and the first scale factor for noise.
		noiseBias   = 256 // The value to add to the first scale factor for noise.
	)
	last, lastNoise, lastIntensity, hasNoise := c.scales[0], c.scales[0]-noiseOffset, 0, false
	for first := range c.spans {
		for b := range c.coded {
			index := first*bandStride + b
			if c.isEmpty[index] {
				continue
			}
			previous := &last
			switch c.kinds[index] {
			case bandNoise:
				previous = &lastNoise
			case bandIntensity, bandIntensity2:
				previous = &lastIntensity
			}
			step := c.scales[index] - *previous
			*previous = c.scales[index]
			if c.kinds[index] == bandNoise && !hasNoise {
				hasNoise = true
				w.Bits(9, uint32(step+noiseBias))
				continue
			}
			w.Bits(int(scaleLengths[step+maxScaleStep]), scaleCodes[step+maxScaleStep])
		}
	}
}
