// This file is part of ffmpeg-go.
//
// Ari Moisio <armoi@sci.fi> Aug 29 2000, based on skeleton effect
// Written by Chris Bagwell (cbagwell@sprynet.com) - March 16, 1999
//
// Copyright 1999 Chris Bagwell And Sundry Contributors
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Chris Bagwell And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/fade.c in sox_ng 14.9.0.1.

package edit

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "fade", Usage: "[type] fade-in-length [stop-position [fade-out-length]]", New: newFade})
}

// fadeCurves has the gain for each part of a fade, from 0 to 1. The key is the type in the arguments.
var fadeCurves = map[byte]func(x float64) float64{
	'q': func(x float64) float64 { return math.Sin(x * math.Pi / 2) },
	'h': func(x float64) float64 { return (1 - math.Cos(x*math.Pi)) / 2 },
	'l': func(x float64) float64 { return math.Pow(0.1, (1-x)*5) },
	't': func(x float64) float64 { return x },
	'p': func(x float64) float64 { return 1 - float64((1-x)*(1-x)) },
	's': func(x float64) float64 { return x * x },
}

// fade is the effect "fade". It increases the level at the start and decreases it at the end.
type fade struct {
	context  *effect.Context
	texts    []string
	stop     effect.Position
	curve    func(float64) float64
	position int64
	inEnd    int64 // The end of the first part, in frames.
	outStart int64 // The start of the last part.
	outEnd   int64 // The end of the output. It is endless if there is no last part.
}

// newFade makes the effect "fade".
func newFade(args []string) (effect.Effect, error) {
	f := &fade{curve: fadeCurves['l']}
	if len(args) > 0 && args[0] != "" {
		if curve := fadeCurves[args[0][0]]; curve != nil {
			f.curve, args = curve, args[1:]
		}
	}
	if len(args) < 1 || len(args) > 3 {
		return nil, effect.ErrUsage
	}
	f.texts = args
	if len(args) > 1 {
		stop, err := effect.ParsePositions(args[1:2], '=')
		if err != nil {
			return nil, err
		}
		f.stop = stop[0]
	}
	for i := 0; i < len(args); i += 2 {
		if _, err := parseLength(args[i], 1); err != nil {
			return nil, err
		}
	}
	return f, nil
}

// parseLength reads a text that contains only a length.
//
// Parameters:
//   - text: the text.
//   - rate: the sample rate.
func parseLength(text string, rate float64) (int64, error) {
	length, rest, err := effect.ParseSamples(text, rate)
	if err == nil && rest != "" {
		err = fmt.Errorf("the length %q is not correct", text)
	}
	return length, err
}

// Start implements [effect.Effect].
func (f *fade) Start(c *effect.Context) ([]effect.Processor, error) {
	f.context = c
	var err error
	if f.inEnd, err = parseLength(f.texts[0], c.In.Rate); err != nil {
		return nil, err
	}
	f.outStart, f.outEnd = endless, endless
	truncate := false
	if len(f.texts) > 1 {
		if f.outEnd, err = f.stop.Resolve(&c.In, 0); err != nil {
			return nil, err
		}
		if truncate = f.outEnd != 0; !truncate {
			f.outEnd = c.In.Frames()
		}
		if f.outEnd <= 0 {
			return nil, errors.New("the length of the sound is not known")
		}
		length := f.inEnd
		if len(f.texts) > 2 {
			if length, err = parseLength(f.texts[2], c.In.Rate); err != nil {
				return nil, err
			}
		}
		if f.outStart = f.outEnd - length; f.outStart < 0 {
			return nil, errors.New("the fade at the end is longer than the sound")
		}
		if f.outStart > 0 {
			if f.inEnd == f.outStart+1 {
				f.inEnd-- // This permits a rounding error.
			}
			if f.inEnd > f.outStart {
				return nil, errors.New("the fades overlap")
			}
		}
	}
	if f.inEnd == 0 && !truncate && f.outStart == f.outEnd {
		return nil, nil
	}
	if truncate {
		c.Out.Length = f.outEnd * int64(c.In.Channels)
	}
	return effect.Together(f), nil
}

// Flow implements [effect.Processor].
func (f *fade) Flow(in, out []int32) (int, int, error) {
	channels := f.context.In.Channels
	n := int(min(int64(min(len(in), len(out))/channels), f.outEnd-f.position)) * channels
	for i := 0; i < n; {
		part, gain := channels, 1.
		switch {
		case f.position < f.inEnd:
			gain = f.curve(float64(f.position) / float64(f.inEnd))
		case f.position < f.outStart:
			part = int(min(int64((n-i)/channels), f.outStart-f.position)) * channels
		default:
			gain = f.curve(float64(f.outEnd-f.position) / float64(f.outEnd-f.outStart))
		}
		if gain == 1 {
			copy(out[i:], in[i:][:part])
		} else {
			for j, v := range in[i:][:part] {
				out[i+j] = int32(float64(v) * gain)
			}
		}
		f.position += int64(part / channels)
		i += part
	}
	if f.position == f.outEnd {
		return n, n, io.EOF
	}
	return n, n, nil
}

// Drain implements [effect.Drainer]. If the sound is too short, silence follows it.
func (f *fade) Drain(out []int32) (int, error) {
	if f.outEnd == endless || f.position == f.outEnd {
		return 0, io.EOF
	}
	channels := f.context.In.Channels
	n := int(min(int64(len(out)/channels), f.outEnd-f.position))
	clear(out[:n*channels])
	f.position += int64(n)
	return n * channels, nil
}
