// Spectral band replication in AAC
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

// Ported to Go from libavcodec/aacsbr_template.c and libavcodec/sbrdsp_template.c in FFmpeg 9.1.

package aac

import (
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/softfloat"
)

// replicator makes the high frequencies of an element from its low frequencies, and doubles the sample rate.
type replicator[T number] interface {
	// readExtension reads the data of a frame. Refer to [replicationStream.readExtension].
	readExtension(r bitio.Reader, size int, kind elementType, slots int, hasChecksum bool, rate int, hasStereo bool) (isStereo bool)

	// readUSAC reads the data of a frame of USAC. Refer to [replicationStream.readUSAC].
	readUSAC(r *bitio.Reader, usual *replicationHeader, isPair, isIndependent bool, rate int) error

	// turnOff stops the replication. Refer to [replicationStream.turnOff].
	turnOff()

	// apply changes the samples of a frame.
	//
	// Parameters:
	//   - kind: the type of the element.
	//   - slots: the number of time slots in a frame. Each slot has 64 input samples.
	//   - rate: the output sample rate of the stream.
	//   - isStereo: true if the decoder makes two channels from one.
	//   - left, right: the samples. The output has two times the number of input samples.
	apply(kind elementType, slots, rate int, isStereo bool, left, right []T)
}

// These are the sizes of the memory of the filter banks.
const (
	analysisOverlap  = 320 - 32   // The number of samples of the last frame that the analysis uses again.
	synthesisOverlap = 1280 - 128 // The same for the synthesis.
	maxColumns       = 38         // The largest number of samples of a band in a frame, with the variable border.
	maxRow           = maxColumns + envelopeOffset
)

// bandRow contains the complex samples of one band.
type bandRow[T number] [maxRow][2]T

// gainTable contains one value for each envelope and each replicated band.
type gainTable[L any] [maxEnvelopes][maxReplicated]L

// gainTables contains the values for the calculation of the gains.
type gainTables[L any] struct {
	target   gainTable[L]                      // The energy in the stream.
	noise    gainTable[L]                      // The ratio of the noise to the signal.
	current  gainTable[L]                      // The energy after the copy from the low bands.
	gains    gainTable[L]                      // The gains of the copied bands.
	added    gainTable[L]                      // The gains of the noise.
	sines    gainTable[L]                      // The gains of the sines.
	hasGroup [maxEnvelopes][maxReplicated]bool // The group of the band has a sine.
}

// replicationMath contains the calculations that are different for floating-point and fixed-point numbers.
//
// The type T is for samples, and L is for energies and gains.
type replicationMath[T number, L any] interface {
	bandMath

	// power returns 2^(exponent/2).
	power(exponent int) L

	// envelopePower is power for the level of an envelope. The result is 1 if the level is too large.
	envelopePower(exponent int) L

	// divide returns the energies of two channels.
	//
	// Parameters:
	//   - sum: the sum of the energies.
	//   - ratio: the energy of the second channel divided by that of the first channel.
	divide(sum, ratio L) (first, second L)

	// chirp returns the strength of the inverse filter for a noise band.
	//
	// Parameters:
	//   - mode: the strength in the stream, from 0 to 3, or 4 for a weak filter after no filter.
	//   - last: the strength for the last frame.
	chirp(mode uint8, last T) T

	// findFilter calculates the coefficients that predict the samples of a band from the two samples before them.
	//
	// Parameters:
	//   - row: the samples of the band.
	findFilter(row *bandRow[T]) (one, two [2]T)

	// generate makes a high band from a low band.
	//
	// Parameters:
	//   - high: the output.
	//   - low: the low band.
	//   - one, two: the coefficients from findFilter.
	//   - chirp: the strength of the filter.
	//   - start, end: the range of the samples.
	generate(high, low *bandRow[T], one, two [2]T, chirp T, start, end int)

	// energy returns the mean energy of the samples in one or more bands.
	//
	// Parameters:
	//   - rows: the bands.
	//   - start, end: the range of the samples.
	//   - isGroup: true if the bands are a group. The function then rounds in a different way.
	energy(rows []bandRow[T], start, end int, isGroup bool) L

	// findGains calculates the gains in one band of the limiter.
	//
	// Parameters:
	//   - t: the tables.
	//   - envelope: the number of the envelope.
	//   - start, end: the range of the bands.
	//   - sines: tells for each band if a sine is in it.
	//   - isAttack: true if the envelope has a sudden sound.
	//   - limit: the number of the largest gain.
	findGains(t *gainTables[L], envelope, start, end int, sines *[maxReplicated]bool, isAttack bool, limit int)

	// smooth calculates the mean values of the gains at five times.
	//
	// Parameters:
	//   - dst: the output.
	//   - history: the gains. The last row is the present time.
	smooth(dst []L, history [][maxReplicated]L)

	// scale multiplies the samples of the high bands at one time by their gains.
	//
	// Parameters:
	//   - dst: the output.
	//   - rows: the bands.
	//   - column: the number of the sample.
	//   - gains: the gains.
	scale(dst [][2]T, rows []bandRow[T], column int, gains []L)

	// addNoise adds noise, or sines in the bands that have one.
	//
	// Parameters:
	//   - dst: the samples of the bands at one time.
	//   - sines, noise: the gains.
	//   - index: the position in the table of the noise.
	//   - phase: the real and the imaginary part of the sine in the first band.
	addNoise(dst [][2]T, sines, noise []L, index int, phase [2]T)

	// addSines adds only the sines.
	//
	// Parameters:
	//   - dst, sines, phase: refer to addNoise.
	//
	// The result is false if a gain is too large. The decoder then does not complete the frame.
	addSines(dst [][2]T, sines []L, phase [2]T) bool
}

