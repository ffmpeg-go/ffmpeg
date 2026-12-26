// Abstract effect: dft filter     Copyright (c) 2008 robs@users.sourceforge.net
// Effect: fir filter from coefs   Copyright (c) 2009 robs@users.sourceforge.net
// Effect: firfit filter     Copyright (c) 2009 robs@users.sourceforge.net
// Effect: loudness filter     Copyright (c) 2008 robs@users.sourceforge.net
// libSoX effect: Hilbert transform filter
// First version of this effect written 11/2011 by Ulrich Klauer, using maths
// from "Understanding digital signal processing" by Richard G. Lyons.
// Copyright 2011 Chris Bagwell and SoX Contributors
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

// Ported to Go from src/dft_filter.c, src/fir.c, src/firfit.c, src/hilbert.c and src/loudness.c in sox_ng 14.9.0.1.

package filter

import (
	"bufio"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(
		&effect.Descriptor{Name: "fir", Usage: "[coefs-file|coefs]", Gain: true, New: newFIR},
		&effect.Descriptor{Name: "firfit", Usage: "[knots-file|{freq gain}]", Gain: true, New: newFit},
		&effect.Descriptor{Name: "hilbert", Usage: "[-n taps]", Gain: true, New: newHilbert},
		&effect.Descriptor{Name: "loudness", Usage: "[gain(-10) [reference(65) [n(1023)]]]", Gain: true, New: newLoudness},
	)
}

// convolver is the processor for all effects that have many coefficients.
type convolver struct {
	*dsp.Convolver
	context *effect.Context
	out     dsp.FIFO[float64]
	missing int64 // The number of input samples minus the number of output samples.
	drained bool
}

// convolve makes a filter for each channel.
//
// Parameters:
//   - c: the context.
//   - h: the coefficients.
//   - postPeak: the number of coefficients after the peak.
func convolve(c *effect.Context, h []float64, postPeak int) []effect.Processor {
	filter := dsp.NewConvolution(h, postPeak)
	return effect.PerChannel(c, func(int) effect.Processor {
		return &convolver{Convolver: filter.NewConvolver(), context: c}
	})
}

// store writes the samples that are complete and returns their number.
//
// Parameters:
//   - out: the destination.
func (f *convolver) store(out []int32) int {
	n := min(len(out), f.out.Len())
	effect.Store(out[:n], f.out.Next(n), &f.context.Clips)
	f.missing -= int64(n)
	return n
}

// Flow implements [effect.Processor].
func (f *convolver) Flow(in, out []int32) (int, int, error) {
	n := f.store(out)
	if n == len(out) {
		return 0, n, nil
	}
	effect.Load(f.Extend(len(in)), in)
	f.missing += int64(len(in))
	f.Process(&f.out)
	return len(in), n, nil
}

// Drain implements [effect.Drainer].
func (f *convolver) Drain(out []int32) (int, error) {
	if !f.drained {
		f.drained = true
		for int64(f.out.Len()) < f.missing {
			f.Zeros(1024)
			f.Process(&f.out)
		}
		f.out.Trim(f.out.Len() - int(f.missing))
	}
	return f.store(out), nil
}

// readWords returns the words of a text file. It ignores comments, which start with "#".
//
// Parameters:
//   - name: the name of the file.
func readWords(name string) ([]string, error) {
	file, err := effect.OpenText(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var words []string
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		text, _, _ := strings.Cut(lines.Text(), "#")
		words = append(words, strings.Fields(text)...)
	}
	return words, lines.Err()
}

// fir is the effect "fir". The user gives the coefficients.
type fir struct {
	file         string // The name of the file, if there are no coefficients.
	coefficients []float64
}

// newFIR makes the effect "fir".
func newFIR(args []string) (effect.Effect, error) {
	switch len(args) {
	case 0:
		return &fir{file: "-"}, nil
	case 1:
		return &fir{file: args[0]}, nil
	}
	f := &fir{}
	return f, f.parse(args)
}

// parse reads the coefficients.
//
// Parameters:
//   - words: the numbers.
func (f *fir) parse(words []string) error {
	for _, word := range words {
		value, err := effect.ParseNumber("coefficient", word)
		if err != nil {
			return err
		}
		f.coefficients = append(f.coefficients, value)
	}
	return nil
}

