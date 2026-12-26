// E-AC-3 decoder
// Copyright (c) 2007 Bartlomiej Wolowiec <bartek.wolowiec@gmail.com>
// Copyright (c) 2008 Justin Ruggles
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

// Ported to Go from libavcodec/eac3dec.c and libavcodec/ac3dec.c in FFmpeg 9.1.

package ac3

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
)

// These parts of E-AC-3 are not supported, as in FFmpeg: enhanced coupling, reduced sample rates, and the correction of the
// noise before a transient.

// readEnhancedFrame reads the information that a frame of E-AC-3 has before its first block.
func (d *decoder[T, O]) readEnhancedFrame() error {
	r, h := &d.bits, &d.header
	low := d.lowChannel()
	full := d.channels[1:low]

	// A short frame has no hybrid transform, and it has a separate strategy for the exponents of each block.
	hasStrategies, hasHybrid := true, false
	if h.Blocks == maxBlocks {
		hasStrategies, hasHybrid = r.Flag(), r.Flag()
	}
	d.snrStrategy = int(r.Bits(2))
	hasTransients := r.Flag()
	if d.hasBlockSwitch = r.Flag(); !d.hasBlockSwitch {
		for i := range d.channels {
			d.channels[i].isShort = false
		}
	}
	if d.hasDither = r.Flag(); !d.hasDither {
		for i := range full {
			full[i].hasDither = true
		}
	}
	d.channels[coupling].hasDither, d.channels[low].hasDither = false, false
	if d.hasAllocation = r.Flag(); !d.hasAllocation {
		a := &d.allocation
		a.slowDecay, a.fastDecay = int(slowDecays[2]), int(fastDecays[1])
		a.slowGain, a.decibelsPerBit, a.floor = int(slowGains[1]), int(decibelsPerBit[2]), int(floors[7])
	}
	d.hasFastGain, d.hasDeltas, d.hasSkip = r.Flag(), r.Flag(), r.Flag()
	hasAttenuation := r.Flag()

	coupled := d.readCouplingUse()
	d.readStrategies(hasStrategies, coupled > 0)
	if h.FrameType == Independent && (h.Blocks == maxBlocks || r.Flag()) {
		r.Skip(5 * len(full)) // The strategies for the conversion to AC-3.
	}
	for i := range d.channels {
		d.channels[i].isHybrid = false
	}
	if hasHybrid {
		d.readHybridUse(coupled == maxBlocks)
	}
	if d.snrStrategy == 0 {
		ratio := ((int(r.Bits(6))-15)<<4 + int(r.Bits(4))) << 2
		for i := range h.Channels + 1 {
			d.channels[i].ratio = ratio
		}
	}
	if hasTransients {
		for range full {
			skipOptional(r, 18)
		}
	}
	for i := range full {
		full[i].attenuation = -1
		if hasAttenuation && r.Flag() {
			full[i].attenuation = int(r.Bits(5))
		}
	}
	if h.Blocks > 1 && r.Flag() {
		r.Skip((h.Blocks - 1) * (3 + bits.Len(uint(h.FrameSize-2)))) // Probably the position of each block.
	}
	for i := range full {
		full[i].isFirstExtension, full[i].isFirstCoupling = true, true
	}
	d.isFirstLeak = true
	return nil
}

// readCouplingUse reads which blocks use the coupling channel. The result is the number of these blocks.
func (d *decoder[T, O]) readCouplingUse() int {
	r := &d.bits
	if d.header.Mode < ModeStereo {
		d.hasCoupling = [maxBlocks]bool{}
		return 0
	}
	count := 0
	for i := range d.header.Blocks {
		if d.newCoupling[i] = i == 0 || r.Flag(); d.newCoupling[i] {
			d.hasCoupling[i] = r.Flag()
		} else {
			d.hasCoupling[i] = d.hasCoupling[i-1]
		}
		if d.hasCoupling[i] {
			count++
		}
	}
	return count
}

