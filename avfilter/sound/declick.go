// the filters adeclick and adeclip, which repair incorrect samples
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/af_adeclick.c in FFmpeg 9.1.

package sound

import (
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
)

func init() {
	register := func(name, description, option, alias, errorsName string, order, threshold float64, detector func(o *avutil.Options) damageDetector) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: []string{"window", "overlap", "arorder", "threshold", option, "method"},
			Aliases: map[string]string{"w": "window", "o": "overlap", "a": "arorder", "t": "threshold", alias: option, "m": "method"},
			Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				return &repairer{
					context: c, errorsName: errorsName, detector: detector(o), next: avutil.NoTimestamp,
					time: o.Float("window", 55, 10, 100), overlap: o.Float("overlap", 75, 50, 95), relativeOrder: o.Float("arorder", order, 0, 25),
					threshold: o.Float("threshold", threshold, 1, 100),
					save:      o.NamedInt("method", 0, 0, 1, map[string]int{"add": 0, "a": 0, "save": 1, "s": 1}) == 1,
				}, nil
			},
		})
	}
	register("adeclick", "Remove impulsive noise from input audio.", "burst", "b", "clicks", 2, 2, func(o *avutil.Options) damageDetector {
		return &clickDetector{burst: o.Float("burst", 2, 0, 10)}
	})
	register("adeclip", "Remove clipping from input audio.", "hsize", "n", "clips", 8, 10, func(o *avutil.Options) damageDetector {
		return &clipDetector{levels: o.Int("hsize", 1000, 100, 9999)}
	})
}

// damageDetector finds the incorrect samples in a window.
type damageDetector interface {
	// detect sets a mark for each incorrect sample. The marks are false at the start.
	detect(r *repairer, c *repairChannel, deviation float64)
}

// repairer replaces incorrect samples. It predicts them from the samples before and after them with autoregression.
type repairer struct {
	context                      *avfilter.Context
	errorsName                   string
	time, overlap, relativeOrder float64
	threshold                    float64
	save                         bool // Use only the center of each window. If not, add the windows.
	detector                     damageDetector
	size, hop, skip              int // The number of samples in a window, between two windows, and before the center.
	order                        int // The number of samples from which the filter predicts a sample.
	weights                      []float64
	channels                     []repairChannel
	enabledQueue                 []bool // Tells for each sample from the input if the timeline enables the filter.
	enabled                      []bool // The same for the samples in the window. The end of the sound does not change the last values.
	next                         int64  // The time of the next output.
	ended                        bool
	remaining                    int // The number of samples until the end of the output.
	samples, errors              int64
}

// repairChannel has the state of a channel.
type repairChannel struct {
	queue         []float64
	input, output []float64 // A window, before and after the repair.
	sum           []float64 // The sum of the output windows.
	marks         []bool    // The incorrect samples in the window.
	repaired      []bool    // The samples that the filter replaced in the window or in an earlier window.

	coefficients, products, work []float64 // The model of the sound.
	positions                    []int     // The positions of the incorrect samples.
	matrix, values               []float64
	starts                       []int // For each row of the matrix, the first column that is not zero.
}

