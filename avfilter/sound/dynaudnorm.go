// Dynamic Audio Normalizer
// Copyright (c) 2015 LoRd_MuldeR <mulder2@gmx.de>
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

// Ported to Go from libavfilter/af_dynaudnorm.c in FFmpeg 9.1.

package sound

import (
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "dynaudnorm", Description: "Dynamic Audio Normalizer.",
		Options: []string{"framelen", "gausssize", "peak", "maxgain", "targetrms", "coupling", "correctdc", "altboundary",
			"compress", "threshold", "channels", "overlap", "curve"},
		Aliases: map[string]string{"f": "framelen", "g": "gausssize", "p": "peak", "m": "maxgain", "r": "targetrms",
			"n": "coupling", "c": "correctdc", "b": "altboundary", "s": "compress", "t": "threshold", "h": "channels",
			"o": "overlap", "v": "curve"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: newDynamicNormalizer,
	})
}

// epsilon is the smallest number that the normalizer uses as a volume.
const epsilon = 0x1p-52

// dynamicNormalizer increases the volume of quiet parts. It calculates a gain for each block, and makes the gains smooth.
type dynamicNormalizer struct {
	context     *avfilter.Context
	length      int // The length of a block, first in milliseconds and then in samples.
	size        int // The number of blocks for one smooth gain. It is odd.
	peak        float64
	maximumGain float64
	target      float64 // The specified effective volume, or 0.
	threshold   float64 // The filter does not increase the volume of blocks below this value.
	compress    float64
	overlap     float64
	coupled     bool
	correct     bool // Remove the constant part of the sound.
	alternative bool // Do not assume a gain of 1 before the start and after the end.
	names       string
	curve       *eval.Expression

	advance  int // The number of new samples for each gain.
	weights  []float64
	active   []bool // Tells which channels the filter changes.
	channels []normalizerChannel
	window   [][]float64 // The samples to examine, if the blocks overlap.
	queue    []normalizerBlock
	sent     int64 // The number of samples that left the filter.
	end      int64 // The time after the last output frame.
	ended    bool
}

// normalizerBlock is a frame that does not have its gain.
type normalizerBlock struct {
	frame   *avutil.Frame
	enabled bool
}

// normalizerChannel has the state of a channel.
type normalizerChannel struct {
	original   []float64 // The gains of the last blocks.
	minimum    []float64 // The smallest gains around each block.
	thresholds []float64 // The value is 1 if a block is louder than the threshold, or 0.
	smooth     []float64 // The gains that are ready.
	gain       float64   // The gain at the end of the last output frame.
	average    float64   // The constant part of the sound.
	limit      float64   // The volume at which the compression starts.
}

// newDynamicNormalizer makes the filter.
func newDynamicNormalizer(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	d := &dynamicNormalizer{
		context: c, end: avutil.NoTimestamp,
		length: o.Int("framelen", 500, 10, 8000), size: o.Int("gausssize", 31, 3, 301) | 1,
		peak: o.Float("peak", 0.95, 0, 1), maximumGain: o.Float("maxgain", 10, 1, 100),
		target: o.Float("targetrms", 0, 0, 1), threshold: o.Float("threshold", 0, 0, 1),
		compress: o.Float("compress", 0, 0, 30), overlap: o.Float("overlap", 0, 0, 1),
		coupled: o.Bool("coupling", true), correct: o.Bool("correctdc", false),
		alternative: o.Bool("altboundary", false), names: o.String("channels", "all"),
	}
	var err error
	if text := o.String("curve", ""); text != "" {
		d.curve, err = eval.Parse(text, []string{"ch", "sn", "nb_channels", "t", "sr", "p"})
	}
	return d, err
}

