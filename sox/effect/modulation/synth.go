// This file is part of ffmpeg-go.
//
// libSoX synth - Synthesizer Effect.
//
// Copyright (c) 2001-2009 SoX contributors
// Copyright (c) Jan 2001  Carsten Borchardt
//
// This source code is freely redistributable and may be used for any purpose.
// This copyright notice must be maintained.  The authors are not responsible
// for the consequences of using this software.
//
// Except for synth types: pluck, tpdf, pinknoise, & brownnoise, and
//            sweep types: linear, square & exp, which are:
//
// Copyright (c) 2006-2013 robs@users.sourceforge.net
// ffmpeg-go is free software; you can redistribute it and/or
// modify it under the terms of the GNU Lesser General Public
// License as published by the Free Software Foundation; either
// version 2.1 of the License, or (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the GNU
// Lesser General Public License for more details.

// Ported to Go from src/synth.c and src/tremolo.c in sox_ng 14.9.0.1. The sources of the sound are in oscillator.go.

package modulation

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(
		&effect.Descriptor{Name: "synth", Usage: "[-j key|-p key] [-n] [length [offset [phase [p1 [p2 [p3]]]]]] " +
			"{type [combine [fixed[,extra[,mix]]]] [freq[:|+|/|-freq2] [offset [phase [p1 [p2 [p3]]]]]]}", Gain: true, New: newSynth},
		&effect.Descriptor{Name: "tremolo", Usage: "speed [depth(40)]", Gain: true, New: newTremolo},
	)
}

// These are the forms of a synthetic sound. The sounds after the form exponential are noises.
const (
	formSine = iota
	formSquare
	formSawtooth
	formTriangle
	formTrapezium
	formExponential
	formWhite
	formTPDF
	formPink
	formBrown
	formPluck
)

// These are the methods to mix a synthetic sound with the input.
const (
	combineCreate = iota
	combineMix
	combineAmplitude
	combineProduct
	combineDelay
)

// sweeps has the characters between two frequencies. The position of the character is the type of the sweep.
const sweeps = ":+/-"

// voiceOptions are the arguments for one channel. The values from 0 to 100 in the arguments are from 0 to 1 here.
type voiceOptions struct {
	form          int
	combine       int
	first, last   float64    // The frequencies.
	sweep         int        // The position in the text sweeps.
	offset, phase float64    // The constant part of the sound and the start of the oscillator.
	shape         [3]float64 // The meaning depends on the form. A negative value is not set.

	fixed, extra float32 // For combineDelay: the shortest delay and the variable part in seconds.
	mix          float32 // For combineDelay: the part of the delayed sound in the output.
}

// synth is the effect "synth". It makes tones and noises.
type synth struct {
	length     string // Empty for the length of the input.
	noHeadroom bool
	options    []voiceOptions // The channels use these in turn.

	context *effect.Context
	voices  []synthVoice
	gain    float64 // Subsequent effects can decrease it to prevent clipping.
	done    int64   // The number of frames that are complete.
	total   int64   // The number of frames to make, or 0 for no limit.
}

// synthVoice makes the sound of one channel.
type synthVoice struct {
	voiceOptions
	source source
	delay  []float64 // The delay line for combineDelay.
	place  int       // The place of the next sample in the delay line.
}

// parseForm returns the form with a name, or -1. The name can have only its first letters.
//
// Parameters:
//   - text: the name.
func parseForm(text string) int {
	if text == "trapetz" {
		return formTrapezium // This is an old name.
	}
	names := []string{"sine", "square", "sawtooth", "triangle", "trapezium", "exp", "whitenoise", "tpdfnoise", "pinknoise",
		"brownnoise", "pluck", "noise"}
	form := effect.FindName(text, names...)
	if form == len(names)-1 {
		return formWhite
	}
	return form
}

