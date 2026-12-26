// libSoX effect: Pad With Silence
// Copyright (c) 2006 robs@users.sourceforge.net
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

// Ported to Go from src/pad.c in sox_ng 14.9.0.1.

package edit

import (
	"errors"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "pad", Usage: "{[%]length[@position]}", New: newPad})
}

// pad is the effect "pad". It adds silence at some positions.
type pad struct {
	context  *effect.Context
	texts    []string
	gaps     []gap // The silences that are not complete.
	missing  int   // The number of silences that the sound did not get to.
	position int64 // The number of input frames.
	written  int64 // The number of output frames.
}

// gap is one silence, in frames. If align is not zero, the length depends on the end of the sound.
type gap struct{ start, length, align int64 }

// newPad makes the effect "pad".
func newPad(args []string) (effect.Effect, error) {
	p := &pad{texts: args}
	_, err := p.parse(&effect.Signal{Rate: 1e5, Channels: 1})
	return p, err
}

// parse reads the arguments.
//
// Parameters:
//   - signal: the input.
func (p *pad) parse(signal *effect.Signal) ([]gap, error) {
	gaps := make([]gap, len(p.texts))
	var latest int64
	for i, text := range p.texts {
		g := &gaps[i]
		text, align := strings.CutPrefix(text, "%")
		length, rest, err := effect.ParseSamples(text, signal.Rate)
		if err != nil {
			return nil, err
		}
		if align {
			g.align = length
		} else {
			g.length = length
		}
		if rest == "" {
			if i > 0 {
				g.start = signal.Frames()
			}
		} else {
			if rest[0] != '@' {
				return nil, fmt.Errorf("the length %q is not correct", text)
			}
			position, rest, err := effect.ParsePosition(rest[1:], '=')
			if err != nil || rest != "" {
				return nil, fmt.Errorf("the position in %q is not correct", text)
			}
			if g.start, err = position.Resolve(signal, latest); err != nil {
				return nil, err
			}
			latest = g.start
		}
		g.start = known(g.start)
	}
	return gaps, nil
}

// Start implements [effect.Effect].
func (p *pad) Start(c *effect.Context) ([]effect.Processor, error) {
	p.context = c
	c.Out.Precision = c.In.Precision
	var err error
	if p.gaps, err = p.parse(&c.In); err != nil {
		return nil, err
	}
	var added int64
	active := false
	for i := range p.gaps {
		g := &p.gaps[i]
		if i > 0 && g.start <= p.gaps[i-1].start {
			return nil, errors.New("each position must be after the one before it")
		}
		if g.align != 0 && g.start != endless {
			g.length, g.align = missingTo(g.start+added, g.align), 0
		}
		if c.In.Length != effect.UnknownLength && g.start > c.In.Frames() {
			return nil, errors.New("a position is after the end of the sound")
		}
		added += g.length
		active = active || g.length != 0 || g.align != 0
	}
	if !active {
		return nil, nil
	}
	if c.In.Length != effect.UnknownLength {
		c.Out.Length += added * int64(c.In.Channels)
	}
	return effect.Together(p), nil
}

// missingTo returns the number of samples from a position to the next multiple of a number.
//
// Parameters:
//   - position: the position.
//   - multiple: the number, which is not zero.
func missingTo(position, multiple int64) int64 { return (multiple - position%multiple) % multiple }

// Flow implements [effect.Processor].
func (p *pad) Flow(in, out []int32) (read, written int, err error) {
	channels := p.context.In.Channels
	for {
		until := int64(endless)
		if len(p.gaps) > 0 {
			until = p.gaps[0].start
		}
		n := min(int64(len(in)-read)/int64(channels), int64(len(out)-written)/int64(channels), until-p.position)
		copy(out[written:], in[read:][:int(n)*channels])
		read, written = read+int(n)*channels, written+int(n)*channels
		p.position += n

		if len(p.gaps) > 0 && p.position == p.gaps[0].start {
			g := &p.gaps[0]
			silence := int(min(int64(len(out)-written)/int64(channels), g.length))
			clear(out[written:][:silence*channels])
			written += silence * channels
			if g.length -= int64(silence); g.length == 0 {
				p.gaps = p.gaps[1:]
			}
		}
		if read == len(in) || written == len(out) {
			p.written += int64(written / channels)
			return read, written, nil
		}
	}
}

// Drain implements [effect.Drainer].
func (p *pad) Drain(out []int32) (int, error) {
	if len(p.gaps) > 0 && p.position != p.gaps[0].start {
		g := &p.gaps[0]
		if g.start != endless {
			p.missing, p.gaps = len(p.gaps), nil
			return 0, nil
		}
		// This silence is at the end of a sound with an unknown length.
		if p.position = endless; g.align != 0 {
			g.length = missingTo(p.written, g.align)
		}
	}
	_, written, err := p.Flow(nil, out)
	return written, err
}

// Stop implements [effect.Stopper].
func (p *pad) Stop() error {
	if missing := p.missing + len(p.gaps); missing > 0 {
		p.context.Warn("the sound is too short for %d silences", missing)
	}
	return nil
}