// Negotiate implements [avfilter.Negotiator].
func (d *dynamicNormalizer) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDoublePlanar)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *dynamicNormalizer) ConfigureInput(in *avfilter.Link) (err error) {
	d.length = int(math.RoundToEven(float64(in.SampleRate) * (float64(d.length) / 1000)))
	d.length += d.length % 2
	d.advance = max(1, int(math.RoundToEven(float64(d.length)*(1-d.overlap))))
	d.channels = make([]normalizerChannel, in.Layout.Channels)
	if d.advance != d.length {
		// FFmpeg uses a window that is two times too long. The second half always contains zeros.
		d.window = make([][]float64, len(d.channels))
		for c := range d.window {
			d.window[c] = make([]float64, 2*d.length)
		}
	}
	d.weights = normalWeights(d.size, (float64(float64(d.size)/2)-1)/3+1.0/3)
	d.active, err = selectChannels(d.names, in.Layout)
	return err
}

// normalWeights returns the weights of a filter that is a normal distribution. The sum of the weights is 1.
//
// Parameters:
//   - size: the number of weights.
//   - deviation: the standard deviation.
func normalWeights(size int, deviation float64) []float64 {
	weights, total := make([]float64, size), 0.
	factor, divisor := 1/float64(deviation*math.Sqrt(2*math.Pi)), float64(2*deviation*deviation)
	for i := range weights {
		x := i - size/2
		weights[i] = float64(factor * libm.Exp(float64(-x*x)/divisor))
		total += weights[i]
	}
	for i := range weights {
		weights[i] *= 1 / total
	}
	return weights
}

// slide returns a value that moves from one number to a different one during a block.
//
// Parameters:
//   - from, to: the numbers.
//   - position: the index of the sample.
//   - step: 1 divided by the number of samples in the block.
func slide(from, to float64, position int, step float64) float64 {
	rest := 1 - float64(step*(float64(position)+1))
	return float64(rest*from) + float64((1-rest)*to)
}

// bound limits a value smoothly.
//
// Parameters:
//   - limit: the limit.
//   - value: the value.
func bound(limit, value float64) float64 {
	const half = 0.8862269254527580136490837416705725913987747280611935 // This is half of the square root of pi.
	return float64(libm.Erf(float64(half*(value/limit))) * limit)
}

// unbound returns the largest limit for which the result of [bound] for the value 1 is not more than a threshold.
//
// Parameters:
//   - threshold: the threshold.
func unbound(threshold float64) float64 {
	if threshold <= epsilon || threshold >= 1-epsilon {
		return threshold
	}
	limit := threshold
	for step := 1.; step > epsilon; step /= 2 {
		for next := limit + step; next < 1 && next > limit && bound(next, 1) <= threshold; next = limit + step {
			limit = next
		}
	}
	return limit
}

// power returns the sum of the squares of samples.
//
// Parameters:
//   - planes: the samples of each channel.
func power(planes [][]float64) float64 {
	sum := 0.
	for _, samples := range planes {
		for _, x := range samples {
			sum += float64(x * x)
		}
	}
	return sum
}

// Activate implements [avfilter.Activator].
func (d *dynamicNormalizer) Activate() error {
	if d.context.StopIfClosed() {
		return nil
	}
	in, out := d.context.Inputs[0], d.context.Outputs[0]
	if !d.ended {
		if frame := in.NextSamples(d.advance, d.advance); frame != nil {
			d.context.SetReady() // The queue can have more samples.
			return d.add(frame)
		}
		status, _ := in.Status()
		d.ended = status != nil
	}
	switch {
	case !d.ended:
		return d.context.ForwardRequest()
	case len(d.queue) == 0:
		out.Finish(io.EOF, d.end)
		return nil
	}
	for len(d.channels[0].smooth) == 0 {
		for c := range d.channels {
			d.addGain(&d.channels[c], d.channels[c].original[0], 1)
		}
	}
	return d.add(d.padding())
}