// replicatedChannel is the state of one channel of the replication.
type replicatedChannel[T number, L any] struct {
	input       [analysisOverlap + 1024]T
	output      [2 * synthesisOverlap]T // The memory of the synthesis. The newest samples are at the position offset.
	offset      int
	page        int                     // The index of the present frame in low, and of the last frame in high.
	low         [2][32][32][2]T         // The samples of the low bands, for this frame and the last one: time, band.
	high        [2][maxColumns][64][2]T // The samples of the high bands after the gains.
	chirps      [maxNoiseBands]T
	gains       [maxColumns + 4][maxReplicated]L
	noises      [maxColumns + 4][maxReplicated]L
	sines       [maxEnvelopes + 1][maxReplicated]bool // The first row is from the last frame.
	levels      [maxEnvelopes + 1][maxReplicated]L
	noiseLevels [3][maxNoiseBands]L
}

// replication implements [replicator].
type replication[T number, L any] struct {
	replicationStream
	math replicationMath[T, L]

	analysis, synthesis *tx.Transform[T]
	window              [640]T
	narrowWindow        [320]T // Each second value of window.

	kernels  signalKernels[T]
	folded   [128]T // The input of the analysis.
	tables   gainTables[L]
	low      [32]bandRow[T]
	high     [64]bandRow[T]
	bandData [2]bandSamples[T] // The samples before the synthesis: channel, real or imaginary part, time, band.
	states   [2]replicatedChannel[T, L]
	space    *parametricStereo[T] // It is nil if the stream does not have parametric stereo.
}

// newReplicator makes a replicator.
func newReplicator[T number]() (replicator[T], error) {
	var result any
	var err error
	if isFixed[T]() {
		result, err = newReplication[int32, softfloat.Number](fixedReplication{}, 1, -1)
	} else {
		result, err = newReplication[float32, float32](floatReplication{}, 1.0/(64*32768), -2*32768)
	}
	if err != nil {
		return nil, err
	}
	return result.(replicator[T]), nil
}