// Start implements [effect.Effect].
func (f *fir) Start(c *effect.Context) ([]effect.Processor, error) {
	if f.file != "" {
		words, err := readWords(f.file)
		if err != nil {
			return nil, err
		}
		if err := f.parse(words); err != nil {
			return nil, err
		}
	}
	if len(f.coefficients) == 0 {
		return nil, nil
	}
	return convolve(c, f.coefficients, len(f.coefficients)/2), nil
}

// response makes the coefficients of a filter with a linear phase from its levels. The caller applies a window.
//
// Parameters:
//   - taps: the number of coefficients, which must be odd.
//   - rate: the sample rate.
//   - level: returns the level in dB for a frequency in hertz.
func response(taps int, rate float64, level func(frequency float64) float64) []float64 {
	size := 8192
	for float64(size) < rate/2 {
		size *= 2
	}
	work := make([]float64, size)
	for i := range size/2 + 1 {
		place := 2 * i
		if i == size/2 {
			place = 1
		}
		work[place] = effect.FromDecibels(level(rate * float64(i) / float64(size)))
	}
	dsp.NewFFT(size).InverseReal(work)
	h := make([]float64, taps)
	for i := range h {
		h[i] = work[(size-taps/2+i)%size] * 2 / float64(size)
	}
	return h
}

// fit is the effect "firfit". It makes a filter from the levels for some frequencies.
type fit struct {
	file               string    // The name of the file, if there are no levels.
	frequencies, gains []float64 // The first ones are logarithms.
	low, high          float64   // The first and the last frequency.
}

// newFit makes the effect "firfit".
func newFit(args []string) (effect.Effect, error) {
	switch len(args) {
	case 0:
		return &fit{file: "-"}, nil
	case 1:
		return &fit{file: args[0]}, nil
	}
	f := &fit{}
	return f, f.parse(args)
}

// parse reads pairs of frequencies and levels.
//
// Parameters:
//   - words: the numbers.
func (f *fit) parse(words []string) error {
	if len(words)%2 != 0 {
		return fmt.Errorf("%w: the gain for the last frequency is missing", effect.ErrUsage)
	}
	for ; len(words) > 0; words = words[2:] {
		frequency, rest, err := effect.ParseFrequency(words[0])
		if err != nil {
			return err
		}
		if rest != "" {
			return fmt.Errorf("the frequency %q is not correct", words[0])
		}
		gain, err := effect.ParseNumber("gain", words[1])
		if err != nil {
			return err
		}
		if len(f.gains) == 0 {
			f.low = max(frequency, 1)
		} else if frequency <= f.high {
			return fmt.Errorf("the frequency %q is not higher than the one before it", words[0])
		}
		f.high = frequency
		f.frequencies = append(f.frequencies, math.Log(max(frequency, 1)))
		f.gains = append(f.gains, gain)
	}
	return nil
}

// Start implements [effect.Effect].
func (f *fit) Start(c *effect.Context) ([]effect.Processor, error) {
	if f.file != "" {
		words, err := readWords(f.file)
		if err != nil {
			return nil, err
		}
		if err := f.parse(words); err != nil {
			return nil, err
		}
	}
	if len(f.gains) == 0 {
		return nil, fmt.Errorf("the file %q has no frequencies", f.file)
	}
	curve := dsp.NewSpline(f.frequencies, f.gains)
	const taps = 2047
	h := response(taps, c.In.Rate, func(frequency float64) float64 {
		switch {
		case frequency < f.low:
			return f.gains[0]
		case frequency > f.high || len(f.gains) == 1:
			return f.gains[len(f.gains)-1]
		}
		return curve.At(math.Log(frequency))
	})
	dsp.Window(h, .3635819, -.4891775, .1365995, -.0106411) // This is the window of Blackman and Nuttall.
	return convolve(c, h, taps/2), nil
}

// hilbert is the effect "hilbert". It turns the phase of all frequencies by one quarter of a turn.
type hilbert struct {
	taps int // Zero to calculate it.
}

