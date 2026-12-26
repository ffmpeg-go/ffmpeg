// the filter aiir, a recursive filter with the coefficients of the user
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

// Ported to Go from libavfilter/af_aiir.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "aiir", Description: "Apply Infinite Impulse Response filter with supplied coefficients.",
		Options: []string{"zeros", "poles", "gains", "dry", "wet", "format", "process", "precision", "normalize", "mix", "response", "channel", "size", "rate"},
		Aliases: map[string]string{"z": "zeros", "p": "poles", "k": "gains", "f": "format", "r": "process", "e": "precision", "n": "normalize"},
		Inputs:  avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &recursiveFilter{
				responseOutput: newResponseOutput(c, o, o.Bool("response", false), "default", "filter_response"),
				zeros:          o.String("zeros", "1+0i 1-0i"), poles: o.String("poles", "1+0i 1-0i"), gains: o.String("gains", "1|1"),
				dry: o.Float("dry", 1, 0, 1), wet: o.Float("wet", 1, 0, 1), mix: o.Float("mix", 1, 0, 1),
				form: o.NamedInt("format", recursiveRoots, recursiveLattice, recursiveAnalogRoots, map[string]int{
					"ll": recursiveLattice, "sf": recursiveAnalog, "tf": recursiveDigital, "zp": recursiveRoots, "pr": recursiveRadians,
					"pd": recursiveDegrees, "sp": recursiveAnalogRoots,
				}),
				structure: o.NamedInt("process", recursiveSerial, recursiveDirect, recursiveParallel, map[string]int{
					"d": recursiveDirect, "s": recursiveSerial, "p": recursiveParallel,
				}),
				format: recursiveFormats[o.NamedInt("precision", 0, 0, 3, map[string]int{"dbl": 0, "flt": 1, "i32": 2, "i16": 3})],
				unity:  o.Bool("normalize", true), shownChannel: o.Int("channel", 0, 0, 1024),
				rate: avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
			}, nil
		},
	})
}

// recursiveFormats has the sample format for each value of the option precision.
var recursiveFormats = [4]avutil.SampleFormat{avutil.SampleDoublePlanar, avutil.SampleFloatPlanar, avutil.SampleS32Planar, avutil.SampleS16Planar}

// These are the values of the option format. The larger values are for lists of zeros and poles.
const (
	recursiveLattice     = iota - 2 // The coefficients of a lattice with a ladder.
	recursiveAnalog                 // The polynomials of an analog filter.
	recursiveDigital                // The polynomials of a digital filter.
	recursiveRoots                  // The zeros and the poles as complex numbers.
	recursiveRadians                // The zeros and the poles as absolute values and angles.
	recursiveDegrees                // The same with angles in degrees.
	recursiveAnalogRoots            // The zeros and the poles of an analog filter.
)

// These are the values of the option process.
const (
	recursiveDirect   = iota // One section with all coefficients.
	recursiveSerial          // Sections of the order 2, one after the other.
	recursiveParallel        // The sum of sections of the order 2.
)

// recursiveFilter is a recursive filter with the coefficients of the user.
type recursiveFilter struct {
	responseOutput
	zeros, poles, gains string
	dry, wet, mix       float64
	form, structure     int
	format              avutil.SampleFormat
	unity               bool // Change the gain for the frequency 0 to 1.
	shownChannel        int
	rate                avutil.Rational // The rate of the pictures.
	magnitude, phase    []float64       // The gain and the phase of the shown channel for each column of the picture.
	channels            []recursiveChannel
	filter              func(out, in *avutil.Frame) // Calculates the output samples.
}

// recursiveChannel has the coefficients and the state of a channel.
type recursiveChannel struct {
	gain            float64
	zeros, poles    []root    // These are for a filter with zeros and poles.
	numerator       []float64 // The coefficients for the input, or the coefficients of the lattice.
	denominator     []float64 // The coefficients for the output, or the coefficients of the ladder.
	sections        []recursiveSection
	direct          float64   // The gain of the input for the parallel structure.
	inputs, outputs []float64 // The last samples, or the state of the lattice in outputs.
	clipped         int       // The number of samples that were too large.
}

