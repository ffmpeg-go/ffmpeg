// audio volume filter
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2012 Justin Ruggles <justin.ruggles@gmail.com>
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

// Ported to Go from libavfilter/af_volume.c and libavfilter/x86/af_volume.asm in FFmpeg 9.1.

// Package sound has filters that change audio samples.
package sound

import (
	"errors"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

// gain multiplies samples with a factor.
//
// Parameters:
//   - samples: the samples.
//   - factor: the factor.
func gain[T float32 | float64](samples []T, factor T) {
	// A version with vectors was not faster in the benchmarks.
	for i := range samples {
		samples[i] *= factor
	}
}

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "volume", Description: "Change input volume.",
		Commands: avfilter.Only("volume"),
		Options:  []string{"volume", "precision", "eval", "replaygain", "replaygain_preamp", "replaygain_noclip"},
		Inputs:   avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.GenericTimeline,
		New: newVolume,
	})
}

// The constants of the volume expression. The order must be the same as in volumeNames.
const (
	volumeN = iota
	volumeChannels
	volumeConsumed
	volumeSamples
	volumePTS
	volumeRate
	volumeStartPTS
	volumeStart
	volumeT
	volumeTimeBase
	volumeLast
)

var volumeNames = strings.Fields("n nb_channels nb_consumed_samples nb_samples pts sample_rate startpts startt t tb volume")

// precision selects the sample formats and the arithmetic of the volume filter.
type precision int

const (
	precisionFixed precision = iota
	precisionFloat
	precisionDouble
)

// volume multiplies the samples with the result of an expression.
type volume struct {
	context    *avfilter.Context
	expression *eval.Expression
	values     []float64
	precision  precision
	eachFrame  bool
	gain       float64
	fixed      int // The gain in units of 1/256, for the fixed precision.
}

// newVolume makes the filter volume.
func newVolume(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	expression, err := eval.Parse(o.String("volume", "1.0"), volumeNames)
	v := &volume{
		context: c, expression: expression, values: make([]float64, len(volumeNames)),
		precision: avutil.Choice(o, "precision", precisionFloat, map[string]precision{
			"fixed": precisionFixed, "float": precisionFloat, "double": precisionDouble}),
		eachFrame: avutil.Choice(o, "eval", 0, map[string]int{"once": 0, "frame": 1}) == 1,
	}
	// Frames do not have replay gain data yet. Thus these options have no effect.
	avutil.Choice(o, "replaygain", 0, map[string]int{"drop": 0, "ignore": 1, "track": 2, "album": 3})
	o.Float("replaygain_preamp", 0, -15, 15)
	o.Bool("replaygain_noclip", true)
	return v, err
}

// Negotiate implements [avfilter.Negotiator].
func (v *volume) Negotiate() error {
	formats := map[precision][]avutil.SampleFormat{
		precisionFixed: {avutil.SampleU8, avutil.SampleU8Planar, avutil.SampleS16, avutil.SampleS16Planar,
			avutil.SampleS32, avutil.SampleS32Planar},
		precisionFloat:  {avutil.SampleFloat, avutil.SampleFloatPlanar},
		precisionDouble: {avutil.SampleDouble, avutil.SampleDoublePlanar},
	}
	v.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(formats[v.precision]...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (v *volume) ConfigureOutput(*avfilter.Link) error {
	in := v.context.Inputs[0]
	for i := range v.values {
		v.values[i] = math.NaN()
	}
	v.values[volumeChannels] = float64(in.Layout.Channels)
	v.values[volumeTimeBase] = in.TimeBase.Float()
	v.values[volumeRate] = float64(in.SampleRate)
	return v.update()
}

// update calculates the gain.
func (v *volume) update() error {
	v.gain = v.expression.Eval(v.values)
	if math.IsNaN(v.gain) {
		if !v.eachFrame {
			return errors.New("the volume is not a number")
		}
		v.gain = 0
	}
	v.values[volumeLast] = v.gain
	if v.precision == precisionFixed {
		v.fixed = int(float64(v.gain*256) + 0.5)
		v.gain = float64(v.fixed) / 256
	}
	return nil
}

// Succeed implements [avfilter.Successor].
func (v *volume) Succeed(previous avfilter.Filter) {
	old := previous.(*volume)
	for _, i := range []int{volumeStartPTS, volumeStart, volumeConsumed} {
		v.values[i] = old.values[i]
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (v *volume) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	seconds, pts := in.PTSSeconds(frame.PTS), math.NaN()
	if frame.PTS != avutil.NoTimestamp {
		pts = float64(frame.PTS)
	}
	if math.IsNaN(v.values[volumeStartPTS]) {
		v.values[volumeStartPTS], v.values[volumeStart] = pts, seconds
	}
	v.values[volumePTS], v.values[volumeT], v.values[volumeN] = pts, seconds, float64(in.FramesOut)
	if v.eachFrame {
		if err := v.update(); err != nil {
			return err
		}
	}
	if v.gain != 1 {
		if err := frame.MakeWritable(); err != nil {
			frame.Release()
			return err
		}
		for _, plane := range frame.Data {
			v.scale(plane, frame.SampleFormat.Packed())
		}
	}
	v.values[volumeConsumed] += float64(frame.Samples)
	return v.context.Outputs[0].Push(frame)
}

// scale multiplies the samples in a plane with the gain.
//
// Parameters:
//   - plane: the samples.
//   - format: the packed format of the samples.
func (v *volume) scale(plane []byte, format avutil.SampleFormat) {
	if v.precision == precisionFixed && v.fixed <= 0 {
		format.Silence(plane) // FFmpeg does not support a negative gain with this precision.
		return
	}
	switch format {
	case avutil.SampleU8:
		for i, s := range plane {
			plane[i] = uint8(max(0, min(255, ((int64(s)-128)*int64(v.fixed)+128)>>8+128)))
		}
	case avutil.SampleS16:
		samples := avutil.View[int16](plane)
		for i, s := range samples {
			samples[i] = int16(max(math.MinInt16, min(math.MaxInt16, (int64(s)*int64(v.fixed)+128)>>8)))
		}
	case avutil.SampleS32:
		// This is the arithmetic of the assembly code of FFmpeg. Its C code rounds differently.
		samples := avutil.View[int32](plane)
		for i, s := range samples {
			samples[i] = int32(math.RoundToEven(max(math.MinInt32, min(math.MaxInt32, float64(s)*v.gain))))
		}
	case avutil.SampleFloat:
		gain(avutil.View[float32](plane), float32(v.gain))
	case avutil.SampleDouble:
		gain(avutil.View[float64](plane), v.gain)
	}
}
