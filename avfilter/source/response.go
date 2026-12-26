// the sources afirsrc and afireqsrc, which make filters from a frequency response
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/asrc_afirsrc.c in FFmpeg 9.1.

package source

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

// standardBands has the center frequencies of the equalizer presets.
const standardBands = "25 40 63 100 160 250 400 630 1000 1600 2500 4000 6300 10000 16000 24000"

// equalizerPresets has the gains in dB for the standard bands.
var equalizerPresets = []struct {
	name  string
	gains [16]float32
}{
	{"flat", [16]float32{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
	{"acoustic", [16]float32{5, 4.5, 4, 3.5, 1.5, 1, 1.5, 1.5, 2, 3, 3.5, 4, 3.7, 3, 3}},
	{"bass", [16]float32{10, 8.8, 8.5, 6.5, 2.5, 1.5, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
	{"beats", [16]float32{-5.5, -5, -4.5, -4.2, -3.5, -3, -1.9, 0, 0, 0, 0, 0, 0, 0, 0}},
	{"classic", [16]float32{-0.3, 0.3, -3.5, -9, -1, 0, 1.8, 2.1, 0, 0, 0, 4.4, 9, 9, 9}},
	{"clear", [16]float32{3.5, 5.5, 6.5, 9.5, 8, 6.5, 3.5, 2.5, 1.3, 5, 7, 9, 10, 11, 9}},
	{"deep bass", [16]float32{12, 8, 0, -6.7, -12, -9, -3.5, -3.5, -6.1, 0, -3, -5, 0, 1.2, 3}},
	{"dubstep", [16]float32{12, 10, 0.5, -1, -3, -5, -5, -4.8, -4.5, -2.5, -1, 0, -2.5, -2.5, 0}},
	{"electronic", [16]float32{4, 4, 3.5, 1, 0, -0.5, -2, 0, 2, 0, 0, 1, 3, 4, 4.5}},
	{"hardstyle", [16]float32{6.1, 7, 12, 6.1, -5, -12, -2.5, 3, 6.5, 0, -2.2, -4.5, -6.1, -9.2, -10}},
	{"hip-hop", [16]float32{4.5, 4.3, 4, 2.5, 1.5, 3, -1, -1.5, -1.5, 1.5, 0, -1, 0, 1.5, 3}},
	{"jazz", [16]float32{0, 0, 0, 2, 4, 5.9, -5.9, -4.5, -2.5, 2.5, 1, -0.8, -0.8, -0.8, -0.8}},
	{"metal", [16]float32{10.5, 10.5, 7.5, 0, 2, 5.5, 0, 0, 0, 6.1, 0, 0, 6.1, 10, 12}},
	{"movie", [16]float32{3, 3, 6.1, 8.5, 9, 7, 6.1, 6.1, 5, 8, 3.5, 3.5, 8, 10, 8}},
	{"pop", [16]float32{0, 0, 0, 0, 0, 1.3, 2, 2.5, 5, -1.5, -2, -3, -3, -3, -3}},
	{"r&b", [16]float32{3, 3, 7, 6.1, 4.5, 1.5, -1.5, -2, -1.5, 2, 2.5, 3, 3.5, 3.8, 4}},
	{"rock", [16]float32{0, 0, 0, 3, 3, -10, -4, -1, 0.8, 3, 3, 3, 3, 3, 3}},
	{"vocal booster", [16]float32{-1.5, -2, -3, -3, -0.5, 1.5, 3.5, 3.5, 3.5, 3, 2, 1.5, 0, 0, -1.5}},
}

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "afirsrc", Description: "Generate a FIR coefficients audio stream.",
		Options: []string{"taps", "frequency", "magnitude", "phase", "sample_rate", "nb_samples", "win_func"},
		Aliases: map[string]string{
			"t": "taps", "f": "frequency", "m": "magnitude", "p": "phase", "r": "sample_rate", "n": "nb_samples", "w": "win_func",
		},
		Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			curve := phaseCurve{
				frequencies: numberList(o.String("frequency", "0 1")), gains: numberList(o.String("magnitude", "1 1")),
				phases: numberList(o.String("phase", "0 0")),
			}
			if err := curve.check(); err != nil {
				return nil, err
			}
			shape := window.Function(o.NamedInt("win_func", int(window.Blackman), 0, int(window.Kaiser), window.Names))
			values, err := curve.impulse(o.Int("taps", 1025, 9, math.MaxUint16)|1, shape)
			return newCoefficients(c, o, avutil.SampleFloat, avutil.DefaultLayout(1), values), err
		},
	})
	presets := map[string]int{"custom": -1}
	for i, preset := range equalizerPresets {
		presets[preset.name] = i
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "afireqsrc", Description: "Generate a FIR equalizer coefficients audio stream.",
		Options: []string{"preset", "gains", "bands", "taps", "sample_rate", "nb_samples", "interp", "phase"},
		Aliases: map[string]string{
			"p": "preset", "g": "gains", "b": "bands", "t": "taps", "r": "sample_rate", "n": "nb_samples", "i": "interp", "h": "phase",
		},
		Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			curve := gainCurve{bands: numberList(standardBands), cubic: o.NamedInt("interp", 0, 0, 1, map[string]int{"linear": 0, "cubic": 1}) == 1}
			if preset := o.NamedInt("preset", 0, -1, len(equalizerPresets)-1, presets); preset >= 0 {
				curve.gains = append(curve.gains, equalizerPresets[preset].gains[:]...)
			} else {
				curve.gains = numberList(o.String("gains", "0 0 0 0 0 0 0 0 0 0 0 0 0 0 0 0"))
				curve.bands = numberList(o.String("bands", standardBands))
			}
			if len(curve.bands) != len(curve.gains) || len(curve.bands) < 2 {
				return nil, errors.New("the numbers of bands and gains must be the same and not less than 2")
			}
			spectrum := curve.spectrum(o.Int("taps", 4096, 16, math.MaxUint16), o.Int("sample_rate", 44100, 1, math.MaxInt32))
			design := linearPhaseImpulse
			if o.NamedInt("phase", 1, 0, 1, map[string]int{"linear": 0, "min": 1}) == 1 {
				design = minimumPhaseImpulse
			}
			values, err := design(spectrum)
			return newCoefficients(c, o, avutil.SampleFloat, avutil.DefaultLayout(1), values), err
		},
	})
}