// padding returns a block for the time after the end of the sound.
func (d *dynamicNormalizer) padding() *avutil.Frame {
	level := d.peak
	if d.alternative {
		level = epsilon
	} else if d.target > epsilon {
		level = min(d.peak, d.target)
	}
	frame := d.context.Outputs[0].NewAudioFrame(d.advance)
	for c, plane := range frame.Data {
		samples := avutil.View[float64](plane)
		for i := range samples {
			samples[i] = level
			if d.correct {
				if i%2 == 1 {
					samples[i] = -level
				}
				samples[i] += d.channels[c].average
			}
		}
	}
	return frame
}

// add sends the blocks that have a gain, and calculates the gain of a new block.
//
// Parameters:
//   - frame: the new block.
func (d *dynamicNormalizer) add(frame *avutil.Frame) error {
	for (len(d.queue) >= d.size || d.ended && len(d.queue) > 0) && len(d.channels[0].smooth) > 0 {
		block := d.queue[0]
		d.queue = slices.Delete(d.queue, 0, 1)
		if err := d.send(block); err != nil {
			frame.Release()
			return err
		}
	}
	if d.correct || d.compress > epsilon {
		if err := frame.MakeWritable(); err != nil {
			frame.Release()
			return err
		}
	}
	d.analyze(frame)
	if d.ended {
		frame.Release()
	} else {
		d.queue = append(d.queue, normalizerBlock{frame, !d.context.Disabled})
	}
	return nil
}

// send changes the volume of a block and sends it.
//
// Parameters:
//   - block: the block.
func (d *dynamicNormalizer) send(block normalizerBlock) error {
	frame := block.frame
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	for i := range d.channels {
		c := &d.channels[i]
		gain := c.smooth[0]
		c.smooth = slices.Delete(c.smooth, 0, 1)
		if block.enabled && d.active[i] {
			samples := avutil.View[float64](frame.Data[i])
			step := 1 / float64(len(samples))
			for i := range samples {
				samples[i] *= slide(c.gain, gain, i, step)
			}
		}
		c.gain = gain
	}
	out := d.context.Outputs[0]
	d.sent += int64(frame.Samples)
	d.end = frame.PTS + avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
	return out.Push(frame)
}

// analyze calculates the gain of a block.
//
// Parameters:
//   - frame: the block.
func (d *dynamicNormalizer) analyze(frame *avutil.Frame) {
	planes, _ := channelViews[float64](frame)
	// Each group of channels gets the same gain.
	size := 1
	if d.coupled {
		size = len(planes)
	}
	first := len(d.channels[0].original) == 0
	if d.correct {
		for c, samples := range planes {
			d.removeAverage(c, samples, first)
		}
	}
	if d.compress > epsilon {
		for c := 0; c < len(planes); c += size {
			d.compressGroup(c, planes[c:][:size], first)
		}
	}
	if d.window != nil {
		for c, window := range d.window {
			offset := d.length - d.advance
			copy(window, window[d.advance:d.length])
			clear(window[offset+copy(window[offset:d.length], planes[c]):])
		}
		planes = d.window
	}
	for c := 0; c < len(planes); c += size {
		channel := c
		if d.coupled {
			channel = -1
		}
		gain, threshold := d.localGain(planes[c:][:size], channel)
		for i := range size {
			d.addGain(&d.channels[c+i], gain, threshold)
		}
	}
}

// removeAverage removes the constant part of the sound in a channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - samples: the samples.
//   - first: this is the first block.
func (d *dynamicNormalizer) removeAverage(channel int, samples []float64, first bool) {
	c := &d.channels[channel]
	step := 1 / float64(len(samples))
	average := 0.
	for _, x := range samples {
		average += float64(x * step)
	}
	before := c.average
	if first {
		before, c.average = average, average
	} else {
		c.average = float64(0.1*average) + float64((1-0.1)*before)
	}
	if d.active[channel] {
		for i := range samples {
			samples[i] -= slide(before, c.average, i, step)
		}
	}
}

