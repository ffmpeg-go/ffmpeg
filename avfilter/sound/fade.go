// Filters that change the volume slowly at the start and at the end
// Copyright (c) 2013-2015 Paul B Mahol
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

// Ported to Go from libavfilter/af_afade.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "afade", Description: "Fade in/out input audio.",
		Commands: avfilter.AllOptions,
		Options:  []string{"type", "start_sample", "nb_samples", "start_time", "duration", "curve", "silence", "unity"},
		Aliases:  map[string]string{"t": "type", "ss": "start_sample", "ns": "nb_samples", "st": "start_time", "d": "duration", "c": "curve"},
		Inputs:   avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.GenericTimeline, New: newFade,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "acrossfade", Description: "Cross fade two input audio streams.",
		Options: []string{"inputs", "nb_samples", "duration", "overlap", "curve1", "curve2"},
		Aliases: map[string]string{"n": "inputs", "ns": "nb_samples", "d": "duration", "o": "overlap", "c1": "curve1", "c2": "curve2"},
		Outputs: avfilter.AudioPads, New: newCrossfade,
	})
}

// curve is the shape of a change of the volume.
type curve int

const (
	curveNone curve = iota - 1
	curveLinear
	curveQuarterSine
	curveExponentialSine
	curveHalfSine
	curveLogarithmic
	curveInvertedParabola
	curveQuadratic
	curveCubic
	curveSquareRoot
	curveCubicRoot
	curveParabola
	curveExponential
	curveInvertedQuarterSine
	curveInvertedHalfSine
	curveDoubleSeat
	curveDoubleSigmoid
	curveLogisticSigmoid
	curveSinc
	curveInvertedSinc
	curveQuartic
	curveQuarticRoot
	curveSquaredQuarterSine
	curveSquaredHalfSine
)

var curveNames = map[string]curve{
	"nofade": curveNone, "tri": curveLinear, "qsin": curveQuarterSine, "esin": curveExponentialSine, "hsin": curveHalfSine,
	"log": curveLogarithmic, "ipar": curveInvertedParabola, "qua": curveQuadratic, "cub": curveCubic, "squ": curveSquareRoot,
	"cbr": curveCubicRoot, "par": curveParabola, "exp": curveExponential, "iqsin": curveInvertedQuarterSine,
	"ihsin": curveInvertedHalfSine, "dese": curveDoubleSeat, "desi": curveDoubleSigmoid, "losi": curveLogisticSigmoid,
	"sinc": curveSinc, "isinc": curveInvertedSinc, "quat": curveQuartic, "quatr": curveQuarticRoot,
	"qsin2": curveSquaredQuarterSine, "hsin2": curveSquaredHalfSine,
}

// cube returns the third power of a number.
func cube(v float64) float64 { return float64(v * v * v) }

// at returns the volume at a position on the curve. The volume is from 0 to 1.
//
// Parameters:
//   - v: the position, from 0 to 1.
func (c curve) at(v float64) float64 {
	switch c {
	case curveNone:
		return 1
	case curveQuarterSine:
		return libm.Sin(v * math.Pi / 2)
	case curveInvertedQuarterSine:
		return 0.6366197723675814 * math.Asin(v)
	case curveExponentialSine:
		return 1 - libm.Cos(math.Pi/4*(cube(float64(2*v)-1)+1))
	case curveHalfSine:
		return (1 - libm.Cos(v*math.Pi)) / 2
	case curveInvertedHalfSine:
		return 0.3183098861837907 * math.Acos(1-float64(2*v))
	case curveExponential:
		return libm.Exp(-11.512925464970227 * (1 - v))
	case curveLogarithmic:
		return min(max(1+float64(0.2*math.Log10(v)), 0), 1)
	case curveParabola:
		return 1 - math.Sqrt(1-v)
	case curveInvertedParabola:
		return 1 - float64((1-v)*(1-v))
	case curveQuadratic:
		return v * v
	case curveCubic:
		return cube(v)
	case curveSquareRoot:
		return math.Sqrt(v)
	case curveCubicRoot:
		return math.Cbrt(v)
	case curveDoubleSeat:
		if v <= 0.5 {
			return math.Cbrt(2*v) / 2
		}
		return 1 - float64(math.Cbrt(2*(1-v))/2)
	case curveDoubleSigmoid:
		if v <= 0.5 {
			return cube(2*v) / 2
		}
		return 1 - float64(cube(2*(1-v))/2)
	case curveLogisticSigmoid:
		slope := 1/(1-0.787) - 1.0
		low, high := 1/(1+libm.Exp(slope)), 1/(1+libm.Exp(-slope))
		return (1/(1+libm.Exp(-float64((v-0.5)*slope)*2)) - low) / (high - low)
	case curveSinc:
		if v >= 1 {
			return 1
		}
		return libm.Sin(math.Pi*(1-v)) / (math.Pi * (1 - v))
	case curveInvertedSinc:
		if v <= 0 {
			return 0
		}
		return 1 - libm.Sin(math.Pi*v)/(math.Pi*v)
	case curveQuartic:
		return v * v * v * v
	case curveQuarticRoot:
		return math.Sqrt(math.Sqrt(v))
	case curveSquaredQuarterSine:
		return libm.Sin(v*math.Pi/2) * libm.Sin(v*math.Pi/2)
	case curveSquaredHalfSine:
		half := (1 - libm.Cos(v*math.Pi)) / 2
		return half * half
	}
	return v
}