// readStrategies reads how the blocks code the exponents.
//
// Parameters:
//   - isSeparate: true if each block has its own strategy, and false if one code gives the strategies of all blocks.
//   - hasCoupling: true if a block uses the coupling channel.
func (d *decoder[T, O]) readStrategies(isSeparate, hasCoupling bool) {
	r, low := &d.bits, d.lowChannel()
	if isSeparate {
		for block := range d.header.Blocks {
			for i := d.firstChannel(block); i < low; i++ {
				d.strategies[block][i] = uint8(r.Bits(2))
			}
		}
	} else {
		first := coupling + 1
		if hasCoupling {
			first = coupling
		}
		for i := first; i < low; i++ {
			for block, strategy := range frameStrategies[r.Bits(5)] {
				d.strategies[block][i] = strategy
			}
		}
	}
	if d.header.HasLowFrequency {
		for block := range d.header.Blocks {
			d.strategies[block][low] = uint8(r.Bit())
		}
	}
}

// readHybridUse reads which channels use the hybrid transform. This is possible only for a channel whose exponents are the
// same in all blocks.
//
// Parameters:
//   - isCoupled: true if all blocks use the coupling channel.
func (d *decoder[T, O]) readHybridUse(isCoupled bool) {
	first := coupling + 1
	if isCoupled {
		first = coupling
	}
	for i := first; i <= d.header.Channels; i++ {
		isPossible := true
		for block := 1; block < maxBlocks; block++ {
			if d.strategies[block][i] != 0 || i == coupling && d.newCoupling[block] {
				isPossible = false
			}
		}
		d.channels[i].isHybrid = isPossible && d.bits.Flag()
	}
}

// readHybrid reads the mantissas of all blocks for the adaptive hybrid transform. This is a second transform of the six
// coefficients that have the same frequency.
//
// Parameters:
//   - r: the source.
//   - noise: the source of random numbers.
func (c *channel[T]) readHybrid(r *bitio.Reader, noise *lfg.Generator) {
	mode := int(r.Bits(2))
	end := uint8(12) // The first pointer that has no gain.
	if mode >= 2 {
		end = 17
	}
	var gains [blockSize + 2]uint8
	count := 0
	switch mode {
	case 1, 2:
		for _, pointer := range c.pointers[c.start:c.end] {
			if pointer > 7 && pointer < end {
				gains[count] = uint8(r.Bit()) << (mode - 1)
				count++
			}
		}
	case 3:
		total := 0
		for _, pointer := range c.pointers[c.start:c.end] {
			if pointer > 7 && pointer < end {
				total++
			}
		}
		for ; count < total; count += 3 {
			code := min(r.Bits(5), 26)
			gains[count], gains[count+1], gains[count+2] = uint8(code/9), uint8(code/3%3), uint8(code%3)
		}
	}

	next := 0
	for i := c.start; i < c.end; i++ {
		pointer, dst := c.pointers[i], &c.hybrid[i]
		size := int(hybridBits[pointer])
		switch {
		case pointer == 0:
			for j := range dst {
				dst[j] = int32(noise.Next()&0x7FFFFF) - 0x400000
			}
		case pointer < 8:
			for j, v := range &hybridVectors[pointer][r.Bits(size)] {
				dst[j] = int32(v) << 8
			}
		default:
			gain := 0
			if mode != 0 && pointer < end {
				gain = int(gains[next])
				next++
			}
			for j := range dst {
				dst[j] = readGainMantissa(r, int(pointer)-8, size, gain)
			}
		}
		inverse6(dst)
	}
}

// readGainMantissa reads a mantissa of the quantizer that has a gain for small numbers.
//
// Parameters:
//   - r: the source.
//   - index: the pointer less 8.
//   - size: the number of bits without the gain.
//   - gain: the exponent of the gain: 0, 1 or 2.
func readGainMantissa(r *bitio.Reader, index, size, gain int) int32 {
	short := size - gain
	v := r.Signed(short)
	if gain != 0 && v == -1<<(short-1) { // This code tells that a large number comes next.
		long := size - 2 + gain
		v = r.Signed(long) << (24 - long)
		offset := int32(1) << (23 - gain)
		if v < 0 {
			offset = int32(remapLargeOffsets[index][gain-1]) << 8
		}
		return v + int32(int64(remapLargeFactors[index][gain-1])*int64(v)>>15) + offset
	}
	v <<= 24 - size
	if gain == 0 {
		v += int32(int64(remapSmall[index]) * int64(v) >> 15)
	}
	return v
}

