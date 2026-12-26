// Filters of the SILK decoder
// Copyright (c) 2012 Andrew D'Addesio
// Copyright (c) 2013-2014 Mozilla Corporation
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

// Ported to Go from libavcodec/opus/silk.c in FFmpeg 9.1.

package opus

import (
	"math"
	"math/bits"
	"slices"
)

// silkFilterTables contains the tables for the filters of a bandwidth.
type silkFilterTables struct {
	order       int
	step        int // The size of the unit of the second indexes.
	models      func(first int) []uint8
	predictions func(first, i int) uint8
	codebook    func(first int) []uint8
	divisors    func(first int) []uint16
	spacing     []uint16
	positions   []uint8 // The order for the calculation of the polynomials.
}

// silkFilterSets contains the tables for the narrow bands and for the wide band.
var silkFilterSets = [2]silkFilterTables{
	{
		order: 10, step: 11796, spacing: silkSpacingNarrow, positions: silkOrderNarrow,
		models:      func(first int) []uint8 { return silkModelsNarrow[first][:] },
		predictions: func(first, i int) uint8 { return silkPredictionNarrow[silkPredictionSetNarrow[first][i]][i] },
		codebook:    func(first int) []uint8 { return silkCodebookNarrow[first][:] },
		divisors:    func(first int) []uint16 { return silkWeightsNarrow[first][:] },
	},
	{
		order: 16, step: 9830, spacing: silkSpacingWide, positions: silkOrderWide,
		models:      func(first int) []uint8 { return silkModelsWide[first][:] },
		predictions: func(first, i int) uint8 { return silkPredictionWide[silkPredictionSetWide[first][i]][i] },
		codebook:    func(first int) []uint8 { return silkCodebookWide[first][:] },
		divisors:    func(first int) []uint16 { return silkWeightsWide[first][:] },
	},
}

// readFilters reads the frequencies that describe the spectrum, and calculates the filters.
//
// Parameters:
//   - c: the channel.
//   - f: the frame.
func (s *silkDecoder) readFilters(c *silkChannel, f *silkFrame) {
	wide, voice := 0, f.signal>>1
	if s.bandwidth == wideBand {
		wide = 1
	}
	t := &silkFilterSets[wide]
	frequencies := s.readFrequencies(t, s.symbol(0, silkModelLSF1[wide][voice]))
	separateFrequencies(frequencies[:t.order], t.spacing)

	// The first two subframes can have a filter between the last one and the present one.
	f.interpolated = 4
	if s.subframes == 4 {
		if factor := s.symbol(0, silkModelInterpolation); c.isCoded {
			f.interpolated = factor
		}
	}
	f.filter = f.filterMemory[0][:t.order]
	switch f.interpolated {
	case 4:
	case 0:
		f.firstFilter = f.filterMemory[1][:t.order]
		copy(f.firstFilter, c.filter[:])
	default:
		f.firstFilter = f.filterMemory[1][:t.order]
		var between [silkMaxOrder]int16
		for i, last := range c.frequencies[:t.order] {
			between[i] = last + int16((int(frequencies[i])-int(last))*f.interpolated>>2)
		}
		t.calculateFilter(f.firstFilter, &between)
	}
	t.calculateFilter(f.filter, &frequencies)
	copy(c.frequencies[:], frequencies[:t.order])
	copy(c.filter[:], f.filter)
}

