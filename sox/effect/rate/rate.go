// Effect: change sample rate  Copyright (c) 2008,12 robs@users.sourceforge.net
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

// Ported to Go from src/rate.c in sox_ng 14.9.0.1.

// Package rate contains the effect of SoX that changes the sample rate.
package rate

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "rate", Usage: "[-q|-l|-m|-g|-h|-e|-v|-u] [-Q quality] [-i interpolator] [-c kbytes] " +
		"[-B bandwidth] [-A bandwidth] [-f] [-n] [-t] [-M|-I|-L|-p phase] [-s|-b bandwidth] [-a] [-d bits] [-R dB] [frequency]", New: newRate})
}

// rate is the effect "rate".
type rate struct {
	settings
	wanted float64 // The output rate, or 0 for the rate at the end of the chain.
}

// qualities has the option for each quality.
const qualities = "qlmghevu"

// newRate makes the effect "rate".
func newRate(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	r := &rate{settings: settings{rolloff: rolloffSmall, phase: 50, interpolator: -1, maxSize: 400}}
	quality := -1
	var rejection, narrow float64 // The bandwidth narrow has a level of -3 dB at its end.
	aliasing := false
	for {
		option, value := a.Option("i:c:b:B:A:p:Q:R:d:MILafnst" + qualities)
		if option == 0 {
			break
		}
		switch option {
		case 'i':
			r.interpolator = int(a.Limited("interpolator", value, -1, 2))
		case 'c':
			r.maxSize = int(a.Limited("size of the coefficients", value, 100, math.MaxInt32))
		case 'p':
			r.phase = a.Limited("phase", value, 0, 100)
		case 'B':
			r.bandwidth = a.Limited("bandwidth", value, 53, 99.5)
		case 'A':
			r.antiAliasing = a.Limited("bandwidth without aliasing", value, 85, 100)
		case 'd':
			r.bits = a.Limited("number of bits", value, 15, 33)
		case 'b':
			narrow = a.Limited("bandwidth", value, 74, 99.7)
		case 'R':
			rejection = a.Limited("rejection", value, 90, 200)
		case 'Q':
			quality = int(a.Limited("quality", value, 0, 7))
		case 'M':
			r.phase = 0
		case 'I':
			r.phase = 25
		case 'L':
			r.phase = 50
		case 'a':
			aliasing = true
		case 'f':
			r.rolloff = rolloffNone
		case 'n':
			r.noSpecial = true
		case 's':
			narrow = 99
		case 't':
			r.precise = true
		default:
			quality = strings.IndexByte(qualities, option)
		}
	}
	if err := a.Err(); err != nil {
		return nil, err
	}
	if len(a.List) > 0 {
		frequency, rest, err := effect.ParseFrequency(a.List[0])
		if err != nil || rest != "" || frequency == 0 {
			return nil, fmt.Errorf("the rate %q is not correct", a.List[0])
		}
		r.wanted, a.List = frequency, a.List[1:]
	}
	if err := a.Finish(); err != nil {
		return nil, err
	}
	return r, r.complete(quality, rejection, narrow, aliasing)
}

// complete calculates the properties that depend on more than one option.
//
// Parameters:
//   - quality: the number of the quality, or -1.
//   - rejection: the attenuation of the filters in dB, or 0.
//   - narrow: the bandwidth at a level of -3 dB as a percentage, or 0.
//   - aliasing: true if some aliasing is permitted.
func (r *rate) complete(quality int, rejection, narrow float64, aliasing bool) error {
	if (quality == 0 || quality == 1) && (r.bandwidth != 0 || narrow != 0 || r.phase != 50 || aliasing || rejection != 0 ||
		r.bits != 0 || r.antiAliasing != 0) {
		return errors.New("the options for the filter are possible only with a higher quality")
	}
	if quality < 0 && rejection == 0 && r.bits == 0 {
		quality = 4
	}
	if rejection != 0 {
		r.bits = rejection / decibels(2)
	} else {
		if quality >= 0 {
			r.bits = 0
			if quality > 0 {
				r.bits = float64(16 + 4*max(quality-3, 0))
			}
			if quality <= 2 {
				r.rolloff = rolloffMedium
			}
		}
		rejection = r.bits * decibels(2)
	}
	if narrow != 0 && r.bandwidth != 0 {
		return errors.New("use only one option for the bandwidth")
	}
	aliasing = aliasing || r.antiAliasing != 0
	if narrow == 0 && r.bandwidth == 0 {
		r.bandwidth = 100 - 5/passEnd(rejection)
		if quality == 1 {
			r.bandwidth = lowBandwidth
		}
	} else if aliasing && (narrow != 0 && narrow < 85 || r.bandwidth != 0 && r.bandwidth < 74) {
		return errors.New("the bandwidth is too small for aliasing. The minimum is 85 for the option -b and 74 for the option -B")
	}
	if narrow != 0 {
		r.bandwidth = 100 - (100-narrow)/passEnd(rejection)
		r.keepWidth = true
	} else {
		narrow = 100 - float64((100-r.bandwidth)*passEnd(rejection))
	}
	if r.antiAliasing == 0 {
		r.antiAliasing = 100
		if aliasing {
			r.antiAliasing = narrow
		}
	}
	return nil
}

