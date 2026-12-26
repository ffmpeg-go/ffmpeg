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

// Ported to Go from libavcodec/dca_core.c, libavcodec/dcadec.c and libavcodec/dcadsp.c in FFmpeg 9.1.

package dca

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
)

// sample is the type of the output of the core.
type sample interface{ float32 | int32 }

// arithmetic contains the calculations for one type of samples. A level has a number of bits after the point.
type arithmetic[T sample] interface {
	// load gets the input of the filter bank.
	//
	// Parameters:
	//   - dst: one number for each subband.
	//   - low: the samples of the subbands of the core.
	//   - wide: the samples of the extension X96, or nil.
	//   - i: the index of the sample.
	load(dst []T, low, wide [][]int32, i int)

	// filter calculates one sample of each subband to one block of the output.
	//
	// Parameters:
	//   - h: the state of the filter.
	//   - dst: the output.
	//   - src: one number for each subband.
	//   - isPerfect: selects the window for 32 subbands.
	filter(h *history[T], dst, src []T, isPerfect bool)

	// interpolate makes the samples of the low-frequency channel. It returns false if the factor is not possible.
	//
	// Parameters:
	//   - dst: the output.
	//   - src: the samples. The first ones are the last lowHistorySize samples of the last frame.
	//   - low: the type of the channel, for example low64.
	interpolate(dst []T, src []int32, low int) bool

	// double doubles the number of samples of the low-frequency channel. It returns the last sample of src.
	//
	// Parameters:
	//   - dst: the output. Its second half can be src.
	//   - src: the samples.
	//   - last: the last sample of the last frame.
	double(dst, src []T, last T) T

	scale(dst []T, level int32, bits uint)         // scale multiplies the samples in dst by the level.
	add(dst, src []T, level int32, bits uint)      // add adds src to dst with the level.
	subtract(dst, src []T, level int32, bits uint) // subtract removes src from dst with the level.
	removeCenter(dst, center []T)                  // removeCenter removes the center surround channel from a surround channel.
	butterfly(a, b []T)                            // butterfly replaces the channels with their sum and their difference.
}

// history is the state of the filter bank of a channel.
type history[T sample] struct {
	blocks  [1024]T // The last 16 blocks after the transform.
	overlap [maxSubbands]T
	offset  int // The position of the next block.
}

// output converts the subbands of a core to samples.
type output[T sample] struct {
	arithmetic[T]
	samples   [speakerCount][]T
	buffer    []T
	histories [maxChannels]history[T]
	lastLow   T // The last sample of the low-frequency channel before the function double.
}

// reset removes the state of the filters.
func (o *output[T]) reset() {
	o.histories = [maxChannels]history[T]{}
	o.lastLow = 0
}

// wideMode tells how to use the extension X96.
type wideMode uint8

// These are the values of wideMode.
const (
	wideUsual wideMode = iota // The output has the double sample rate if there is an extension.
	wideNever
	wideEmpty // The output has the double sample rate, but it does not use the extension.
)

// isWide tells if the output of a core has the double sample rate.
//
// Parameters:
//   - mode: refer to synthesize.
func (c *core) isWide(mode wideMode) bool {
	return mode == wideEmpty || mode == wideUsual && c.used&anyWideBand != 0
}