// inverse6 calculates an inverse discrete cosine transform with 6 points.
//
// Parameters:
//   - v: the numbers.
func inverse6(v *[maxBlocks]int32) {
	const (
		factor1 = 10273905 // sqrt(2) * cos(2*pi/12), with 23 bits after the point.
		factor2 = 11863283 // sqrt(2)
		factor3 = 3070444  // sqrt(2) * cos(5*pi/12)
	)
	odd1 := v[1] - v[3] - v[5]
	a := int32(int64(v[2]) * factor1 >> 23)
	b := int32(int64(v[4]) * factor2 >> 23)
	c := int32(int64(v[1]+v[5]) * factor3 >> 23)
	middle := v[0] + b>>1
	even0, even1, even2 := middle+a, v[0]-b, middle-a
	odd0, odd2 := c+v[1]+v[3], c+v[5]-v[3]
	*v = [maxBlocks]int32{even0 + odd0, even1 + odd1, even2 + odd2, even2 - odd2, even1 - odd1, even0 - odd0}
}

// readExtensionBands reads which channels and which frequencies use the spectral extension.
//
// Parameters:
//   - isFirst: true for the first block of a frame.
func (d *decoder[T, O]) readExtensionBands(isFirst bool) error {
	r, e := &d.bits, &d.extension
	for i := 1; i < d.lowChannel(); i++ {
		d.channels[i].isExtended = d.header.Mode == ModeMono || r.Flag()
	}
	copyStart := 12*int(r.Bits(2)) + 25
	start, endCode := int(r.Bits(3))+2, int(r.Bits(3))
	if start > 7 {
		start += start - 7
	}
	end := endCode + 5
	if end > 7 {
		end += end - 7
	}
	e.endCode = endCode
	if start >= end {
		return fmt.Errorf("invalid spectral extension range (%d >= %d): %w", start, end, avutil.ErrInvalidData)
	}
	if first := 12*start + 25; copyStart >= first {
		return fmt.Errorf("invalid spectral extension copy start bin (%d >= %d): %w", copyStart, first, avutil.ErrInvalidData)
	}
	e.copyStart, e.start, e.end = copyStart, 12*start+25, 12*end+25
	e.bands.read(r, isFirst, true, start, end, usualExtensionBands[:])
	return nil
}

// readExtension reads the parameters of the spectral extension for one channel.
//
// Parameters:
//   - r: the source.
//   - e: the parameters for all channels.
func (c *channel[T]) readExtension(r *bitio.Reader, e *extension) {
	if !c.isExtended {
		c.isFirstExtension = true
		return
	}
	if !c.isFirstExtension && !r.Flag() {
		return
	}
	c.isFirstExtension = false
	blend := int32(r.Bits(5))
	shift := 3 * int(r.Bits(2))
	at := e.start
	for band, size := range e.bands.sizes[:e.bands.count] {
		exponent, mantissa := int(r.Bits(4)), int32(r.Bits(2))
		if exponent == 15 {
			mantissa <<= 1
		} else {
			mantissa += 4
		}
		mantissa <<= 25 - exponent - shift
		if isFixed[T]() {
			noise, signal := fixedBlend(at, int(size), e.endCode, blend)
			c.noiseBlend[band] = T(int32((int64(noise)*int64(mantissa) + 1<<22) >> 23))
			c.signalBlend[band] = T(int32((int64(signal)*int64(mantissa) + 1<<22) >> 23))
		} else {
			ratio := float32(at+int(size)/2)/float32(e.end) - float32(float32(blend)*(1.0/32))
			ratio = min(max(ratio, 0), 1)
			level := float32(mantissa) * (1.0 / (1 << 23))
			// The factor 3 gives the noise, which has values from -1 to 1, a variance of 1.
			c.noiseBlend[band] = T(squareRoot(3*ratio) * level)
			c.signalBlend[band] = T(squareRoot(1-ratio) * level)
		}
		at += int(size)
	}
}

// squareRoot returns the square root of a number.
//
// Parameters:
//   - x: the number.
func squareRoot(x float32) float32 { return float32(math.Sqrt(float64(x))) }

// endFactors contains 2^32 / end for each code of the end of the spectral extension.
var endFactors = [8]int32{50529027, 44278013, 39403370, 32292987, 27356480, 23729101, 20951060, 18755316}