// Start implements [effect.Effect].
func (r *rate) Start(c *effect.Context) ([]effect.Processor, error) {
	out := r.wanted
	if out == 0 {
		out = c.Wanted.Rate
	}
	if out == 0 {
		return nil, errors.New("give the output rate")
	}
	if out == c.In.Rate {
		return nil, nil
	}
	if out < 1 || c.In.Rate < 1 {
		return nil, errors.New("a rate below 1 Hz is not possible")
	}
	if c.In.Headroom != nil {
		*c.In.Headroom *= .705 // A filter can increase the peaks by the inverse of this factor.
	}
	stages, err := newStages(c.In.Rate, out, r.settings)
	if err != nil {
		return nil, err
	}
	if len(stages) == 0 {
		c.Warn("the input rate and the output rate are almost equal. The effect does nothing")
		return nil, nil
	}
	c.Out.Rate = out
	if c.In.Length != effect.UnknownLength {
		c.KeepLength()
		c.Out.Length = scaleLength(c.In.Frames(), c.In.Rate/out) * int64(c.In.Channels)
	}
	return effect.PerChannel(c, func(int) effect.Processor {
		s := &resampler{context: c, factor: c.In.Rate / out}
		for _, create := range stages {
			s.stages = append(s.stages, create())
		}
		s.extension = newExtension(int(c.In.Rate), int(out))
		return s
	}), nil
}

// scaleLength returns the number of output samples.
//
// Parameters:
//   - samples: the number of input samples.
//   - factor: the input rate divided by the output rate.
func scaleLength(samples int64, factor float64) int64 { return int64(float64(samples)/factor + .5) }

// resampler changes the rate of one channel.
type resampler struct {
	context *effect.Context
	factor  float64 // The input rate divided by the output rate.
	stages  []stage
	out     queue

	extension
	started bool    // The input before the first sample is in the stages.
	drained bool    // The input after the last sample is in the stages.
	recent  []int32 // The last input samples, but not more than the length of the extension.
	skip    int     // The number of output samples that come before the first input sample.
	read    int64
	written int64
}

// process sends input samples through all stages.
//
// Parameters:
//   - in: the samples.
func (r *resampler) process(in []int32) {
	effect.Load(r.stages[0].Queue().Extend(len(in)), in)
	r.run()
}

// run calls the stages.
func (r *resampler) run() {
	for i, s := range r.stages {
		if i+1 == len(r.stages) {
			s.Process(&r.out)
		} else {
			s.Process(r.stages[i+1].Queue())
		}
	}
}

// start calculates the sound before the first sample, and sends it and the first samples through the stages.
//
// Parameters:
//   - n: the number of samples to calculate.
//   - skip: the number of output samples for them.
func (r *resampler) start(n, skip int) {
	r.started = true
	r.skip = skip
	reversed := slices.Clone(r.recent[:n])
	slices.Reverse(reversed)
	before := extrapolate(reversed)
	slices.Reverse(before)
	r.process(before)
	r.process(r.recent)
}

// store writes the samples that are complete and returns their number.
//
// Parameters:
//   - out: the destination.
func (r *resampler) store(out []int32) int {
	n := min(r.skip, r.out.Len())
	r.out.Next(n)
	r.skip -= n
	n = min(len(out), r.out.Len())
	effect.Store(out[:n], r.out.Next(n), &r.context.Clips)
	r.written += int64(n)
	return n
}

// Flow implements [effect.Processor].
func (r *resampler) Flow(in, out []int32) (int, int, error) {
	n := r.store(out)
	if n == len(out) {
		return 0, n, nil
	}
	r.read += int64(len(in))
	if !r.started {
		first := min(len(in), r.length-len(r.recent))
		r.recent = append(r.recent, in[:first]...)
		if len(r.recent) < r.length {
			return len(in), n, nil
		}
		r.start(r.length, r.skipLength)
		r.remember(in[first:])
		r.process(in[first:])
		return len(in), n, nil
	}
	r.remember(in)
	r.process(in)
	return len(in), n, nil
}

// remember keeps the last input samples.
//
// Parameters:
//   - in: the new samples.
func (r *resampler) remember(in []int32) {
	if len(in) >= r.length {
		copy(r.recent, in[len(in)-r.length:])
		return
	}
	copy(r.recent, r.recent[len(in):])
	copy(r.recent[len(r.recent)-len(in):], in)
}

// Drain implements [effect.Drainer].
func (r *resampler) Drain(out []int32) (int, error) {
	if !r.drained && r.read > 0 {
		r.drained = true
		n := r.limit(len(r.recent))
		if !r.started {
			r.start(n, int(float64(n)/r.factor+.5))
		}
		r.process(extrapolate(r.recent[len(r.recent)-n:]))
		missing := int(scaleLength(r.read, r.factor)-r.written) + r.skip
		for r.out.Len() < missing {
			r.stages[0].Queue().Zeros(1024)
			r.run()
		}
		r.out.Trim(r.out.Len() - missing)
	}
	return r.store(out), nil
}
