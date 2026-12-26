// Temporal noise shaping of the AAC encoder
// Copyright (C) 2015 Rostislav Pehlivanov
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

// Ported to Go from libavcodec/aacenc_tns.c in FFmpeg 9.1.

package aac

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/lpc"
)

const (
	// lowestGain and highestGain are the limits for the gain that the linear prediction promises. A larger gain comes from a
	// filter that is almost not stable.
	lowestShapingGain  = 1.4
	highestShapingGain = 6

	// smallestEnergy prevents a division by zero.
	smallestEnergy = 1e-9
)

// shapedBands returns the number of bands that the filters can change. Bands with noise do not have filters.
//
// Parameters:
//   - limit: the largest result.
func (c *codedChannel) shapedBands(limit int) int {
	limit = min(limit, c.shaped)
	for w := range c.spans {
		for b := range limit {
			if c.kinds[w*bandStride+b] == bandNoise {
				limit = b
				break
			}
		}
	}
	return limit
}

// weightSpectrum divides coefficients by the threshold of their band.
//
// Parameters:
//   - dst: the output. It starts with the coefficients of the first band.
//   - c: the channel.
//   - heard: the results of the psychoacoustic model.
//   - window: the window.
//   - first, last: the first band, and the band after the last one.
func weightSpectrum(dst []float32, c *codedChannel, heard *bandTable[audibility], window, first, last int) {
	level := func(b int) float32 {
		return root(maximum(heard[window*bandStride+b].threshold, 0) / float32(max(c.width(b), 1)))
	}
	lowest := float32(0)
	for b := first; b < last; b++ {
		lowest = maximum(lowest, level(b))
	}
	lowest = maximum(float32(lowest*0.01), smallestEnergy)
	offset := int(c.starts[first])
	for b := first; b < last; b++ {
		weight := 1 / maximum(level(b), lowest)
		for k := int(c.starts[b]); k < int(c.starts[b+1]); k++ {
			dst[k-offset] = c.coefficients[window*shortStride+k] * weight
		}
	}
}

// predictor contains the coefficients of a filter that the decoder uses.
type predictor []float32

// fit finds the filter for coefficients and returns its predictor. The result is nil if a filter does not help.
//
// Parameters:
//   - f: gets the filter. Its order must have a value.
//   - e: the encoder.
//   - spectrum: the weighted coefficients.
//   - window: the window function, or nil.
func (f *noiseFilter) fit(e *encoder, spectrum []float32, window []float64) predictor {
	var found [shapingLimit]float64
	reflections := found[:f.order]
	gain := e.prediction.ReflectionFloat(reflections, spectrum, window)
	if !(float32(gain) >= lowestShapingGain && float32(gain) <= highestShapingGain) {
		return nil
	}
	const resolution = 1 // The coefficients have 4 bits.
	for i, v := range reflections {
		best, smallest := 0, float32(math.Inf(1))
		for j, value := range shapingCoefficients[resolution] {
			difference := float32(-v) - value
			if square := difference * difference; square < smallest {
				best, smallest = j, square
			}
		}
		f.symbols[i], f.reflections[i] = uint8(best), shapingCoefficients[resolution][best]
	}
	return f.predictor()
}

// hannWindow returns the window function of Hann. The encoder keeps the results, because it uses only a few lengths.
//
// Parameters:
//   - length: the number of coefficients.
func (e *encoder) hannWindow(length int) []float64 {
	window := e.hann[length]
	if window == nil {
		window = lpc.Hann(length)
		e.hann[length] = window
	}
	return window
}

// predictor returns the coefficients of the filter in the decoder.
func (f *noiseFilter) predictor() predictor {
	p := append(predictor(nil), f.reflections[:f.order]...)
	toPredictor(p)
	return p
}

// energies returns the energies of coefficients before and after the filter.
//
// Parameters:
//   - spectrum: the coefficients.
//   - isDown: true to filter from the highest coefficient to the lowest one.
func (p predictor) energies(spectrum []float32, isDown bool) (before, after float32) {
	var filtered [1024]float32
	out := filtered[:len(spectrum)]
	copy(out, spectrum)
	p.filter(out, spectrum, isDown)
	return energy(spectrum), energy(out)
}

// filter adds the prediction to coefficients.
//
// Parameters:
//   - dst: the coefficients that the function changes.
//   - src: the same coefficients before the change.
//   - isDown: true to filter from the highest coefficient to the lowest one.
func (p predictor) filter(dst, src []float32, isDown bool) {
	at, step := 0, 1
	if isDown {
		at, step = len(dst)-1, -1
	}
	for m := range dst {
		sum := dst[at]
		for i := range min(m, len(p)) {
			sum += float32(p[i] * src[at-(i+1)*step])
		}
		dst[at] = sum
		at += step
	}
}