// newReplication makes a replication.
//
// Parameters:
//   - math: the calculations.
//   - synthesis, analysis: the scales of the transforms. The replication uses samples from -32768 to 32767.
func newReplication[T number, L any](math replicationMath[T, L], synthesis, analysis float64) (*replication[T, L], error) {
	s := &replication[T, L]{math: math, kernels: kernelsFor[T]()}
	s.replicationStream.math = math
	s.turnOff()
	for i := range s.states {
		s.states[i].offset = synthesisOverlap
	}
	for i, v := range replicationWindow {
		s.window[i] = fromFloat[T](v, 31)
		if i == 384 || i == 512 { // As in FFmpeg, the rounding of these negative numbers is different.
			s.window[i] = -fromFloat[T](-v, 31)
		}
		if i%2 == 0 {
			s.narrowWindow[i/2] = s.window[i]
		}
	}
	var err error
	if s.synthesis, err = tx.New[T](tx.MDCT, 64, true, synthesis, 0); err != nil {
		return nil, err
	}
	s.analysis, err = tx.New[T](tx.MDCT, 64, true, analysis, 0)
	return s, err
}

// apply implements [replicator].
func (s *replication[T, L]) apply(kind elementType, slots, rate int, isStereo bool, left, right []T) {
	if kind != s.kind || s.isStarted && !s.hasData {
		s.turnOff()
	}
	if !s.isSaved {
		s.keepRange()
	}
	s.isSaved = false
	outputs, count := [2][]T{left, right}, 1
	if kind == pairElement {
		count = 2
	}
	if s.isStarted {
		s.restoreLevels(count == 2)
		s.hasData = false
	}
	for channel := range count {
		s.analyze(&s.states[channel], outputs[channel][:slots*64])
		s.joinLow(&s.states[channel], 2*slots)
		s.states[channel].page ^= 1
		if s.isStarted {
			s.replicate(channel)
		}
		s.collect(channel, 2*slots)
	}
	if isStereo {
		s.separate()
		count = 2
	}
	isNarrow := rate < s.rate
	for channel := range count {
		s.synthesize(&s.states[channel], &s.bandData[channel], outputs[channel], 2*slots, isNarrow)
	}
}

// separate makes the bands of two channels from the bands of the first one.
func (s *replication[T, L]) separate() {
	if !s.stereo.isStarted {
		s.bandData[1] = s.bandData[0]
		return
	}
	if s.space == nil {
		s.space = newParametricStereo[T]()
	}
	s.space.apply(&s.stereo, &s.bandData[0], &s.bandData[1], s.bands.start[1]+s.bands.count[1])
}

// restoreLevels calculates the levels from the numbers in the stream.
//
// Parameters:
//   - isPair: true for two channels.
func (s *replication[T, L]) restoreLevels(isPair bool) {
	const noiseOffset = 6
	first, second := &s.channels[0], &s.channels[1]
	if isPair && s.isCoupled {
		step, center := 1, 24
		if first.isCoarse {
			step, center = 2, 12
		}
		for i := 1; i <= first.count; i++ {
			for j := range s.bands.counts[first.resolutions[i]] {
				sum := s.math.envelopePower(int(first.levels[i][j])*step + 14)
				ratio := s.math.power((center - int(second.levels[i][j])) * step)
				s.states[0].levels[i][j], s.states[1].levels[i][j] = s.math.divide(sum, ratio)
			}
		}
		for i := 1; i <= first.noiseCount; i++ {
			for j := range s.bands.noiseCount {
				sum := s.math.power(2 * (noiseOffset - int(first.noiseLevels[i][j]) + 1))
				ratio := s.math.power(2 * (12 - int(second.noiseLevels[i][j])))
				s.states[0].noiseLevels[i][j], s.states[1].noiseLevels[i][j] = s.math.divide(sum, ratio)
			}
		}
		return
	}
	for channel := range s.channels {
		if channel == 1 && !isPair {
			break
		}
		e, state := &s.channels[channel], &s.states[channel]
		step := 1
		if e.isCoarse {
			step = 2
		}
		for i := 1; i <= e.count; i++ {
			for j := range s.bands.counts[e.resolutions[i]] {
				state.levels[i][j] = s.math.envelopePower(int(e.levels[i][j])*step + 12)
			}
		}
		for i := 1; i <= e.noiseCount; i++ {
			for j := range s.bands.noiseCount {
				state.noiseLevels[i][j] = s.math.power(2 * (noiseOffset - int(e.noiseLevels[i][j])))
			}
		}
	}
}

