// Monkey's Audio lossless audio decoder
// Copyright (c) 2007 Benjamin Zores <ben@geexbox.org>
//  based upon libdemac from Dave Chapman.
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

// Ported to Go from libavcodec/apedec.c in FFmpeg 9.1.

package ape

// smooth is a filter of the first order that both predictors use after the prediction. The factor is 31/32.
//
// Parameters:
//   - old: the last result of the filter.
func smooth[T int32 | int64](old T) T { return (old * 31) >> 5 }

// stage calculates the sum of the products of the weights and the values before the present sample. The values are the last sample
// and the differences between the samples before it.
type stage[T int32 | int64] struct {
	values  [5]T
	signs   [5]T // The direction in which each weight can change.
	weights [5]T
}

// push adds a sample.
//
// Parameters:
//   - v: the sample.
//   - direction: returns the direction for a value.
func (s *stage[T]) push(v T, direction func(T) T) {
	last := s.values[0]
	copy(s.values[2:], s.values[1:4])
	copy(s.signs[2:], s.signs[1:4])
	s.values[0], s.values[1] = v, v-last
	s.signs[0], s.signs[1] = direction(s.values[0]), direction(s.values[1])
}

// sum returns the prediction.
//
// Parameters:
//   - count: the number of weights, which is 4 or 5.
func (s *stage[T]) sum(count int) T {
	v, w := &s.values, &s.weights
	sum := v[0]*w[0] + v[1]*w[1] + v[2]*w[2] + v[3]*w[3]
	if count == 5 {
		sum += v[4] * w[4]
	}
	return sum
}

// adapt changes the weights.
//
// Parameters:
//   - direction: 1, -1 or 0.
func (s *stage[T]) adapt(direction T) {
	for i, v := range s.signs {
		s.weights[i] += v * direction
	}
}

// firstWeights contains the weights at the start of a packet.
var firstWeights = [4]int32{360, 317, -109, 98}

// simplePredictor is the predictor for the versions from versionJoined to versionTwoStages.
type simplePredictor [2]struct {
	stage[int32]
	last, smooth int32
}

// newSimplePredictor returns a predictor at the start of a packet.
func newSimplePredictor() *simplePredictor {
	p := new(simplePredictor)
	for ch := range p {
		copy(p[ch].weights[:], firstWeights[:])
		p[ch].signs = [5]int32{-1, -1, -1, -1, -1} // The direction for zero.
	}
	return p
}

// predict implements the type predictor.
func (p *simplePredictor) predict(channels [][]int32) {
	const count = 4
	direction := func(v int32) int32 {
		if v < 0 {
			return 1
		}
		return -1
	}
	for i := range channels[0] {
		var results [2]int32
		for ch := range channels {
			c := &p[ch]
			v := channels[len(channels)-1-ch][i] // The channels have the opposite order in the stream.
			c.push(c.last, direction)
			c.last = v + c.sum(count)>>9
			c.smooth = c.last + smooth(c.smooth)
			c.adapt(sign(v))
			results[ch] = c.smooth
		}
		for ch := range channels {
			channels[ch][i] = results[ch]
		}
	}
}

// choice is a Boolean value that can be unknown.
type choice int8

// These are the values of the type choice.
const (
	no choice = iota
	yes
	unknown
)

// twoStagePredictor is the predictor for versionTwoStages and later versions.
type twoStagePredictor struct {
	channels [2]twoStageChannel

	// isWide tells if the encoder used 64 bits for the prediction of samples with 24 bits. Some old encoders did. The stream does
	// not have this information. The predictor uses both sizes until the samples become too large with one of them.
	isWide *choice
	copies [2][]int32
}

// twoStageChannel is the state of one channel.
type twoStageChannel struct {
	own    stage[int64] // The prediction from the same channel.
	other  stage[int64] // The prediction from the other channel.
	last   int64
	smooth int64
	source int64 // The last value of the other channel.
}

// newTwoStagePredictor returns a predictor at the start of a packet.
//
// Parameters:
//   - isWide: refer to the type twoStagePredictor. The value stays the same for all packets.
func newTwoStagePredictor(isWide *choice) *twoStagePredictor {
	p := &twoStagePredictor{isWide: isWide}
	for ch := range p.channels {
		for i, w := range firstWeights {
			p.channels[ch].own.weights[i] = int64(w)
		}
	}
	return p
}

