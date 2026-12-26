// SoX Effects chain
// Copyright (c) 2007 robs@users.sourceforge.net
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

// Ported to Go from src/effects.c and src/sox_ng.h in sox_ng 14.9.0.1.

// Package effect applies audio effects of SoX to samples.
//
// Make a [Chain] with the properties of the input, add effects by their SoX names with [Chain.Add], and call
// [Chain.Run]. The packages below this one contain the effects. Import the package all to get each of them.
package effect

import (
	"errors"
	"fmt"
	"io"
	"iter"

	"github.com/avsuite-go/ffmpeg/internal/registry"
)

// UnknownLength is the length of a signal if the number of samples is not known.
const UnknownLength = -1

// Signal gives the properties of a sound between two effects.
type Signal struct {
	Rate     float64 // The number of samples in each second for one channel.
	Channels int

	// Precision is the number of bits that contain information. The samples always have 32 bits.
	Precision int

	// Length is the number of samples of all channels together, or [UnknownLength].
	Length int64

	// Headroom is not nil if an effect decreased the level to prevent clipping. It is the factor that remains to be
	// corrected. Effects that can increase the level divide it by their gain. Refer to the effect "gain -h".
	Headroom *float64
}

// Frames returns the number of samples for each channel, or [UnknownLength].
func (s *Signal) Frames() int64 {
	if s.Length == UnknownLength {
		return UnknownLength
	}
	return s.Length / int64(s.Channels)
}

// Context connects an effect to its chain. The method Start of an effect changes the output signal in it.
type Context struct {
	// In is the input signal.
	In Signal

	// Out is the output signal. It starts as a copy of In with a precision of 32 bits. If an effect changes the rate
	// or the channels but not the length, the chain calculates the new length.
	Out Signal

	// Wanted is the signal that the user of the chain wants at the end. Its fields are zero if they are not known.
	Wanted Signal

	// Report gets the text that is the result of an effect. It is never nil.
	Report io.Writer

	// Clips is the number of samples that were too large for the output.
	Clips int64

	// Random is the generator for all effects of the chain.
	Random *Random

	name       string
	warn       func(string)
	keepLength bool
}

// KeepLength tells the chain that the effect sets the length of the output, also if it is the same as for the input.
func (c *Context) KeepLength() { c.keepLength = true }

// Warn sends a message about the use of the effect to the user.
//
// Parameters: refer to [fmt.Sprintf].
func (c *Context) Warn(format string, args ...any) {
	if c.warn != nil {
		c.warn(c.name + ": " + fmt.Sprintf(format, args...))
	}
}

// ReduceHeadroom tells the subsequent effects that this effect can increase the level.
//
// Parameters:
//   - gain: the maximum gain of the effect.
func (c *Context) ReduceHeadroom(gain float64) {
	if c.In.Headroom != nil {
		*c.In.Headroom /= gain
	}
}

// Descriptor describes a type of effect.
type Descriptor struct {
	Name  string
	Usage string // The arguments. Empty if there are none.

	// Gain is true if the effect controls the level itself. The reserve for the level then ends at this effect.
	Gain bool

	// New reads the arguments. The error [ErrUsage] shows the usage to the user.
	New func(args []string) (Effect, error)
}

// Effect contains the arguments of an effect. One value can operate only in one chain.
type Effect interface {
	// Start makes the processors when the input signal is known, and sets the output signal in the context.
	//
	// If it returns one processor for each channel, each gets the samples of its channel. If it returns one processor,
	// this gets the samples of all channels, one after the other. If there are none, the effect does not change the
	// sound, and the chain ignores it.
	Start(c *Context) ([]Processor, error)
}

// Processor does the work of an effect on samples.
type Processor interface {
	// Flow reads samples from in and writes samples to out. It returns the number of samples that it read and wrote.
	// The error [io.EOF] shows that the effect needs no more input. All processors of an effect must return the same
	// numbers. The slices do not overlap.
	Flow(in, out []int32) (read, written int, err error)
}

// Drainer is a processor that has output after the end of its input.
type Drainer interface {
	// Drain writes the remaining samples. The error [io.EOF] shows that there are no more. The chain also stops if the
	// number of samples is zero.
	Drain(out []int32) (written int, err error)
}

// Stopper is a processor with work at the end, such as a warning to the user.
type Stopper interface {
	Stop() error
}

// ErrUsage shows that the number or the type of the arguments is not correct.
var ErrUsage = errors.New("incorrect arguments")

var effects registry.Registry[Descriptor]

// Register makes an effect available. Call it only from init functions.
//
// Parameters:
//   - descriptors: the effects.
func Register(descriptors ...*Descriptor) {
	for _, d := range descriptors {
		effects.Add(d.Name, d)
	}
}

// Find returns the effect with a name, or nil.
//
// Parameters:
//   - name: the name in SoX.
func Find(name string) *Descriptor { return effects.Get(name) }

// All returns all effects in the order of their names.
func All() iter.Seq[*Descriptor] { return effects.All() }

// NoArguments makes the function New for an effect that has no arguments.
//
// Parameters:
//   - create: makes the effect.
func NoArguments(create func() Effect) func([]string) (Effect, error) {
	return func(args []string) (Effect, error) {
		if len(args) > 0 {
			return nil, ErrUsage
		}
		return create(), nil
	}
}

// Together returns the list for one processor that gets the samples of all channels.
//
// Parameters:
//   - p: the processor.
func Together(p Processor) []Processor { return []Processor{p} }

// PerChannel returns a list with one processor for each input channel.
//
// Parameters:
//   - c: the context.
//   - create: makes the processor for a channel.
func PerChannel(c *Context, create func(channel int) Processor) []Processor {
	list := make([]Processor, c.In.Channels)
	for i := range list {
		list[i] = create(i)
	}
	return list
}

// Map is a processor that makes one output sample from each input sample. The function writes the samples in out, which
// has the same length as in.
type Map func(in, out []int32)

// Flow implements [Processor].
func (m Map) Flow(in, out []int32) (int, int, error) {
	n := min(len(in), len(out))
	m(in[:n], out[:n])
	return n, n, nil
}