// fixedBlend calculates the levels of the noise and of the signal, with 23 bits after the point. The part of the noise
// increases with the frequency.
//
// Parameters:
//   - start, size: the first frequency and the number of frequencies of the band.
//   - endCode: the index into endFactors.
//   - blend: the value from the stream.
func fixedBlend(start, size, endCode int, blend int32) (noise, signal int32) {
	ratio := int32(int64(start<<23+size<<22)*int64(endFactors[endCode])>>32) - blend<<18
	switch {
	case ratio < 0:
		return 0, 1 << 23
	case ratio >= 1<<23:
		return 14529495, 0 // sqrt(3)
	}
	noise = int32((int64(fixedRoot(ratio))*1859775393 + 1<<29) >> 30)
	return noise, fixedRoot(1<<23 - ratio)
}

// fixedRoot returns the square root of a number with 23 bits after the point.
//
// Parameters:
//   - x: the number.
func fixedRoot(x int32) int32 {
	const guessBits = 8 // The first step does not find these bits.
	root := int64(math.Sqrt(float64(x<<7))) << guessBits
	for bit := int64(1) << (guessBits - 1); bit > 0; bit >>= 1 {
		guess := root + bit
		if int64(x) >= (guess*guess+bit)>>23 {
			root += bit
		}
	}
	return int32(root)
}

// truncate converts a number to T. As on an x86 processor, a number that is too large for an integer becomes the smallest
// integer.
//
// Parameters:
//   - v: the number.
func truncate[T coefficient](v float32) T {
	if isFixed[T]() && !(v >= math.MinInt32 && v < -math.MinInt32) {
		return T(int32(math.MinInt32))
	}
	return T(v)
}

// extend makes the high frequencies of all channels that use the spectral extension.
func (d *decoder[T, O]) extend() {
	e := &d.extension
	sizes := e.bands.sizes[:e.bands.count]

	// Find the sections to copy. A band must not contain the end and the start of the source, except if it is larger than
	// the source. isWrapped marks the bands that start again at the start of the source.
	isWrapped := [maxExtensionBands]bool{true}
	var copies [maxExtensionBands]int
	count, at := 0, e.copyStart
	restart := func() {
		copies[count] = at - e.copyStart
		count++
		at = e.copyStart
	}
	for band, size := range sizes {
		if at+int(size) > e.start {
			restart()
			isWrapped[band] = true
		}
		for left := int(size); left > 0; {
			if at == e.start {
				restart()
			}
			part := min(left, e.start-at)
			at += part
			left -= part
		}
	}
	restart()

	for i := 1; i < d.lowChannel(); i++ {
		if c := &d.channels[i]; c.isExtended {
			at := e.start
			for _, size := range copies[:count] {
				copy(c.spectrum[at:at+size], c.spectrum[e.copyStart:])
				at += size
			}
			c.blendExtension(e.start, sizes, &isWrapped, &d.noise)
		}
	}
}

// blendExtension adds noise to the copied coefficients and corrects their levels.
//
// Parameters:
//   - start: the first frequency of the extension.
//   - sizes: the size of each band.
//   - isWrapped: the bands whose start needs a filter, because the copy is not continuous there.
//   - noise: the source of random numbers.
func (c *channel[T]) blendExtension(start int, sizes []uint8, isWrapped *[maxExtensionBands]bool, noise *lfg.Generator) {
	var energies [maxExtensionBands]float32
	at := start
	for band, size := range sizes {
		sum := float32(0)
		for _, v := range c.spectrum[at:][:size] {
			sum += float32(float32(v) * float32(v))
		}
		energies[band] = squareRoot(sum / float32(size))
		at += int(size)
	}
	if c.attenuation >= 0 {
		filter, at := &extensionAttenuations[c.attenuation], start-2
		for band, size := range sizes {
			if isWrapped[band] {
				for i, v := range c.spectrum[at:][:5] {
					c.spectrum[at+i] = truncate[T](float32(v) * filter[min(i, 4-i)])
				}
			}
			at += int(size)
		}
	}
	at = start
	for band, size := range sizes {
		noiseLevel := float32(c.noiseBlend[band]) * energies[band] * (-1.0 / (1 << 31))
		signalLevel := float32(c.signalBlend[band])
		if isFixed[T]() {
			noiseLevel = max(noiseLevel*(1.0/(1<<23)), -1)
			signalLevel *= 1.0 / (1 << 23)
		}
		values := c.spectrum[at:][:size]
		for i, v := range values {
			n := truncate[T](noiseLevel * float32(int32(noise.Next())))
			values[i] = truncate[T](float32(v)*signalLevel) + n
		}
		at += int(size)
	}
}
