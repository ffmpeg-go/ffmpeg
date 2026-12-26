// Measurement of the loudness each 100 ms
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavfilter/f_ebur128.c in FFmpeg 9.1.

package ebur128

import (
	"math"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	grain    = 100                    // The number of parts of a fine histogram for each LU.
	fineBins = (10-Silence)*grain + 1 // The histogram is from Silence to 10 LUFS.
	noEnergy = 1e-12                  // The energy of silence. It prevents a logarithm of 0.
)

// fineEnergies has the energy of each part of a fine histogram.
var fineEnergies = sync.OnceValue(func() *[fineBins]float64 {
	var values [fineBins]float64
	for i := range values {
		values[i] = libm.Exp10((fineLoudness(i) + 0.691) / 10)
	}
	return &values
})

// fineLoudness returns the loudness of a part of a fine histogram.
//
// Parameters:
//   - i: the part.
func fineLoudness(i int) float64 { return float64(i)/grain + Silence }

// fineBin returns the part of a fine histogram for a loudness.
//
// Parameters:
//   - loudness: the loudness in LUFS.
func fineBin(loudness float64) int { return min(max(int((loudness-Silence)*grain), 0), fineBins-1) }

// gate collects the blocks that are not silent. It ignores blocks that are much quieter than the mean.
type gate struct {
	size      int     // The number of samples in a block.
	margin    float64 // The difference between the mean and the threshold in LU. It is negative.
	histogram [fineBins]uint32
	energy    float64 // The sum of the energies of all blocks.
	blocks    int
	threshold float64
}

// add adds a block. It returns the first part of the histogram that is above the threshold.
//
// Parameters:
//   - energy, level: the energy and the loudness of the block.
func (g *gate) add(energy, level float64) int {
	g.histogram[fineBin(level)]++
	g.energy += energy
	g.blocks++
	mean := g.energy / float64(g.blocks)
	if mean == 0 {
		mean = noEnergy
	}
	g.threshold = loudness(mean) + g.margin
	return fineBin(g.threshold)
}

// Result is the present state of a [Scanner]. The loudness is in LUFS.
type Result struct {
	Momentary, ShortTerm      float64 // The loudness of the last 400 ms and of the last 3 s.
	Integrated, Range         float64
	Low, High                 float64 // The limits of the loudness range.
	Threshold, RangeThreshold float64
}

// Scanner measures the loudness of sound each 100 ms. The difference from a [Meter] is that the loudness of the last
// seconds is always available, and that the results have more precision.
type Scanner struct {
	rate, block     int
	channels        []scannedChannel
	shelfA, shelfB  [3]float64
	passA, passB    [3]float64
	position, count int // The position in the rings, and the number of samples until now.
	short, long     gate
	result          Result
	correction      float64 // The loudness that a second loudspeaker adds.
}

// scannedChannel has the state of one channel.
type scannedChannel struct {
	weight                  float64
	shelf, pass             [2]float64 // The states of the filters.
	ring                    []float64  // The squares of the samples of the last 3 s.
	shortEnergy, longEnergy float64    // The sums of the last 400 ms and 3 s.
}

// NewScanner makes a scanner.
//
// Parameters:
//   - layout: the channels.
//   - rate: the sample rate.
//   - correction: the loudness that the scanner adds to the result, for a single channel with two loudspeakers.
func NewScanner(layout avutil.ChannelLayout, rate int, correction float64) *Scanner {
	s := &Scanner{
		rate: rate, block: max(rate/10, 1), channels: make([]scannedChannel, layout.Channels), correction: correction,
		short: gate{size: rate * 2 / 5, margin: -10}, long: gate{size: rate * 3, margin: -20}, result: Result{Integrated: Silence},
	}
	s.shelfA, s.shelfB, s.passA, s.passB = weighting(float64(rate))
	channels := layout.List()
	for i := range s.channels {
		weight := 1.
		if i < len(channels) {
			switch channels[i].String() {
			case "LFE", "LFE2":
				weight = 0
			case "BL", "BC", "BR", "SL", "SR", "SDL", "SDR":
				weight = 1.41
			}
		}
		s.channels[i] = scannedChannel{weight: weight, ring: make([]float64, s.long.size)}
	}
	return s
}

// Block returns the number of samples between two results.
func (s *Scanner) Block() int { return s.block }

// Add measures samples until the next result or until the end of the samples. It returns the number of samples that it used
// for each channel, and tells if there is a new result.
//
// Parameters:
//   - samples: the samples. The samples of the channels follow each other.
func (s *Scanner) Add(samples []float64) (used int, ready bool) {
	step := len(s.channels)
	used = min(s.block-s.count%s.block, len(samples)/step)
	for c := range s.channels {
		s.filter(&s.channels[c], samples[c:], step, used)
	}
	s.count += used
	s.position = (s.position + used) % s.long.size
	if used == 0 || s.count%s.block != 0 {
		return used, false
	}
	s.update()
	return used, true
}

