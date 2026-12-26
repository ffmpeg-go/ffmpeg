// filters that change each sample
// Copyright (c) 2000 Chris Ausbrooks <weed@bucket.pp.ualr.edu>
// Copyright (c) 2000 Fabien COELHO <fabien@coelho.net>
// Copyright (c) 2008 Rob Sykes
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen, Vladimir Sadovnikov and others
// Copyright (c) 2016 The FFmpeg Project
// Copyright (c) 2015-2018 Paul B Mahol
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

// Ported to Go from libavfilter/af_dcshift.c, libavfilter/af_acontrast.c, libavfilter/af_crystalizer.c, libavfilter/af_aderivative.c, libavfilter/af_compensationdelay.c and libavfilter/af_amultiply.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// floatFormats has the four formats with floating-point samples.
var floatFormats = []avutil.SampleFormat{avutil.SampleFloat, avutil.SampleFloatPlanar, avutil.SampleDouble, avutil.SampleDoublePlanar}

func init() {
	registerEffects(
		effectKind{
			name: "dcshift", description: "Apply a DC shift to the audio.", options: []string{"shift", "limitergain"},
			timeline: avfilter.GenericTimeline, formats: []avutil.SampleFormat{avutil.SampleS32Planar},
			make: func(o *avutil.Options) (processor, error) {
				s := &levelShift{shift: o.Float("shift", 0, -1, 1), gain: o.Float("limitergain", 0, 0, 1)}
				s.threshold = math.MaxInt32 * (1 - (math.Abs(s.shift) - s.gain))
				return s, nil
			},
		},
		effectKind{
			name: "acontrast", description: "Simple audio dynamic range compression/expansion filter.", options: []string{"contrast"},
			formats: floatFormats,
			make: func(o *avutil.Options) (processor, error) {
				return contrast(float32(o.Float("contrast", 33, 0, 100)) / 750), nil
			},
		},
		effectKind{
			name: "crystalizer", description: "Simple audio noise sharpening filter.", options: []string{"i", "c"},
			commands: avfilter.AllOptions,
			timeline: avfilter.InternalTimeline, formats: floatFormats,
			make: func(o *avutil.Options) (processor, error) {
				return &crystalizer{intensity: float32(o.Float("i", 2, -10, 10)), clip: o.Bool("c", true)}, nil
			},
		},
		effectKind{
			name: "aderivative", description: "Compute derivative of input audio.", timeline: avfilter.InternalTimeline,
			formats: []avutil.SampleFormat{
				avutil.SampleS16Planar, avutil.SampleFloatPlanar, avutil.SampleS32Planar, avutil.SampleDoublePlanar,
			},
			make: func(*avutil.Options) (processor, error) { return &derivative{}, nil },
		},
		effectKind{
			name: "aintegral", description: "Compute integral of input audio.", timeline: avfilter.InternalTimeline,
			formats: []avutil.SampleFormat{avutil.SampleFloatPlanar, avutil.SampleDoublePlanar},
			make:    func(*avutil.Options) (processor, error) { return &integral{}, nil },
		},
		effectKind{
			name: "compensationdelay", description: "Audio Compensation Delay Line.", options: []string{"mm", "cm", "m", "dry", "wet", "temp"},
			timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDoublePlanar},
			make: func(o *avutil.Options) (processor, error) {
				d := &distanceDelay{dry: o.Float("dry", 0, 0, 1), wet: o.Float("wet", 1, 0, 1)}
				meters, centimeters, millimeters := o.Int("m", 0, 0, 100), o.Int("cm", 0, 0, 100), o.Int("mm", 0, 0, 10)
				kelvin := float64(o.Int("temp", 20, -50, 50)) + 273.15
				speed := 1.85325 * (643.95 * math.Sqrt(kelvin/273.15)) * 100000 / 3600 // The unit is centimeters per second.
				distance := float64(float64(meters)*100) + float64(centimeters) + float64(float64(millimeters)*0.1)
				d.seconds = distance * (1 / speed)
				return d, nil
			},
		},
	)
	avfilter.Register(&avfilter.Descriptor{
		Name: "amultiply", Description: "Multiply two audio streams.",
		Inputs:  []avfilter.Pad{{Name: "multiply0", Type: avutil.MediaAudio}, {Name: "multiply1", Type: avutil.MediaAudio}},
		Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &product{context: c}, nil
		},
	})
}

// stateless is a mixin for a [processor] that does not depend on the properties of the input.
type stateless struct{}

