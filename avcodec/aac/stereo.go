// Parametric stereo in AAC
// Copyright (c) 2010 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aacps.c and libavcodec/aacpsdsp_template.c in FFmpeg 9.1.

package aac

import "math"

const (
	maxHybridBands = 91
	longDelay      = 14 // The number of samples that some bands are late.
	filterDelay    = 2  // The number of samples before the all-pass filters.
	maxLinkDelay   = 5
	hybridTaps     = 13
	hybridOverlap  = hybridTaps/2 + maxColumns
	hybridInputs   = 5 // The number of bands that the hybrid filters divide.
)

// hybridLayout contains the numbers of the hybrid bands. The hybrid filters divide only the lowest bands. The bands are in
// groups, which have the same parameters.
type hybridLayout struct {
	bands      int
	groups     int
	phased     int // The number of groups with phases.
	filtered   int // The number of bands with all-pass filters.
	delayed    int // The end of the bands with a long delay. The other bands have a delay of one sample.
	decayStart int // After this band, the all-pass filters become weaker.
	divided    int // The number of bands that the hybrid filters divide.
}

// hybridLayouts contains the layouts for 20 groups and for 34 groups.
var hybridLayouts = [2]hybridLayout{
	{bands: 71, groups: 20, phased: 11, filtered: 30, delayed: 42, decayStart: 10, divided: 3},
	{bands: maxHybridBands, groups: maxGroups, phased: 17, filtered: maxFilteredBand, delayed: 62, decayStart: 32, divided: 5},
}

// hybridRow contains the complex samples of one hybrid band.
type hybridRow[T number] [stereoColumns][2]T

// bandSamples contains the samples of the bands: real or imaginary part, time, band.
type bandSamples[T number] = [2][maxColumns][replicationBands]T

// mixer contains the gains for the mix at a border between two envelopes. The indexes are the part of the complex number, the
// gain, and the group.
type mixer[T number] [2][4][maxGroups]T

// parametricStereo makes two channels from one channel. A decorrelated copy of the signal gives the impression of space.
type parametricStereo[T number] struct {
	tables  *stereoTables[T]
	kernels signalKernels[T]

	input      [hybridInputs][hybridOverlap][2]T
	delays     [maxHybridBands][stereoColumns + longDelay][2]T
	linkDelays [maxFilteredBand]delayLinks[T]

	peaks, powers, falls [maxGroups]T        // The state of the detector of sudden sounds.
	history              [maxGroups][2]uint8 // The last two phases of each group: for the first channel, and for the difference.
	mixers               [maxStereoEnvelopes + 1]mixer[T]

	left, right [maxHybridBands]hybridRow[T]
	group       [maxGroups][stereoColumns]T // The power, and then the gain of the decorrelated signal.

	// These are the factors for the band that the functions process now.
	turns        allPassTurns[T]
	gains, steps [2][4]T
}

// newParametricStereo makes a parametricStereo.
func newParametricStereo[T number]() *parametricStereo[T] {
	return &parametricStereo[T]{tables: tablesForStereo[T](), kernels: kernelsFor[T]()}
}

// index returns 1 for true.
//
// Parameters:
//   - isSecond: the condition.
func index(isSecond bool) int {
	if isSecond {
		return 1
	}
	return 0
}

// apply makes the two channels.
//
// Parameters:
//   - s: the parameters.
//   - left: the samples of the bands. The function replaces them with those of the first channel.
//   - right: gets the samples of the second channel.
//   - top: the number of bands that are not empty.
func (p *parametricStereo[T]) apply(s *stereoStream, left, right *bandSamples[T], top int) {
	layout := &hybridLayouts[index(s.isWide)]
	top += layout.bands - replicationBands
	clear(p.delays[top:layout.bands])
	if top < layout.filtered {
		clear(p.linkDelays[top:layout.filtered])
	}
	p.divide(left, layout, s.isWide)
	p.decorrelate(layout, s)
	p.mix(s, layout)
	p.join(left, &p.left, layout, s.isWide)
	p.join(right, &p.right, layout, s.isWide)
}