// synthesize calculates the samples of all channels.
//
// Parameters:
//   - c: the core.
//   - mode: tells how to use the extension X96.
//
// The result is the number of samples in each channel.
func (o *output[T]) synthesize(c *core, mode wideMode) (int, error) {
	size, wideChannels := coreSubbands, 0
	if c.isWide(mode) {
		size = maxSubbands
		if mode == wideUsual {
			wideChannels = c.wide.channels
		}
	}
	count := c.Blocks * size
	o.buffer = grow(o.buffer, count*c.mask.count())
	o.samples = [speakerCount][]T{}
	rest := o.buffer
	for s := range c.mask.speakers {
		o.samples[s], rest = rest[:count:count], rest[count:]
	}

	var low, wide [maxSubbands][]int32
	var values [maxSubbands]T
	for i := range c.count {
		s, found := c.speakerOf(i)
		if !found {
			return 0, invalid("speaker of a DTS channel")
		}
		for band := range coreSubbands {
			low[band] = c.samples.band(i, band)[historySize:][:c.Blocks]
		}
		var extension [][]int32
		if i < wideChannels {
			for band := range wide {
				wide[band] = c.wideSamples.band(i, band)[historySize:][:c.Blocks]
			}
			extension = wide[:]
		}
		dst := o.samples[s]
		for j := range c.Blocks {
			o.load(values[:size], low[:coreSubbands], extension, j)
			o.filter(&o.histories[i], dst[j*size:][:size], values[:size], c.isPerfect)
		}
	}
	if c.low == lowNone {
		return count, nil
	}

	dst := o.samples[lowFrequency]
	src := dst
	if size == maxSubbands {
		src = dst[count/2:]
	}
	lowCount := c.Blocks / 4 * c.low
	if !o.interpolate(src, c.lowSamples[:lowHistorySize+lowCount], c.low) {
		return 0, unsupported("a low-frequency channel with half of the usual rate and integer samples")
	}
	if size == maxSubbands {
		o.lastLow = o.double(dst, src, o.lastLow)
	}
	// As in FFmpeg, the order of the copy is important for a short frame.
	for i := lowHistorySize - 1; i >= 0; i-- {
		c.lowSamples[i] = c.lowSamples[lowCount+i]
	}
	return count, nil
}

// finish removes the mixes and the differences between channels.
//
// Parameters:
//   - c: the core.
//   - toStereo: true to mix all channels to stereo.
func (o *output[T]) finish(c *core, toStereo bool) error {
	if c.isExtendedSurround && c.used&coreChannel != 0 && c.mode >= mode2F2R {
		for _, s := range [2]speaker{surroundLeft, surroundRight} {
			o.removeCenter(o.samples[s], o.samples[surroundCenter])
		}
	}
	if c.used&anyChannels != 0 && c.extra.hasMix {
		if err := o.removeExtraMix(c); err != nil {
			return err
		}
	}
	if c.used&(anyChannels|coreChannel) == 0 {
		if c.hasFrontDifference && c.mode > modeMono || c.mode == modeSumDifference {
			o.butterfly(o.samples[left], o.samples[right])
		}
		if c.hasSurroundDifference && c.mode >= mode2F2R {
			o.butterfly(o.samples[surroundLeft], o.samples[surroundRight])
		}
	}
	if toStereo {
		count := c.mask.count()
		mixToStereo(o.arithmetic, &o.samples, c.mask, c.mixLevels[:count], c.mixLevels[count:])
	}
	return nil
}

// removeExtraMix removes the channels of the extension XXCH from the channels of the core.
//
// Parameters:
//   - c: the core.
func (o *output[T]) removeExtraMix(c *core) error {
	x := &c.extra
	_, isFixed := any(o).(*output[int32])
	scale := func() {
		for s := range x.core.speakers {
			o.scale(o.samples[s], x.mix.inverse, 16)
		}
	}
	if isFixed { // The integers are scaled first, thus the levels also get the scale.
		scale()
	}
	base := int(modeChannels[c.mode])
	for i := base; i < c.count; i++ {
		src, found := c.speakerOf(i)
		if !found {
			return invalid("speaker of a DTS channel")
		}
		for s := range x.mix.targets[i-base].speakers {
			level := x.mix.levels[i-base][s]
			if isFixed {
				level = multiply(level, x.mix.inverse, 16)
			}
			if level != 0 {
				o.subtract(o.samples[s], o.samples[src], level, 15)
			}
		}
	}
	if !isFixed {
		scale()
	}
	return nil
}