// configure implements [processor].
func (stateless) configure(*avfilter.Link) error { return nil }

// levelShift adds a constant to the samples.
type levelShift struct {
	stateless
	shift           float64
	gain, threshold float64 // The gain above the threshold. The value 0 disables this limiter.
}

// process implements [processor].
func (s *levelShift) process(frame *avutil.Frame, _ bool) {
	eachChannel(frame, func(_ int, samples []int32, _ int) {
		for i, sample := range samples {
			v := float64(sample)
			switch {
			case s.gain == 0:
				v += float64(s.shift * (1 << 31))
			case v > s.threshold && s.shift > 0:
				v = float64((v-s.threshold)*s.gain/(math.MaxInt32-s.threshold)) + s.threshold + s.shift
			case v < -s.threshold && s.shift < 0:
				v = float64((v+s.threshold)*s.gain/(math.MaxInt32-s.threshold)) - s.threshold + s.shift
			default:
				v += float64(s.shift * math.MaxInt32)
			}
			samples[i] = int32(min(max(v, math.MinInt32), math.MaxInt32))
		}
	})
}

// contrast makes the quiet samples louder.
type contrast float32

// configure implements [processor].
func (contrast) configure(*avfilter.Link) error { return nil }

// process implements [processor].
func (c contrast) process(frame *avutil.Frame, _ bool) {
	for _, plane := range frame.Data {
		if frame.SampleFormat.Packed() == avutil.SampleFloat {
			samples := avutil.View[float32](plane)
			for i, sample := range samples {
				v := float32(float64(sample) * (math.Pi / 2))
				samples[i] = libm.Sin32(v + float32(float32(c)*libm.Sin32(v*4)))
			}
			continue
		}
		samples := avutil.View[float64](plane)
		for i, sample := range samples {
			v := float64(sample * (math.Pi / 2))
			samples[i] = libm.Sin(v + float64(float64(c)*libm.Sin(v*4)))
		}
	}
}

// previousSamples is a mixin that keeps the last sample of each channel.
type previousSamples struct{ previous []float64 }

// configure implements [processor].
func (p *previousSamples) configure(in *avfilter.Link) error {
	p.previous = make([]float64, in.Layout.Channels)
	return nil
}

// crystalizer makes the changes between samples larger, or smaller with a negative intensity.
type crystalizer struct {
	previousSamples
	intensity float32
	clip      bool
}

// inherit implements [heir].
func (c *crystalizer) inherit(previous any) {
	c.previous = previous.(*crystalizer).previous
}

// process implements [processor].
func (c *crystalizer) process(frame *avutil.Frame, disabled bool) {
	intensity := c.intensity
	if disabled {
		intensity = 0
	}
	if frame.SampleFormat.Packed() == avutil.SampleFloat {
		sharpen(c, frame, intensity)
	} else {
		sharpen(c, frame, float64(intensity))
	}
}

// sharpen changes the samples of a frame.
//
// Parameters:
//   - c: the filter.
//   - frame: the frame.
//   - intensity: the intensity.
func sharpen[T float32 | float64](c *crystalizer, frame *avutil.Frame, intensity T) {
	eachChannel(frame, func(channel int, samples []T, step int) {
		previous, scale := T(c.previous[channel]), 1/(1-intensity)
		for i := 0; i < len(samples); i += step {
			v := samples[i]
			if intensity >= 0 {
				v, previous = v+T((v-previous)*intensity), v
			} else {
				v = (v - T(previous*intensity)) * scale
				previous = v
			}
			if c.clip {
				v = min(max(v, -1), 1)
			}
			samples[i] = v
		}
		c.previous[channel] = float64(previous)
	})
}

// derivative calculates the differences between successive samples.
type derivative struct{ previousSamples }

// process implements [processor].
func (d *derivative) process(frame *avutil.Frame, disabled bool) {
	switch frame.SampleFormat {
	case avutil.SampleS16Planar:
		accumulate(&d.previousSamples, frame, disabled, func(v, previous int16) (int16, int16) {
			return int16(saturate16(int32(v) - int32(previous))), v
		})
	case avutil.SampleS32Planar:
		accumulate(&d.previousSamples, frame, disabled, func(v, previous int32) (int32, int32) {
			return int32(min(max(int64(v)-int64(previous), math.MinInt32), math.MaxInt32)), v
		})
	case avutil.SampleFloatPlanar:
		accumulate(&d.previousSamples, frame, disabled, func(v, previous float32) (float32, float32) { return v - previous, v })
	default:
		accumulate(&d.previousSamples, frame, disabled, func(v, previous float64) (float64, float64) { return v - previous, v })
	}
}