// numberList reads numbers that have one character between them.
//
// Parameters:
//   - text: the text. A part that is not a number gives the number 0.
func numberList(text string) (values []float32) {
	for {
		v, rest := eval.ParseNumber(text)
		values = append(values, float32(v))
		if len(rest) <= 1 {
			return values
		}
		text = rest[1:]
	}
}

// complexTransform transforms complex numbers.
//
// Parameters:
//   - values: the numbers.
//   - inverse: selects the inverse transform, without a scale.
func complexTransform(values []tx.Complex[float32], inverse bool) ([]tx.Complex[float32], error) {
	transform, err := tx.New[float32](tx.FFT, len(values), inverse, 1, 0)
	if err != nil {
		return nil, err
	}
	out := make([]tx.Complex[float32], len(values))
	transform.Complex(out, values, 1)
	return out, nil
}

// phaseCurve is the frequency response for the source afirsrc. The values between two points are on a line.
type phaseCurve struct {
	frequencies []float32 // The range is 0 to 1, which is the half of the sample rate.
	gains       []float32
	phases      []float32 // The phases in radians.
}

// check returns an error if the points are not correct.
func (p *phaseCurve) check() error {
	last := len(p.frequencies) - 1
	if last < 1 || len(p.gains) != last+1 || len(p.phases) != last+1 {
		return errors.New("the numbers of frequencies, magnitudes and phases must be the same and not less than 2")
	}
	if p.frequencies[0] != 0 || p.frequencies[last] != 1 {
		return errors.New("the first frequency must be 0 and the last frequency must be 1")
	}
	for i, f := range p.frequencies[1:] {
		if f < p.frequencies[i] {
			return fmt.Errorf("the frequency %g is after the higher frequency %g", f, p.frequencies[i])
		}
	}
	return nil
}

// at returns the frequency response at a frequency.
//
// Parameters:
//   - x: the frequency.
func (p *phaseCurve) at(x float32) tx.Complex[float32] {
	i := 1
	for x > p.frequencies[i] {
		i++
	}
	position := (x - p.frequencies[i-1]) / (p.frequencies[i] - p.frequencies[i-1])
	gain := float32(position*(p.gains[i]-p.gains[i-1])) + p.gains[i-1]
	phase := float32(position*(p.phases[i]-p.phases[i-1])) + p.phases[i-1]
	return tx.Complex[float32]{Re: gain * libm.Cos32(phase), Im: gain * libm.Sin32(phase)}
}

// impulse returns the coefficients of the filter.
//
// Parameters:
//   - taps: the number of coefficients. It must be odd.
//   - shape: the window function.
func (p *phaseCurve) impulse(taps int, shape window.Function) ([]float32, error) {
	size := 2
	for size <= taps {
		size *= 2
	}
	spectrum := make([]tx.Complex[float32], size)
	for i := range size / 2 {
		spectrum[i] = p.at(float32(i) / float32(size/2))
	}
	impulse, err := complexTransform(spectrum, true)
	if err != nil {
		return nil, err
	}
	// The two halves of the result are symmetrical around the center.
	values, middle, scale := window.New(shape, taps), taps/2, 2/float32(size)
	for i := range values {
		values[i] *= impulse[max(i-middle, middle-i)].Re * scale
	}
	return values, nil
}

// gainCurve is the frequency response for the source afireqsrc.
type gainCurve struct {
	bands, gains []float32 // The center frequencies and the gains in dB.
	cubic        bool      // Use curves instead of lines between the bands.
}