// ramp is a change of the volume.
type ramp struct {
	curve          curve
	length         int64   // The number of samples.
	silence, unity float64 // The volume at the two ends.
}

// gains returns the volume for each sample of a frame.
//
// Parameters:
//   - start: the position of the first sample on the curve.
//   - step: the direction, 1 or -1. It is 0 if all samples have the same volume.
//   - count: the number of samples.
func (r *ramp) gains(start, step int64, count int) []float64 {
	gains := make([]float64, count)
	for i := range gains {
		position := min(max(float64(start+int64(i)*step)/float64(r.length), 0), 1)
		if i > 0 && (step == 0 || position == 0 && start < 0 || position == 1 && start > r.length) {
			gains[i] = gains[i-1] // The sample is not on the curve, and the calculation is slow.
			continue
		}
		gains[i] = r.silence + float64((r.unity-r.silence)*r.curve.at(position))
	}
	return gains
}

// rampFormats lists the sample formats that a filter with a [ramp] supports.
var rampFormats = []avutil.SampleFormat{
	avutil.SampleS16, avutil.SampleS16Planar, avutil.SampleS32, avutil.SampleS32Planar,
	avutil.SampleFloat, avutil.SampleFloatPlanar, avutil.SampleDouble, avutil.SampleDoublePlanar,
}

// applyGains multiplies the samples of a frame with their volumes. If there is a second frame, the function adds its samples.
//
// Parameters:
//   - dst: the output.
//   - src: one or two frames, which can be the output.
//   - gains: the volumes for each frame.
func applyGains(dst *avutil.Frame, src []*avutil.Frame, gains [][]float64) {
	_, step := dst.SampleFormat.Planes(dst.Layout.Channels)
	for p, plane := range dst.Data {
		planes := make([][]byte, len(src))
		for i := range src {
			planes[i] = src[i].Data[p]
		}
		switch dst.SampleFormat.Packed() {
		case avutil.SampleS16:
			mixGains[int16](plane, planes, gains, step)
		case avutil.SampleS32:
			mixGains[int32](plane, planes, gains, step)
		case avutil.SampleFloat:
			mixGains[float32](plane, planes, gains, step)
		case avutil.SampleDouble:
			mixGains[float64](plane, planes, gains, step)
		}
	}
}

// mixGains is [applyGains] for one plane.
//
// Parameters:
//   - dst, src, gains: refer to applyGains.
//   - step: the number of channels in the plane.
func mixGains[T int16 | int32 | float32 | float64](dst []byte, src [][]byte, gains [][]float64, step int) {
	out, first := avutil.View[T](dst), avutil.View[T](src[0])
	if len(src) == 1 {
		for i, gain := range gains[0] {
			for c := i * step; c < (i+1)*step; c++ {
				out[c] = T(float64(first[c]) * gain)
			}
		}
		return
	}
	second := avutil.View[T](src[1])
	for i, gain := range gains[0] {
		other := gains[1][i]
		for c := i * step; c < (i+1)*step; c++ {
			out[c] = T(float64(float64(first[c])*gain) + float64(float64(second[c])*other))
		}
	}
}