// analyze divides the samples of a frame into 32 bands.
//
// Parameters:
//   - c: the state of the channel.
//   - samples: the input samples.
func (s *replication[T, L]) analyze(c *replicatedChannel[T, L], samples []T) {
	copy(c.input[:], c.input[len(samples):][:analysisOverlap])
	copy(c.input[analysisOverlap:], samples)
	z := &s.folded
	for time := range len(samples) / 32 {
		s.kernels.fold((*[64]T)(z[:64]), (*[320]T)(c.input[time*32:]), &s.narrowWindow)
		z[64], z[65] = z[0], z[1]
		for k := 1; k < 32; k++ {
			z[64+2*k], z[65+2*k] = -z[64-k], z[k+1]
		}
		if isFixed[T]() {
			const largest = 1 << 24
			for i, v := range z[64:] {
				z[64+i] = min(max(v, -largest), largest)
			}
		}
		s.analysis.Real(z[:64], z[64:], 1)
		row := &c.low[c.page][time]
		for k := range row {
			row[k] = [2]T{-z[63-k], z[k]}
		}
	}
}

// joinLow collects the low bands of this frame and the end of the last frame.
//
// Parameters:
//   - c: the state of the channel.
//   - columns: the number of samples of a band in a frame.
func (s *replication[T, L]) joinLow(c *replicatedChannel[T, L], columns int) {
	clear(s.low[:])
	present, last := &c.low[c.page], &c.low[1-c.page]
	for band := range s.bands.start[1] {
		row := s.low[band][generationOffset:][:columns]
		for time := range row {
			row[time] = present[time][band]
		}
	}
	for band := range s.bands.start[0] {
		for time := range generationOffset {
			s.low[band][time] = last[columns-generationOffset+time][band]
		}
	}
}

// replicate makes the high bands of a frame.
//
// Parameters:
//   - channel: the number of the channel.
func (s *replication[T, L]) replicate(channel int) {
	e, c := &s.channels[channel], &s.states[channel]
	var one, two [32][2]T
	for band := range min(s.bands.first, len(one)) {
		one[band], two[band] = s.math.findFilter(&s.low[band])
	}
	for i := range s.bands.noiseCount {
		mode := e.filterModes[0][i]
		if mode+e.filterModes[1][i] == 1 {
			mode = 4
		}
		c.chirps[i] = s.math.chirp(mode, c.chirps[i])
	}

	band, noiseBand := s.bands.start[1], 0
	for _, p := range s.bands.patches[:s.bands.patchCount] {
		for source := p.start; source < p.start+p.count; source++ {
			for noiseBand+1 <= s.bands.noiseCount && band >= s.bands.noise[noiseBand+1] {
				noiseBand++
			}
			s.math.generate(&s.high[band], &s.low[source], one[source], two[source], c.chirps[min(noiseBand, maxNoiseBands-1)],
				2*e.times[0]+envelopeOffset, 2*e.times[e.count]+envelopeOffset)
			band++
		}
	}
	if end := s.bands.start[1] + s.bands.count[1]; band < end {
		clear(s.high[band:end])
	}

	s.mapBands(e, c)
	s.estimate(e)
	for i := range e.count {
		for j := range s.bands.limiterSize {
			start, end := s.bands.limiter[j]-s.bands.start[1], s.bands.limiter[j+1]-s.bands.start[1]
			s.math.findGains(&s.tables, i, start, end, &c.sines[i+1], e.isAttack(i), s.limiterGain)
		}
	}
	s.assemble(e, c)
}

// isAttack tells if an envelope has a sudden sound.
//
// Parameters:
//   - envelope: the number of the envelope.
func (e *envelopes) isAttack(envelope int) bool {
	return envelope == e.attacks[0] || envelope == e.attacks[1]
}