// readFrequencies reads the frequencies.
//
// Parameters:
//   - t: the tables.
//   - first: the first index.
func (s *silkDecoder) readFrequencies(t *silkFilterTables, first int) (frequencies [silkMaxOrder]int16) {
	var indexes [silkMaxOrder]int
	for i, model := range t.models(first) {
		index := s.symbol(0, silkModelLSF2[model]) - 4
		if index == -4 {
			index -= s.symbol(0, silkModelLSF2Extension)
		} else if index == 4 {
			index += s.symbol(0, silkModelLSF2Extension)
		}
		indexes[i] = index
	}
	codebook, divisors := t.codebook(first), t.divisors(first)
	residual := 0
	for i := t.order - 1; i >= 0; i-- {
		value := indexes[i] * 1024
		if value < 0 {
			value += 102
		} else if value > 0 {
			value -= 102
		}
		value = int(int16(value * t.step >> 16))
		if i+1 < t.order {
			value = int(int16(value + residual*int(t.predictions(first, i))>>8))
		}
		residual = value
		frequencies[i] = int16(min(max(int(codebook[i])*128+value*16384/int(divisors[i]), 0), math.MaxInt16))
	}
	return frequencies
}

// separateFrequencies makes sure that the distances between the frequencies are sufficient. Only then the filter is stable.
//
// Parameters:
//   - v: the frequencies.
//   - spacing: the smallest distances.
func separateFrequencies(v []int16, spacing []uint16) {
	const end = 1 << 15
	order := len(v)
	for range 20 {
		// Find the pair with the largest error.
		worst, position := 0, 0
		for i := range order + 1 {
			low, high := 0, end
			if i > 0 {
				low = int(v[i-1])
			}
			if i < order {
				high = int(v[i])
			}
			if d := high - low - int(spacing[i]); d < worst {
				worst, position = d, i
			}
		}
		if worst == 0 {
			return
		}
		switch position {
		case 0:
			v[0] = int16(spacing[0])
		case order:
			v[order-1] = int16(end - int(spacing[order]))
		default:
			// Move both frequencies away from their center.
			half := int(spacing[position] >> 1)
			low, high := half, end-half
			for _, d := range spacing[:position] {
				low += int(d)
			}
			for _, d := range spacing[position+1 : order+1] {
				high -= int(d)
			}
			center := (int(v[position-1]) + int(v[position]) + 1) >> 1
			center = min(high, max(low, center))
			v[position-1] = int16(center - half)
			v[position] = int16(int(v[position-1]) + int(spacing[position]))
		}
	}

	// This method is always successful, but the errors are larger.
	slices.Sort(v)
	v[0] = max(v[0], int16(spacing[0]))
	for i := 1; i < order; i++ {
		v[i] = max(v[i], int16(min(int(v[i-1])+int(spacing[i]), math.MaxInt16)))
	}
	v[order-1] = min(v[order-1], int16(end-int(spacing[order])))
	for i := order - 2; i >= 0; i-- {
		v[i] = min(v[i], int16(int(v[i+1])-int(spacing[i+1])))
	}
}

// shiftRounded returns the product of two numbers without the low bits.
//
// Parameters:
//   - a, b: the numbers.
//   - shift: the number of bits to remove.
func shiftRounded(a, b int64, shift int) int64 { return (a*b>>(shift-1) + 1) >> 1 }

// polynomial multiplies factors of the second degree.
//
// Parameters:
//   - p: the function fills it with the first half of the coefficients. The polynomial is symmetrical.
//   - factors: the coefficients of the factors. The function uses each second one.
func polynomial(p, factors []int32) {
	p[0], p[1] = 1<<16, -factors[0]
	for i := 1; i < len(p)-1; i++ {
		factor := int64(factors[2*i])
		p[i+1] = p[i-1]*2 - int32(shiftRounded(factor, int64(p[i]), 16))
		for j := i; j > 1; j-- {
			p[j] += p[j-2] - int32(shiftRounded(factor, int64(p[j-1]), 16))
		}
		p[1] -= int32(factor)
	}
}

// expandBandwidth multiplies the coefficients by the powers of a number that is smaller than 1. This makes the peaks of the
// spectrum wider.
//
// Parameters:
//   - a: the coefficients.
//   - factor: the number with 16 bits after the point.
func expandBandwidth(a []int32, factor uint32) {
	power := factor
	for i, v := range a {
		a[i] = int32(shiftRounded(int64(v), int64(power), 16))
		power = (factor*power + 1<<15) >> 16
	}
}