// divide makes the hybrid bands.
//
// Parameters:
//   - bands: the samples.
//   - layout, isWide: the layout of the hybrid bands, and true for 34 groups.
func (p *parametricStereo[T]) divide(bands *bandSamples[T], layout *hybridLayout, isWide bool) {
	for band := range p.input {
		in := p.input[band][hybridTaps/2:]
		for time := range in {
			in[time] = [2]T{bands[0][time][band], bands[1][time][band]}
		}
	}
	first := 0
	if isWide {
		for band, filters := range p.tables.wide {
			for time := range stereoColumns {
				in := (*[hybridTaps][2]T)(p.input[band][time:])
				for i := range filters {
					p.left[first+i][time] = filters[i].apply(in)
				}
			}
			first += len(filters)
		}
	} else {
		p.divideFirst()
		p.divideInTwo(1, 7, 6)
		p.divideInTwo(2, 8, 9)
		first = 10
	}
	for i := range p.left[first:layout.bands] {
		row, band := &p.left[first+i], layout.divided+i
		for time := range row {
			row[time] = [2]T{bands[0][time][band], bands[1][time][band]}
		}
	}
	for band := range p.input {
		copy(p.input[band][:hybridTaps/2], p.input[band][stereoColumns:])
	}
}

// apply returns one output sample of the filter.
//
// Parameters:
//   - in: the input samples.
func (f *hybridFilter[T]) apply(in *[hybridTaps][2]T) [2]T {
	if isFixed[T]() {
		center := int64(f[6][0])
		re, im := center*int64(in[6][0]), center*int64(in[6][1])
		for i, c := range f[:6] {
			a, b := in[i], in[hybridTaps-1-i]
			re += int64(c[0])*int64(a[0]+b[0]) - int64(c[1])*int64(a[1]-b[1])
			im += int64(c[0])*int64(a[1]+b[1]) + int64(c[1])*int64(a[0]-b[0])
		}
		return [2]T{T(int32((re + 1<<30) >> 31)), T(int32((im + 1<<30) >> 31))}
	}
	re, im := T(f[6][0]*in[6][0]), T(f[6][0]*in[6][1])
	for i, c := range f[:6] {
		a, b := in[i], in[hybridTaps-1-i]
		re += T(c[0]*(a[0]+b[0])) - T(c[1]*(a[1]-b[1]))
		im += T(c[0]*(a[1]+b[1])) + T(c[1]*(a[0]-b[0]))
	}
	return [2]T{re, im}
}

// divideFirst divides the first band into 6 hybrid bands for 20 groups. Two pairs of the 8 filters have a common output.
func (p *parametricStereo[T]) divideFirst() {
	for time := range stereoColumns {
		in := (*[hybridTaps][2]T)(p.input[0][time:])
		var out [8][2]T
		for i := range out {
			out[i] = p.tables.eight[i].apply(in)
		}
		p.left[0][time], p.left[1][time], p.left[2][time], p.left[3][time] = out[6], out[7], out[0], out[1]
		p.left[4][time] = [2]T{out[2][0] + out[5][0], out[2][1] + out[5][1]}
		p.left[5][time] = [2]T{out[3][0] + out[4][0], out[3][1] + out[4][1]}
	}
}

// halfFilter contains the coefficients that are not 0 of the filter that divides a band into two bands.
var halfFilter = [3]float32{0.01899487526049, -0.07293139167538, 0.30596630545168}

// divideInTwo divides a band into two hybrid bands with a real filter.
//
// Parameters:
//   - band: the number of the band.
//   - first, second: the numbers of the hybrid bands.
func (p *parametricStereo[T]) divideInTwo(band, first, second int) {
	center := fromFloat[T](0.5, 31)
	c0, c1, c2 := fromFloat[T](halfFilter[0], 31), fromFloat[T](halfFilter[1], 31), fromFloat[T](halfFilter[2], 31)
	for time := range stereoColumns {
		in := (*[hybridTaps][2]T)(p.input[band][time:])
		for part := range 2 {
			even := product(center, in[6][part], 31)
			a, b, c := in[1][part]+in[11][part], in[3][part]+in[9][part], in[5][part]+in[7][part]
			odd := productSum4(c0, a, c1, b, c2, c, 0, 0, 31)
			p.left[first][time][part], p.left[second][time][part] = even+odd, even-odd
		}
	}
}

