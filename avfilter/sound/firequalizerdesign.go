// the impulse responses for the filter firequalizer
// Copyright (c) 2016 Muhammad Faiz <mfcc64@gmail.com>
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

// Ported to Go from libavfilter/af_firequalizer.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/gaincurve"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// equalizerWindows has the factors for cos(0), cos(u), cos(2*u) and cos(3*u) in the window functions. The Tukey window is not in this
// list.
var equalizerWindows = [9][4]float64{
	{1},
	{0.5, 0.5},
	{0.53836, 0.46164},
	{0.42, 0.5, 0.08},
	{0.40897, 0.5, 0.09103},
	{0.4243801, 0.4973406, 0.0782793},
	{0.355768, 0.487396, 0.144232, 0.012604},
	{0.3635819, 0.4891775, 0.1365995, 0.0106411},
	{0.35875, 0.48829, 0.14128, 0.01168},
}

// equalizerWindow returns a value of a window function.
//
// Parameters:
//   - kind: the index of the function.
//   - u: the position. The center is 0, and the end is pi.
func equalizerWindow(kind int, u float64) float64 {
	if kind < len(equalizerWindows) {
		c := &equalizerWindows[kind]
		sum := c[0] + float64(c[1]*libm.Cos(u))
		sum += float64(c[2] * libm.Cos(2*u))
		return sum + float64(c[3]*libm.Cos(3*u))
	}
	if u <= 0.5*math.Pi {
		return 1
	}
	return 0.5 + float64(0.5*libm.Cos(2*u-math.Pi))
}

// equalizerDesign makes the impulse responses for the filter firequalizer.
type equalizerDesign struct {
	context      *avfilter.Context
	gain         string // The expression for the gain of a frequency.
	entries      string // The expression that makes the points for the functions gain_interpolate and cubic_interpolate.
	accuracy     float64
	multiple     bool // Calculate a different response for each channel.
	minimumPhase bool // Use the response with the smallest delay.
	zeroPhase    bool // Remove the delay of the filter from the time of the frames.
	window       int
	scale        gainScale
	report       string // The name of the file for the responses.
	reportScale  gainScale

	length, size, fineSize     int // The lengths of the response, of the transform, and of the transform for the gains.
	points                     gaincurve.Curve[float64]
	forward                    *tx.Transform[float32] // The transform of the filter.
	fineInverse                *tx.Transform[float32]
	cepstrumSize               int
	toCepstrum, toLogarithm    *tx.Transform[float32]
	samples, spectrum, desired []float32 // The response, its spectrum, and the spectrum before the window.
}

