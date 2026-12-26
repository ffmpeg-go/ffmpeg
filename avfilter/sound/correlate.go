// the filter axcorrelate, which compares two sounds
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

// Ported to Go from libavfilter/af_axcorrelate.c in FFmpeg 9.1.

package sound

import (
	"io"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "axcorrelate", Description: "Cross-correlate two audio streams.", Options: []string{"size", "algo"},
		Inputs:  []avfilter.Pad{{Name: "axcorrelate0", Type: avutil.MediaAudio}, {Name: "axcorrelate1", Type: avutil.MediaAudio}},
		Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &correlator{
				pairedInputs: pairedInputs{context: c, formats: realFormats}, size: o.Int("size", 256, 2, 131072), next: avutil.NoTimestamp,
				algorithm: o.NamedInt("algo", correlationBest, 0, correlationBest, map[string]int{
					"slow": correlationSlow, "fast": correlationFast, "best": correlationBest,
				}),
			}, nil
		},
	})
}

// These are the values of the option algo.
const (
	correlationSlow = iota // Calculate the energies of each segment again.
	correlationFast        // Do not subtract the mean values.
	correlationBest
)

// correlator tells for each sample how similar two sounds are in the segment that starts at the sample.
type correlator struct {
	pairedInputs
	size, algorithm int
	queues          correlationQueues
	next            int64 // The time of the next output.
	ended           bool
}

