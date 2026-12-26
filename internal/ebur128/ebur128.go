// Loudness of sound according to EBU R 128 and ITU-R BS.1770
// Copyright (c) 2011 Jan Kokemüller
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

// Ported to Go from libavfilter/ebur128.c in FFmpeg 9.1.

// Package ebur128 measures the loudness of sound according to EBU R 128 and ITU-R BS.1770.
//
// The license of libebur128, which FFmpeg used for its version, is in this file:
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.
package ebur128

import (
	"math"
	"sort"
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// Silence is the loudness in LUFS below which the measurement ignores sound.
const Silence = -70

// bins is the number of parts in a histogram. Each part is 0.1 LU wide, and the first one starts at [Silence].
const bins = 1000

// histogram counts blocks of sound with approximately the same energy.
type histogram [bins]int

// energies has the energy in the middle of each part of a histogram. limits has the energy at the start of each part.
var energies, limits = func() (func() *[bins]float64, func() *[bins]float64) {
	table := func(first float64) func() *[bins]float64 {
		return sync.OnceValue(func() *[bins]float64 {
			var values [bins]float64
			for i := range values {
				values[i] = libm.Pow(10, (float64(i)/10+first+0.691)/10)
			}
			return &values
		})
	}
	return table(Silence + 0.05), table(Silence)
}()

// bin returns the part of a histogram for an energy. The energy must not be less than the first limit.
//
// Parameters:
//   - energy: the energy.
func bin(energy float64) int {
	return max(0, sort.Search(bins, func(i int) bool { return energy < limits()[i] })-1)
}

// firstBin returns the first part of a histogram with a middle that is not below an energy.
//
// Parameters:
//   - energy: the energy.
func firstBin(energy float64) int {
	if energy < limits()[0] {
		return 0
	}
	i := bin(energy)
	if energy > energies()[i] {
		i++
	}
	return i
}

// sum returns the number of blocks in a histogram and their total energy.
//
// Parameters:
//   - first: the first part to use.
func (h *histogram) sum(first int) (count int, energy float64) {
	for i := first; i < bins; i++ {
		count += h[i]
		energy += float64(float64(h[i]) * energies()[i])
	}
	return count, energy
}

// loudness converts an energy to LUFS.
//
// Parameters:
//   - energy: the energy.
func loudness(energy float64) float64 {
	if energy <= 0 {
		return math.Inf(-1)
	}
	return float64(10*libm.Log10(energy)) - 0.691
}

// Meter measures the loudness of sound.
type Meter struct {
	channels []channel
	a, b     [5]float64 // The coefficients of the filter.

	block    int // The number of samples in 100 ms.
	size     int // The number of samples in a ring.
	position int // The position of the next sample in the rings.
	needed   int // The number of samples until the next measurement.
	recent   int // The number of samples since the start of the last short-term block.

	blocks, shortTerm histogram
}

// channel has the state of one channel.
type channel struct {
	weight float64    // The factor for the energy. It is 0 if the channel has no effect.
	state  [4]float64 // The last values of the filter.
	ring   []float64  // The filtered samples of the last 3 seconds.
	peak   float64    // The largest absolute value.
}

// New makes a meter.
//
// Parameters:
//   - channels: the number of channels. The order of the channels is the usual one of FFmpeg.
//   - rate: the sample rate.
//   - dualMono: a single channel is for two loudspeakers.
func New(channels, rate int, dualMono bool) *Meter {
	const surround = 1.41
	weights := []float64{1, 1, 1, 0, surround, surround}
	switch channels {
	case 4:
		weights = []float64{1, 1, surround, surround}
	case 5:
		weights = []float64{1, 1, 1, surround, surround}
	case 1:
		if dualMono {
			weights = []float64{2}
		}
	}
	m := &Meter{channels: make([]channel, channels), block: (rate + 5) / 10}
	m.size = rate * 3
	if rest := m.size % m.block; rest != 0 {
		m.size += m.block - rest
	}
	m.needed = m.block * 4 // The first measurement is for 400 ms.
	for i := range m.channels {
		if i < len(weights) {
			m.channels[i].weight = weights[i]
		}
		m.channels[i].ring = make([]float64, m.size)
	}
	shelfA, shelfB, passA, passB := weighting(float64(rate))
	m.a, m.b = multiply(shelfA, passA), multiply(shelfB, passB)
	return m
}

// weighting calculates the filters for the measurement: a high shelf for the effect of the head, and a high-pass filter.
// The results are the coefficients of the recursive part and of the other part.
//
// Parameters:
//   - rate: the sample rate.
func weighting(rate float64) (shelfA, shelfB, passA, passB [3]float64) {
	high := libm.Pow(10, 3.999843853973347/20)
	band := libm.Pow(high, 0.4996667741545416)
	// denominator returns the coefficients of the recursive part, and the divisor for the other part.
	denominator := func(frequency, quality float64) (a [3]float64, k, ratio, divisor float64) {
		k = libm.Tan(math.Pi * frequency / rate)
		ratio = k / quality
		square := float64(k * k)
		divisor = 1 + ratio + square
		return [3]float64{1, float64(2*(square-1)) / divisor, (1 - ratio + square) / divisor}, k, ratio, divisor
	}
	shelfA, k, _, divisor := denominator(1681.974450955533, 0.7071752369554196)
	square, middle := float64(k*k), float64(band*k)/0.7071752369554196
	shelfB = [3]float64{(high + middle + square) / divisor, float64(2*(square-high)) / divisor,
		(high - middle + square) / divisor}
	passA, _, _, _ = denominator(38.13547087602444, 0.5003270373238773)
	return shelfA, shelfB, passA, [3]float64{1, -2, 1}
}

// multiply returns the product of two polynomials.
//
// Parameters:
//   - p, q: the coefficients.
func multiply(p, q [3]float64) [5]float64 {
	return [5]float64{
		float64(p[0] * q[0]),
		float64(p[0]*q[1]) + float64(p[1]*q[0]),
		float64(p[0]*q[2]) + float64(p[1]*q[1]) + float64(p[2]*q[0]),
		float64(p[1]*q[2]) + float64(p[2]*q[1]),
		float64(p[2] * q[2]),
	}
}

// Add measures more samples.
//
// Parameters:
//   - samples: the samples. The samples of the channels follow each other.
func (m *Meter) Add(samples []float64) {
	for len(samples) > 0 {
		count := min(m.needed, len(samples)/len(m.channels))
		for i := range m.channels {
			m.channels[i].filter(&m.a, &m.b, samples[i:], len(m.channels), m.position, count)
		}
		samples = samples[count*len(m.channels):]
		m.position += count
		m.recent += count
		if m.needed -= count; m.needed > 0 {
			return
		}
		m.needed = m.block
		if energy := m.energy(m.block * 4); energy >= limits()[0] {
			m.blocks[bin(energy)]++
		}
		if m.recent == m.block*30 {
			if energy := m.energy(m.block * 30); energy >= limits()[0] {
				m.shortTerm[bin(energy)]++
			}
			m.recent = m.block * 20
		}
		if m.position == m.size {
			m.position = 0
		}
	}
}

// filter puts filtered samples in the ring.
//
// Parameters:
//   - a, b: the coefficients.
//   - samples: the samples, with those of other channels between them.
//   - step: the distance between two samples of this channel.
//   - position: the position in the ring.
//   - count: the number of samples.
func (c *channel) filter(a, b *[5]float64, samples []float64, step, position, count int) {
	c.peak = max(c.peak, largest(samples, step, count))
	if c.weight == 0 {
		return
	}
	v1, v2, v3, v4 := c.state[0], c.state[1], c.state[2], c.state[3]
	for i := range c.ring[position:][:count] {
		v0 := samples[i*step] - float64(a[1]*v1) - float64(a[2]*v2) - float64(a[3]*v3) - float64(a[4]*v4)
		c.ring[position+i] = float64(b[0]*v0) + float64(b[1]*v1) + float64(b[2]*v2) + float64(b[3]*v3) + float64(b[4]*v4)
		v1, v2, v3, v4 = v0, v1, v2, v3
	}
	c.state = [4]float64{v1, v2, v3, v4}
	for i, v := range c.state { // Very small numbers are slow on some processors.
		if math.Abs(v) < 0x1p-1022 {
			c.state[i] = 0
		}
	}
}

// largest returns the largest absolute value.
//
// Parameters:
//   - samples: the samples, with those of other channels between them.
//   - step: the distance between two samples of this channel.
//   - count: the number of samples.
func largest(samples []float64, step, count int) float64 {
	peak := 0.
	for i := range count {
		if size := math.Abs(samples[i*step]); size > peak {
			peak = size
		}
	}
	return peak
}

// energy returns the mean energy of the last samples of all channels.
//
// Parameters:
//   - count: the number of samples.
func (m *Meter) energy(count int) float64 {
	total := 0.
	for i := range m.channels {
		c := &m.channels[i]
		if c.weight == 0 {
			continue
		}
		sum := 0.
		if m.position < count {
			// The order of the sum is the same as in FFmpeg, because it has an effect on the last bits.
			sum = addSquares(sum, c.ring[:m.position])
			sum = addSquares(sum, c.ring[m.size-(count-m.position):])
		} else {
			sum = addSquares(sum, c.ring[m.position-count:m.position])
		}
		total += float64(sum * c.weight)
	}
	return total / float64(count)
}

// addSquares adds the squares of samples to a sum.
//
// Parameters:
//   - sum: the sum.
//   - samples: the samples.
func addSquares(sum float64, samples []float64) float64 {
	for _, x := range samples {
		sum += float64(x * x)
	}
	return sum
}

// threshold returns the energy below which a block has no effect on the global loudness. The number of blocks is 0 if
// there was only silence.
func (m *Meter) threshold() (count int, energy float64) {
	count, energy = m.blocks.sum(0)
	if count > 0 {
		energy = float64(energy / float64(count) * 0.1)
	}
	return count, energy
}

// Threshold returns the relative threshold in LUFS.
func (m *Meter) Threshold() float64 {
	count, energy := m.threshold()
	if count == 0 {
		return Silence
	}
	return loudness(energy)
}

// Global returns the integrated loudness of all sound in LUFS. The result is negative infinity if there was only silence.
func (m *Meter) Global() float64 {
	count, energy := m.threshold()
	if count > 0 {
		count, energy = m.blocks.sum(firstBin(energy))
	}
	if count == 0 {
		return math.Inf(-1)
	}
	return loudness(energy / float64(count))
}

// ShortTerm returns the loudness of the last 3 seconds in LUFS.
func (m *Meter) ShortTerm() float64 { return loudness(m.energy(m.block * 30)) }

// Range returns the loudness range in LU. It is the difference between quiet and loud parts, according to EBU Tech 3342.
func (m *Meter) Range() float64 {
	count, energy := m.shortTerm.sum(0)
	if count == 0 {
		return 0
	}
	first := firstBin(float64(0.01 * (energy / float64(count))))
	count, _ = m.shortTerm.sum(first)
	if count == 0 {
		return 0
	}
	// level returns the loudness that a part of the blocks does not exceed.
	level := func(part float64) float64 {
		place, sum, i := int(float64(float64(count-1)*part)+0.5), 0, first
		for ; sum <= place; i++ {
			sum += m.shortTerm[i]
		}
		return loudness(energies()[i-1])
	}
	return level(0.95) - level(0.1)
}

// Peak returns the largest absolute value of the samples of all channels.
func (m *Meter) Peak() float64 {
	peak := 0.
	for i := range m.channels {
		peak = max(peak, m.channels[i].peak)
	}
	return peak
}
