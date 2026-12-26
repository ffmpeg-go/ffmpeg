// CELT frames of Opus
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
// Copyright (c) 2016 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/celt.c and libavcodec/opus/celt.h in FFmpeg 9.1.

package opus

import (
	"math"
)

const (
	shortBlock       = 120 // The number of samples in the smallest block.
	maxBands         = 21
	maxCeltFrame     = 8 * shortBlock
	allocationSteps  = 6
	fineOffset       = 21
	maxFineBits      = 8
	byteBits         = 8 // The factor for the units of 1/8 bit.
	silentEnergy     = -28
	minPitchPeriod   = 15
	spreadNone       = 0
	spreadNormal     = 2
	spreadAggressive = 3
)

// celtChannel contains the data of one channel that the encoder and the decoder have in common.
type celtChannel struct {
	energy        [maxBands]float32
	linearEnergy  [maxBands]float32 // Only the encoder uses it.
	collapseMasks [maxBands]uint8   // One bit for each short block that has pulses.
	spectrum      [maxCeltFrame]float32
}

// celtFrame contains the parameters of a frame that the encoder and the decoder have in common, and the methods that write
// or read the bands.
type celtFrame struct {
	coder
	isEncoder     bool
	channelData   [2]celtChannel
	channels      int
	bits          int // The number of bits in the frame.
	size          int // The logarithm of the number of short blocks in the frame.
	isTransient   bool
	blocks        int // The number of transforms in the frame. It is larger than 1 for a transient.
	startBand     int
	endBand       int
	codedBands    int // The first band without pulses.
	skipFloor     int // Only for the encoder: it does not skip the bands before this one.
	spread        int
	trim          int
	boosts        [maxBands]int // Only for the encoder: the number of steps to increase the allocation.
	intensityBand int           // The first band of which the channels have the same spectrum.
	isDual        bool          // The channels are independent.
	keepPhase     bool          // Ignore the flag that the channels have opposite signs.
	seed          uint32
	collapseBits  int // The number of bits to keep for the flag against collapsed blocks, in units of 1/8.

	// These fields are the allocation. All numbers of bits are in units of 1/8, except fineBits.
	left       int // The bits that the bands before this one did not use.
	bandLeft   int // The bits that the present band can use.
	caps       [maxBands]int
	fineBits   [maxBands]int
	isFineFull [maxBands]bool // The band has a low priority for the bits that are left at the end.
	pulses     [maxBands]int
	resolution [maxBands]int // The change of the resolution. Refer to celtResolution.

	pulseMemory   [256]int32
	search        *pulseSearch // Only for the encoder.
	reorderMemory [256]float32
	folding       [2][maxCeltFrame]float32 // The spectrum of the bands for the bands without pulses.
	foldingBand   [maxCeltFrame / 4]float32
}

// random returns the next random number.
func (f *celtFrame) random() uint32 {
	f.seed = 1664525*f.seed + 1013904223
	return f.seed
}

// normalize scales a vector.
//
// Parameters:
//   - x: the vector.
//   - gain: the new length.
func normalize(x []float32, gain float32) {
	sum := float32(1e-15)
	for _, v := range x {
		sum += float32(v * v)
	}
	scaleVector(x, gain/sqrt32(sum))
}

// scaleVector multiplies a vector.
//
// Parameters:
//   - x: the vector.
//   - factor: the factor.
func scaleVector(x []float32, factor float32) {
	for i := range x {
		x[i] *= factor
	}
}

// sqrt32 returns the square root.
//
// Parameters:
//   - v: the number.
func sqrt32(v float32) float32 { return float32(math.Sqrt(float64(v))) }