// correlationQueues has the samples of two sounds that do not have a result.
type correlationQueues interface {
	// add adds samples to one of the two sounds.
	add(input int, frame *avutil.Frame)
	// addSilence adds zeros to the two sounds.
	addSilence(samples int)
	// available returns the number of samples that the two sounds have.
	available() int
	// take calculates the results for the first samples and removes the samples.
	take(out *avutil.Frame)
	// shorter returns the index of the sound that needs more samples.
	shorter() int
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (c *correlator) ConfigureOutput(out *avfilter.Link) error {
	if out.SampleFormat == avutil.SampleDoublePlanar {
		c.queues = newCorrelation(c, out.Layout.Channels, 1e-9)
	} else {
		c.queues = newCorrelation[float32](c, out.Layout.Channels, 1e-6)
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (c *correlator) Activate() error {
	if c.context.StopIfClosed() {
		return nil
	}
	out := c.context.Outputs[0]
	for i, in := range c.context.Inputs {
		if frame := in.Next(); frame != nil && !c.ended {
			if c.next == avutil.NoTimestamp {
				c.next = frame.PTS
			}
			c.queues.add(i, frame)
			frame.Release()
		}
	}
	if samples := c.queues.available() - c.size; samples > 0 {
		frame := out.NewAudioFrame(samples)
		c.queues.take(frame)
		frame.PTS = c.next
		c.next += int64(samples)
		c.context.SetReady()
		return out.Push(frame)
	}
	if c.ended {
		out.Finish(io.EOF, c.next)
		return nil
	}
	for _, in := range c.context.Inputs {
		if status, _ := in.Status(); status != nil && !c.ended {
			c.ended = true
			c.queues.addSilence(c.size)
			c.context.SetReady()
			return nil
		}
	}
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	c.context.Inputs[c.queues.shorter()].Request()
	return nil
}

// correlation is an implementation of [correlationQueues].
type correlation[F real] struct {
	size, algorithm int
	least           F // A smaller energy gives the result 0.
	channels        []correlationChannel[F]
}

// correlationChannel has the state of a channel.
type correlationChannel[F real] struct {
	samples  [2][]F
	started  bool
	sums     [2]F // The sum of the samples in the segment for each sound.
	energies [2]F // The sum of the squares.
	product  F    // The sum of the products of the two sounds.
}

// newCorrelation makes the queues.
//
// Parameters:
//   - c: the filter.
//   - channels: the number of channels.
//   - least: refer to [correlation].
func newCorrelation[F real](c *correlator, channels int, least F) *correlation[F] {
	return &correlation[F]{c.size, c.algorithm, least, make([]correlationChannel[F], channels)}
}

// add implements [correlationQueues].
func (q *correlation[F]) add(input int, frame *avutil.Frame) {
	eachChannel(frame, func(c int, samples []F, _ int) {
		queue := &q.channels[c].samples[input]
		*queue = append(*queue, samples...)
	})
}

// addSilence implements [correlationQueues].
func (q *correlation[F]) addSilence(samples int) {
	for i := range q.channels {
		for j, queue := range q.channels[i].samples {
			q.channels[i].samples[j] = append(queue, make([]F, samples)...)
		}
	}
}

// available implements [correlationQueues].
func (q *correlation[F]) available() int {
	return min(len(q.channels[0].samples[0]), len(q.channels[0].samples[1]))
}

// shorter implements [correlationQueues].
func (q *correlation[F]) shorter() int {
	if len(q.channels[0].samples[0]) > q.size {
		return 1
	}
	return 0
}

// take implements [correlationQueues].
func (q *correlation[F]) take(out *avutil.Frame) {
	eachChannel(out, func(c int, results []F, _ int) {
		channel := &q.channels[c]
		if !channel.started {
			channel.start(q.size)
		}
		switch q.algorithm {
		case correlationSlow:
			channel.slow(results, q.size, q.least)
		case correlationFast:
			channel.fast(results, q.size, q.least)
		default:
			channel.best(results, q.size, q.least)
		}
		for i, queue := range channel.samples {
			channel.samples[i] = queue[:copy(queue, queue[len(results):])]
		}
	})
}

// start calculates the sums for the first segment.
//
// Parameters:
//   - size: the number of samples in a segment.
func (c *correlationChannel[F]) start(size int) {
	c.started = true
	for i, x := range c.samples[0][:size] {
		y := c.samples[1][i]
		c.sums[0] += x
		c.sums[1] += y
		c.energies[0] += F(x * x)
		c.energies[1] += F(y * y)
		c.product += F(x * y)
	}
}

// moveSums changes the sums of the samples for the next segment.
//
// Parameters:
//   - n: the index of the first sample in the segment.
//   - size: the number of samples in a segment.
func (c *correlationChannel[F]) moveSums(n, size int) {
	for i, samples := range c.samples {
		c.sums[i] = c.sums[i] - samples[n] + samples[n+size]
	}
}

// moveProducts changes the energies and the sum of the products for the next segment.
//
// Parameters: refer to [correlationChannel.moveSums].
func (c *correlationChannel[F]) moveProducts(n, size int) {
	x, y, newX, newY := c.samples[0][n], c.samples[1][n], c.samples[0][n+size], c.samples[1][n+size]
	c.product = c.product - F(x*y) + F(newX*newY)
	c.energies[0] = max(c.energies[0]-F(x*x)+F(newX*newX), 0)
	c.energies[1] = max(c.energies[1]-F(y*y)+F(newY*newY), 0)
}

// slow calculates the results with the algorithm "slow".
//
// Parameters:
//   - results: receives the results.
//   - size: the number of samples in a segment.
//   - least: refer to [correlation].
func (c *correlationChannel[F]) slow(results []F, size int, least F) {
	count, sqrt := F(size), mathOf[F]().sqrt
	for n := range results {
		first, second := c.sums[0]/count, c.sums[1]/count
		var product, energyX, energyY F
		y := c.samples[1][n:][:size]
		for i, v := range c.samples[0][n:][:size] {
			a, b := v-first, y[i]-second
			product += F(a * b)
			energyX += F(a * a)
			energyY += F(b * b)
		}
		product /= count
		results[n] = 0
		if energy := sqrt(F(energyX*energyY) / count / count); !(energy <= least) {
			results[n] = product / energy
		}
		c.moveSums(n, size)
	}
}

// fast calculates the results with the algorithm "fast".
//
// Parameters: refer to [correlationChannel.slow].
func (c *correlationChannel[F]) fast(results []F, size int, least F) {
	count, sqrt := F(size), mathOf[F]().sqrt
	for n := range results {
		results[n] = 0
		if energy := sqrt(F(c.energies[0]*c.energies[1]) / count / count); !(energy <= least) {
			results[n] = min(max(c.product/count/energy, -1), 1)
		}
		c.moveProducts(n, size)
	}
}

// best calculates the results with the algorithm "best".
//
// Parameters: refer to [correlationChannel.slow].
func (c *correlationChannel[F]) best(results []F, size int, least F) {
	count, sqrt := F(size), mathOf[F]().sqrt
	for n := range results {
		first, second := c.sums[0]/count, c.sums[1]/count
		product := c.product - F(F(count*first)*second)
		energy := F(sqrt(max(c.energies[0]-F(F(count*first)*first), 0)) * sqrt(max(c.energies[1]-F(F(count*second)*second), 0)))
		results[n] = 0
		if !(energy <= least) {
			results[n] = min(max(product/energy, -1), 1)
		}
		c.moveSums(n, size)
		c.moveProducts(n, size)
	}
}