// predict implements the type predictor.
func (p *twoStagePredictor) predict(channels [][]int32) {
	if len(channels) == 1 {
		p.predictMono(channels[0])
		return
	}
	if *p.isWide != unknown {
		p.predictStereo(channels, *p.isWide == yes, false)
		return
	}
	state := p.channels
	for ch, src := range channels {
		p.copies[ch] = append(p.copies[ch][:0], src...)
	}
	if !p.predictStereo(channels, false, true) {
		*p.isWide = yes
	}
	narrow := p.channels
	p.channels = state
	if !p.predictStereo(p.copies[:], true, true) {
		*p.isWide = no
	}
	if *p.isWide != yes {
		p.channels = narrow
		return
	}
	for ch, dst := range channels {
		copy(dst, p.copies[ch])
	}
}

// predictMono calculates the samples of one channel.
//
// Parameters:
//   - samples: the function changes them.
func (p *twoStagePredictor) predictMono(samples []int32) {
	const count = 4
	c := &p.channels[0]
	for i, v := range samples {
		c.own.push(c.last, direction)
		c.last = int64(v + int32(c.own.sum(count))>>10)
		c.own.adapt(int64(sign(v)))
		c.smooth = c.last + smooth(c.smooth)
		samples[i] = int32(c.smooth)
	}
}

// predictStereo calculates the samples of two channels.
//
// Parameters:
//   - channels: the function changes them.
//   - isWide: the prediction has 64 bits.
//   - mustExamine: the function stops if a sample has more than 24 bits. The result is then false.
func (p *twoStagePredictor) predictStereo(channels [][]int32, isWide, mustExamine bool) bool {
	const largest = 1 << 23
	first, second := &p.channels[0], &p.channels[1]
	other := channels[1][:len(channels[0])]
	for i, v := range channels[0] {
		a := first.next(v, second.smooth, isWide)
		b := second.next(other[i], first.smooth, isWide)
		channels[0][i], other[i] = a, b
		if mustExamine {
			left := b - a/2
			right := left + a
			if min(left, -left) < -largest || min(right, -right) < -largest {
				return false
			}
		}
	}
	return true
}

// direction returns the direction in which the weight for a value can change.
//
// Parameters:
//   - v: the value. The function uses only 32 bits.
func direction(v int64) int64 { return int64(sign(int32(v))) }

// next calculates one sample.
//
// Parameters:
//   - v: the difference from the stream.
//   - other: the last result of the other channel.
//   - isWide: the prediction has 64 bits.
func (c *twoStageChannel) next(v int32, other int64, isWide bool) int32 {
	c.own.push(c.last, direction)
	c.other.push(other-smooth(c.source), direction)
	c.source = other
	a, b := c.own.sum(4), c.other.sum(5)
	if isWide {
		c.last = int64(v) + (a+b>>1)>>10
	} else {
		c.last = int64(v + (int32(a)+int32(b)>>1)>>10)
	}
	c.smooth = c.last + smooth(c.smooth)
	step := int64(sign(v))
	c.own.adapt(step)
	c.other.adapt(step)
	return int32(c.smooth)
}

// oldChannel is the state of one channel of an oldPredictor.
type oldChannel struct {
	samples       [3]int32 // The last results of the first stage.
	results       [2]int32 // The last results of the second stage.
	last, second  int32
	smooth        int32
	firstWeights  [3]int32
	secondWeights [2]int32
}

// oldPredictor is the predictor for the versions before versionJoined.
type oldPredictor struct {
	version, level int
	position       int // The number of samples before the present one.
	channels       [2]oldChannel
}

// newOldPredictor returns a predictor at the start of a packet.
//
// Parameters:
//   - version: the version of the stream.
//   - level: the compression level.
func newOldPredictor(version, level int) *oldPredictor {
	p := &oldPredictor{version: version, level: level}
	first := oldChannel{firstWeights: [3]int32{64, 115, 64}, secondWeights: [2]int32{740, 0}}
	if level == levelFast {
		first.firstWeights = [3]int32{375, 0, 0}
	}
	p.channels = [2]oldChannel{first, first}
	return p
}

