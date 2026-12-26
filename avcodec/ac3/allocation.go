// Bit allocation for AC-3 and E-AC-3
// Copyright (c) 2000 Fabrice Bellard
// Copyright (c) 2011 Justin Ruggles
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

// Ported to Go from libavcodec/ac3.c and libavcodec/ac3dsp.c in FFmpeg 9.1.

package ac3

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// The decoder and the encoder use the exponents to calculate how many bits each mantissa has. The calculation has three
// stages: the level of the signal in each band, then the mask, which is the level of a noise that a person cannot hear, and
// then a pointer for each frequency. The pointer selects the quantizer.

// allocation contains the parameters of the mask that are the same for all channels.
type allocation struct {
	rateCode, rateShift                int // Refer to [Header].
	slowDecay, fastDecay               int
	slowGain                           int
	decibelsPerBit                     int
	floor                              int
	couplingFastLeak, couplingSlowLeak int
}

// These are the values of deltas.mode.
const (
	deltaReuse = iota
	deltaNew
	deltaNone
	deltaReserved
)

// deltas contains corrections of the mask.
type deltas struct {
	mode                     int
	count                    int
	offsets, lengths, values [8]uint8
}

// levels contains the level of a signal at each frequency, and in each critical band.
type levels struct {
	bins  [blockSize]int16
	bands [criticalBands]int16
}

// calculate is the first stage. It uses the exponents.
//
// Parameters:
//   - exponents: the exponents.
//   - start, end: the limits of the frequencies.
func (l *levels) calculate(exponents *[blockSize]uint8, start, end int) {
	for i := start; i < end; i++ {
		l.bins[i] = 3072 - int16(exponents[i])<<7
	}
	// Each of the first 28 bands has one frequency.
	if start < 28 {
		copy(l.bands[start:min(end, 28)], l.bins[start:])
	}
	for i := max(start, 28); i < end; {
		band := bandOf[i]
		v := int(l.bins[i])
		limit := min(int(bandStarts[band+1]), end)
		for i++; i < limit; i++ {
			w := int(l.bins[i])
			largest := max(v, w)
			v = largest + int(logAdd[min(largest-(v+w+1)>>1, 255)])
		}
		l.bands[band] = int16(v)
	}
}

// lowCompensation returns the next correction of the mask at low frequencies.
//
// Parameters:
//   - last: the last correction.
//   - level, next: the levels of this band and the next one.
//   - rise: the correction if the next level is much higher.
func lowCompensation(last, level, next, rise int) int {
	switch {
	case level+256 == next:
		return rise
	case level > next:
		return max(last-64, 0)
	}
	return last
}

// mask is the second stage.
//
// Parameters:
//   - dst: the mask of each critical band.
//   - levels: the levels of the bands.
//   - start, end: the limits of the frequencies.
//   - fastGain: the gain for the present channel.
//   - isLow: true for the low-frequency channel.
//   - d: the corrections.
func (a *allocation) mask(dst, levels *[criticalBands]int16, start, end, fastGain int, isLow bool, d *deltas) error {
	if end <= 0 {
		return fmt.Errorf("a channel has no frequencies: %w", avutil.ErrInvalidData)
	}
	var excitation [criticalBands]int16
	first, last := int(bandOf[start]), int(bandOf[end-1])+1
	band, fast, slow := first, a.couplingFastLeak<<8+768, a.couplingSlowLeak<<8+768
	if first == 0 {
		band, fast, slow = a.exciteLow(&excitation, levels, min(last, 22), fastGain, isLow)
	}
	for ; band < last; band++ {
		level := int(levels[band])
		fast = max(fast-a.fastDecay, level-fastGain)
		slow = max(slow-a.slowDecay, level-a.slowGain)
		excitation[band] = int16(max(fast, slow))
	}
	for band := first; band < last; band++ {
		if over := a.decibelsPerBit - int(levels[band]); over > 0 {
			excitation[band] += int16(over >> 2)
		}
		dst[band] = max(int16(hearingThresholds[band>>a.rateShift][a.rateCode]), excitation[band])
	}
	if d.mode == deltaReuse || d.mode == deltaNew {
		return d.apply(dst, first)
	}
	return nil
}

// exciteLow calculates the excitation of the low bands.
//
// Parameters:
//   - dst: the excitation of each band.
//   - levels: the levels of the bands.
//   - end: the band after the last one, not more than 22.
//   - fastGain, isLow: refer to mask.
//
// The results are the next band, and the levels to which the excitation decreased with the fast and the slow decay.
func (a *allocation) exciteLow(dst, levels *[criticalBands]int16, end, fastGain int, isLow bool) (band, fast, slow int) {
	compensation := 0
	start := 7
	for band := range 7 {
		level, next := int(levels[band]), int(levels[band+1])
		isLast := isLow && band == 6 // The low-frequency channel has no next band.
		if !isLast {
			compensation = lowCompensation(compensation, level, next, 384)
		}
		fast, slow = level-fastGain, level-a.slowGain
		dst[band] = int16(fast - compensation)
		if band >= 2 && !isLast && level <= next {
			start = band + 1
			break
		}
	}
	for band := start; band < end; band++ {
		level, next := int(levels[band]), int(levels[band+1])
		switch {
		case isLow && band == 6:
		case band < 7:
			compensation = lowCompensation(compensation, level, next, 384)
		case band < 20:
			compensation = lowCompensation(compensation, level, next, 320)
		default:
			compensation = max(compensation-128, 0)
		}
		fast = max(fast-a.fastDecay, level-fastGain)
		slow = max(slow-a.slowDecay, level-a.slowGain)
		dst[band] = int16(max(fast-compensation, slow))
	}
	return 22, fast, slow
}

// apply corrects a mask.
//
// Parameters:
//   - mask: the mask.
//   - band: the first critical band of the channel.
func (d *deltas) apply(mask *[criticalBands]int16, band int) error {
	for i := range d.count {
		band += int(d.offsets[i])
		length := int(d.lengths[i])
		if band+length > criticalBands || band == criticalBands {
			return fmt.Errorf("a correction of the bit allocation is out of range: %w", avutil.ErrInvalidData)
		}
		delta := int16(d.values[i]) - 4
		if delta >= 0 {
			delta++
		}
		for range length {
			mask[band] += delta * 128
			band++
		}
	}
	return nil
}

// point is the third stage.
//
// Parameters:
//   - dst: the pointer for each frequency.
//   - mask: the mask of each critical band.
//   - levels: the level of each frequency.
//   - start, end: the limits of the frequencies.
//   - offset: the ratio of the signal to the noise.
//   - floor: the lowest mask.
//   - table: the pointer for each distance.
func point(dst *[blockSize]uint8, mask *[criticalBands]int16, levels *[blockSize]int16, start, end, offset, floor int, table *[64]uint8) {
	if offset == -960 {
		*dst = [blockSize]uint8{} // This value means that no mantissa has bits.
		return
	}
	for i := start; i < end; {
		band := bandOf[i]
		m := max(int(mask[band])-offset-floor, 0)&0x1FE0 + floor
		for limit := min(int(bandStarts[band+1]), end); i < limit; i++ {
			dst[i] = table[min(max((int(levels[i])-m)>>5, 0), 63)]
		}
	}
}
