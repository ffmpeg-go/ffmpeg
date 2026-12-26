// Compressors and gates
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen, Damien Zammit and others
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/af_sidechaincompress.c, libavfilter/af_agate.c and libavfilter/hermite.h in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	register := func(name, description string, options []string, timeline avfilter.Timeline, side bool,
		make func(o *avutil.Options) gainCurve, limits dynamicsLimits) {
		inputs := avfilter.AudioPads
		if side {
			inputs = []avfilter.Pad{{Name: "main", Type: avutil.MediaAudio}, {Name: "sidechain", Type: avutil.MediaAudio}}
		}
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: options, Commands: avfilter.AllOptions,
			Inputs: inputs, Outputs: avfilter.AudioPads, Timeline: timeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				if d := newDynamics(c, o, make(o), limits); side {
					return &sideDynamics{dynamics: d}, nil
				} else {
					return d, nil
				}
			},
		})
	}
	compressor := []string{"level_in", "mode", "threshold", "ratio", "attack", "release", "makeup", "knee", "link",
		"detection", "level_sc", "mix"}
	compressorLimits := dynamicsLimits{0.000976563, 20, 2000, 2.82843}
	register("acompressor", "Audio compressor.", compressor, avfilter.NoTimeline, false, newCompressor, compressorLimits)
	register("sidechaincompress", "Sidechain compressor.", compressor, avfilter.NoTimeline, true, newCompressor,
		compressorLimits)
	gate := []string{"level_in", "mode", "range", "threshold", "ratio", "attack", "release", "makeup", "knee",
		"detection", "link", "level_sc"}
	gateLimits := dynamicsLimits{0, 9000, 9000, 2.828427125}
	register("agate", "Audio gate.", gate, avfilter.GenericTimeline, false, newGate, gateLimits)
	register("sidechaingate", "Audio sidechain gate.", gate, avfilter.InternalTimeline, true, newGate, gateLimits)
}

// gainCurve gives the gain for a level.
type gainCurve interface {
	// prepare calculates the limits of the curve.
	prepare(d *dynamics)
	// factors returns two numbers. The filter multiplies the samples with the first one and then with the second one.
	factors(d *dynamics, level float64) (first, second float64)
}

// dynamics changes the volume as a function of the level of the sound.
type dynamics struct {
	context              *avfilter.Context
	curve                gainCurve
	levelIn, levelSide   float64 // The factors for the inputs.
	makeup               float64 // The factor for the output.
	threshold, ratio     float64
	knee                 float64 // The width of the smooth part of the curve, as a factor.
	attack, release      float64 // The times in milliseconds.
	upward, maximum, rms bool

	rising, falling float64 // These factors control how fast the level changes.
	level           float64
}

// dynamicsLimits has the smallest threshold, the largest ratio, the longest attack and the default knee.
type dynamicsLimits struct{ threshold, ratio, attack, knee float64 }

// newDynamics reads the options that all of these filters have.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - curve: the function for the gain.
//   - limits: the permitted values.
func newDynamics(c *avfilter.Context, o *avutil.Options, curve gainCurve, limits dynamicsLimits) *dynamics {
	return &dynamics{
		context: c, curve: curve,
		levelIn:   o.Float("level_in", 1, 0.015625, 64),
		levelSide: o.Float("level_sc", 1, 0.015625, 64),
		makeup:    o.Float("makeup", 1, 1, 64),
		threshold: o.Float("threshold", 0.125, limits.threshold, 1),
		ratio:     o.Float("ratio", 2, 1, limits.ratio),
		attack:    o.Float("attack", 20, 0.01, limits.attack),
		release:   o.Float("release", 250, 0.01, 9000),
		knee:      o.Float("knee", limits.knee, 1, 8),
		upward:    o.NamedInt("mode", 0, 0, 1, map[string]int{"downward": 0, "upward": 1}) == 1,
		maximum:   o.NamedInt("link", 0, 0, 1, map[string]int{"average": 0, "maximum": 1}) == 1,
		rms:       o.NamedInt("detection", 1, 0, 1, map[string]int{"peak": 0, "rms": 1}) == 1,
	}
}

// Negotiate implements [avfilter.Negotiator].
func (d *dynamics) Negotiate() error {
	d.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDouble)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *dynamics) ConfigureOutput(out *avfilter.Link) error {
	speed := func(time float64) float64 { return min(1, 1/(float64(time*float64(out.SampleRate))/4000)) }
	d.rising, d.falling = speed(d.attack), speed(d.release)
	d.curve.prepare(d)
	return nil
}