// mixToStereo mixes all channels to the left and the right channel.
//
// Parameters:
//   - a: the arithmetic of the samples.
//   - samples: the samples of each speaker.
//   - mask: the speakers.
//   - toLeft, toRight: the levels of each channel, with 15 bits after the point.
func mixToStereo[T sample](a arithmetic[T], samples *[speakerCount][]T, mask speakerMask, toLeft, toRight []int32) {
	first := 0
	if mask.has(center) {
		first = 1
	}
	a.scale(samples[left], toLeft[first], 15)
	a.scale(samples[right], toRight[first+1], 15)
	i := 0
	for s := range mask.speakers {
		if s != left && toLeft[i] != 0 {
			a.add(samples[left], samples[s], toLeft[i], 15)
		}
		if s != right && toRight[i] != 0 {
			a.add(samples[right], samples[s], toRight[i], 15)
		}
		i++
	}
}

// scaleSamples multiplies samples by a level.
//
// Parameters:
//   - dst: the samples.
//   - level, bits: the level and the number of its bits after the point.
func scaleSamples(dst []int32, level int32, bits uint) {
	for i, v := range dst {
		dst[i] = multiply(v, level, bits)
	}
}

// addSamples adds a channel to a different one. The parameters are those of subtractSamples.
func addSamples(dst, src []int32, level int32, bits uint) {
	for i, v := range src[:len(dst)] {
		dst[i] += multiply(v, level, bits)
	}
}

// subtractSamples removes a channel from a different one.
//
// Parameters:
//   - dst, src: the channels.
//   - level, bits: the level of src and the number of its bits after the point.
func subtractSamples(dst, src []int32, level int32, bits uint) {
	for i, v := range src[:len(dst)] {
		dst[i] -= multiply(v, level, bits)
	}
}

// fixedArithmetic is the arithmetic for integers with 24 bits.
type fixedArithmetic struct{}

// scale implements arithmetic.
func (fixedArithmetic) scale(dst []int32, level int32, bits uint) { scaleSamples(dst, level, bits) }

// add implements arithmetic.
func (fixedArithmetic) add(dst, src []int32, level int32, bits uint) {
	addSamples(dst, src, level, bits)
}

// subtract implements arithmetic.
func (fixedArithmetic) subtract(dst, src []int32, level int32, bits uint) {
	subtractSamples(dst, src, level, bits)
}

// removeCenter implements arithmetic.
func (fixedArithmetic) removeCenter(dst, center []int32) {
	const level = 5931520 // The square root of 1/2.
	subtractSamples(dst, center, level, 23)
}

// butterfly implements arithmetic.
func (fixedArithmetic) butterfly(a, b []int32) {
	for i, v := range b[:len(a)] {
		a[i], b[i] = a[i]+v, a[i]-v
	}
}

// scale implements arithmetic.
func (*floatArithmetic) scale(dst []float32, level int32, bits uint) {
	audiodsp.Scale.Best(dst, dst, toFloat(level, bits))
}

// add implements arithmetic.
func (*floatArithmetic) add(dst, src []float32, level int32, bits uint) {
	audiodsp.MulAdd.Best(dst, src, toFloat(level, bits))
}

// subtract implements arithmetic.
func (*floatArithmetic) subtract(dst, src []float32, level int32, bits uint) {
	audiodsp.MulAdd.Best(dst, src, -toFloat(level, bits))
}

// removeCenter implements arithmetic.
func (*floatArithmetic) removeCenter(dst, center []float32) {
	audiodsp.MulAdd.Best(dst, center, -1/math.Sqrt2)
}

// butterfly implements arithmetic.
func (*floatArithmetic) butterfly(a, b []float32) { audiodsp.Butterfly.Best(a, b) }

// toFloat converts a level.
//
// Parameters:
//   - level, bits: the level and the number of its bits after the point.
func toFloat(level int32, bits uint) float32 { return float32(level) / float32(int32(1)<<bits) }