// recursiveSection is a filter of the order 2.
type recursiveSection struct {
	numerator, denominator [3]float64
	state                  [2]float64
}

// Negotiate implements [avfilter.Negotiator].
func (r *recursiveFilter) Negotiate() error {
	r.negotiate(r.format, avutil.PixelFormatRGB0)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (r *recursiveFilter) ConfigureOutput(out *avfilter.Link) error {
	if out.Type == avutil.MediaVideo {
		out.FrameRate, out.TimeBase = r.rate, r.rate.Inverse()
		if err := r.configure(out); err != nil {
			return err
		}
		r.drawResponse(r.context.Inputs[0].SampleRate)
	}
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer]. It reads the coefficients.
func (r *recursiveFilter) ConfigureInput(in *avfilter.Link) error {
	r.channels = make([]recursiveChannel, in.Layout.Channels)
	if err := r.readCoefficients(); err != nil {
		return err
	}
	if r.form <= recursiveDigital && r.structure != recursiveDirect {
		return errors.New("a filter without zeros and poles must have the option process=d")
	}
	if r.shown {
		r.measureResponse(&r.channels[min(r.shownChannel, len(r.channels)-1)])
	}
	for i := range r.channels {
		if err := r.prepare(&r.channels[i]); err != nil {
			return err
		}
	}
	switch r.format {
	case avutil.SampleFloatPlanar:
		r.filter = recursiveFunction[float32](r, 0)
	case avutil.SampleS32Planar:
		r.filter = recursiveFunction[int32](r, 1<<31)
	case avutil.SampleS16Planar:
		r.filter = recursiveFunction[int16](r, 1<<15)
	default:
		r.filter = recursiveFunction[float64](r, 0)
	}
	return nil
}

// measureResponse calculates the gain and the phase for the picture. As in FFmpeg, it uses the coefficients before the function prepare
// changes them.
//
// Parameters:
//   - c: the channel.
func (r *recursiveFilter) measureResponse(c *recursiveChannel) {
	r.magnitude, r.phase = make([]float64, r.width), make([]float64, r.width)
	for i := range r.width {
		gain, phase := c.response(float64(i)*math.Pi/float64(r.width-1), r.form == recursiveDigital || r.form == recursiveAnalog)
		r.magnitude[i], r.phase[i] = c.gain*gain, phase
	}
}

// prepare calculates the coefficients for the structure of the filter.
//
// Parameters:
//   - c: the channel.
func (r *recursiveFilter) prepare(c *recursiveChannel) (err error) {
	switch {
	case r.form == recursiveLattice:
		if len(c.denominator) != len(c.numerator)+1 {
			return errors.New("the number of ladder coefficients must be the number of reflection coefficients and one more")
		}
	case r.form <= recursiveDigital:
		first := c.denominator[0]
		for i := range c.denominator {
			c.denominator[i] /= first
		}
		c.denominator[0] = 1
		for i := range c.numerator {
			c.numerator[i] *= c.gain
		}
		r.normalize(c)
	case r.structure == recursiveDirect:
		if c.denominator, err = expandRoots(c.poles); err != nil {
			return err
		}
		if c.numerator, err = expandRoots(c.zeros); err != nil {
			return err
		}
		r.normalize(c)
	default:
		if err = c.split(r.unity); err == nil && r.structure == recursiveParallel {
			c.makeParallel()
		}
		return err
	}
	c.inputs, c.outputs = make([]float64, len(c.numerator)+1), make([]float64, len(c.denominator)+1)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *recursiveFilter) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	out := frame
	if !frame.Writable() || r.structure == recursiveParallel {
		out = r.context.Outputs[0].NewAudioFrame(frame.Samples)
		out.CopyProperties(frame)
	}
	r.filter(out, frame)
	if out != frame {
		frame.Release()
	}
	for i := range r.channels {
		if c := &r.channels[i]; c.clipped > 0 {
			r.context.Log("Channel %d clipping %d times. Please reduce gain.", i, c.clipped)
			c.clipped = 0
		}
	}
	if r.shown {
		if pts := avutil.RescaleTime(out.PTS, in.TimeBase, r.context.Outputs[1].TimeBase); pts > r.picture.PTS {
			if err := r.send(pts); err != nil {
				out.Release()
				return err
			}
		}
	}
	return r.context.Outputs[0].Push(out)
}