// newSynth makes the effect "synth".
func newSynth(args []string) (effect.Effect, error) {
	s := &synth{gain: 1}
	tuning := effect.EqualTuning
	for ; len(args) > 0 && strings.HasPrefix(args[0], "-"); args = args[1:] {
		switch option := args[0]; option {
		case "-n":
			s.noHeadroom = true
		case "-j", "-p":
			if args = args[1:]; len(args) == 0 {
				return nil, effect.ErrUsage
			}
			key, err := strconv.Atoi(args[0])
			if err != nil {
				note, rest, ok := effect.ParseNote(args[0])
				if !ok || rest != "" {
					return nil, fmt.Errorf("the key %q is not a number of semitones or a note", args[0])
				}
				key = note
			}
			if tuning = pythagoreanTuning(key); option == "-j" {
				tuning = justTuning(key)
			}
		default:
			return nil, effect.ErrUsage
		}
	}
	if len(args) > 0 && args[0] != "" && (args[0][0] == '.' || '0' <= args[0][0] && args[0][0] <= '9') {
		if _, rest, err := effect.ParseSamples(args[0], 1); err != nil || rest != "" {
			return nil, fmt.Errorf("the length %q is not correct", args[0])
		}
		s.length, args = args[0], args[1:]
	}

	// The arguments before the first type are the usual values for all types.
	usual := voiceOptions{first: 440, last: 440, shape: [3]float64{-1, -1, -1}}
	a := effect.Arguments{List: args}
	usual.parseShape(&a)
	for len(a.List) > 0 {
		v := usual
		if err := v.parse(&a, tuning, s.length != ""); err != nil {
			return nil, err
		}
		s.options = append(s.options, v)
	}
	if len(s.options) == 0 {
		s.options = append(s.options, usual)
	}
	return s, a.Finish()
}

// parseShape reads the arguments for the form of the sound.
//
// Parameters:
//   - a: the arguments.
func (v *voiceOptions) parseShape(a *effect.Arguments) {
	const missing = -1000
	low := -100.
	for _, value := range []*float64{&v.offset, &v.phase, &v.shape[0], &v.shape[1], &v.shape[2]} {
		number := a.Number("parameter", missing, low, 100)
		if number == missing {
			return
		}
		*value, low = number/100, 0
	}
}

// parse reads the arguments for one type.
//
// Parameters:
//   - a: the arguments.
//   - tuning: gives the frequency of a note.
//   - limited: true if the user gave the length.
func (v *voiceOptions) parse(a *effect.Arguments, tuning func(float64) float64, limited bool) error {
	if err := a.Err(); err != nil {
		return err
	}
	if v.form = parseForm(a.List[0]); v.form < 0 {
		return fmt.Errorf("the type %q does not exist", a.List[0])
	}
	a.List = a.List[1:]
	if len(a.List) == 0 {
		return nil
	}
	if combine := effect.FindName(a.List[0], "create", "mix", "amod", "fmod", "vdelay"); combine >= 0 {
		v.combine, a.List = combine, a.List[1:]
	}
	if v.combine == combineDelay {
		if len(a.List) == 0 {
			return effect.ErrUsage
		}
		if err := v.parseDelay(a.List[0]); err != nil {
			return err
		}
		a.List = a.List[1:]
	}
	if len(a.List) == 0 || strings.HasPrefix(a.List[0], "-") || parseForm(a.List[0]) >= 0 {
		return nil
	}

	text := a.List[0]
	first, rest, err := effect.ParseTunedFrequency(text, tuning)
	if err != nil {
		return err
	}
	if v.form == formPluck && (first < 27.5 || first > 4220) {
		return errors.New("the frequency of the type pluck must be from 27.5 to 4220")
	}
	v.first, v.last = first, first
	if rest != "" {
		v.sweep = strings.IndexByte(sweeps, rest[0])
		if v.sweep < 0 {
			return fmt.Errorf("the frequency %q is not correct", text)
		}
		if v.form > formExponential {
			return errors.New("a noise cannot have two frequencies")
		}
		if v.last, rest, err = effect.ParseTunedFrequency(rest[1:], tuning); err != nil || rest != "" {
			return fmt.Errorf("the second frequency in %q is not correct", text)
		}
		if !limited {
			return errors.New("give the length if there are two frequencies")
		}
		if v.sweep >= sweepExponential && v.first*v.last == 0 {
			return errors.New("the frequencies of an exponential sweep must not be zero")
		}
	}
	a.List = a.List[1:]
	v.parseShape(a)
	return nil
}