// codeBands writes or reads the spectra of all bands.
func (f *celtFrame) codeBands() {
	total := f.bits*byteBits - f.collapseBits
	first, second := &f.channelData[0], &f.channelData[f.channels-1]
	start := int(celtBands[f.startBand])
	foldingFrom, updateFolding := 0, true // The band to use for the bands without pulses.
	for i := f.startBand; i < f.endBand; i++ {
		offset, size := int(celtBands[i])<<f.size, int(celtRanges[i])<<f.size
		p := part{band: i, blocks: f.blocks, size: f.size, gain: 1}
		masks := [2]uint32{1<<f.blocks - 1, 1<<f.blocks - 1}
		x := first.spectrum[offset:][:size]
		var y []float32
		if f.channels == 2 {
			y = second.spectrum[offset:][:size]
		}

		// Find the number of bits for this band.
		consumed, bits := f.tellFraction(), 0
		if i != f.startBand {
			f.left -= consumed
		}
		f.bandLeft = total - consumed - 1
		if i < f.codedBands {
			balance := f.left / min(3, f.codedBands-i)
			bits = min(max(min(f.bandLeft+1, f.pulses[i]+balance), 0), 1<<14-1)
		}

		if (int(celtBands[i])-int(celtRanges[i]) >= start || i == f.startBand+1) && (updateFolding || foldingFrom == 0) {
			foldingFrom = i
		}
		if i == f.startBand+1 {
			// The second band of a hybrid frame is larger than the first one. Copy the end of the first band, so that the
			// second one never needs random numbers.
			count := int(celtRanges[i]-celtRanges[i-1]) << f.size
			for channel := range f.channels {
				copy(f.folding[channel][offset:], f.folding[channel][offset-count:offset])
			}
		}
		foldingStart := -1
		if foldingFrom != 0 && (f.spread != spreadAggressive || f.blocks > 1 || f.resolution[i] < 0) {
			foldingStart, masks = f.findFolding(i, foldingFrom)
		}
		if f.isDual && i == f.intensityBand {
			f.isDual = false
			for j := start << f.size; j < offset; j++ {
				f.folding[0][j] = (f.folding[0][j] + f.folding[1][j]) / 2
			}
		}
		var sources [2][]float32
		if foldingStart >= 0 {
			for channel := range sources {
				sources[channel] = f.folding[channel][foldingStart<<f.size:]
			}
		}

		if f.isDual {
			other := p
			p.bits, other.bits = bits>>1, bits>>1
			p.fill, other.fill = masks[0], masks[1]
			masks[0] = f.codePart(p, x, nil, sources[0], f.folding[0][offset:], f.foldingBand[:])
			masks[1] = f.codePart(other, y, nil, sources[1], f.folding[1][offset:], f.foldingBand[:])
		} else {
			p.bits, p.fill = bits, masks[0]|masks[1]
			masks[0] = f.codePart(p, x, y, sources[0], f.folding[0][offset:], f.foldingBand[:])
			masks[1] = masks[0]
		}
		first.collapseMasks[i] = uint8(masks[0])
		second.collapseMasks[i] = uint8(masks[1])
		f.left += f.pulses[i] + consumed

		// Use a later band for the folding only if it has more than 1 bit for each frequency.
		updateFolding = bits > size*byteBits
	}
}

// findFolding finds the frequencies that give the spectrum of a band without pulses.
//
// Parameters:
//   - band: the band.
//   - from: the band after the frequencies.
//
// The results are the first frequency, in units of the smallest frame, and the blocks with pulses for each channel.
func (f *celtFrame) findFolding(band, from int) (start int, masks [2]uint32) {
	size := int(celtRanges[band])
	start = max(int(celtBands[f.startBand]), int(celtBands[from])-size)
	first, last := from-1, from
	for int(celtBands[first]) > start {
		first--
	}
	for last < band && int(celtBands[last]) < start+size {
		last++
	}
	for i := first; i < last; i++ {
		masks[0] |= uint32(f.channelData[0].collapseMasks[i])
		masks[1] |= uint32(f.channelData[f.channels-1].collapseMasks[i])
	}
	return start, masks
}

// scaled converts an allocation from the units of the tables to units of 1/8 bit.
//
// Parameters:
//   - bits: the allocation. Refer to celtAllocation.
func (f *celtFrame) scaled(bits int) int { return bits << (f.channels - 1) << f.size >> 2 }

// allocator contains the data for the function allocate.
type allocator struct {
	low, extra [maxBands]int // The allocation of the lower vector, and the difference to the higher vector.
	boost      [maxBands]int
	tilt       [maxBands]int
	threshold  [maxBands]int // A band with fewer bits has no pulses.
}

// allocate writes or reads the parameters of the allocation, and calculates the number of bits for each band.
func (f *celtFrame) allocate() {
	var a allocator
	left := f.codeBoosts(&a)
	if f.tellFraction()+6*byteBits <= left {
		f.trim = f.symbol(f.trim, celtModelTrim)
	} else if !f.isEncoder {
		f.trim = 5
	}

	// Keep bits for the flags.
	left = f.bits*byteBits - f.tellFraction() - 1
	f.collapseBits = 0
	if f.isTransient && f.size >= 2 && left >= (f.size+2)*byteBits {
		f.collapseBits = byteBits
	}
	left -= f.collapseBits
	skipBits, intensityBits, dualBits := 0, 0, 0
	if left >= byteBits {
		skipBits = byteBits
	}
	left -= skipBits
	if f.channels == 2 {
		if bits := int(celtLogFraction[f.endBand-f.startBand]); bits <= left {
			intensityBits = bits
			left -= bits
			if left >= byteBits {
				dualBits = byteBits
				left -= dualBits
			}
		}
	}

	lastBoost := f.interpolate(&a, left)
	left, total, intensityBits := f.skipBands(&a, left, lastBoost, skipBits, intensityBits)

	// Write or read the parameters for stereo sound.
	if intensityBits > 0 {
		f.intensityBand = min(f.intensityBand, f.codedBands)
		size := uint32(f.codedBands + 1 - f.startBand)
		f.intensityBand = f.startBand + int(f.uniform(uint32(f.intensityBand), size))
	} else if !f.isEncoder {
		f.intensityBand = 0
	}
	switch {
	case f.intensityBand <= f.startBand:
		left += dualBits
		f.isDual = f.isDual && f.isEncoder
	case dualBits > 0:
		f.isDual = f.flag(f.isDual, 1)
	case !f.isEncoder:
		f.isDual = false
	}
	f.divide(left - total)
}