// samplesOf converts a duration to samples.
//
// Parameters:
//   - duration: the duration in microseconds. If it is zero, the result is the other number.
//   - samples: the number of samples from the user.
//   - rate: the sample rate.
func samplesOf(duration, samples int64, rate int) int64 {
	if duration == 0 {
		return samples
	}
	return avutil.Rescale(duration, int64(rate), 1_000_000, avutil.RoundNearest)
}

// fade increases the volume at the start, or decreases it at the end.
type fade struct {
	context             *avfilter.Context
	ramp                ramp
	out                 bool // The volume decreases.
	start               int64
	startTime, duration int64 // The position and the length in microseconds, or zero.
}

// newFade makes the filter afade.
func newFade(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	f := &fade{
		context: c, out: avutil.Choice(o, "type", 0, map[string]int{"in": 0, "out": 1}) == 1,
		start: int64(o.Int("start_sample", 0, 0, math.MaxInt64)),
		ramp: ramp{
			curve: avutil.Choice(o, "curve", curveLinear, curveNames), length: int64(o.Int("nb_samples", 44100, 1, math.MaxInt64)),
			silence: o.Float("silence", 0, 0, 1), unity: o.Float("unity", 1, 0, 1),
		},
		startTime: o.Duration("start_time", 0), duration: o.Duration("duration", 0),
	}
	if f.startTime < 0 || f.duration < 0 || math.MaxInt64-f.ramp.length < f.start {
		return nil, errors.New("the start or the length of the fade is not possible")
	}
	return f, nil
}

// Negotiate implements [avfilter.Negotiator].
func (f *fade) Negotiate() error {
	f.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(rampFormats...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *fade) ConfigureOutput(out *avfilter.Link) error {
	f.start = samplesOf(f.startTime, f.start, out.SampleRate)
	f.ramp.length = samplesOf(f.duration, f.ramp.length, out.SampleRate)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *fade) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	out, r := f.context.Outputs[0], &f.ramp
	first := avutil.RescaleTime(frame.PTS, in.TimeBase, avutil.Rational{Num: 1, Den: in.SampleRate})
	before, after := first+int64(frame.Samples) < f.start, f.start+r.length < first
	loud, silent := after, before
	if f.out {
		loud, silent = before, after
	}
	if loud && r.unity == 1 {
		return out.Push(frame)
	}
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	var gains []float64
	switch {
	case silent && r.silence == 0:
		for _, plane := range frame.Data {
			frame.SampleFormat.Silence(plane)
		}
		return out.Push(frame)
	case silent:
		gains = (&ramp{curve: curveNone, length: 1, unity: r.silence}).gains(0, 0, frame.Samples)
	case loud:
		gains = (&ramp{curve: curveNone, length: 1, unity: r.unity}).gains(0, 0, frame.Samples)
	case f.out:
		gains = r.gains(f.start+r.length-first, -1, frame.Samples)
	default:
		gains = r.gains(first-f.start, 1, frame.Samples)
	}
	applyGains(frame, []*avutil.Frame{frame}, [][]float64{gains})
	return out.Push(frame)
}

// crossfade plays the inputs one after the other. Each input fades out while the next input fades in.
type crossfade struct {
	context  *avfilter.Context
	curves   [2]curve // The curves for the end of an input and for the start of the next one.
	length   int64    // The number of samples of the change.
	duration int64    // The same in microseconds, or zero.
	overlap  bool     // The two inputs play at the same time.
	next     int64    // The time of the next frame.
	current  int      // The index of the input that plays.
}

// newCrossfade makes the filter acrossfade.
func newCrossfade(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	c.SetInputs(avfilter.NumberedPads("crossfade", avutil.MediaAudio, o.Int("inputs", 2, 1, math.MaxInt16)))
	f := &crossfade{
		context: c, overlap: o.Bool("overlap", true),
		length: int64(o.Int("nb_samples", 44100, 1, math.MaxInt32/10)), duration: o.Duration("duration", 0),
		curves: [2]curve{avutil.Choice(o, "curve1", curveLinear, curveNames), avutil.Choice(o, "curve2", curveLinear, curveNames)},
	}
	if f.duration < 0 || f.duration > 60_000_000 {
		return nil, errors.New("the duration must be from 0 to 60 seconds")
	}
	return f, nil
}