// Negotiate implements [avfilter.Negotiator].
func (r *repairer) Negotiate() error {
	r.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (r *repairer) ConfigureInput(in *avfilter.Link) error {
	r.size = int(max(100, float64(float64(in.SampleRate)*r.time)/1000))
	r.order = int(max(float64(float64(r.size)*r.relativeOrder)/100, 1))
	r.hop = int(max(1, float64(r.size)*(1-r.overlap/100)))
	if r.save {
		r.skip = (r.size - r.hop) / 2
	}
	r.enabled = make([]bool, r.size)
	r.channels = make([]repairChannel, in.Layout.Channels)
	for i := range r.channels {
		c := &r.channels[i]
		c.queue = make([]float64, r.skip)
		c.input, c.output, c.sum = make([]float64, r.size), make([]float64, r.size), make([]float64, 2*r.size)
		c.marks, c.repaired = make([]bool, r.size), make([]bool, r.size)
		c.coefficients, c.products, c.work = make([]float64, r.order+1), make([]float64, r.order+1), make([]float64, r.order+1)
	}
	return r.setWeights()
}

// setWeights calculates the weight of each sample in a window. The weights are the convolution of two rectangles.
func (r *repairer) setWeights() error {
	size := 1 << bits.Len(uint(r.size))
	forward, err := tx.New[float64](tx.RDFT, size, false, 1, 0)
	if err != nil {
		return err
	}
	inverse, err := tx.New[float64](tx.RDFT, size, true, 1/float64(size), 0)
	if err != nil {
		return err
	}
	spectrum := func(length int) []float64 {
		rectangle, out := make([]float64, size+2), make([]float64, size+2)
		for i := range length {
			rectangle[i] = 1
		}
		forward.Real(out, rectangle, 1)
		return out
	}
	product := spectrum(r.size - r.hop)
	first, second := tx.ToComplex(product), tx.ToComplex(spectrum(r.hop))
	for i, a := range first {
		b := second[i]
		first[i].Re, first[i].Im = float64(a.Re*b.Re)-float64(a.Im*b.Im), float64(a.Re*b.Im)+float64(b.Re*a.Im)
	}
	r.weights = make([]float64, size+2)
	inverse.Real(r.weights, product, 1)
	r.weights = r.weights[:r.size]
	scale := 1 / float64(r.size-r.hop)
	for i := range r.weights {
		r.weights[i] *= scale
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (r *repairer) Activate() error {
	if r.context.StopIfClosed() {
		return nil
	}
	in, out := r.context.Inputs[0], r.context.Outputs[0]
	if frame := in.NextSamples(r.size, r.size); frame != nil {
		if r.next == avutil.NoTimestamp {
			r.next = frame.PTS
		}
		eachChannel(frame, func(c int, samples []float64, _ int) { r.channels[c].queue = append(r.channels[c].queue, samples...) })
		for i := range frame.Samples {
			r.enabled[i] = !r.context.Disabled
		}
		r.enabledQueue = append(r.enabledQueue, r.enabled[:frame.Samples]...)
		frame.Release()
	}
	if len(r.channels[0].queue) >= r.size || r.remaining > 0 {
		r.context.SetReady()
		return r.repair()
	}
	if status, _ := in.Status(); status != nil && !r.ended {
		r.ended, r.remaining = true, len(r.channels[0].queue)-r.skip
		r.context.SetReady()
		return nil
	}
	if r.ended {
		out.Finish(io.EOF, r.next)
		return nil
	}
	return r.context.ForwardRequest()
}

// repair sends the samples until the next window to the output.
func (r *repairer) repair() error {
	out := r.context.Outputs[0].NewAudioFrame(r.hop)
	copy(r.enabled, r.enabledQueue)
	eachChannel(out, func(i int, samples []float64, _ int) {
		c := &r.channels[i]
		copy(c.input, c.queue)
		r.repairWindow(c)
		copy(samples, c.sum)
		clear(c.sum[copy(c.sum, c.sum[r.hop:]):])
		clear(c.repaired[copy(c.repaired, c.repaired[r.hop:]):])
		// As in FFmpeg, the count does not include samples that only the last window repaired.
		for _, repaired := range c.repaired[:r.hop] {
			if repaired {
				r.errors++
			}
		}
		c.queue = c.queue[:copy(c.queue, c.queue[min(r.hop, len(c.queue)):])]
	})
	r.enabledQueue = r.enabledQueue[:copy(r.enabledQueue, r.enabledQueue[min(r.hop, len(r.enabledQueue)):])]
	if r.remaining > 0 {
		out.Trim(0, min(r.hop, r.remaining), r.context.Outputs[0].TimeBase)
		r.remaining -= r.hop
	}
	out.PTS = r.next
	link := r.context.Outputs[0]
	r.next += avutil.RescaleTime(int64(r.hop), avutil.Rational{Num: 1, Den: link.SampleRate}, link.TimeBase)
	r.samples += int64(out.Samples * len(r.channels))
	return link.Push(out)
}

// repairWindow replaces the incorrect samples in the input of a channel, and adds the result to the output.
//
// Parameters:
//   - c: the channel.
func (r *repairer) repairWindow(c *repairChannel) {
	deviation := c.model(r.order)
	copy(c.output, c.input)
	if c.isFinite() {
		clear(c.marks)
		r.detector.detect(r, c, deviation)
		// There are not sufficient samples for a prediction at the start and at the end.
		clear(c.marks[:r.order])
		clear(c.marks[r.size-r.order:])
		c.positions = c.positions[:0]
		for i, mark := range c.marks {
			if mark {
				c.positions = append(c.positions, i)
			}
		}
		if len(c.positions) > 0 && c.interpolate(r.order) {
			for i, position := range c.positions {
				if r.enabled[position] {
					c.output[position], c.repaired[position] = c.values[i], true
				}
			}
		}
	}
	if r.save {
		copy(c.sum[:r.hop], c.output[r.skip:])
		return
	}
	for i, v := range c.output {
		c.sum[i] += float64(v * r.weights[i])
	}
}

// model calculates the coefficients that predict a sample from the samples before it, with the algorithm of Levinson and Durbin. The
// result is the standard deviation of the difference between the samples and their prediction.
//
// Parameters:
//   - order: the number of coefficients.
func (c *repairChannel) model(order int) float64 {
	a, k, products := c.work, c.coefficients, c.products
	clear(a)
	correlate(products, c.input, 1/float64(len(c.input)))
	a[0] = -products[1] / products[0]
	alpha := products[0] * (1 - float64(a[0]*a[0]))
	for i := 1; i < order; i++ {
		sum := 0.0
		for j, v := range a[:i] {
			sum += float64(v * products[i-j])
		}
		sum += products[i+1]
		k[i] = -sum / alpha
		alpha *= 1 - float64(k[i]*k[i])
		for j := i - 1; j >= 0; j-- {
			k[j] = a[j] + float64(k[i]*a[i-j-1])
		}
		copy(a, k[:i+1])
	}
	k[0] = 1
	copy(k[1:], a[:order])
	return math.Sqrt(alpha)
}

// correlate calculates the sum of the products of the samples for each distance between two samples. The processor can calculate four
// sums at the same time, because they do not depend on each other.
//
// Parameters:
//   - out: receives the sums.
//   - samples: the samples.
//   - scale: the factor for the sums.
func correlate(out, samples []float64, scale float64) {
	distance := 0
	for ; distance+4 <= len(out); distance += 4 {
		var a, b, c, d float64
		later := samples[distance:]
		count := len(later) - 3
		for j, v := range samples[:count] {
			next := later[j:][:4]
			a += float64(next[0] * v)
			b += float64(next[1] * v)
			c += float64(next[2] * v)
			d += float64(next[3] * v)
		}
		rest := out[distance:][:4]
		rest[0], rest[1], rest[2], rest[3] = a, b, c, d
		for i := range 3 {
			for j := count; j < len(later)-i; j++ {
				rest[i] += float64(later[j+i] * samples[j])
			}
		}
	}
	for ; distance < len(out); distance++ {
		sum := 0.0
		later := samples[distance:]
		for j, v := range samples[:len(later)] {
			sum += float64(later[j] * v)
		}
		out[distance] = sum
	}
	for i := range out {
		out[i] *= scale
	}
}

// isFinite tells if all coefficients are numbers. They are not for silence.
func (c *repairChannel) isFinite() bool {
	for _, v := range c.coefficients {
		if v-v != 0 {
			return false
		}
	}
	return true
}

// interpolate calculates new values for the incorrect samples. It selects the values for which the model has the smallest errors. The
// result is false if this is not possible.
//
// Parameters:
//   - order: the number of coefficients of the model.
func (c *repairChannel) interpolate(order int) bool {
	n := len(c.positions)
	if cap(c.matrix) < n*n {
		c.matrix = make([]float64, n*n)
	}
	if cap(c.values) < n {
		c.values, c.starts = make([]float64, len(c.input)), make([]int, len(c.input))
	}
	c.values, c.starts = c.values[:n], c.starts[:n]
	weights := c.products
	correlate(weights, c.coefficients, 1)
	start := 0
	for i, position := range c.positions {
		for position-c.positions[start] > order {
			start++
		}
		c.starts[i] = start
		row := c.matrix[:n*n][i*n:][:n]
		for j, other := range c.positions[start : i+1] {
			row[start+j] = weights[position-other]
		}
		sum := 0.0
		for j := -order; j <= order; j++ {
			if !c.marks[position-j] {
				sum -= float64(c.input[position-j] * weights[max(j, -j)])
			}
		}
		c.values[i] = sum
	}
	return c.solve(n)
}

// solve solves the system of linear equations for the incorrect samples. It divides the matrix into a triangle, a diagonal and the
// same triangle with exchanged rows and columns. A value before the start of a row stays zero.
//
// Parameters:
//   - n: the number of unknown values. The results replace the constants of the equations.
func (c *repairChannel) solve(n int) bool {
	row := func(i int) []float64 { return c.matrix[i*n:][:n] }
	for i := range n {
		current := row(i)
		for j := c.starts[i]; j < i; j++ {
			other := row(j)
			v := current[j]
			for k := max(c.starts[i], c.starts[j]); k < j; k++ {
				v -= float64(float64(c.matrix[k*n+k]*other[k]) * current[k])
			}
			current[j] = v / other[j]
		}
		v := current[i]
		for j := c.starts[i]; j < i; j++ {
			v -= float64(float64(c.matrix[j*n+j]*current[j]) * current[j])
		}
		if v == 0 {
			return false
		}
		current[i] = v
	}
	values := c.values
	for i := range n {
		v := values[i]
		for j := c.starts[i]; j < i; j++ {
			v -= float64(row(i)[j] * values[j])
		}
		values[i] = v
	}
	for i := n - 1; i >= 0; i-- {
		v := values[i] / row(i)[i]
		for j := i + 1; j < n && c.starts[j] <= i; j++ {
			v -= float64(row(j)[i] * values[j])
		}
		values[i] = v
	}
	return true
}

// Close implements [avfilter.Closer]. It shows the number of incorrect samples.
func (r *repairer) Close() {
	if r.samples > 0 {
		r.context.Log("%s", avutil.Format("Detected %s in %d of %d samples (%.6g%%).", r.errorsName, r.errors, r.samples, 100*float64(r.errors)/float64(r.samples)))
	}
}

// clickDetector finds the samples that are very different from their prediction.
type clickDetector struct {
	burst  float64   // The largest distance between two clicks that the filter repairs together.
	errors []float64 // For each sample, the difference between the sample and its prediction.
}

// detect implements [damageDetector].
func (d *clickDetector) detect(r *repairer, c *repairChannel, deviation float64) {
	if d.errors == nil {
		d.errors = make([]float64, r.size-r.order)
	}
	clear(d.errors)
	for j, v := range c.coefficients {
		samples := c.input[r.order-j:][:len(d.errors)]
		for i := range d.errors {
			d.errors[i] += float64(v * samples[i])
		}
	}
	limit := deviation * r.threshold
	for i, v := range d.errors {
		c.marks[r.order+i] = math.Abs(v) > limit
	}
	burst, previous := int(float64(float64(r.size)*d.burst)/1000), -1
	for i, mark := range c.marks {
		if !mark {
			continue
		}
		if previous >= 0 && i <= previous+burst {
			for j := previous + 1; j < i; j++ {
				c.marks[j] = true
			}
		}
		previous = i
	}
}

// clipDetector finds the samples with the largest amplitude, if many samples have this amplitude.
type clipDetector struct {
	levels int // The number of different amplitudes.
	counts []uint32
}

// detect implements [damageDetector].
func (d *clipDetector) detect(r *repairer, c *repairChannel, _ float64) {
	if d.counts == nil {
		d.counts = make([]uint32, d.levels)
	}
	clear(d.counts)
	for _, v := range c.input {
		d.counts[int(min(math.Abs(v), 1)*float64(d.levels-1))]++
	}
	for level := d.levels - 1; level > 1; level-- {
		if d.counts[level] == 0 {
			continue
		}
		if float64(d.counts[level])/float64(max(d.counts[level-1], 1)) > r.threshold {
			limit := float64(level) / float64(d.levels)
			for i, v := range c.input {
				c.marks[i] = math.Abs(v) >= limit
			}
		}
		break
	}
}