// codeBoosts writes or reads the first parameters of the allocation: the rotation, and the bands with more bits.
//
// Parameters:
//   - a: the function sets boost.
//
// The result is the number of bits without the boosts.
func (f *celtFrame) codeBoosts(a *allocator) (left int) {
	if f.tell()+4 <= f.bits {
		f.spread = f.symbol(f.spread, celtModelSpread)
	} else {
		f.spread = spreadNormal
	}
	for i := range f.caps {
		f.caps[i] = f.scaled((int(celtCaps[f.size][f.channels-1][i]) + 64) * int(celtRanges[i]))
	}
	left = f.bits * byteBits
	firstCost := 6
	for i := f.startBand; i < f.endBand; i++ {
		step := int(celtRanges[i]) << (f.channels - 1) << f.size
		step = min(step*byteBits, max(6*byteBits, step))
		cost := firstCost
		for count := f.boosts[i]; f.tellFraction()+cost*byteBits < left && a.boost[i] < f.caps[i]; count-- {
			if !f.flag(count > 0, cost) {
				break
			}
			a.boost[i] += step
			left -= step
			cost = 1
		}
		if a.boost[i] > 0 {
			firstCost = max(firstCost-1, 2)
		}
	}
	return left
}

// limited returns the bits of a band in an allocation. The bands after the last one with sufficient bits have no pulses.
//
// Parameters:
//   - a: the data.
//   - band, bits: the band and its bits.
//   - found: true after the function found a band with sufficient bits. The caller examines the last band first.
func (f *celtFrame) limited(a *allocator, band, bits int, found *bool) int {
	switch {
	case *found || bits >= a.threshold[band]:
		*found = true
		return min(bits, f.caps[band])
	case bits >= f.channels*byteBits:
		return f.channels * byteBits
	}
	return 0
}

// vectorBits returns the bits of a band for a vector in celtAllocation. The vector after the last one is the maximum.
//
// Parameters:
//   - a: the data.
//   - vector, band: the number of the vector and the band.
func (f *celtFrame) vectorBits(a *allocator, vector, band int) int {
	bits := f.caps[band]
	if vector < len(celtAllocation) {
		bits = f.scaled(int(celtRanges[band]) * int(celtAllocation[vector][band]))
	}
	if bits != 0 {
		bits = max(bits+a.tilt[band], 0)
	}
	return bits
}

// interpolate finds the allocation between two vectors of celtAllocation that uses the available bits. It sets the field
// pulses.
//
// Parameters:
//   - a: the data.
//   - left: the available bits.
//
// The result is the last band with a boost, or the first band.
func (f *celtFrame) interpolate(a *allocator, left int) (lastBoost int) {
	for i := f.startBand; i < f.endBand; i++ {
		size, duration := int(celtRanges[i]), f.size+3
		a.threshold[i] = max(3*size<<duration>>4, f.channels*byteBits)
		slope := size * (f.endBand - i - 1) << (duration + f.channels - 1)
		a.tilt[i] = (f.trim - 5 - f.size) * slope >> 6
		if size<<f.size == 1 {
			a.tilt[i] -= f.channels * byteBits
		}
	}
	// total returns the number of bits for all bands.
	total := func(bits func(band int) int) (sum int) {
		found := false
		for i := f.endBand - 1; i >= f.startBand; i-- {
			sum += f.limited(a, i, bits(i), &found)
		}
		return sum
	}

	low, high := 1, len(celtAllocation)-1
	for low <= high {
		center := (low + high) >> 1
		if total(func(i int) int { return f.vectorBits(a, center, i) + a.boost[i] }) > left {
			high = center - 1
		} else {
			low = center + 1
		}
	}
	low, high = low-1, low

	lastBoost = f.startBand
	for i := f.startBand; i < f.endBand; i++ {
		a.low[i] = f.vectorBits(a, low, i)
		if low > 0 {
			a.low[i] += a.boost[i]
		}
		if a.boost[i] > 0 {
			lastBoost = i
		}
		a.extra[i] = max(f.vectorBits(a, high, i)+a.boost[i]-a.low[i], 0)
	}

	low, high = 0, 1<<allocationSteps
	for range allocationSteps {
		center := (low + high) >> 1
		if total(func(i int) int { return a.low[i] + center*a.extra[i]>>allocationSteps }) > left {
			high = center
		} else {
			low = center
		}
	}
	found := false
	for i := f.endBand - 1; i >= f.startBand; i-- {
		f.pulses[i] = f.limited(a, i, a.low[i]+low*a.extra[i]>>allocationSteps, &found)
	}
	return lastBoost
}