// Negotiate implements [avfilter.Negotiator].
func (f *crossfade) Negotiate() error {
	f.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(rampFormats...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *crossfade) ConfigureOutput(out *avfilter.Link) error {
	out.TimeBase = f.context.Inputs[0].TimeBase
	f.length = samplesOf(f.duration, f.length, out.SampleRate)
	return nil
}

// push sends a frame to the output and updates the time.
//
// Parameters:
//   - frame: the frame.
func (f *crossfade) push(frame *avutil.Frame) error {
	out := f.context.Outputs[0]
	frame.PTS = f.next
	f.next += avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
	return out.Push(frame)
}

// Activate implements [avfilter.Activator].
func (f *crossfade) Activate() error {
	c, length := f.context, int(f.length)
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[f.current], c.Outputs[0]
	if f.current == len(c.Inputs)-1 {
		if frame := in.Next(); frame != nil {
			return f.push(frame)
		}
		if status, pts := in.Status(); status != nil {
			out.Finish(status, pts)
			return nil
		}
		return requestFor(out, in)
	}

	// Send the samples that are not in the change.
	extra := in.QueuedSamples() - length
	if extra > 0 && extra >= in.Peek(0).Samples {
		return f.push(in.Next())
	}
	if !in.Closed() {
		return requestFor(out, in)
	}
	if extra > 0 {
		return f.push(in.NextSamples(extra, extra))
	}
	// An input between two other inputs has two changes. Thus it must have samples for the two.
	next, needed := c.Inputs[f.current+1], length
	middle := f.current+1 < len(c.Inputs)-1
	if middle {
		needed *= 2
	}
	if next.QueuedSamples() < needed && !next.Closed() {
		return requestFor(out, next)
	}
	available := next.QueuedSamples()
	if middle && next.Closed() {
		available /= 2
	}
	f.current++
	c.SetReady()
	return f.change(in, next, in.QueuedSamples(), min(available, length))
}

// requestFor asks an input for a frame if the output needs one.
//
// Parameters:
//   - out: the output.
//   - in: the input.
func requestFor(out, in *avfilter.Link) error {
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	in.Request()
	return nil
}

// change sends the end of an input and the start of the next input.
//
// Parameters:
//   - last, next: the inputs.
//   - ending, starting: the numbers of samples in the inputs that the change can use.
func (f *crossfade) change(last, next *avfilter.Link, ending, starting int) error {
	if f.overlap {
		count := min(ending, starting)
		if ending > count {
			if err := f.push(last.NextSamples(ending-count, ending-count)); err != nil {
				return err
			}
		}
		if count == 0 {
			return nil
		}
		return f.fade(count, last, next)
	}
	if ending > 0 {
		if err := f.fade(ending, last, nil); err != nil {
			return err
		}
	}
	if starting > 0 {
		return f.fade(starting, nil, next)
	}
	return nil
}

// fade sends one frame in which the volume of the inputs changes.
//
// Parameters:
//   - count: the number of samples.
//   - last, next: the inputs. One of them can be nil.
func (f *crossfade) fade(count int, last, next *avfilter.Link) error {
	var frames []*avutil.Frame
	var gains [][]float64
	if last != nil {
		r := ramp{curve: f.curves[0], length: int64(count), unity: 1}
		frames, gains = append(frames, last.NextSamples(count, count)), append(gains, r.gains(int64(count)-1, -1, count))
	}
	if next != nil {
		r := ramp{curve: f.curves[1], length: int64(count), unity: 1}
		frames, gains = append(frames, next.NextSamples(count, count)), append(gains, r.gains(0, 1, count))
	}
	result := f.context.Outputs[0].NewAudioFrame(count)
	applyGains(result, frames, gains)
	for _, frame := range frames {
		frame.Release()
	}
	return f.push(result)
}