// filter adds the energy of the samples of one channel to the sums.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples, with those of other channels between them.
//   - step: the distance between two samples of this channel.
//   - count: the number of samples.
func (s *Scanner) filter(c *scannedChannel, samples []float64, step, count int) {
	shelf, pass := c.shelf, c.pass
	short, long := c.shortEnergy, c.longEnergy
	position := s.position
	old := position - s.short.size // The position of the sample that leaves the sum for 400 ms.
	if old < 0 {
		old += len(c.ring)
	}
	for i := range count {
		x := samples[i*step]
		y := float64(s.shelfB[0]*x) + shelf[0]
		shelf[0] = shelf[1] - float64(s.shelfA[1]*y) + float64(s.shelfB[1]*x) // This order gives the residue of FFmpeg.
		shelf[1] = float64(s.shelfB[2]*x) - float64(s.shelfA[2]*y)
		z := float64(s.passB[0]*y) + pass[0]
		pass[0] = pass[1] - float64(s.passA[1]*z) + float64(s.passB[1]*y)
		pass[1] = float64(s.passB[2]*y) - float64(s.passA[2]*z)

		energy := float64(z * z)
		short += energy - c.ring[old]
		long += energy - c.ring[position]
		c.ring[position] = energy
		if position++; position == len(c.ring) {
			position = 0
		}
		if old++; old == len(c.ring) {
			old = 0
		}
	}
	c.shelf, c.pass = shelf, pass
	c.shortEnergy, c.longEnergy = short, long
}

// energy returns the mean energy of the last samples of all channels.
//
// Parameters:
//   - g: the gate for blocks of this length.
//   - sum: returns the sum of one channel.
func (s *Scanner) energy(g *gate, sum func(c *scannedChannel) float64) float64 {
	total := noEnergy
	if s.count < g.size {
		return total
	}
	for i := range s.channels {
		total += float64(s.channels[i].weight * sum(&s.channels[i]))
	}
	return total / float64(g.size)
}

// update calculates the result.
func (s *Scanner) update() {
	r := &s.result
	short := s.energy(&s.short, func(c *scannedChannel) float64 { return c.shortEnergy })
	long := s.energy(&s.long, func(c *scannedChannel) float64 { return c.longEnergy })
	r.Momentary, r.ShortTerm = loudness(short), loudness(long)
	if r.Momentary >= Silence {
		var sum float64
		var count uint64
		first := s.short.add(short, r.Momentary)
		for i, n := range s.short.histogram[first:] {
			count += uint64(n)
			sum += float64(float64(n) * fineEnergies()[first+i])
		}
		if count > 0 {
			r.Integrated = loudness(sum/float64(count)) - s.correction
		}
	}
	if r.ShortTerm >= Silence {
		s.updateRange(s.long.add(long, r.ShortTerm))
	}
	r.Threshold, r.RangeThreshold = s.short.threshold, s.long.threshold
	r.Momentary -= s.correction
	r.ShortTerm -= s.correction
}

// updateRange calculates the loudness range.
//
// Parameters:
//   - first: the first part of the histogram that is above the threshold.
func (s *Scanner) updateRange(first int) {
	total := uint64(0)
	for _, n := range s.long.histogram[first:] {
		total += uint64(n)
	}
	if total == 0 {
		return
	}
	count, limit := uint64(0), uint64(float64(float64(10*total)*0.01)+0.5)
	for i := first; i < fineBins; i++ {
		if count += uint64(s.long.histogram[i]); count >= limit {
			s.result.Low = fineLoudness(i)
			break
		}
	}
	count, limit = total, uint64(float64(float64(95*total)*0.01)+0.5)
	for i := fineBins - 1; i >= 0; i-- {
		if count -= min(count, uint64(s.long.histogram[i])); count < limit {
			s.result.High = fineLoudness(i)
			break
		}
	}
	s.result.Range = s.result.High - s.result.Low
}

// Result returns the last result.
func (s *Scanner) Result() Result { return s.result }

// Summary returns the result for the end of the sound. The difference from [Scanner.Result] is that the correction is also
// in the thresholds and in the limits of the loudness range.
func (s *Scanner) Summary() Result {
	r := s.result
	r.Threshold = s.short.threshold - s.correction
	r.RangeThreshold = s.long.threshold - s.correction
	r.Low -= s.correction
	r.High -= s.correction
	return r
}

// AddPeaks increases peaks if the samples are larger. It returns the largest peak.
//
// Parameters:
//   - peaks: the largest absolute value of each channel until now.
//   - samples: the samples. The samples of the channels follow each other.
func AddPeaks(peaks, samples []float64) float64 {
	result := 0.
	for c := range peaks {
		peaks[c] = math.Max(peaks[c], largest(samples[min(c, len(samples)):], len(peaks), len(samples)/len(peaks)))
		result = max(result, peaks[c])
	}
	return result
}