// spectrum returns the gains for a transform. The length is two times the number of coefficients.
//
// Parameters:
//   - taps: the number of coefficients.
//   - rate: the sample rate.
func (g *gainCurve) spectrum(taps, rate int) []tx.Complex[float32] {
	half, last := float32(float64(rate)*0.5), len(g.bands)-1
	g.bands, g.gains = append(g.bands, half), append(g.gains, g.gains[last])
	out := make([]tx.Complex[float32], 2*taps)
	step := min(half, g.bands[last]) / float32(len(out))
	gain := g.line
	if g.cubic {
		gain = g.curve
	}
	band := func(x float32) (int, bool) {
		for i, upper := range g.bands[1:] {
			if x <= upper {
				return i, true
			}
		}
		return 0, false
	}
	for i := range taps {
		x := step * float32(i)
		if j, found := band(x); found {
			out[i].Re = gain(x, j)
			out[len(out)-1-i].Re = out[i].Re
		}
	}
	for i := range out {
		out[i].Re = libm.Exp1032(out[i].Re / 20)
	}
	return out
}

// line returns the gain at a frequency from a line between two bands.
//
// Parameters:
//   - x: the frequency.
//   - i: the index of the band before the frequency.
func (g *gainCurve) line(x float32, i int) float32 {
	before, after := x-g.bands[i], g.bands[i+1]-x
	switch {
	case before == 0:
		return g.gains[i]
	case after == 0:
		return g.gains[i+1]
	}
	return (float32(before*g.gains[i+1]) + float32(after*g.gains[i])) / (g.bands[i+1] - g.bands[i])
}

// curve returns the gain at a frequency from a curve of the order 3 between two bands.
//
// Parameters: refer to [gainCurve.line].
func (g *gainCurve) curve(x float32, i int) float32 {
	if x <= g.bands[i] {
		return g.gains[i]
	}
	unit := g.bands[i+1] - g.bands[i]
	// These are the slopes before, in and after the segment.
	slope := func(i int) float32 {
		if i < 0 || i+1 >= len(g.bands) {
			return 0
		}
		return unit * (g.gains[i+1] - g.gains[i]) / (g.bands[i+1] - g.bands[i])
	}
	mean := func(a, b float32) float32 {
		absolute := func(x float32) float32 { return float32(math.Abs(float64(x))) }
		if sum := absolute(a) + absolute(b); sum > 0 {
			return (float32(absolute(a)*b) + float32(absolute(b)*a)) / sum
		}
		return 0
	}
	inside := g.gains[i+1] - g.gains[i]
	first, last := mean(slope(i-1), inside), mean(inside, slope(i+1))
	b := float32(3*g.gains[i+1]) - last - float32(2*first) - float32(3*g.gains[i])
	a := g.gains[i+1] - b - first - g.gains[i]
	x = (x - g.bands[i]) / unit
	return float32(a*float32(float32(x*x)*x)) + float32(b*float32(x*x)) + float32(first*x) + g.gains[i]
}

// linearPhaseImpulse returns the symmetrical coefficients for a frequency response.
//
// Parameters:
//   - spectrum: the frequency response.
func linearPhaseImpulse(spectrum []tx.Complex[float32]) ([]float32, error) {
	impulse, err := complexTransform(spectrum, true)
	if err != nil {
		return nil, err
	}
	values := make([]float32, len(spectrum)/2)
	middle := len(values) / 2
	for i := range middle {
		values[middle-i] = impulse[i].Re / float32(len(spectrum))
		values[middle+i] = values[middle-i]
	}
	return values, nil
}

// minimumPhaseImpulse returns the coefficients with the smallest delay for a frequency response.
//
// Parameters:
//   - spectrum: the frequency response. The function changes it.
func minimumPhaseImpulse(spectrum []tx.Complex[float32]) ([]float32, error) {
	size, taps := len(spectrum), len(spectrum)/2
	least := libm.Pow32(10, -100.0/20)
	for i, v := range spectrum {
		spectrum[i].Re = libm.Log32(max(v.Re, least))
	}
	// Move the negative times of the cepstrum to the positive times.
	cepstrum, err := complexTransform(spectrum, true)
	if err != nil {
		return nil, err
	}
	for i := range cepstrum {
		cepstrum[i].Re /= float32(size)
		cepstrum[i].Im /= float32(size)
	}
	for i := 1; i < taps; i++ {
		cepstrum[i].Re += cepstrum[size-i].Re
		cepstrum[i].Im -= cepstrum[size-i].Im
		cepstrum[size-i] = tx.Complex[float32]{}
	}
	cepstrum[taps-1].Im *= -1
	if spectrum, err = complexTransform(cepstrum, false); err != nil {
		return nil, err
	}
	for i, v := range spectrum {
		gain := libm.Exp32(v.Re)
		spectrum[i] = tx.Complex[float32]{Re: gain * libm.Cos32(v.Im), Im: gain * libm.Sin32(v.Im)}
	}
	impulse, err := complexTransform(spectrum, true)
	if err != nil {
		return nil, err
	}
	values := make([]float32, taps)
	for i := range values {
		values[i] = impulse[i].Re / float32(size)
	}
	return values, nil
}
