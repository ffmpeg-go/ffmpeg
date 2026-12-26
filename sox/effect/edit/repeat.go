// libSoX repeat effect
// Copyright (c) 2004 Jan Paul Schmidt <jps@fundament.org>
// Re-write (c) 2008 robs@users.sourceforge.net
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

// Ported to Go from src/repeat.c in sox_ng 14.9.0.1.

package edit

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/spool"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "repeat", Usage: "[count(1)|-]", New: newRepeat})
}

// endlessRepeats is the number of times for the argument "-".
const endlessRepeats = math.MaxUint32

// repeat is the effect "repeat". It keeps the sound, and then writes it again.
type repeat struct {
	spool.Spool
	count    int64 // The number of times that remain.
	position int64
}

// newRepeat makes the effect "repeat".
func newRepeat(args []string) (effect.Effect, error) {
	if len(args) == 1 && args[0] == "-" {
		return &repeat{count: endlessRepeats}, nil
	}
	a := effect.Arguments{List: args}
	return &repeat{count: int64(a.Number("count", 1, 0, endlessRepeats-1))}, a.Finish()
}

// Start implements [effect.Effect].
func (r *repeat) Start(c *effect.Context) ([]effect.Processor, error) {
	if r.count == 0 {
		return nil, nil
	}
	c.Out.Precision = c.In.Precision
	if c.In.Length != effect.UnknownLength && r.count != endlessRepeats && c.In.Length < math.MaxInt64/(r.count+1) {
		c.Out.Length = c.In.Length * (r.count + 1)
	} else {
		c.Out.Length = effect.UnknownLength
	}
	return effect.Together(r), nil
}

// Flow implements [effect.Processor].
func (r *repeat) Flow(in, out []int32) (int, int, error) {
	n := copy(out, in)
	return n, n, r.Append(in[:n])
}

// Drain implements [effect.Drainer].
func (r *repeat) Drain(out []int32) (written int, err error) {
	for written < len(out) && r.count > 0 && r.Len() > 0 {
		n, err := r.Read(out[written:], r.position)
		if err != nil {
			return written, err
		}
		written += n
		if r.position += int64(n); r.position == r.Len() {
			r.position = 0
			if r.count != endlessRepeats {
				r.count--
			}
		}
	}
	if written == 0 {
		return 0, io.EOF
	}
	return written, nil
}

// Stop implements [effect.Stopper].
func (r *repeat) Stop() error { return r.Close() }