// integral adds all samples up to each sample.
type integral struct{ previousSamples }

// process implements [processor].
func (n *integral) process(frame *avutil.Frame, disabled bool) {
	if frame.SampleFormat == avutil.SampleFloatPlanar {
		accumulate(&n.previousSamples, frame, disabled, func(v, sum float32) (float32, float32) { return v + sum, v + sum })
	} else {
		accumulate(&n.previousSamples, frame, disabled, func(v, sum float64) (float64, float64) { return v + sum, v + sum })
	}
}

// accumulate changes each sample with a function of the sample and of one number.
//
// Parameters:
//   - p: the numbers of the channels.
//   - frame: the frame.
//   - disabled: do not change the frame, and start again with the number 0.
//   - f: returns the new sample and the new number.
func accumulate[T int16 | int32 | float32 | float64](p *previousSamples, frame *avutil.Frame, disabled bool, f func(v, previous T) (T, T)) {
	if disabled {
		clear(p.previous)
		return
	}
	eachChannel(frame, func(c int, samples []T, _ int) {
		previous := T(p.previous[c])
		for i, v := range samples {
			samples[i], previous = f(v, previous)
		}
		p.previous[c] = float64(previous)
	})
}

// distanceDelay delays the sound as a distance from the loudspeaker does.
type distanceDelay struct {
	dry, wet float64 // The volumes of the input and of the delayed sound.
	seconds  float64
	lines    []delayLine
	delayed  []byte
}

// configure implements [processor].
func (d *distanceDelay) configure(in *avfilter.Link) error {
	d.lines = make([]delayLine, in.Layout.Channels)
	for i := range d.lines {
		d.lines[i].samples = make([]byte, int(d.seconds*float64(in.SampleRate))*in.SampleFormat.Size())
	}
	return nil
}

// process implements [processor].
func (d *distanceDelay) process(frame *avutil.Frame, disabled bool) {
	for c, plane := range frame.Data {
		if len(d.delayed) < len(plane) {
			d.delayed = make([]byte, len(plane))
		}
		delayed := d.delayed[:len(plane)]
		d.lines[c].exchange(delayed, plane)
		if disabled {
			continue
		}
		samples := avutil.View[float64](plane)
		for i, v := range avutil.View[float64](delayed) {
			samples[i] = float64(d.dry*samples[i]) + float64(d.wet*v)
		}
	}
}

// product multiplies the samples of two inputs.
type product struct{ context *avfilter.Context }

// Negotiate implements [avfilter.Negotiator].
func (p *product) Negotiate() error {
	p.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(floatFormats...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *product) ConfigureOutput(out *avfilter.Link) error {
	return nil
}

// Activate implements [avfilter.Activator].
func (p *product) Activate() error {
	c := p.context
	if c.StopIfClosed() {
		return nil
	}
	out, first, second := c.Outputs[0], c.Inputs[0], c.Inputs[1]
	if samples := min(first.QueuedSamples(), second.QueuedSamples()); samples > 0 {
		return p.multiply(first.NextSamples(samples, samples), second.NextSamples(samples, samples))
	}
	for _, in := range c.Inputs {
		if status, pts := in.Status(); status != nil {
			out.Finish(status, pts)
			return nil
		}
	}
	if out.Wanted() {
		for _, in := range c.Inputs {
			if in.Queued() == 0 {
				in.Request()
				break
			}
		}
	}
	return nil
}

// multiply multiplies the samples of two frames and sends the result.
//
// Parameters:
//   - frame, other: the frames. The function releases them.
func (p *product) multiply(frame, other *avutil.Frame) error {
	defer other.Release()
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	for i, plane := range frame.Data {
		if frame.SampleFormat.Packed() == avutil.SampleFloat {
			multiplySamples(avutil.View[float32](plane), avutil.View[float32](other.Data[i]))
		} else {
			multiplySamples(avutil.View[float64](plane), avutil.View[float64](other.Data[i]))
		}
	}
	return p.context.Outputs[0].Push(frame)
}

// multiplySamples multiplies the samples in dst with other samples.
//
// Parameters:
//   - dst: the samples.
//   - src: the factors.
func multiplySamples[T float32 | float64](dst, src []T) {
	for i, v := range src[:len(dst)] {
		dst[i] *= v
	}
}
