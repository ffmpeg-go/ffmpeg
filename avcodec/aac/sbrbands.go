// Frequency bands for spectral band replication in AAC
// Copyright (c) 2008-2009 Robert Swain ( rob opendot cl )
// Copyright (c) 2009-2010 Alex Converse <alex.converse@gmail.com>
// Copyright (c) 2013 MIPS Technologies, Inc., California.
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

// Ported to Go from libavcodec/aacsbr_template.c in FFmpeg 9.1.

package aac

import (
	"fmt"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// replicationBands is the number of frequency bands of the filter banks. The decoder reads the low bands from the usual
// stream and makes the high bands from them.
const replicationBands = 64

// spectrumParameters contains the values in the stream that set the limits of the bands. Each change of them starts the
// replication again.
type spectrumParameters struct {
	start, stop  int
	crossover    int // The number of groups of bands at the start that the replication does not use.
	bandsPerPart int // Zero for groups with the same width. Other values select the number of groups in an octave.
	isAltered    bool
	noiseBands   int // The number of noise bands in an octave.
}

// noSpectrum is different from all parameters in a stream.
var noSpectrum = spectrumParameters{start: -1}

// bandMath contains the calculations for the bands that need logarithms. The results of the floating-point decoder and the
// fixed-point decoder can be different.
type bandMath interface {
	// split divides a range into bands whose limits have the same ratio.
	//
	// Parameters:
	//   - widths: gets the width of each band.
	//   - start, stop: the limits of the range.
	split(widths []int, start, stop int)

	// octaves returns the number of octaves between two bands, multiplied by a factor.
	//
	// Parameters:
	//   - start, stop: the bands.
	//   - factor: the factor.
	//   - isAltered: true to divide the result by 1.3.
	octaves(start, stop, factor int, isAltered bool) int

	// isWide tells if the distance between two bands is sufficient for a band of the limiter.
	//
	// Parameters:
	//   - start, stop: the bands.
	//   - mode: the number of limiter bands in an octave: 1, 2 or 3 for 1.2, 2 or 3 bands.
	isWide(start, stop, mode int) bool
}

// patch is a group of low bands that the decoder copies to higher bands.
type patch struct{ start, count int }

// bandLimits contains the limits of all bands. The first index of the arrays with two rows is 0 for the low frequency
// resolution, and 1 for the high one.
type bandLimits struct {
	first, last int // The first band of the replication, and the end of the last band, before the parameter crossover.

	master      [50]int
	masterCount int

	limits      [2][50]int
	counts      [2]int
	noise       [6]int
	noiseCount  int
	limiter     [32]int
	limiterSize int

	patches    [6]patch
	patchCount int

	// These are the first band that the decoder replaces, and the number of these bands. The first entry is for the last frame.
	start, count [2]int
}

// find calculates the limits.
//
// Parameters:
//   - math: the calculations.
//   - p: the parameters.
//   - rate: the output sample rate.
//   - limiterMode: refer to makeLimiter.
func (b *bandLimits) find(math bandMath, p *spectrumParameters, rate, limiterMode int) error {
	if err := b.findRange(math, p, rate); err != nil {
		return err
	}
	var err error
	if p.bandsPerPart == 0 {
		err = b.makeEqual(p)
	} else {
		err = b.makeRatios(math, p)
	}
	if err != nil {
		return err
	}
	return b.derive(math, p, rate, limiterMode)
}

// errBands shows that the limits of the bands are not correct.
var errBands = fmt.Errorf("invalid bands for the spectral band replication: %w", avutil.ErrInvalidData)

// findRange finds the first and the last band.
//
// Parameters: refer to find.
func (b *bandLimits) findRange(math bandMath, p *spectrumParameters, rate int) error {
	var row, lowest, most int
	switch rate {
	case 16000:
		row = 0
	case 22050:
		row = 1
	case 24000:
		row = 2
	case 32000:
		row = 3
	case 44100, 48000, 64000:
		row = 4
	case 88200, 96000, 128000, 176400, 192000:
		row = 5
	default:
		return fmt.Errorf("the sample rate %d is not possible for spectral band replication: %w", rate, avutil.ErrInvalidData)
	}
	switch {
	case rate < 32000:
		lowest = 3000
	case rate < 64000:
		lowest = 4000
	default:
		lowest = 5000
	}
	b.first = (lowest<<7+rate/2)/rate + int(startBands[row][p.start])
	switch p.stop {
	case 14:
		b.last = 2 * b.first
	case 15:
		b.last = 3 * b.first
	default:
		b.last = (lowest<<8 + rate/2) / rate
		var widths [13]int
		math.split(widths[:], b.last, replicationBands)
		slices.Sort(widths[:])
		for _, width := range widths[:p.stop] {
			b.last += width
		}
	}
	b.last = min(b.last, replicationBands)

	switch {
	case rate <= 32000:
		most = 48
	case rate == 44100:
		most = 35
	default:
		most = 32
	}
	if count := b.last - b.first; count < 0 || count > most {
		return errBands
	}
	return nil
}

// setMaster sets the limits of the groups of bands.
//
// Parameters:
//   - widths: the widths of the groups. All must be positive.
//   - crossover: refer to spectrumParameters.
func (b *bandLimits) setMaster(widths []int, crossover int) error {
	if len(widths) == 0 || crossover >= len(widths) {
		return errBands
	}
	b.masterCount = len(widths)
	b.master[0] = b.first
	for i, width := range widths {
		b.master[i+1] = b.master[i] + width
	}
	return nil
}

// makeEqual makes groups that have one or two bands.
//
// Parameters:
//   - p: the parameters.
func (b *bandLimits) makeEqual(p *spectrumParameters) error {
	width, total := 1, b.last-b.first
	count := total / 2 * 2
	if p.isAltered {
		width = 2
		count = (total + 2) / 4 * 2
	}
	var widths [50]int
	for i := range count {
		widths[i] = width
	}
	if count > 0 {
		switch difference := total - count*width; {
		case difference < 0:
			widths[0]--
			if difference < -1 {
				widths[1]--
			}
		case difference > 0:
			widths[count-1]++
		}
	}
	return b.setMaster(widths[:count], p.crossover)
}

// makeRatios makes groups whose limits have the same ratio.
//
// Parameters: refer to find.
func (b *bandLimits) makeRatios(math bandMath, p *spectrumParameters) error {
	const half = 49 // The largest number of groups in one part.
	factor := 7 - p.bandsPerPart
	middle, hasTwoParts := b.last, 49*b.last > 110*b.first
	if hasTwoParts {
		middle = 2 * b.first
	}
	count := 2 * math.octaves(b.first, middle, factor, false)
	if count <= 0 || count > half {
		return errBands
	}
	var widths [2 * half]int
	low := widths[:count]
	math.split(low, b.first, middle)
	slices.Sort(low)
	if low[0] <= 0 {
		return errBands
	}
	if hasTwoParts {
		more := 2 * math.octaves(middle, b.last, factor, p.isAltered)
		if more < 0 || count+more >= len(b.master) {
			return errBands
		}
		high := widths[count:][:more]
		if more > 0 {
			math.split(high, middle, b.last)
			slices.Sort(high)
			if largest := low[count-1]; high[0] < largest {
				change := min(largest-high[0], (high[more-1]-high[0])>>1)
				high[0] += change
				high[more-1] -= change
				slices.Sort(high)
			}
			if high[0] <= 0 {
				return errBands
			}
		}
		count += more
	}
	return b.setMaster(widths[:count], p.crossover)
}

// derive makes the other limits from the limits of the groups.
//
// Parameters: refer to find.
func (b *bandLimits) derive(math bandMath, p *spectrumParameters, rate, limiterMode int) error {
	high := b.limits[1][:]
	b.counts[1] = b.masterCount - p.crossover
	b.counts[0] = (b.counts[1] + 1) / 2
	copy(high, b.master[p.crossover:b.masterCount+1])
	b.start[1], b.count[1] = high[0], high[b.counts[1]]-high[0]
	if b.start[1]+b.count[1] > replicationBands || b.start[1] > replicationBands/2 {
		return errBands
	}
	low, isOdd := b.limits[0][:], b.counts[1]&1
	low[0] = high[0]
	for i := 1; i <= b.counts[0]; i++ {
		low[i] = high[2*i-isOdd]
	}
	b.noiseCount = max(1, math.octaves(b.start[1], b.last, p.noiseBands, false))
	if b.noiseCount >= len(b.noise) {
		b.noiseCount = 1
		return errBands
	}
	b.noise[0] = low[0]
	for i, at := 1, 0; i <= b.noiseCount; i++ {
		at += (b.counts[0] - at) / (b.noiseCount + 1 - i)
		b.noise[i] = low[at]
	}
	if err := b.makePatches(rate); err != nil {
		return err
	}
	b.makeLimiter(math, limiterMode)
	return nil
}

// makePatches finds the low bands that are the source of the high bands.
//
// Parameters:
//   - rate: the output sample rate.
func (b *bandLimits) makePatches(rate int) error {
	start, end := b.start[1], b.start[1]+b.count[1]
	goal := (1000<<11 + rate/2) / rate // The band for 16 kHz.
	group := b.masterCount
	if goal < end {
		group = slices.IndexFunc(b.master[:], func(limit int) bool { return limit >= goal })
	}
	b.patchCount = 0
	source, target := b.first, start // The end of the source and the start of the target.
	lastGroup, lastSource := -1, -1
	for band := 0; band != end; {
		if group == lastGroup && source == lastSource || b.patchCount == len(b.patches) {
			return errBands
		}
		lastGroup, lastSource = group, source
		isOdd := 0
		for i := group; i == group || band > b.first-1+source-isOdd; i-- {
			band = b.master[i]
			isOdd = (band + b.first) & 1
		}
		if count := band - target; count > 0 {
			b.patches[b.patchCount] = patch{b.first - isOdd - count, count}
			b.patchCount++
			source, target = band, band
		} else {
			source = start
		}
		if b.master[group]-band < 3 {
			group = b.masterCount
		}
	}
	if b.patchCount > 1 && b.patches[b.patchCount-1].count < 3 {
		b.patchCount--
	}
	return nil
}

// makeLimiter makes the bands in which the decoder limits the gains.
//
// Parameters:
//   - math: the calculations.
//   - mode: refer to bandMath, or zero for one band.
func (b *bandLimits) makeLimiter(math bandMath, mode int) {
	low := b.limits[0][:b.counts[0]+1]
	if mode == 0 {
		b.limiter[0], b.limiter[1], b.limiterSize = low[0], low[len(low)-1], 1
		return
	}
	var borders [7]int
	borders[0] = b.start[1]
	for i, p := range b.patches[:b.patchCount] {
		borders[i+1] = borders[i] + p.count
	}
	isBorder := func(band int) bool { return slices.Contains(borders[:b.patchCount+1], band) }

	// The limits are those of the low resolution and the borders of the patches, without the ones that are too near to others.
	list := append(b.limiter[:0], low...)
	if b.patchCount > 1 {
		list = append(list, borders[1:b.patchCount]...)
	}
	slices.Sort(list[:b.patchCount+b.counts[0]])
	last := 0
	for _, band := range list[1 : b.patchCount+b.counts[0]] {
		switch {
		case math.isWide(list[last], band, mode):
			last++
			list[last] = band
		case band == list[last] || !isBorder(band):
		case !isBorder(list[last]):
			list[last] = band
		default:
			last++
			list[last] = band
		}
	}
	b.limiterSize = last
}

// read reads the parameters of the bands.
//
// Parameters:
//   - r: the stream.
//   - hasCrossover: true if the stream contains the crossover at this position.
//
// The result tells that more parameters are in the stream.
func (p *spectrumParameters) read(r *bitio.Reader, hasCrossover bool) (hasMore bool) {
	p.start, p.stop = int(r.Bits(4)), int(r.Bits(4))
	if hasCrossover {
		p.crossover = int(r.Bits(3))
	}
	r.Skip(2)
	hasBands, hasMore := r.Flag(), r.Flag()
	p.bandsPerPart, p.isAltered, p.noiseBands = 2, true, 2
	if hasBands {
		p.bandsPerPart, p.isAltered, p.noiseBands = int(r.Bits(2)), r.Flag(), int(r.Bits(2))
	}
	return hasMore
}