// responses returns the spectrum of the impulse response for each channel. If all channels are the same, there is one spectrum.
//
// Parameters:
//   - length: the length of an impulse response.
//   - size: the length of the transform.
//   - forward: the transform.
func (d *equalizerDesign) responses(length, size int, forward *tx.Transform[float32]) ([][]tx.Complex[float32], error) {
	in := d.context.Inputs[0]
	d.length, d.size, d.forward = length, size, forward
	if err := d.prepare(in.SampleRate); err != nil {
		return nil, err
	}
	if err := d.readPoints(); err != nil {
		return nil, err
	}
	interpolate := func(f func(x float64, i int) float64) func(any, float64, float64) float64 {
		return func(_ any, frequency, _ float64) float64 { return d.interpolate(f, frequency) }
	}
	gain, err := eval.Parse(d.gain, []string{"f", "sr", "ch", "chid", "chs", "chlayout"},
		eval.Function{Name: "gain_interpolate", Parameters: 1, Call: interpolate(d.points.Line)},
		eval.Function{Name: "cubic_interpolate", Parameters: 1, Call: interpolate(d.points.Cubic)})
	if err != nil {
		return nil, err
	}
	file, err := avfilter.OpenReport(d.report)
	if err != nil {
		d.context.Log("the filter cannot write the file: %v", err)
	}
	if file != nil {
		defer file.Close()
	}
	channels := in.Layout.List()
	if !d.multiple {
		channels = channels[:1]
	}
	out := make([][]tx.Complex[float32], len(channels))
	for i, channel := range channels {
		constants := []float64{0, float64(in.SampleRate), float64(i), float64(channel), float64(in.Layout.Channels), float64(in.Layout.Mask)}
		d.sampleGains(func(frequency float64) float64 {
			constants[0] = d.scale.frequency(frequency)
			return gain.Eval(constants)
		})
		if out[i], err = d.response(); err != nil {
			return nil, err
		}
		if file != nil {
			if err := d.write(file, i); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// prepare makes the transforms and the memory.
//
// Parameters:
//   - rate: the sample rate.
func (d *equalizerDesign) prepare(rate int) (err error) {
	if d.minimumPhase {
		if d.cepstrumSize = min(8*d.size, equalizerMostSize); 4*d.size > equalizerMostSize {
			return errors.New("the delay is too large")
		}
		if d.toCepstrum, err = tx.New[float32](tx.RDFT, d.cepstrumSize, true, 0.5, 0); err != nil {
			return err
		}
		if d.toLogarithm, err = tx.New[float32](tx.RDFT, d.cepstrumSize, false, 1, 0); err != nil {
			return err
		}
	}
	for d.fineSize = d.size; float64(rate) > d.accuracy*float64(d.fineSize); d.fineSize *= 2 {
		if d.fineSize == equalizerMostSize {
			return errors.New("the accuracy is too small")
		}
	}
	d.samples, d.spectrum = make([]float32, d.fineSize+2), make([]float32, d.fineSize+2)
	d.fineInverse, err = tx.New[float32](tx.RDFT, d.fineSize, true, 0.5, 0)
	return err
}

// readPoints reads the points of the curve.
func (d *equalizerDesign) readPoints() (err error) {
	if d.entries == "" {
		return nil
	}
	entry := func(_ any, frequency, gain float64) float64 {
		switch last := len(d.points.Positions) - 1; {
		case last+1 >= 4096:
			err = errors.New("there are too many gain entries")
		case math.IsNaN(frequency):
			err = errors.New("the frequency of a gain entry is not a number")
		case last >= 0 && frequency <= d.points.Positions[last]:
			err = fmt.Errorf("the frequency %g of a gain entry is not larger than the frequency before it", frequency)
		default:
			d.points.Positions, d.points.Values = append(d.points.Positions, frequency), append(d.points.Values, gain)
		}
		return 0
	}
	expression, parseError := eval.Parse(d.entries, nil, eval.Function{Name: "entry", Parameters: 2, Call: entry})
	if parseError != nil {
		return parseError
	}
	expression.Eval(nil)
	return err
}

// interpolate returns the gain for a frequency.
//
// Parameters:
//   - f: the function that calculates a value between two points.
//   - frequency: the frequency.
func (d *equalizerDesign) interpolate(f func(x float64, i int) float64, frequency float64) float64 {
	x, last := d.points.Positions, len(d.points.Positions)-1
	switch {
	case math.IsNaN(frequency):
		return frequency
	case last < 0:
		return 0
	case frequency <= x[0]:
		return d.points.Values[0]
	case frequency >= x[last]:
		return d.points.Values[last]
	}
	return f(frequency, sort.SearchFloat64s(x, frequency)-1)
}

// sampleGains calculates the gains for all frequencies.
//
// Parameters:
//   - gain: returns the gain for a frequency.
func (d *equalizerDesign) sampleGains(gain func(frequency float64) float64) {
	step := float64(d.context.Inputs[0].SampleRate) / float64(d.fineSize)
	for i := 0; i <= d.fineSize/2; i++ {
		v := gain(float64(i) * step)
		if d.scale.logarithmicGain() {
			v = libm.Pow(10, 0.05*v)
		} else if d.minimumPhase {
			v = math.Abs(v)
		}
		d.spectrum[2*i], d.spectrum[2*i+1] = float32(v), 0
	}
	d.desired = append(d.desired[:0], d.spectrum...)
}

// response makes the impulse response from the gains and returns its spectrum.
func (d *equalizerDesign) response() ([]tx.Complex[float32], error) {
	d.fineInverse.Real(d.samples, d.spectrum, 1)
	center := d.length / 2
	for i := 0; i <= center; i++ {
		u := float64(i) * (math.Pi / float64(center))
		scale := 2 / float64(d.fineSize) * (2 / float64(d.size)) * equalizerWindow(d.window, u)
		d.samples[i] = float32(float64(d.samples[i]) * scale)
		if i > 0 {
			d.samples[d.fineSize-i] = d.samples[i]
		}
	}
	clear(d.samples[center+1 : d.fineSize-center])
	// The second half of the response is before the start.
	impulse := append(append([]float32(nil), d.samples[:d.size/2]...), d.samples[d.fineSize-d.size/2:d.fineSize]...)
	if d.minimumPhase {
		impulse = d.minimize(impulse)
	}
	out := make([]tx.Complex[float32], d.size/2+1)
	d.forward.Real(tx.FromComplex(out), impulse, 1)
	for i := range out {
		if !d.minimumPhase {
			out[i].Im = 0
		}
		if x := float64(out[i].Re) + float64(out[i].Im); math.IsNaN(x) || math.IsInf(x, 0) {
			return nil, errors.New("the impulse response contains a number that is not finite")
		}
	}
	return out, nil
}

// minimize returns the impulse response with the same gains and the smallest delay.
//
// Parameters:
//   - impulse: the impulse response. Its center is at the start.
func (d *equalizerDesign) minimize(impulse []float32) []float32 {
	size, half := d.cepstrumSize, len(impulse)/2
	samples, spectrum := make([]float32, size), make([]float32, size+2)
	copy(samples, impulse[:half])
	copy(samples[size-half:], impulse[half:])
	d.toLogarithm.Real(spectrum, samples, 1)
	least := 1e-7 / float64(d.size)
	for i := 0; i < len(spectrum); i += 2 {
		spectrum[i], spectrum[i+1] = float32(libm.Log(max(float64(spectrum[i]), least))), 0
	}
	// Move the negative times of the cepstrum to the positive times.
	d.toCepstrum.Real(samples, spectrum, 1)
	clear(samples[size/2+1:])
	for i := range samples[1 : size/2+1] {
		samples[1+i] *= 2
	}
	d.toLogarithm.Real(spectrum, samples, 1)
	scale := 2 / float64(size)
	for i := 0; i < len(spectrum); i += 2 {
		gain, phase := libm.Exp(float64(spectrum[i])*scale)*scale, float64(spectrum[i+1])*scale
		spectrum[i], spectrum[i+1] = float32(gain*libm.Cos(phase)), float32(gain*libm.Sin(phase))
	}
	d.toCepstrum.Real(samples, spectrum, 1)
	clear(samples[d.length:])
	clear(d.samples)
	copy(d.samples, samples[:d.length])
	return samples[:d.size]
}

// write writes the impulse response and the gains to a file. The program gnuplot can show them.
//
// Parameters:
//   - file: the file.
//   - channel: the index of the channel.
func (d *equalizerDesign) write(file io.Writer, channel int) (err error) {
	print := func(format string, values ...any) {
		if err == nil {
			_, err = io.WriteString(file, strings.ToLower(fmt.Sprintf(format, values...))) // C writes "inf" and "nan".
		}
	}
	rate, center := float64(d.context.Inputs[0].SampleRate), d.length/2
	for i := range d.samples {
		d.samples[i] *= float32(d.size / 2)
	}
	if channel > 0 {
		print("\n\n")
	}
	print("# time[%d] (time amplitude)\n", channel)
	if d.minimumPhase {
		for i, v := range d.samples[:d.length] {
			print("%15.10f %15.10f\n", float64(i)/rate, v)
		}
	} else {
		delay := float64(center) / rate
		if d.zeroPhase {
			delay = 0
		}
		for i := -center; i <= center; i++ {
			print("%15.10f %15.10f\n", delay+float64(i)/rate, d.samples[(i+d.fineSize)%d.fineSize])
		}
	}
	forward, err := tx.New[float32](tx.RDFT, d.fineSize, false, 1, 0)
	if err != nil {
		return err
	}
	forward.Real(d.spectrum, d.samples, 1)
	print("\n\n# freq[%d] (frequency desired_gain actual_gain)\n", channel)
	for i, v := range tx.ToComplex(d.spectrum) {
		desired, actual := float64(d.desired[2*i]), float64(v.Re)
		if d.minimumPhase {
			actual = float64(libm.Hypot32(v.Re, v.Im))
		}
		if d.reportScale.logarithmicGain() {
			desired, actual = 20*libm.Log10(math.Abs(desired)), 20*libm.Log10(math.Abs(actual))
		}
		print("%17.10f %17.10f %17.10f\n", d.reportScale.frequency(float64(i)*rate/float64(d.fineSize)), desired, actual)
	}
	return err
}