// Succeed implements [avfilter.Successor].
func (d *dynamics) Succeed(previous avfilter.Filter) {
	d.level = previous.(*dynamics).level
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *dynamics) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	samples, channels := avutil.View[float64](frame.Data[0]), in.Layout.Channels
	d.process(samples, samples, samples, channels, channels, d.levelIn)
	return d.context.Outputs[0].Push(frame)
}

// process changes the volume of samples. The three slices can be the same memory.
//
// Parameters:
//   - dst, src: the output and the input.
//   - side: the samples that control the volume.
//   - channels, sideChannels: the numbers of channels.
//   - gain: the factor for the samples in side.
func (d *dynamics) process(dst, src, side []float64, channels, sideChannels int, gain float64) {
	for ; len(src) >= channels; dst, src, side = dst[channels:], src[channels:], side[sideChannels:] {
		d.follow(side[:sideChannels], gain)
		first, second := d.curve.factors(d, d.level)
		for c, x := range src[:channels] {
			dst[c] = float64(float64(x*first) * second)
		}
	}
}

// follow updates the level.
//
// Parameters:
//   - samples: one sample of each channel.
//   - gain: the factor for the samples.
func (d *dynamics) follow(samples []float64, gain float64) {
	level := math.Abs(float64(samples[0] * gain))
	if d.maximum {
		for _, x := range samples[1:] {
			level = max(level, math.Abs(float64(x*gain)))
		}
	} else {
		for _, x := range samples[1:] {
			level += math.Abs(float64(x * gain))
		}
		level /= float64(len(samples))
	}
	if d.rms {
		level = float64(level * level)
	}
	speed := d.falling
	if level > d.level {
		speed = d.rising
	}
	d.level += float64((level - d.level) * speed)
}

// hermite returns a point on a smooth curve between two points.
//
// Parameters:
//   - x: the position.
//   - x0, x1: the positions of the two points.
//   - p0, p1: the values at the two points.
//   - m0, m1: the slopes at the two points.
func hermite(x, x0, x1, p0, p1, m0, m1 float64) float64 {
	width := x1 - x0
	t := (x - x0) / width
	m0 = float64(m0 * width)
	m1 = float64(m1 * width)
	t2 := float64(t * t)
	c2 := float64(-3*p0) - (m0 + m0) + float64(3*p1) - m1
	c3 := p0 + p0 + m0 - (p1 + p1) + m1
	return float64(c3*float64(t2*t)) + float64(c2*t2) + float64(m0*t) + p0
}

// compressor decreases the volume of loud sound. In the upward mode, it increases the volume of quiet sound.
type compressor struct {
	mix         float64
	threshold   float64 // The logarithm of the threshold.
	start, stop float64 // The logarithms of the limits of the smooth part.
	limit       float64 // The level where the change starts.
	ending      float64 // The logarithm of the output level at the other limit.
	delta       float64
}

// newCompressor makes the curve of a compressor.
func newCompressor(o *avutil.Options) gainCurve { return &compressor{mix: o.Float("mix", 1, 0, 1)} }

// prepare implements [gainCurve].
func (c *compressor) prepare(d *dynamics) {
	root := math.Sqrt(d.knee)
	start, stop := d.threshold/root, float64(d.threshold*root)
	c.threshold, c.start, c.stop = libm.Log(d.threshold), libm.Log(start), libm.Log(stop)
	c.limit, c.ending = start, c.stop
	if d.upward {
		c.limit, c.ending = stop, c.start
	}
	c.ending = (c.ending-c.threshold)/d.ratio + c.threshold
	c.delta = 1 / d.ratio
	if d.rms {
		c.limit = float64(c.limit * c.limit)
	}
}

// factors implements [gainCurve].
func (c *compressor) factors(d *dynamics, level float64) (first, second float64) {
	gain := 1.
	if level > 0 && (d.upward && level < c.limit || !d.upward && level > c.limit) {
		in := libm.FastLog(level)
		if d.rms {
			in = float64(in * 0.5)
		}
		out := (in-c.threshold)/d.ratio + c.threshold
		if d.knee > 1 {
			if d.upward && in > c.start {
				out = hermite(in, c.stop, c.start, c.stop, c.ending, 1, c.delta)
			} else if !d.upward && in < c.stop {
				out = hermite(in, c.start, c.stop, c.start, c.ending, 1, c.delta)
			}
		}
		gain = libm.FastExp(out - in)
	}
	return d.levelIn, float64(gain*d.makeup*c.mix) + (1 - c.mix)
}

