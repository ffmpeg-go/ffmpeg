// libSoX effect: trim - cut portions out of the audio
// First version written 01/2012 by Ulrich Klauer.
// Replaces an older trim effect originally written by Curt Zirzow in 2000.
// Copyright 2012 Chris Bagwell and SoX Contributors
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

// Ported to Go from src/trim.c in sox_ng 14.9.0.1.

// Package edit has the effects that remove, add, repeat or move samples.
package edit

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "trim", Usage: "{position(+)}", New: newTrim})
}

// endless is a position that a sound does not get to. It replaces [effect.UnknownLength] in comparisons.
const endless = math.MaxInt64

// known returns a position, or endless if it is not known.
//
// Parameters:
//   - position: the position.
func known(position int64) int64 {
	if position == effect.UnknownLength {
		return endless
	}
	return position
}

// trim is the effect "trim". The first position starts the output, the second stops it, the third starts it again.
type trim struct {
	context  *effect.Context
	texts    []effect.Position
	switches []int64 // The positions in frames that start or stop the output. The first ones go away during the work.
	position int64
	copying  bool
}

// newTrim makes the effect "trim".
func newTrim(args []string) (effect.Effect, error) {
	positions, err := effect.ParsePositions(args, '+')
	return &trim{texts: positions}, err
}

// Start implements [effect.Effect].
func (t *trim) Start(c *effect.Context) ([]effect.Processor, error) {
	t.context = c
	c.Out.Precision = c.In.Precision
	length := known(c.In.Frames())
	var latest int64
	for i, text := range t.texts {
		position, err := text.Resolve(&c.In, latest)
		if err != nil {
			return nil, err
		}
		if position = known(position); position < latest {
			return nil, fmt.Errorf("position %d is before the position that precedes it", i+1)
		}
		t.switches, latest = append(t.switches, position), position
	}
	if latest > length {
		c.Warn("a position is after the end of the sound")
	}
	for n := len(t.switches); n > 0 && t.switches[n-1] == endless; n-- {
		t.switches = t.switches[:n-1]
	}
	if len(t.switches) == 1 && t.switches[0] == 0 {
		return nil, nil
	}

	c.Out.Length = 0
	for i, position := range t.switches {
		if i%2 == 0 {
			c.Out.Length -= min(position, length)
		} else {
			c.Out.Length += min(position, length)
		}
	}
	if len(t.switches)%2 == 1 {
		c.Out.Length += length
	}
	if len(t.switches)%2 == 1 && length == endless {
		c.Out.Length = effect.UnknownLength
	} else {
		c.Out.Length *= int64(c.In.Channels)
	}
	return effect.Together(t), nil
}

// Flow implements [effect.Processor].
func (t *trim) Flow(in, out []int32) (read, written int, err error) {
	channels := t.context.In.Channels
	for frames := min(len(in), len(out)) / channels; frames > 0; {
		if len(t.switches) > 0 && t.position == t.switches[0] {
			t.copying = !t.copying
			t.switches = t.switches[1:]
		}
		if len(t.switches) == 0 && !t.copying {
			return read, written, io.EOF
		}
		part := frames
		if len(t.switches) > 0 {
			part = int(min(int64(frames), t.switches[0]-t.position))
		}
		if t.copying {
			written += copy(out[written:], in[read:][:part*channels])
		}
		read += part * channels
		t.position += int64(part)
		frames -= part
	}
	return read, written, nil
}

// Stop implements [effect.Stopper].
func (t *trim) Stop() error {
	remaining := len(t.switches)
	if remaining == 1 && t.copying && t.switches[0] == t.position {
		remaining = 0 // The sound stops here without this position.
	}
	if remaining > 0 {
		t.context.Warn("the sound is too short for %d positions", remaining)
	}
	return nil
}
