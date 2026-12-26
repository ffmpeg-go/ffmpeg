// This file is part of ffmpeg-go.
//
// June 1, 1992
// Copyright 1992 Guido van Rossum And Sundry Contributors
//
// This source code is freely redistributable and may be used for
// any purpose.  This copyright notice must be maintained.
// Guido van Rossum And Sundry Contributors are not responsible for
// the consequences of using this software.

// Ported to Go from src/reverse.c in sox_ng 14.9.0.1.

package edit

import (
	"io"
	"slices"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/spool"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "reverse", New: effect.NoArguments(func() effect.Effect { return reverse{} })})
}

// reverse is the effect "reverse". It writes the last sample first.
type reverse struct{}

// Start implements [effect.Effect].
func (reverse) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Precision = c.In.Precision
	return effect.PerChannel(c, func(int) effect.Processor { return &reverser{} }), nil
}

// reverser keeps the samples of one channel.
type reverser struct {
	spool.Spool
	written int64
}

// Flow implements [effect.Processor].
func (r *reverser) Flow(in, _ []int32) (int, int, error) { return len(in), 0, r.Append(in) }

// Drain implements [effect.Drainer].
func (r *reverser) Drain(out []int32) (int, error) {
	remaining := r.Len() - r.written
	if remaining == 0 {
		return 0, io.EOF
	}
	out = out[:min(int64(len(out)), remaining)]
	if _, err := r.Read(out, remaining-int64(len(out))); err != nil {
		return 0, err
	}
	slices.Reverse(out)
	r.written += int64(len(out))
	return len(out), nil
}

// Stop implements [effect.Stopper].
func (r *reverser) Stop() error { return r.Close() }