// join adds the hybrid bands of each band.
//
// Parameters:
//   - bands: gets the samples.
//   - rows: the hybrid bands.
//   - layout, isWide: the layout of the hybrid bands, and true for 34 groups.
func (p *parametricStereo[T]) join(bands *bandSamples[T], rows *[maxHybridBands]hybridRow[T], layout *hybridLayout, isWide bool) {
	counts := []int{6, 2, 2}
	if isWide {
		counts = []int{12, 8, 4, 4, 4}
	}
	first := 0
	for band, count := range counts {
		for time := range stereoColumns {
			var sum [2]T
			for i := range rows[first : first+count] {
				v := rows[first+i][time]
				sum[0] += v[0]
				sum[1] += v[1]
			}
			bands[0][time][band], bands[1][time][band] = sum[0], sum[1]
		}
		first += count
	}
	for i := range rows[first:layout.bands] {
		band := layout.divided + i
		for time, v := range rows[first+i] {
			bands[0][time][band], bands[1][time][band] = v[0], v[1]
		}
	}
}

// decorrelate makes the decorrelated signal from the hybrid bands.
//
// Parameters:
//   - layout: the layout of the hybrid bands.
//   - s: the parameters.
func (p *parametricStereo[T]) decorrelate(layout *hybridLayout, s *stereoStream) {
	if s.isWide != s.wasWide {
		clear(p.peaks[:])
		clear(p.powers[:])
		clear(p.falls[:])
		clear(p.delays[:])
		clear(p.linkDelays[:])
	}
	table := index(s.isWide)
	groups := parameterBands[table]
	clear(p.group[:])
	for band := range p.left[:layout.bands] {
		p.kernels.addSquares(&p.group[groups[band]], &p.left[band])
	}
	for i := range layout.groups {
		p.findGains(i)
	}

	for band := range p.left[:layout.bands] {
		delayed, gains, out := &p.delays[band], &p.group[groups[band]], &p.right[band]
		copy(delayed[:longDelay], delayed[stereoColumns:])
		copy(delayed[longDelay:], p.left[band][:])
		if band < layout.filtered {
			links := &p.linkDelays[band]
			for i := range links {
				copy(links[i][:maxLinkDelay], links[i][stereoColumns:])
			}
			slope := decaySlope[T](band - layout.decayStart)
			p.turns = allPassTurns[T]{phase: p.tables.phase[table][band], fractional: p.tables.fractional[table][band]}
			for i, v := range filterStrengths {
				p.turns.strengths[i] = product(fromFloat[T](v, 31), slope, 30)
			}
			p.kernels.allPass(out, delayed[longDelay-filterDelay:], links, &p.turns, gains)
			continue
		}
		source := delayed[:stereoColumns]
		if band >= layout.delayed {
			source = delayed[longDelay-1:][:stereoColumns]
		}
		for time, v := range source {
			out[time] = [2]T{product(v[0], gains[time], 16), product(v[1], gains[time], 16)}
		}
	}
}

// findGains calculates the gains of the decorrelated signal for a group. They are smaller after the end of a sudden sound.
//
// Parameters:
//   - i: the number of the group.
func (p *parametricStereo[T]) findGains(i int) {
	decay := fromFloat[T](0.76592833836465, 31)
	peak, power, fall := p.peaks[i], p.powers[i], p.falls[i]
	for time, v := range &p.group[i] {
		peak = maximum(product(decay, peak, 31), v)
		gain := fromFloat[T](1, 16)
		if isFixed[T]() {
			power = T(int32(int64(power) + (int64(v)+2-int64(power))>>2))
			fall = T(int32(int64(fall) + (int64(peak)+2-int64(v)-int64(fall))>>2))
			if fall != 0 {
				gain = T(int32(min(int64(power)*43691/int64(fall), 1<<16))) // 43691 is 2/3 with 16 bits after the point.
			}
		} else {
			power += T((v - power) / 4)
			fall += T((peak - v - fall) / 4)
			if limit := T(3*fall) / 2; limit > power {
				gain = power / limit
			}
		}
		p.group[i][time] = gain
	}
	p.peaks[i], p.powers[i], p.falls[i] = peak, power, fall
}