// findFilters selects the filters for a channel.
//
// Parameters:
//   - c: the channel.
//   - channel: the number of the channel.
func (e *encoder) findFilters(c *codedChannel, channel int) {
	c.shaper = noiseShaper{}
	from := int(shapedFromLong[e.rateIndex])
	if c.isShort() {
		from = int(shapedFromShort[e.rateIndex])
	}
	limit := c.shapedBands(c.coded)
	first, last := min(from, limit), min(c.bands, limit)
	if c.starts[last] <= c.starts[first] {
		return
	}
	if c.isShort() {
		e.findShortFilters(c, channel, from)
		return
	}
	heard := &e.model.channels[channel].result
	early, late := energy(c.windowed[:1024]), energy(c.windowed[1024:])
	isDown := early > late
	switch c.sequence {
	case longStop:
		isDown = true
	case longStart:
		isDown = false
	}
	const order = 6
	s := &c.shaper
	top, count := c.bands, last-first
	for i := range s.filters[0] {
		f := &s.filters[0][i]
		f.bands = count / 2
		if i == 1 {
			f.bands = count - count/2
		}
		bottom := max(0, top-f.bands)
		low, high := min(bottom, limit), min(top, limit)
		top = bottom
		length := int(c.starts[high]) - int(c.starts[low])
		if length <= 2*order {
			continue
		}
		var weighted [1024]float32
		weightSpectrum(weighted[:], c, heard, 0, low, high)
		candidate := noiseFilter{bands: f.bands, order: order, isDown: isDown}
		p := candidate.fit(e, weighted[:length], e.hannWindow(length))
		if p == nil {
			continue
		}
		before, after := p.energies(weighted[:length], isDown)
		if !(before < float32(lowestShapingGain*maximum(after, smallestEnergy))) {
			*f = candidate
			s.isUsed = true
		}
	}
	if s.isUsed {
		s.counts[0] = len(s.filters[0])
	}
}

// findShortFilters selects one filter for each group of short windows. The windows of a group have the same scale factors, thus
// different filters would remove some windows.
//
// Parameters:
//   - c: the channel.
//   - channel: the number of the channel.
//   - from: the first band that a filter can change.
func (e *encoder) findShortFilters(c *codedChannel, channel, from int) {
	const order = shapingLimit
	limit := c.coded
	if limit == 0 {
		limit = c.bands
	}
	limit = c.shapedBands(limit)
	first, last := min(from, limit), min(c.bands, limit)
	length := int(c.starts[last]) - int(c.starts[first])
	if length <= 2*order {
		return
	}
	s := &c.shaper
	bar := e.shapingBar(channel)
	for w, count := range c.spans {
		var weighted [1024]float32
		for i := range count {
			weightSpectrum(weighted[i*length:], c, &e.model.channels[channel].result, w+i, first, last)
		}
		f := noiseFilter{bands: last - first, order: order}
		p := f.fit(e, weighted[:length*count], nil)
		if p == nil {
			continue
		}
		lowest := float32(math.MaxFloat32)
		for i := range count {
			before, after := p.energies(weighted[i*length:][:length], false)
			lowest = minimum(lowest, before/maximum(after, smallestEnergy))
		}
		if lowest < bar {
			continue
		}
		for i := range count {
			s.counts[w+i], s.filters[w+i][0] = 1, f
		}
		s.isUsed = true
	}
	if e.ratio != nil {
		e.ratio.wasShaped[channel] = s.isUsed
	}
}

// shapingBar returns the smallest gain for which the encoder uses a filter in short windows.
//
// Parameters:
//   - channel: the number of the channel.
func (e *encoder) shapingBar(channel int) float32 {
	const usual = 3.2
	switch {
	case e.ratio == nil || !e.ratio.wasShort:
		return usual
	case e.ratio.wasShaped[channel]:
		return usual * 0.5
	}
	return float32(usual) * 1.8
}

// applyFilters filters the coefficients of a channel.
//
// Parameters:
//   - c: the channel.
func (e *encoder) applyFilters(c *codedChannel) {
	if !c.shaper.isUsed {
		return
	}
	limit := c.shapedBands(c.coded)
	source := c.coefficients
	for w := range c.windows {
		bottom := c.bands
		for i := range c.shaper.counts[w] {
			f := &c.shaper.filters[w][i]
			top := bottom
			bottom = max(0, top-f.bands)
			low, high := w*shortStride+int(c.starts[min(bottom, limit)]), w*shortStride+int(c.starts[min(top, limit)])
			if f.order != 0 && low < high {
				f.predictor().filter(c.coefficients[low:high], source[low:high], f.isDown)
			}
		}
	}
}

// write writes the filters.
//
// Parameters:
//   - w: the output.
//   - windows: the number of windows.
func (s *noiseShaper) write(w *bitio.Writer, windows int) {
	less := 0 // The number of bits that the fields of short windows do not have.
	if windows == shortWindows {
		less = 1
	}
	for window := range windows {
		w.Bits(2-less, uint32(s.counts[window]))
		if s.counts[window] == 0 {
			continue
		}
		w.Bits(1, 1) // The coefficients have 4 bits.
		for i := range s.counts[window] {
			f := &s.filters[window][i]
			w.Bits(6-2*less, uint32(f.bands))
			w.Bits(5-2*less, uint32(f.order))
			if f.order == 0 {
				continue
			}
			w.Flag(f.isDown)
			// If all numbers are small, the highest bit of each coefficient is not necessary.
			isCompressed := true
			for _, v := range f.symbols[:f.order] {
				isCompressed = isCompressed && (v < 4 || v > 11)
			}
			w.Flag(isCompressed)
			for _, v := range f.symbols[:f.order] {
				if isCompressed {
					w.Bits(3, uint32(v&7))
				} else {
					w.Bits(4, uint32(v))
				}
			}
		}
	}
}