// gate decreases the volume of quiet sound. In the upward mode, it increases the volume of loud sound.
type gate struct {
	lowest      float64 // The smallest gain.
	threshold   float64 // The logarithm of the threshold.
	start, stop float64 // The logarithms of the limits of the smooth part.
	limit       float64 // The level where the change starts.
	ending      float64 // The logarithm of the output level at the other limit.
}

// newGate makes the curve of a gate.
func newGate(o *avutil.Options) gainCurve { return &gate{lowest: o.Float("range", 0.06125, 0, 1)} }

// prepare implements [gainCurve].
func (g *gate) prepare(d *dynamics) {
	threshold, root := d.threshold, math.Sqrt(d.knee)
	if d.rms {
		threshold = float64(threshold * threshold)
	}
	start, stop := threshold/root, float64(threshold*root)
	g.threshold, g.start, g.stop = libm.Log(threshold), libm.Log(start), libm.Log(stop)
	g.limit, g.ending = stop, g.start
	if d.upward {
		g.limit, g.ending = start, g.stop
	}
	g.ending = float64((g.ending-g.threshold)*d.ratio) + g.threshold
}

// factors implements [gainCurve].
func (g *gate) factors(d *dynamics, level float64) (first, second float64) {
	if d.context.Disabled {
		return 1, 1
	}
	gain := 1.
	if level > 0 && (d.upward && level > g.limit || !d.upward && level < g.limit) {
		in := libm.FastLog(level)
		out := float64((in-g.threshold)*d.ratio) + g.threshold
		if d.knee > 1 {
			if d.upward && in < g.stop {
				out = hermite(in, g.stop, g.start, g.ending, g.start, d.ratio, 1)
			} else if !d.upward && in > g.start {
				out = hermite(in, g.start, g.stop, g.ending, g.stop, d.ratio, 1)
			}
		}
		gain = max(g.lowest, libm.FastExp(out-in))
	}
	return float64(d.levelIn * gain * d.makeup), 1
}

// sideDynamics is a version of [dynamics] that has a second input. This input controls the volume.
type sideDynamics struct {
	*dynamics
	queues [2][]float64 // The samples of each input that the filter did not use yet.
	next   int64        // The time of the next frame. FFmpeg always starts at 0.
}

// Negotiate implements [avfilter.Negotiator]. The second input can have a different layout.
func (s *sideDynamics) Negotiate() error {
	s.context.Inputs[1].To.Layouts = avfilter.AnyLayout()
	return s.dynamics.Negotiate()
}

// Succeed implements [avfilter.Successor].
func (s *sideDynamics) Succeed(previous avfilter.Filter) {
	old := previous.(*sideDynamics)
	s.dynamics.Succeed(old.dynamics)
	s.queues, s.next = old.queues, old.next
}

// Activate implements [avfilter.Activator].
func (s *sideDynamics) Activate() error {
	c := s.context
	if c.StopIfClosed() {
		return nil
	}
	out := c.Outputs[0]
	samples := math.MaxInt
	for i, in := range c.Inputs {
		if frame := in.Next(); frame != nil {
			s.queues[i] = append(s.queues[i], avutil.View[float64](frame.Data[0])...)
			frame.Release()
		}
		samples = min(samples, len(s.queues[i])/in.Layout.Channels)
	}
	if samples > 0 {
		if err := out.Push(s.take(samples)); err != nil {
			return err
		}
	}
	for _, in := range c.Inputs {
		if status, pts := in.Status(); status != nil {
			out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
			return nil
		}
	}
	if out.Wanted() {
		for i, in := range c.Inputs {
			if len(s.queues[i]) == 0 {
				in.Request()
			}
		}
	}
	return nil
}

// take makes a frame from the first samples of the queues.
//
// Parameters:
//   - samples: the number of samples in each channel.
func (s *sideDynamics) take(samples int) *avutil.Frame {
	main, side := s.context.Inputs[0].Layout.Channels, s.context.Inputs[1].Layout.Channels
	out := s.context.Outputs[0]
	frame := out.NewAudioFrame(samples)
	frame.PTS = s.next
	s.next += avutil.RescaleTime(int64(samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
	s.process(avutil.View[float64](frame.Data[0]), s.queues[0][:samples*main], s.queues[1], main, side, s.levelSide)
	for i, used := range []int{samples * main, samples * side} {
		s.queues[i] = append(s.queues[i][:0], s.queues[i][used:]...)
	}
	return frame
}
