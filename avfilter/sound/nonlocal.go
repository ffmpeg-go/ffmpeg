// the filter anlmdn, which removes noise
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/af_anlmdn.c in FFmpeg 9.1.

package sound

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(effectKind{
		name: "anlmdn", description: "Reduce broadband noise from stream using Non-Local Means.", timeline: avfilter.InternalTimeline,
		options: []string{"strength", "patch", "research", "output", "smooth"}, formats: realFormats[:1], wrap: withBlocks,
		aliases: map[string]string{"s": "strength", "p": "patch", "r": "research", "o": "output", "m": "smooth"},
		make: func(o *avutil.Options) (processor, error) {
			return &nonLocalMeans{
				strength: single(o, "strength", 0.00001, 0.00001, 10000), smooth: single(o, "smooth", 11, 1, 1000),
				patchTime:  durationOption(o, "patch", 2000, 1000, 100000),
				searchTime: durationOption(o, "research", 6000, 2000, 300000),
				output:     o.NamedInt("output", denoisedSound, 0, removedNoise, map[string]int{"i": noisySound, "o": denoisedSound, "n": removedNoise}),
			}, nil
		},
	})
}

// These are the values of the option output.
const (
	noisySound = iota
	denoisedSound
	removedNoise
)

// nonLocalMeans replaces each sample with the mean value of the adjacent samples. A sample has more weight if the sound near it is
// similar to the sound near the sample that the filter replaces.
type nonLocalMeans struct {
	strength, smooth      float32
	patchTime, searchTime int64
	output                int
	patch                 int // The number of samples on each side for a comparison.
	search                int // The number of samples on each side for the mean value.
	scale                 float32
	weights               []float32 // The weight for each difference.
	weightScale           float32   // The number of items in weights for a difference of 1.
	channels              []nonLocalChannel
}

// nonLocalChannel has the state of a channel.
type nonLocalChannel struct {
	samples     []float32 // The last samples.
	differences []float32 // The differences between the sound near the current sample and the sound near the other samples.
}

// durationOption reads an option with a duration in microseconds.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the permitted range.
func durationOption(o *avutil.Options, name string, value, low, high int64) int64 {
	return avutil.Option(o, name, value, func(s string) (int64, error) {
		duration, err := avutil.ParseDuration(s)
		if err == nil && (duration < low || duration > high) {
			err = fmt.Errorf("%q is not a time from %d to %d microseconds", s, low, high)
		}
		return duration, err
	})
}

// configure implements [processor].
func (n *nonLocalMeans) configure(in *avfilter.Link) error {
	samples := func(time int64) int {
		return int(avutil.RescaleTime(time, avutil.Microseconds, avutil.Rational{Num: 1, Den: in.SampleRate}))
	}
	n.patch, n.search = samples(n.patchTime), samples(n.searchTime)
	n.scale = 65536 / float32(4*n.patch+2) / float32(math.Sqrt(float64(n.strength)))
	const size = 1 << 20
	n.weightScale = float32(1 / n.smooth * size)
	n.weights = make([]float32, size)
	for i := range n.weights {
		n.weights[i] = libm.Exp32(float32(-i) / n.weightScale)
	}
	n.channels = make([]nonLocalChannel, in.Layout.Channels)
	for i := range n.channels {
		n.channels[i] = nonLocalChannel{make([]float32, n.block()+2*(n.patch+n.search)), make([]float32, 2*n.search)}
	}
	return nil
}

// block returns the number of samples in a frame.
func (n *nonLocalMeans) block() int { return 2*n.patch + 1 }

// process implements [processor].
func (n *nonLocalMeans) process(frame *avutil.Frame, disabled bool) {
	eachChannel(frame, func(c int, samples []float32, _ int) { n.filter(&n.channels[c], samples, disabled) })
}

// filter changes the samples of a channel.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples.
//   - disabled: true if the timeline disables the filter.
func (n *nonLocalMeans) filter(c *nonLocalChannel, samples []float32, disabled bool) {
	kept := copy(c.samples, c.samples[n.block():])
	clear(c.samples[kept+copy(c.samples[kept:], samples):])

	limit := min(n.smooth, float32(len(n.weights))/n.weightScale)
	for i := range samples {
		// The slices start at the first sample near the sample that the filter replaces.
		position := i + n.patch + n.search
		before, after := c.samples[i+n.patch:][:n.search], c.samples[position+1:][:n.search]
		if i == 0 {
			for j := range n.search {
				c.differences[j] = n.difference(c.samples, position, n.patch+j)
				c.differences[n.search+j] = n.difference(c.samples, position, position+1+j)
			}
		} else {
			moveDifferences(c.differences[:n.search], c.samples[i-1:], c.samples[position-n.patch-1], c.samples[i+2*n.patch:], c.samples[position+n.patch])
			moveDifferences(c.differences[n.search:], c.samples[position-n.patch:], c.samples[position-n.patch-1], c.samples[position+n.patch+1:], c.samples[position+n.patch])
		}
		sample := c.samples[position]
		if disabled {
			before, after = nil, nil
		}
		sum, total := float32(0), float32(0)
		for side, near := range [2][]float32{before, after} {
			differences := c.differences[side*n.search:][:len(near)]
			for j, difference := range differences {
				if difference < 0 {
					differences[j], difference = 0, 0
				}
				if difference = float32(difference * n.scale); difference < limit {
					weight := n.weights[int(difference*n.weightScale)]
					sum += float32(weight * near[j])
					total += weight
				}
			}
		}
		mean := (sum + sample) / (total + 1)
		switch n.output {
		case noisySound:
			samples[i] = sample
		case denoisedSound:
			samples[i] = mean
		case removedNoise:
			samples[i] = sample - mean
		}
	}
}

// difference returns the difference between the sound near two samples.
//
// Parameters:
//   - samples: the samples of a channel.
//   - i, j: the positions of the two samples.
func (n *nonLocalMeans) difference(samples []float32, i, j int) float32 {
	sum := float32(0)
	second := samples[j-n.patch:][:n.block()]
	for k, v := range samples[i-n.patch:][:n.block()] {
		d := v - second[k]
		sum += float32(d * d)
	}
	return sum
}

// moveDifferences changes the differences for the next sample. It subtracts the oldest pair of samples and adds the newest pair.
//
// Parameters:
//   - differences: the differences.
//   - oldest: the oldest sample for each difference.
//   - first: the oldest sample near the current sample.
//   - newest: the newest sample for each difference.
//   - last: the newest sample near the current sample.
func moveDifferences(differences, oldest []float32, first float32, newest []float32, last float32) {
	oldest, newest = oldest[:len(differences)], newest[:len(differences)]
	for i, v := range oldest {
		a, b := first-v, last-newest[i]
		differences[i] += float32(b*b) - float32(a*a)
	}
}