// recursiveSample is the type of the samples.
type recursiveSample interface {
	int16 | int32 | float32 | float64
}

// recursiveFunction returns the function that calculates the output.
//
// Parameters:
//   - r: the filter.
//   - limit: the first integer that is too large, or 0 for samples that are not integers.
func recursiveFunction[T recursiveSample](r *recursiveFilter, limit float64) func(out, in *avutil.Frame) {
	filter := recursiveDirectly[T]
	switch {
	case r.form == recursiveLattice:
		filter = recursiveLadder[T]
	case r.structure == recursiveSerial:
		filter = recursiveSerially[T]
	case r.structure == recursiveParallel:
		filter = recursiveSum[T]
	}
	return func(out, in *avutil.Frame) {
		sources, _ := channelViews[T](in)
		eachChannel(out, func(i int, samples []T, _ int) {
			c := &r.channels[i]
			filter(r, c, samples, sources[i], recursiveLimiter[T](limit, &c.clipped))
		})
	}
}

// recursiveLimiter returns a function that converts a value to a sample.
//
// Parameters:
//   - limit: refer to [recursiveFunction].
//   - clipped: the function adds the number of values that are too large to this variable.
func recursiveLimiter[T recursiveSample](limit float64, clipped *int) func(v float64) T {
	if limit == 0 {
		return func(v float64) T { return T(v) }
	}
	return func(v float64) T {
		if v < -limit || v > limit-1 {
			*clipped++
			v = max(min(v, limit-1), -limit)
		}
		return T(v)
	}
}

// recursiveDirectly calculates the output for the direct structure.
//
// Parameters:
//   - r: the filter.
//   - c: the channel.
//   - out, in: the samples.
//   - limit: refer to [recursiveLimiter].
func recursiveDirectly[T recursiveSample](r *recursiveFilter, c *recursiveChannel, out, in []T, limit func(float64) T) {
	inputs, outputs := c.inputs[:len(c.numerator)], c.outputs[:len(c.denominator)]
	gain, rest := r.wet*c.gain, 1-r.mix
	for n, v := range in {
		copy(inputs[1:], inputs)
		copy(outputs[1:], outputs)
		inputs[0] = float64(v) * r.dry
		sample := 0.0
		for i, coefficient := range c.numerator {
			sample += float64(coefficient * inputs[i])
		}
		for i := 1; i < len(outputs); i++ {
			sample -= float64(c.denominator[i] * outputs[i])
		}
		outputs[0] = sample
		out[n] = limit(float64(float64(sample*gain)*r.mix) + float64(inputs[0]*rest))
	}
}

// recursiveLadder calculates the output for a lattice with a ladder. The parameters are those of [recursiveDirectly].
func recursiveLadder[T recursiveSample](r *recursiveFilter, c *recursiveChannel, out, in []T, limit func(float64) T) {
	gain, rest, state := r.wet*c.gain, 1-r.mix, c.outputs
	for n, v := range in {
		input := float64(v) * r.dry
		forward, sum := input, 0.0
		for i := len(c.numerator) - 1; i >= 0; i-- {
			reflection := c.numerator[i]
			forward -= float64(reflection * state[i])
			backward := float64(forward*reflection) + state[i]
			sum += float64(backward * c.denominator[i+1])
			state[i+1] = backward
		}
		sum += float64(forward * c.denominator[0])
		state[0] = forward
		out[n] = limit(float64(float64(sum*gain)*r.mix) + float64(input*rest))
	}
}