// calculateFilter converts the frequencies to the coefficients of the filter.
//
// Parameters:
//   - filter: the function fills it.
//   - frequencies: the frequencies.
func (t *silkFilterTables) calculateFilter(filter []float32, frequencies *[silkMaxOrder]int16) {
	order := t.order
	var cosines [silkMaxOrder]int32
	for i, v := range frequencies[:order] {
		index, fraction := v>>8, int32(v&255)
		low := int32(silkCosine[index])
		cosines[t.positions[i]] = (low*256 + (int32(silkCosine[index+1])-low)*fraction + 4) >> 3
	}
	var p, q [silkMaxOrder/2 + 1]int32
	polynomial(p[:order/2+1], cosines[:])
	polynomial(q[:order/2+1], cosines[1:])
	var long [silkMaxOrder]int32 // The coefficients with 17 bits after the point.
	for i := range order / 2 {
		sum, difference := p[i+1]+p[i], q[i+1]-q[i]
		long[i], long[order-1-i] = -difference-sum, difference-sum
	}

	// Make the coefficients so small that they fit in 16 bits.
	a := long[:order]
	var short [silkMaxOrder]int16 // The coefficients with 12 bits after the point.
	round := func() {
		for i, v := range a {
			short[i] = int16((v + 16) >> 5)
		}
	}
	isSmall := false
	for range 10 {
		// The standard uses the largest coefficient. But FFmpeg always uses the first one.
		largest := (uint32(max(a[0], -a[0])) + 16) >> 5
		if isSmall = largest <= math.MaxInt16; isSmall {
			break
		}
		largest = min(largest, 163838)
		expandBandwidth(a, 65470-(largest-math.MaxInt16)<<14/(largest>>2))
	}
	if isSmall {
		round()
	} else {
		for i, v := range a {
			short[i] = int16(min(max((v+16)>>5, math.MinInt16), math.MaxInt16))
			a[i] = int32(short[i]) << 5
		}
	}
	for i := 1; i <= 16 && !isStable(short[:order]); i++ {
		expandBandwidth(a, 1<<16-1<<i)
		round()
	}
	for i := range filter {
		filter[i] = float32(short[i]) / 4096
	}
}

// isStable tells if the output of a filter does not grow without a limit.
//
// Parameters:
//   - filter: the coefficients with 12 bits after the point.
func isStable(filter []int16) bool {
	var rows [2][silkMaxOrder]int32
	sum := 0
	last := len(filter) - 1
	for i, v := range filter {
		sum += int(v)
		rows[1-last&1][i] = int32(v) << 12
	}
	if sum >= 4096 {
		return false
	}
	// high returns the high half of a product.
	high := func(a, b int32) int32 { return int32(int64(a) * int64(b) >> 32) }
	inverseGain := int32(1 << 30)
	for k := last; ; k-- {
		// Remove one coefficient in each step. The reflection coefficient must be smaller than 1.
		row, next := &rows[1-k&1], &rows[k&1]
		if v := row[k]; max(v, -v) > 16773022 {
			return false
		}
		reflection := -row[k] << 7
		divisor := 1<<30 - high(reflection, reflection)
		inverseGain = high(inverseGain, divisor) << 2
		if k == 0 {
			return inverseGain >= 107374
		}
		// Calculate the inverse of the divisor.
		size := bits.Len32(uint32(divisor))
		gain := (1<<29 - 1) / (divisor >> (size - 15))
		err := 1<<29 - int32(int64(divisor<<(31-size))*int64(gain)>>16)
		gain = gain<<16 + err*gain>>13
		for j := range k {
			product := shiftRounded(int64(row[k-j-1]), int64(reflection), 31)
			x := min(max(int64(row[j])-int64(int32(product)), math.MinInt32), math.MaxInt32)
			v := shiftRounded(x, int64(gain), size)
			if v < math.MinInt32 || v > math.MaxInt32 {
				return false
			}
			next[j] = int32(v)
		}
	}
}