// mapBands copies the levels of each group to its bands.
//
// Parameters:
//   - e: the data in the stream.
//   - c: the state of the channel.
func (s *replication[T, L]) mapBands(e *envelopes, c *replicatedChannel[T, L]) {
	b, t := &s.bands, &s.tables
	first := b.start[1]
	clear(c.sines[1:8])
	for i := range e.count {
		resolution := e.resolutions[i+1]
		limits := b.limits[resolution][:b.counts[resolution]+1]
		for j, limit := range limits[1:] {
			for band := limits[j]; band < limit; band++ {
				t.target[i][band-first] = c.levels[i+1][j]
			}
		}
		part := 1
		if e.noiseCount > 1 && e.times[i] >= e.noiseTimes[1] {
			part = 2
		}
		for j := range b.noiseCount {
			for band := b.noise[j]; band < b.noise[j+1]; band++ {
				t.noise[i][band-first] = c.noiseLevels[part][j]
			}
		}
		if e.hasSines { // The sine is in the middle of the group.
			for j := range b.counts[1] {
				middle := (b.limits[1][j]+b.limits[1][j+1])/2 - first
				c.sines[i+1][middle] = e.sines[j] && (i >= e.attacks[1] || c.sines[0][middle])
			}
		}
		for j, limit := range limits[1:] {
			hasSine := false
			for band := limits[j]; band < limit; band++ {
				hasSine = hasSine || c.sines[i+1][band-first]
			}
			for band := limits[j]; band < limit; band++ {
				t.hasGroup[i][band-first] = hasSine
			}
		}
	}
	c.sines[0] = c.sines[e.count]
}

// estimate calculates the energy of the high bands before the gains.
//
// Parameters:
//   - e: the data in the stream.
func (s *replication[T, L]) estimate(e *envelopes) {
	first := s.bands.start[1]
	for i := range e.count {
		start, end := 2*e.times[i]+envelopeOffset, 2*e.times[i+1]+envelopeOffset
		if start >= maxRow {
			return
		}
		current := &s.tables.current[i]
		if s.hasFineGains {
			for band := range s.bands.count[1] {
				current[band] = s.math.energy(s.high[first+band:][:1], start, end, false)
			}
			continue
		}
		resolution := e.resolutions[i+1]
		limits := s.bands.limits[resolution][:s.bands.counts[resolution]+1]
		for j, limit := range limits[1:] {
			energy := s.math.energy(s.high[limits[j]:limit], start, end, true)
			for band := limits[j]; band < limit; band++ {
				current[band-first] = energy
			}
		}
	}
}

// sinePhases contains the phases of a sine at four times. The sign of the imaginary part changes with each band.
var sinePhases = [4][2]int8{{1, 0}, {0, 1}, {-1, 0}, {0, -1}}

// assemble applies the gains to the high bands and adds the noise and the sines.
//
// Parameters:
//   - e: the data in the stream.
//   - c: the state of the channel.
func (s *replication[T, L]) assemble(e *envelopes, c *replicatedChannel[T, L]) {
	first, count := s.bands.start[1], s.bands.count[1]
	delay := 4 // The number of the last gains for the mean value.
	if s.hasSharpGains {
		delay = 0
	}
	start := 2 * e.times[0]
	if s.isReset {
		for i := range delay {
			copy(c.gains[start+i][:count], s.tables.gains[0][:])
			copy(c.noises[start+i][:count], s.tables.added[0][:])
		}
	} else if delay > 0 {
		for i := range delay {
			c.gains[start+i] = c.gains[2*e.lastEnd+i]
			c.noises[start+i] = c.noises[2*e.lastEnd+i]
		}
	}
	for i := range e.count {
		for time := 2 * e.times[i]; time < 2*e.times[i+1]; time++ {
			copy(c.gains[delay+time][:count], s.tables.gains[i][:])
			copy(c.noises[delay+time][:count], s.tables.added[i][:])
		}
	}

	rows, output := s.high[first:first+count], &c.high[c.page]
	noiseIndex, sineIndex := e.noiseIndex, e.sineIndex
	var smoothGains, smoothNoises [maxReplicated]L
	for i := range e.count {
		sines, isAttack := s.tables.sines[i][:count], e.isAttack(i)
		for time := 2 * e.times[i]; time < 2*e.times[i+1]; time++ {
			// As in FFmpeg, the noise is not at the same time as the gain after a sudden sound.
			gains, noises := c.gains[time+delay][:count], c.noises[time][:count]
			if delay > 0 && !isAttack {
				gains, noises = smoothGains[:count], smoothNoises[:count]
				s.math.smooth(gains, c.gains[time:][:delay+1])
				s.math.smooth(noises, c.noises[time:][:delay+1])
			}
			dst := output[time][first : first+count]
			s.math.scale(dst, rows, time+envelopeOffset, gains)
			phase := [2]T{T(sinePhases[sineIndex][0]), T(sinePhases[sineIndex][1])}
			if first&1 != 0 {
				phase[1] = -phase[1]
			}
			if !isAttack {
				s.math.addNoise(dst, sines, noises, noiseIndex, phase)
			} else if !s.math.addSines(dst, sines, phase) {
				return
			}
			noiseIndex = (noiseIndex + count) % len(replicationNoise)
			sineIndex = (sineIndex + 1) % len(sinePhases)
		}
	}
	e.noiseIndex, e.sineIndex = noiseIndex, sineIndex
}