// compressGroup decreases the volume of the loudest samples.
//
// Parameters:
//   - channel: the index of the first channel.
//   - planes: the samples of the channels that get the same limit.
//   - first: this is the first block.
func (d *dynamicNormalizer) compressGroup(channel int, planes [][]float64, first bool) {
	c := &d.channels[channel]
	count := len(planes[0])
	deviation := max(math.Sqrt(power(planes)/float64(len(planes)*count-1)), epsilon)
	limit := min(1, float64(d.compress*deviation))
	if !d.coupled {
		limit = unbound(limit)
	}
	before := c.limit
	if first {
		before, c.limit = limit, limit
	} else {
		c.limit = float64(1.0/3*limit) + float64((1-1.0/3)*before)
	}
	from, to, step := unbound(before), unbound(c.limit), 1/float64(count)
	for i, samples := range planes {
		if !d.active[channel+i] {
			continue
		}
		for i, x := range samples {
			samples[i] = math.Copysign(bound(slide(from, to, i, step), math.Abs(x)), x)
		}
	}
}

// localGain returns the largest possible gain for a block. The threshold is 1 if the block is sufficiently loud, or 0.
//
// Parameters:
//   - planes: the samples of the channels that get the same gain.
//   - channel: the index of the channel for the curve, or -1 for all channels.
func (d *dynamicNormalizer) localGain(planes [][]float64, channel int) (gain, threshold float64) {
	loudest := epsilon
	for _, samples := range planes {
		loudest = max(loudest, peak(samples))
	}
	gain = d.peak / loudest
	if d.target > epsilon {
		mean := power(planes) / float64(len(planes)*len(planes[0]))
		gain = min(gain, d.target/max(math.Sqrt(mean), epsilon))
	}
	if d.curve != nil {
		out := d.context.Outputs[0]
		target := d.curve.Eval([]float64{float64(channel), float64(d.sent), float64(len(d.channels)),
			float64(d.sent) / float64(out.SampleRate), float64(out.SampleRate), loudest}) / loudest
		if !math.IsNaN(target) {
			gain = min(gain, target)
		}
	}
	if loudest > d.threshold {
		threshold = 1
	}
	return bound(d.maximumGain, gain), threshold
}

// addGain adds the gain of a block to the history of a channel. It calculates a smooth gain if there are sufficient blocks.
//
// Parameters:
//   - c: the channel.
//   - gain, threshold: the results of [dynamicNormalizer.localGain].
func (d *dynamicNormalizer) addGain(c *normalizerChannel, gain, threshold float64) {
	half := d.size / 2
	if len(c.original) == 0 {
		initial := gain
		if !d.alternative {
			initial = min(1, gain)
		}
		c.gain = initial
		c.original, c.thresholds = slices.Repeat([]float64{initial}, half), slices.Repeat([]float64{threshold}, half)
	}
	if c.original = append(c.original, gain); len(c.original) < d.size {
		return
	}
	if len(c.minimum) == 0 {
		initial := 1.
		if d.alternative {
			initial = c.original[0]
		}
		for _, gain := range c.original[half+1:] {
			initial = min(initial, gain)
			c.minimum = append(c.minimum, initial)
		}
	}
	c.minimum = append(c.minimum, slices.Min(c.original))
	c.thresholds = append(c.thresholds, threshold)
	c.original = slices.Delete(c.original, 0, 1)
	if len(c.minimum) < d.size {
		return
	}
	smooth, total := 0., 0.
	for i, weight := range d.weights {
		weight = float64(weight * c.thresholds[i])
		total += weight
		smooth += float64(weight * c.minimum[i])
	}
	if total == 0 {
		smooth = 1
	}
	c.smooth = append(c.smooth, min(smooth, c.original[0]))
	c.minimum, c.thresholds = slices.Delete(c.minimum, 0, 1), slices.Delete(c.thresholds, 0, 1)
}

// Close implements [avfilter.Closer].
func (d *dynamicNormalizer) Close() {
	for _, block := range d.queue {
		block.frame.Release()
	}
	d.queue = nil
}
