// This file is part of ffmpeg-go.
//
// libSoX Basic time stretcher.
// Copyright (c) 2000 Fabien COELHO <fabien@coelho.net>
// This source code is freely redistributable and may be used for any purpose.

// Ported to Go from src/stretch.c in sox_ng 14.9.0.1.

package tempo

import (
	"errors"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "stretch", Usage: "factor [window fade shift fading]", New: newStretch})
}

// stretch is the effect "stretch". It divides the sound into parts, moves them, and fades from one part to the next.
type stretch struct {
	factor float64 // The output is longer if it is more than 1.
	window float64 // The length of a part in milliseconds.
	shift  float64 // The larger one of the two steps, as a ratio of the window.
	fading float64 // The length of a fade, as a ratio of the window.
	curve  int     // The number of a function in stretchCurves.
}

// stretchCurves has the level in a fade. x goes from 0 at the start to 1 at the end, where the sound is silent.
var stretchCurves = [...]func(x float64) float64{
	nil, // The linear curve and the next one do not use x, because the last bit is important.
	nil,
	func(x float64) float64 { return .5 + float64(libm.Cos(x*math.Pi)/2) },
	func(x float64) float64 { return libm.Cos(x * math.Pi / 2) },
}

// newStretch makes the effect "stretch".
func newStretch(args []string) (effect.Effect, error) {
	e := &stretch{factor: 1, window: 20}
	if len(args) > 5 {
		return nil, effect.ErrUsage
	}
	var err error
	number := func(i int, what string, value *float64) {
		if err == nil && i < len(args) {
			*value, err = effect.ParseNumber(what, args[i])
		}
	}
	number(0, "factor", &e.factor)
	number(1, "window", &e.window)
	if len(args) > 2 {
		if args[2] == "" {
			return nil, effect.ErrUsage
		}
		if e.curve = effect.FindName(args[2][:1], "linear", "sqrt", "half", "quarter"); e.curve < 0 {
			return nil, errors.New("the fade must be linear, sqrt, half or quarter")
		}
	}
	if e.shift = 1; e.factor > 1 {
		e.shift = .8
	}
	number(3, "shift", &e.shift)
	e.fading = min(1-float64(min(e.factor, 1)*e.shift), .5)
	number(4, "fading", &e.fading)
	switch {
	case err != nil:
		return nil, err
	case e.factor <= 0:
		return nil, errors.New("the factor must be more than zero")
	case e.window < 1:
		return nil, errors.New("the window must not be less than one millisecond")
	case e.shift <= 0 || e.shift > 1:
		return nil, errors.New("the shift must be more than 0 and not more than 1")
	case e.fading < 0 || e.fading > .5:
		return nil, errors.New("the fading must be from 0 to 0.5")
	}
	return e, nil
}

// Start implements [effect.Effect].
func (e *stretch) Start(c *effect.Context) ([]effect.Processor, error) {
	if e.factor == 1 {
		return nil, nil
	}
	size := int(min(c.In.Rate*.001*e.window, math.MaxInt32))
	var stepIn, stepOut int
	if e.factor < 1 {
		stepIn = int(e.shift * float64(size))
		stepOut = int(e.factor * float64(stepIn))
	} else {
		stepOut = int(e.shift * float64(size))
		stepIn = int(float64(stepOut) / e.factor)
	}
	if stepIn == 0 || stepOut == 0 {
		return nil, errors.New("the window is too short for this factor")
	}

	levels := make([]float64, int(e.fading*float64(size)))
	last := len(levels) - 1
	for i := range levels {
		switch linear := 1 / float64(last) * float64(last-i); {
		case i == 0:
			levels[i] = 1
		case i == last:
			levels[i] = 0
		case e.curve == 0:
			levels[i] = linear
		case e.curve == 1:
			levels[i] = math.Sqrt(linear)
		default:
			levels[i] = stretchCurves[e.curve](float64(i) / float64(last))
		}
	}
	c.Out.Length = effect.UnknownLength
	return effect.PerChannel(c, func(int) effect.Processor {
		return &stretcher{
			context: c, levels: levels, stepIn: stepIn, stepOut: stepOut,
			in: make([]int32, size), out: make([]float64, size),
			// The first part starts in its center, so that the sound does not start with a fade.
			stored: size / 2, written: size / 2,
		}
	}), nil
}

// stretcher does the work for one channel.
type stretcher struct {
	context         *effect.Context
	levels          []float64 // The levels of a fade at the end of a part.
	stepIn, stepOut int       // The distances between two parts.
	in              []int32   // The input of the current part.
	stored          int       // The number of samples in the field in.
	out             []float64 // The sum of the parts.
	written         int       // The number of samples from the field out that are complete.
	writing         bool      // True if the effect writes output before it reads more input.
}

// add adds the current part to the output.
func (s *stretcher) add() {
	size, fade := len(s.in), len(s.levels)
	for i, level := range s.levels {
		s.out[fade-1-i] += float64(level * float64(s.in[fade-1-i]))
	}
	for i := fade; i < size-fade; i++ {
		s.out[i] += float64(s.in[i])
	}
	for i, level := range s.levels {
		s.out[size-fade+i] += float64(level * float64(s.in[size-fade+i]))
	}
}

// write writes complete samples.
//
// Parameters:
//   - out: the destination.
//   - limit: the number of samples in the field out that are ready.
func (s *stretcher) write(out []int32, limit int) int {
	n := min(len(out), max(0, limit-s.written))
	for i, v := range s.out[s.written:][:n] {
		out[i] = effect.Truncate(v, &s.context.Clips)
	}
	s.written += n
	return n
}

// Flow implements [effect.Processor].
func (s *stretcher) Flow(in, out []int32) (read, written int, err error) {
	for read < len(in) && written < len(out) {
		if !s.writing {
			n := copy(s.in[s.stored:], in[read:])
			read += n
			if s.stored += n; s.stored == len(s.in) {
				s.add()
				s.stored = copy(s.in, s.in[s.stepIn:])
				s.writing = true
			}
		}
		if s.writing {
			written += s.write(out[written:], s.stepOut)
			if s.written >= s.stepOut && written < len(out) {
				s.written -= s.stepOut
				clear(s.out[copy(s.out, s.out[s.stepOut:]):])
				s.writing = false
			}
		}
	}
	return read, written, nil
}

// Drain implements [effect.Drainer].
func (s *stretcher) Drain(out []int32) (int, error) {
	if !s.writing {
		clear(s.in[s.stored:])
		s.add()
		s.writing = true
	}
	n := s.write(out, s.stored)
	if s.written >= s.stored {
		return n, io.EOF
	}
	return n, nil
}