// decaySlope returns the strength of the all-pass filters.
//
// Parameters:
//   - distance: the number of bands after the first band in which they are weaker.
func decaySlope[T number](distance int) T {
	one, step := fromFloat[T](1, 30), fromFloat[T](0.05, 30)
	return max(one-T(step*T(max(distance, 0))), 0)
}

// filterStrengths contains the strengths of the all-pass filters.
var filterStrengths = [filterLinks]float32{0.65143905753106, 0.56471812200776, 0.48954165955695}

// delayLinks contains the memory of the all-pass filters for a hybrid band.
type delayLinks[T number] [filterLinks][stereoColumns + maxLinkDelay][2]T

// allPassTurns contains the factors of the all-pass filters for a hybrid band.
type allPassTurns[T number] struct {
	phase      [2]T              // This rotation delays the input by less than one sample.
	fractional [filterLinks][2]T // The rotations for the delays in the filters.
	strengths  [filterLinks]T
}

// addSquares adds the squares of the samples of a hybrid band to the power of its group.
//
// Parameters:
//   - power: the power at each time.
//   - row: the samples.
func addSquares[T number](power *[stereoColumns]T, row *hybridRow[T]) {
	for time, v := range row {
		power[time] += productSum(v[0], v[0], v[1], v[1], 28)
	}
}

// filterAllPass applies three all-pass filters to a hybrid band.
//
// Parameters:
//   - out: the output.
//   - in: the input.
//   - links: the memory of the filters.
//   - turns: the factors.
//   - gains: the gain of each sample.
func filterAllPass[T number](out *hybridRow[T], in [][2]T, links *delayLinks[T], turns *allPassTurns[T], gains *[stereoColumns]T) {
	phase, fractional := turns.phase, &turns.fractional
	for time, v := range in[:stereoColumns] {
		re, im := productDifference(v[0], phase[0], v[1], phase[1], 30), productSum(v[0], phase[1], v[1], phase[0], 30)
		for i, strength := range turns.strengths {
			partRe, partIm := product(strength, re, 31), product(strength, im, 31)
			delayed, turn := links[i][time+2-i], fractional[i]
			lastRe, lastIm := re, im
			re = productDifference(delayed[0], turn[0], delayed[1], turn[1], 30) - partRe
			im = productSum(delayed[0], turn[1], delayed[1], turn[0], 30) - partIm
			links[i][time+maxLinkDelay] = [2]T{lastRe + product(strength, re, 31), lastIm + product(strength, im, 31)}
		}
		out[time] = [2]T{product(gains[time], re, 16), product(gains[time], im, 16)}
	}
}

// mix makes the two channels from the signal and the decorrelated signal.
//
// Parameters:
//   - s: the parameters.
//   - layout: the layout of the hybrid bands.
func (p *parametricStereo[T]) mix(s *stereoStream, layout *hybridLayout) {
	if s.lastCount > 0 {
		p.mixers[0] = p.mixers[s.lastCount]
	}
	if s.isWide != s.wasWide {
		for part := range p.mixers[0] {
			for i := range p.mixers[0][part] {
				if row := &p.mixers[0][part][i]; s.isWide {
					widenRow(row, meanGain)
				} else {
					narrowGains(row)
				}
			}
		}
		clear(p.history[:layout.phased])
	}
	for i := range s.count {
		p.setMixer(s, layout, i)
		start, end := s.borders[i]+1, s.borders[i+1]+1
		if start == end {
			continue
		}
		width := fromFloat[T](1, 30) / T(end-start)
		if isFixed[T]() {
			width = T(int32(min(2*int64(width), math.MaxInt32)))
		}
		for band, group := range parameterBands[index(s.isWide)][:layout.bands] {
			gains, steps := &p.gains, &p.steps
			for part := range 1 + index(s.hasPhases) {
				isNegative := part == 1 && (s.isWide && band >= 9 && band <= 13 || !s.isWide && band <= 1)
				for j := range gains[part] {
					gain, next := p.mixers[i][part][j][group], p.mixers[i+1][part][j][group]
					if isNegative {
						gain = -gain
					}
					gains[part][j], steps[part][j] = gain, productDifference(next, width, gain, width, 31)
					if !isFixed[T]() {
						steps[part][j] = (next - gain) * width
					}
				}
			}
			left, right := p.left[band][start:end], p.right[band][start:end]
			if s.hasPhases {
				mixWithPhases(left, right, gains, steps)
			} else {
				p.kernels.mix(left, right, &gains[0], &steps[0])
			}
		}
	}
}