// collect puts the low bands and the high bands of a frame together for the synthesis.
//
// Parameters:
//   - channel: the number of the channel.
//   - columns: the number of samples of a band in a frame.
func (s *replication[T, L]) collect(channel, columns int) {
	b, out := &s.bands, &s.bandData[channel]
	c := &s.states[channel]
	*out = bandSamples[T]{}
	border := max(2*s.channels[channel].lastEnd-columns, 0) // The last frame continues until this time.
	put := func(band, start, end int) {
		for time := start; time < end; time++ {
			v := s.low[band][time+envelopeOffset]
			out[0][time][band], out[1][time][band] = v[0], v[1]
		}
	}
	putHigh := func(bands, start, end int, rows [][64][2]T) {
		first := b.start[bands]
		for time := start; time < end; time++ {
			for band, v := range rows[time][first : first+b.count[bands]] {
				out[0][time][first+band], out[1][time][first+band] = v[0], v[1]
			}
		}
	}
	for band := range b.start[0] {
		put(band, 0, border)
	}
	putHigh(0, 0, border, c.high[1-c.page][columns:])
	for band := range b.start[1] {
		put(band, border, maxColumns)
	}
	putHigh(1, border, columns, c.high[c.page][:])
}

// synthesize converts the bands to samples.
//
// Parameters:
//   - c: the state of the channel.
//   - bands: the samples of the bands. The function changes them.
//   - out: the output samples.
//   - columns: the number of samples of a band in a frame.
//   - isNarrow: true to make only the lower 32 bands. The output then has half the sample rate.
func (s *replication[T, L]) synthesize(c *replicatedChannel[T, L], bands *bandSamples[T], out []T, columns int, isNarrow bool) {
	size, overlap := 64, synthesisOverlap
	if isNarrow {
		size, overlap = size/2, overlap/2
	}
	var sum, difference [64]T
	for time := range columns {
		if c.offset < 2*size {
			copy(c.output[len(c.output)-overlap:], c.output[:overlap])
			c.offset = len(c.output) - overlap
		}
		c.offset -= 2 * size
		v := c.output[c.offset:]
		real, imaginary := &bands[0][time], &bands[1][time]
		if isNarrow {
			for i := range 32 {
				real[i], real[32+i] = -real[i], imaginary[31-i]
			}
			s.synthesis.Real(sum[:], real[:], 1)
			for i := range 32 {
				v[i], v[63-i] = withoutHeadroom(sum[63-2*i]), withoutHeadroom(-sum[62-2*i])
			}
			s.kernels.spread(out[time*size:][:size], v, s.narrowWindow[:])
			continue
		}
		for i := 1; i < 64; i += 2 {
			imaginary[i] = -imaginary[i]
		}
		s.synthesis.Real(sum[:], real[:], 1)
		s.synthesis.Real(difference[:], imaginary[:], 1)
		for i := range 64 {
			v[i], v[127-i] = withoutHeadroom(difference[i]-sum[63-i]), withoutHeadroom(difference[i]+sum[63-i])
		}
		s.kernels.spread(out[time*size:][:size], v, s.window[:])
	}
}

// withoutHeadroom removes the additional bits of a fixed-point number after the transform.
//
// Parameters:
//   - v: the number.
func withoutHeadroom[T number](v T) T {
	if isFixed[T]() {
		return T((int32(v) + 0x10) >> 5)
	}
	return v
}