// recursiveSerially calculates the output for the serial structure. The parameters are those of [recursiveDirectly].
func recursiveSerially[T recursiveSample](r *recursiveFilter, c *recursiveChannel, out, in []T, limit func(float64) T) {
	gain, rest := r.wet*c.gain, 1-r.mix
	for i := len(c.sections) - 1; i >= 0; i-- {
		section := &c.sections[i]
		b, a, first, second := &section.numerator, &section.denominator, section.state[0], section.state[1]
		// As in FFmpeg, the last section gets the input again after the other sections.
		source := in
		if i > 0 {
			source = out
		}
		for n, v := range source {
			input := r.dry * float64(v)
			output := float64(input*b[0]) + first
			first = float64(b[1]*input) + second - float64(a[1]*output)
			second = float64(b[2]*input) - float64(a[2]*output)
			out[n] = limit(float64(float64(output*gain)*r.mix) + float64(rest*input))
		}
		section.state = [2]float64{first, second}
	}
}

// recursiveSum calculates the output for the parallel structure. The parameters are those of [recursiveDirectly].
func recursiveSum[T recursiveSample](r *recursiveFilter, c *recursiveChannel, out, in []T, limit func(float64) T) {
	gain, rest := r.wet*c.gain, 1-r.mix
	clear(out)
	for i := range c.sections {
		section := &c.sections[i]
		b, a, first, second := &section.numerator, &section.denominator, section.state[0], section.state[1]
		for n, v := range in {
			input, output := r.dry*float64(v), first
			first = float64(b[1]*input) + second - float64(a[1]*output)
			second = float64(b[2]*input) - float64(a[2]*output)
			out[n] = limit(float64(output*gain) + float64(out[n]))
		}
		section.state = [2]float64{first, second}
	}
	for n, v := range in {
		sum := T(float64(out[n]) + float64(c.direct*float64(v)))
		out[n] = T(float64(float64(sum)*r.mix) + float64(rest*float64(v)))
	}
}

// drawResponse draws the gain, the phase and the delay for each frequency.
//
// Parameters:
//   - rate: the sample rate.
func (r *recursiveFilter) drawResponse(rate int) {
	magnitude, phase, delay := r.magnitude, r.phase, make([]float64, r.width)
	// Remove the steps of a full turn.
	turns := 0.0
	previous := phase[0]
	for i, v := range phase[1:] {
		step := float64(math.Ceil(math.Abs(previous-v)/(2*math.Pi)) * 2 * math.Pi)
		switch difference := previous - v; {
		case difference > math.Pi:
			turns += step
		case difference < -math.Pi:
			turns -= step
		}
		previous = v
		phase[i+1] = v + turns
	}
	scale := float64(r.width) / float64(rate)
	for i := range r.width - 1 {
		delay[i+1] = (phase[i+1] - phase[i]) / scale
	}
	// As in FFmpeg, the first delay has no effect on the limits.
	limits := [3]valueRange{newValueRange(magnitude), newValueRange(phase), newValueRange(delay[1:])}
	delay[0] = delay[1]
	r.drawCurves([]responseCurve{
		{magnitude, valueRange{0, limits[0].high}, 0xffff00ff}, {phase, limits[1], 0xff00ff00}, {delay, limits[2], 0xff00ffff},
	})
	if r.width <= 400 || r.height <= 100 {
		return
	}
	for i, name := range []string{"Magnitude", "Phase", "Delay"} {
		column := 15 * 8
		if name == "Delay" {
			column = 11 * 8
		}
		for j, v := range []float64{limits[i].high, limits[i].low} {
			y := 2 + 20*i + 10*j
			r.drawText(2, y, []string{"Max ", "Min "}[j]+name+":")
			r.drawText(2+column, y, avutil.Format("%.2f", v))
		}
	}
}