// setMixer calculates the gains at the end of an envelope.
//
// Parameters:
//   - s: the parameters.
//   - layout: the layout of the hybrid bands.
//   - i: the number of the envelope.
func (p *parametricStereo[T]) setMixer(s *stereoStream, layout *hybridLayout, i int) {
	convert := func(row [maxGroups]int8, count int) [maxGroups]int8 {
		convertRow(&row, count, s.isWide)
		return row
	}
	levels, numbers := convert(s.levels[i], s.levelCount), convert(s.coherences[i], s.coherenceCount)
	var phases, common [maxGroups]int8
	if s.hasPhases {
		phases, common = convert(s.phases[i], s.phaseCount), convert(s.commonPhases[i], s.phaseCount)
	}
	table, first := &p.tables.mixing[index(s.coherenceMode >= 3)], 7
	if s.isFine {
		first = 30
	}
	mixer := &p.mixers[i+1]
	for group := range layout.groups {
		gains := table[int(levels[group])+first][numbers[group]]
		if s.hasPhases && group < layout.phased {
			history := &p.history[group]
			commonIndex, index := int(history[0])*8+int(common[group]), int(history[1])*8+int(phases[group])
			history[0], history[1] = uint8(commonIndex&63), uint8(index&63)
			a, b := p.tables.smooth[commonIndex], p.tables.smooth[index]
			// The second channel has the difference of the two phases.
			b = [2]T{productSum(a[0], b[0], a[1], b[1], 30), productDifference(a[1], b[0], a[0], b[1], 30)}
			for j, gain := range gains {
				turn := a
				if j&1 != 0 {
					turn = b
				}
				gains[j], mixer[1][j][group] = product(gain, turn[0], 30), product(gain, turn[1], 30)
			}
		}
		for j, gain := range gains {
			mixer[0][j][group] = gain
		}
	}
}

// mixGains mixes two signals. The gains change with each sample.
//
// Parameters:
//   - left, right: the signal and the decorrelated signal. The function replaces them with the output.
//   - gains: the gains before the first sample. The function changes them.
//   - steps: the differences between the gains of two samples.
func mixGains[T number](left, right [][2]T, gains, steps *[4]T) {
	right = right[:len(left)]
	for i, a := range left {
		b := right[i]
		for j := range gains {
			gains[j] += steps[j]
		}
		left[i] = [2]T{productSum(gains[0], a[0], gains[2], b[0], 30), productSum(gains[0], a[1], gains[2], b[1], 30)}
		right[i] = [2]T{productSum(gains[1], a[0], gains[3], b[0], 30), productSum(gains[1], a[1], gains[3], b[1], 30)}
	}
}

// mixWithPhases is mixGains for complex gains. The first index of the gains is 0 for the real part and 1 for the imaginary
// part.
//
// Parameters: refer to mixGains.
func mixWithPhases[T number](left, right [][2]T, gains, steps *[2][4]T) {
	right = right[:len(left)]
	for i, a := range left {
		b := right[i]
		for part := range gains {
			for j := range gains[part] {
				gains[part][j] += steps[part][j]
			}
		}
		for j, out := range [2]*[2]T{&left[i], &right[i]} {
			re0, re1, im0, im1 := gains[0][j], gains[0][j+2], gains[1][j], gains[1][j+2]
			out[0] = productSum4(re0, a[0], re1, b[0], -im0, a[1], -im1, b[1], 30)
			out[1] = productSum4(re0, a[1], re1, b[1], im0, a[0], im1, b[0], 30)
		}
	}
}