// predict implements the type predictor.
func (p *oldPredictor) predict(channels [][]int32) {
	const versionShortFilter = 3830 // From this version, there is one more filter for the level levelExtraHigh.
	start, shift := 4, 10           // The number of samples without a prediction, and the number of fractional bits.
	switch p.level {
	case levelHigh:
		start = 16
		for _, samples := range channels {
			applyLongFilter(samples, start, 9)
		}
	case levelExtraHigh:
		start = 128
		filterShift := 11
		if p.version >= versionShortFilter {
			start, shift, filterShift = 256, shift+1, filterShift+1
			for _, samples := range channels {
				applyShortFilter(samples[min(start, len(samples)):])
			}
		}
		for _, samples := range channels {
			applyLongFilter(samples, start, filterShift)
		}
	}
	for i := range channels[0] {
		var results [2]int32
		for ch := range channels {
			c := &p.channels[ch]
			v := channels[len(channels)-1-ch][i] // The channels have the opposite order in the stream.
			if p.level == levelFast {
				results[ch] = c.nextFast(v, p.position)
			} else {
				results[ch] = c.next(v, p.position < start, shift)
			}
		}
		for ch := range channels {
			channels[ch][i] = results[ch]
		}
		p.position++
	}
}

// nextFast calculates one sample for the level levelFast.
//
// Parameters:
//   - v: the difference from the stream.
//   - position: the number of samples before the present one.
func (c *oldChannel) nextFast(v int32, position int) int32 {
	c.samples[0], c.samples[1] = c.last, c.samples[0]
	if position < 3 {
		c.last, c.smooth = v, v
		return v
	}
	prediction := c.samples[0]*2 - c.samples[1]
	c.last = v + (prediction*c.firstWeights[0])>>9
	if v^prediction > 0 {
		c.firstWeights[0]++
	} else {
		c.firstWeights[0]--
	}
	c.smooth += c.last
	return c.smooth
}

// next calculates one sample.
//
// Parameters:
//   - v: the difference from the stream.
//   - isStart: the sample has no prediction, because there are not sufficient samples before it.
//   - shift: the number of fractional bits of the weights of the second stage.
func (c *oldChannel) next(v int32, isStart bool, shift int) int32 {
	s, r := &c.samples, &c.results
	s[0], s[1], s[2] = c.last, s[0], s[1]
	r[0], r[1] = c.second, r[0]
	if isStart {
		c.last, c.second = v, v
		c.smooth += v
		return c.smooth
	}
	// step returns the change of a weight, which depends on the sign of a value.
	step := func(value, size int32) int32 { return value>>31&(2*size) - size }

	values := [3]int32{s[0] + (s[2]-s[1])*8, (s[0] - s[1]) * 2, s[0]}
	w := &c.firstWeights
	first := values[0]*w[0] + values[1]*w[1] + values[2]*w[2]
	direction := sign(v)
	w[0] += step(values[0], 1) * direction
	w[1] += step(values[1], 4) * direction
	w[2] += step(values[2], 4) * direction

	line, u := r[0]*2-r[1], &c.secondWeights
	second := line*u[0] - r[0]*u[1]
	c.last = v + first>>11
	direction = sign(c.last)
	u[0] += step(line, 2) * direction
	u[1] -= step(r[0], 1) * direction
	c.second = c.last + second>>shift
	c.smooth = c.second + smooth(c.smooth)
	return c.smooth
}

// signStep returns -1 for a negative number, and 1 for other numbers.
//
// Parameters:
//   - v: the number.
func signStep(v int32) int32 { return v>>31 | 1 }

// applyLongFilter subtracts the prediction of an adaptive filter from the samples.
//
// Parameters:
//   - samples: the samples of the channel.
//   - order: the number of weights. The function does not change as many samples at the start.
//   - shift: the number of fractional bits of the weights.
func applyLongFilter(samples []int32, order, shift int) {
	weights := make([]int32, order)
	for i := order; i < len(samples); i++ {
		history, direction, sum := samples[i-order:i], sign(samples[i]), int32(0)
		for j, v := range history {
			sum += v * weights[j]
			weights[j] += signStep(v) * direction
		}
		samples[i] -= sum >> shift
	}
}

// applyShortFilter subtracts the prediction of an adaptive filter with 8 weights. The filter uses the samples without this change.
//
// Parameters:
//   - samples: the samples.
func applyShortFilter(samples []int32) {
	const (
		order = 8
		shift = 9
	)
	var history, weights [order]int32
	for i, v := range samples {
		sum, direction := int32(0), sign(v)
		for j, old := range history {
			sum += old * weights[j]
			weights[j] += signStep(old) * direction
		}
		copy(history[1:], history[:order-1])
		history[0] = v
		samples[i] = v - sum>>shift
	}
}
