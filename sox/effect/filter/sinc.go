// Effect: sinc filters     Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/sinc.c in sox_ng 14.9.0.1.

package filter

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "sinc", Usage: "[-a att|-b beta] [-p phase|-M|-I|-L] [-t tbw|-n taps] " +
		"[freqHP][-freqLP [-t tbw|-n taps]] [-r] [-d]", Gain: true, New: newSinc})
}

// maxTaps is the maximum number of coefficients that the user can select.
const maxTaps = 1<<30 - 1

// edge is one end of the frequency range of the effect "sinc".
type edge struct {
	frequency float64 // Zero if there is no limit.
	width     float64 // The transition in hertz, or 0.
	taps      int     // The number of coefficients, or 0.
}

// sinc is the effect "sinc". It removes the frequencies that are not in a range.
type sinc struct {
	high, low   edge // The filters that keep the higher and the lower frequencies.
	attenuation float64
	beta, phase float64
	round       bool // Select the number of coefficients that puts zeros at the ends.
	optional    bool // Do nothing if the frequency is too high.
}

// newSinc makes the effect "sinc".
func newSinc(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	s := &sinc{beta: -1, phase: 50}
	if err := s.options(&a); err != nil {
		return nil, err
	}
	s.high.width, s.high.taps = s.low.width, s.low.taps
	if len(a.List) == 0 {
		return nil, errors.New("give a frequency range")
	}
	text := a.List[0]
	a.List = a.List[1:]
	rest := text
	var err error
	if !strings.HasPrefix(rest, "-") {
		if s.high.frequency, rest, err = effect.ParseFrequency(rest); err != nil {
			return nil, err
		}
	}
	if strings.HasPrefix(rest, "-") {
		if s.low.frequency, rest, err = effect.ParseFrequency(rest[1:]); err != nil {
			return nil, err
		}
	}
	if rest != "" {
		return nil, fmt.Errorf("the frequency range %q is not correct", text)
	}
	if err := s.options(&a); err != nil {
		return nil, err
	}
	if s.low.frequency == 0 {
		s.high.width, s.high.taps = s.low.width, s.low.taps
	}
	return s, a.Finish()
}

// isLowPass tells if an argument is a frequency for a low-pass filter, such as "-4k", and not an option.
//
// Parameters:
//   - text: the argument.
func isLowPass(text string) bool {
	if len(text) < 2 || text[0] != '-' {
		return false
	}
	return '0' <= text[1] && text[1] <= '9' || len(text) > 2 && (text[1] == '%' || 'A' <= text[1] && text[1] <= 'G')
}

// options reads the options before or after the frequency range.
//
// Parameters:
//   - a: the arguments.
func (s *sinc) options(a *effect.Arguments) error {
	for len(a.List) == 0 || !isLowPass(a.List[0]) {
		option, value := a.Option("ra:b:p:MILt:n:d")
		switch option {
		case 'r':
			s.round = true
		case 'a':
			s.attenuation = a.Limited("attenuation", value, 40, 180)
		case 'b':
			s.beta = a.Limited("beta", value, 0, 256)
		case 'p':
			s.phase = a.Limited("phase", value, 0, 100)
		case 'M':
			s.phase = 0
		case 'I':
			s.phase = 25
		case 'L':
			s.phase = 50
		case 'n':
			s.low.taps = int(a.Limited("number of taps", value, 11, maxTaps))
		case 't':
			width, rest, err := effect.ParseFrequency(value)
			if err != nil || rest != "" || width < 1 {
				return fmt.Errorf("the width of the transition %q is not a frequency of 1 Hz or more", value)
			}
			s.low.width = width
		case 'd':
			s.optional = true
		}
		if option == 0 {
			break
		}
	}
	if s.attenuation != 0 && s.beta >= 0 {
		return errors.New("use only one of the options -a and -b")
	}
	if s.low.width != 0 && s.low.taps != 0 {
		return errors.New("use only one of the options -t and -n")
	}
	return a.Err()
}

// lowPass calculates the filter that keeps the frequencies below an edge. The result is nil if there is no edge.
//
// Parameters:
//   - e: the edge.
//   - nyquist: half of the sample rate.
func (s *sinc) lowPass(e edge, nyquist float64) []float64 {
	cutoff := e.frequency / nyquist
	if cutoff <= 0 || cutoff >= 1 {
		return nil
	}
	attenuation, width := 120., .05
	if s.attenuation != 0 {
		attenuation = s.attenuation
	}
	if e.width != 0 {
		width = e.width / nyquist
	}
	var taps int
	s.beta, taps = dsp.KaiserWindow(attenuation, cutoff, width*.5, s.beta, e.taps)
	if e.taps == 0 {
		taps = max(11, min(taps, maxTaps))
		if s.round {
			zeros := int(float64(float64(taps/2)*cutoff) + .5)
			taps = 1 + 2*int(float64(zeros)/cutoff+.5)
		}
	}
	return dsp.LowPass{Taps: taps | 1, Cutoff: cutoff, Beta: s.beta, Scale: 1}.Coefficients()
}

// invert changes a low-pass filter to a high-pass filter, or the opposite.
//
// Parameters:
//   - h: the coefficients.
func invert(h []float64) {
	for i := range h {
		h[i] = -h[i]
	}
	h[len(h)/2]++
}

// Start implements [effect.Effect].
func (s *sinc) Start(c *effect.Context) ([]effect.Processor, error) {
	nyquist := c.In.Rate * .5
	if s.high.frequency >= nyquist || s.low.frequency >= nyquist {
		if s.high.frequency == 0 && s.optional {
			return nil, nil
		}
		return nil, errors.New("the frequency must be less than half of the sample rate")
	}
	high, h := s.lowPass(s.high, nyquist), s.lowPass(s.low, nyquist)
	if high != nil {
		invert(high)
	}
	if h == nil {
		h = high
	} else if high != nil {
		if len(high) >= len(h) {
			h, high = high, h
		}
		middle := h[(len(h)-len(high))/2:]
		for i, v := range high {
			middle[i] += v
		}
		if s.high.frequency < s.low.frequency {
			invert(h)
		}
	}
	if h == nil {
		return nil, errors.New("give a frequency that is not zero")
	}
	postPeak := len(h) / 2
	if s.phase != 50 {
		h, postPeak = dsp.ChangePhase(h, s.phase)
	}
	return convolve(c, h, postPeak), nil
}