// skipBands writes or reads the number of bands with pulses. The other bands have only a few bits for the energy.
//
// Parameters:
//   - a: the data.
//   - left: the available bits.
//   - lastBoost: the function does not skip this band.
//   - skipBits, intensityBits: the bits that the caller subtracted for the last flag and for the parameter for stereo.
//
// The results are the new values of left and intensityBits, and the sum of the bits for all bands.
func (f *celtFrame) skipBands(a *allocator, left, lastBoost, skipBits, intensityBits int) (newLeft, total, newIntensity int) {
	for i := f.startBand; i < f.endBand; i++ {
		total += f.pulses[i]
	}
	start := int(celtBands[f.startBand])
	for f.codedBands = f.endBand; ; f.codedBands-- {
		last := f.codedBands - 1
		if last == lastBoost {
			return left + skipBits, total, intensityBits // All other bands have pulses.
		}
		// Find the bits that the band would get.
		spare, width := left-total, int(celtBands[last+1])-start
		share := spare / width
		spare -= share * width
		bits := f.pulses[last] + share*int(celtRanges[last]) + max(spare-(int(celtBands[last])-start), 0)
		if bits >= max(a.threshold[last], (f.channels+1)*byteBits) {
			if f.flag(f.codedBands <= f.skipFloor, 1) {
				return left, total, intensityBits
			}
			total += byteBits
			bits -= byteBits
		}

		total -= f.pulses[last]
		if intensityBits > 0 {
			total -= intensityBits
			intensityBits = int(celtLogFraction[last-f.startBand])
			total += intensityBits
		}
		f.pulses[last] = 0
		if bits >= f.channels*byteBits {
			f.pulses[last] = f.channels * byteBits
		}
		total += f.pulses[last]
	}
}

// divide gives the bits that are left to the bands. Then it divides the bits of each band between the energy and the pulses.
//
// Parameters:
//   - spare: the bits that are left.
func (f *celtFrame) divide(spare int) {
	width := int(celtBands[f.codedBands]) - int(celtBands[f.startBand])
	share := spare / width
	spare -= share * width
	for i := f.startBand; i < f.codedBands; i++ {
		size := int(celtRanges[i])
		bits := min(spare, size)
		f.pulses[i] += bits + share*size
		spare -= bits
	}

	extra := 0 // The bits that a band cannot use. The next band gets them.
	stereo := f.channels - 1
	for i := f.startBand; i < f.codedBands; i++ {
		size, previous := int(celtRanges[i])<<f.size, extra
		f.pulses[i] += extra
		if size > 1 {
			extra = max(f.pulses[i]-f.caps[i], 0)
			f.pulses[i] -= extra

			// Intensity stereo has one more number.
			numbers := size * f.channels
			if f.channels == 2 && size > 2 && !f.isDual && i < f.intensityBand {
				numbers++
			}
			logarithm := numbers * (int(celtLogRanges[i]) + f.size*byteBits)
			offset := logarithm>>1 - numbers*fineOffset
			if size == 2 {
				offset += numbers << 1
			}
			// The first pulses need more bits.
			if unit := numbers * byteBits; f.pulses[i]+offset < 2*unit {
				offset += logarithm >> 2
			} else if f.pulses[i]+offset < 3*unit {
				offset += logarithm >> 3
			}
			fine := (f.pulses[i] + offset + numbers<<2) / (numbers * byteBits)
			f.fineBits[i] = min(max(fine, 0), max(min(f.pulses[i]>>3>>stereo, maxFineBits), 0))
			f.isFineFull[i] = f.fineBits[i]*numbers*byteBits >= f.pulses[i]+offset
			f.pulses[i] -= f.fineBits[i] << stereo * byteBits
		} else {
			// The band needs only the sign. All other bits are for the energy.
			extra = max(f.pulses[i]-f.channels*byteBits, 0)
			f.pulses[i] -= extra
			f.fineBits[i], f.isFineFull[i] = 0, true
		}
		if extra > 0 {
			fine := min(extra>>(f.channels+2), maxFineBits-f.fineBits[i])
			f.fineBits[i] += fine
			fine <<= f.channels + 2
			f.isFineFull[i] = fine >= extra-previous
			extra -= fine
		}
	}
	f.left = extra
	for i := f.codedBands; i < f.endBand; i++ {
		f.fineBits[i] = f.pulses[i] >> stereo >> 3
		f.pulses[i] = 0
		f.isFineFull[i] = f.fineBits[i] < 1
	}
}