// parseDelay reads the lengths for the method "vdelay".
//
// Parameters:
//   - text: the shortest delay in milliseconds, the variable part, and the percentage in the output.
func (v *voiceOptions) parseDelay(text string) error {
	values := [3]float64{2: 50}
	fields := strings.Split(text, ",")
	if len(fields) > len(values) {
		return effect.ErrUsage
	}
	for i, field := range fields {
		var err error
		if values[i], err = effect.ParseNumber("delay", field); err != nil {
			return err
		}
		if values[i] < 0 || values[i] > 1e7 {
			return errors.New("a delay must not be negative or very long")
		}
	}
	if values[2] > 100 {
		return errors.New("the mix must be from 0 to 100")
	}
	v.fixed = float32(float64(float32(values[0])) / 1000)
	v.extra = float32(float64(float32(values[1])) / 1000)
	v.mix = float32(float64(float32(values[2])) / 100)
	return nil
}

// Start implements [effect.Effect].
func (s *synth) Start(c *effect.Context) ([]effect.Processor, error) {
	s.context = c
	if s.length != "" {
		var err error
		if s.total, _, err = effect.ParseSamples(s.length, c.In.Rate); err != nil {
			return nil, err
		}
	} else if c.In.Length != effect.UnknownLength {
		s.total = c.In.Frames()
	}
	for i := range c.In.Channels {
		v := synthVoice{voiceOptions: s.options[i%len(s.options)]}
		var err error
		if v.source, err = v.newSource(c, s.total); err != nil {
			return nil, err
		}
		if v.combine == combineDelay {
			v.delay = make([]float64, int(float64(v.fixed+v.extra)*c.In.Rate)+2)
		}
		s.voices = append(s.voices, v)
	}
	if !s.noHeadroom {
		c.Out.Headroom = &s.gain
	}
	c.Out.Length = effect.UnknownLength
	if s.total > 0 {
		c.Out.Length = s.total * int64(c.In.Channels)
	}
	return effect.Together(s), nil
}

// Flow implements [effect.Processor].
func (s *synth) Flow(in, out []int32) (int, int, error) {
	channels := len(s.voices)
	n := min(len(in), len(out)) / channels * channels
	for start := 0; start < n; start += channels {
		// The channels use the same random numbers, thus the order is important.
		for i := range s.voices {
			v := &s.voices[i]
			sound := v.source.next(s.done)
			sound = float64(sound*(1-math.Abs(v.offset))) + v.offset // The offset does not increase the maximum level.
			sound = v.mixWith(float64(in[start+i]), sound, s.context.In.Rate)
			out[start+i] = effect.Round(sound*s.gain, &s.context.Clips)
		}
		if s.done++; s.done == s.total {
			return start + channels, start + channels, io.EOF
		}
	}
	return n, n, nil
}

// mixWith calculates an output sample.
//
// Parameters:
//   - in: the input sample.
//   - sound: the synthetic sound, from -1 to 1.
//   - rate: the sample rate.
func (v *synthVoice) mixWith(in, sound, rate float64) float64 {
	switch v.combine {
	case combineMix:
		return (float64(sound*effect.MaxSample) + in) * .5
	case combineAmplitude:
		return (sound + 1) * in * .5
	case combineProduct:
		return sound * in
	case combineDelay:
		size := len(v.delay)
		v.delay[v.place] = in
		// The sound selects a position in the delay line, which can be between two samples.
		distance := float64((float64(v.fixed) + float64(float64(v.extra)*((sound+1)/2))) * rate)
		later := math.Trunc(distance)
		early := v.delay[(v.place-int(math.Ceil(distance))+size)%size]
		late := v.delay[(v.place-int(later)+size)%size]
		delayed := early
		if distance != later {
			x := 1 - (distance - later)
			delayed = float64(early*(1-x)) + float64(late*x)
		}
		if v.place++; v.place == size {
			v.place = 0
		}
		return float64(float32(float32(in)*(1-v.mix))) + float64(float64(v.mix)*delayed)
	}
	return sound * effect.MaxSample
}

// newTremolo makes the effect "tremolo", which is a special use of "synth". The sound changes its level all the time.
func newTremolo(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	const missing = -1
	speed := a.Number("speed", missing, 0, math.MaxFloat64)
	depth := a.Number("depth", 40, math.SmallestNonzeroFloat64, 100)
	if err := a.Finish(); err != nil {
		return nil, err
	}
	if speed == missing {
		return nil, effect.ErrUsage
	}
	offset := strconv.FormatFloat(100-float64(depth/2), 'g', 6, 64)
	return newSynth([]string{"sine", "fmod", args[0], offset, "25"})
}