// newHilbert makes the effect "hilbert".
func newHilbert(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	h := &hilbert{}
	for {
		option, value := a.Option("n:")
		if option == 0 {
			break
		}
		h.taps = int(a.Limited("number of taps", value, 3, maxTaps))
		if h.taps%2 == 0 && a.Err() == nil {
			return nil, fmt.Errorf("the number of taps %d is not odd", h.taps)
		}
	}
	return h, a.Finish()
}

// Start implements [effect.Effect].
func (h *hilbert) Start(c *effect.Context) ([]effect.Processor, error) {
	taps := h.taps
	if taps == 0 {
		// The filter then operates correctly from approximately 75 Hz.
		taps = int(c.In.Rate/76.5+2) | 1
	}
	values := make([]float64, taps)
	for i := range values {
		if k := i - taps/2; k%2 != 0 {
			values[i] = 2 / (math.Pi * float64(k))
		}
	}
	dsp.Blackman(values, .16)
	return convolve(c, values, taps/2), nil
}

// equalLoudness has the levels that give the same loudness for each frequency, from the standard ISO 226.
var equalLoudness = [...]struct{ frequency, exponent, transfer, threshold float64 }{
	{20, .532, -31.6, 78.5}, {25, .506, -27.2, 68.7}, {31.5, .480, -23.0, 59.5},
	{40, .455, -19.1, 51.1}, {50, .432, -15.9, 44.0}, {63, .409, -13.0, 37.5},
	{80, .387, -10.3, 31.5}, {100, .367, -8.1, 26.5}, {125, .349, -6.2, 22.1},
	{160, .330, -4.5, 17.9}, {200, .315, -3.1, 14.4}, {250, .301, -2.0, 11.4},
	{315, .288, -1.1, 8.6}, {400, .276, -.4, 6.2}, {500, .267, 0, 4.4},
	{630, .259, .3, 3.0}, {800, .253, .5, 2.2}, {1000, .250, 0, 2.4},
	{1250, .246, -2.7, 3.5}, {1600, .244, -4.1, 1.7}, {2000, .243, -1.0, -1.3},
	{2500, .243, 1.7, -4.2}, {3150, .243, 2.5, -6.0}, {4000, .242, 1.2, -5.4},
	{5000, .242, -2.1, -1.5}, {6300, .245, -7.1, 6.0}, {8000, .254, -11.2, 12.6},
	{10000, .271, -10.7, 13.9}, {12500, .301, -3.1, 12.3},
}

// loudness is the effect "loudness". It changes the level and corrects the balance of the frequencies for the ear.
type loudness struct {
	gain, reference float64
	taps            int
}

// newLoudness makes the effect "loudness".
func newLoudness(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	l := &loudness{gain: a.Number("gain", -10, -50, 15), reference: a.Number("reference", 65, 50, 75)}
	l.taps = 2*int(a.Number("half of the number of taps", 1023, 127, 2047)) + 1
	return l, a.Finish()
}

// Start implements [effect.Effect].
func (l *loudness) Start(c *effect.Context) ([]effect.Processor, error) {
	if l.gain == 0 {
		return nil, nil
	}
	frequencies, levels := []float64{0}, []float64{l.gain * .2}
	for _, t := range equalLoudness {
		// pressure returns the level in dB that has a loudness in phon.
		pressure := func(phon float64) float64 {
			threshold := math.Pow(.4*math.Pow(10, (t.threshold+t.transfer)/10-9), t.exponent)
			return float64(10/t.exponent*math.Log10(float64(4.47e-3*(math.Pow(10, .025*phon)-1.15))+threshold)) - t.transfer + 94
		}
		frequencies = append(frequencies, math.Log(t.frequency))
		levels = append(levels, pressure(l.reference+l.gain)-pressure(l.reference))
	}
	curve := dsp.NewSpline(append(frequencies, math.Log(100000)), append(levels, levels[0]))
	h := response(l.taps, c.In.Rate, func(frequency float64) float64 {
		if frequency < 1 {
			return levels[0]
		}
		return curve.At(math.Log(frequency))
	})
	dsp.Kaiser(h, dsp.KaiserBeta(40+float64(2./3*math.Abs(l.gain)), .1))
	return convolve(c, h, l.taps/2), nil
}
