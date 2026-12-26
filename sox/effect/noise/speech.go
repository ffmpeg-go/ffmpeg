// libSoX effect: use the Speex DSP library to improve perceived sound quality
//
// Copyright 1999-2009 Chris Bagwell And SoX Contributors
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

// Ported to Go from src/speexdsp.c in sox_ng 14.9.0.1.

package noise

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/speex"
)

func init() {
	effect.Register(&effect.Descriptor{
		Name: "speexdsp", Usage: "[-agc [target]] [-denoise [max]] [-dereverb] [-fps number|-spf number]", Gain: true, New: newSpeech,
	})
}

// speech is the effect "speexdsp".
type speech struct {
	level       float32
	attenuation int
	perSecond   int // The number of frames in a second.
	size        int // The number of samples in a frame, or 0 if it comes from the sample rate.
}

// newSpeech makes the effect "speexdsp".
func newSpeech(args []string) (effect.Effect, error) {
	// The library uses its usual level (8000) and attenuation (15 dB) if a function is not selected. It does not switch
	// a function off.
	const unit = float32(327.68)
	e := &speech{level: 8000, attenuation: 15, perSecond: 50}
	selected := false
	for len(args) > 0 {
		name := strings.ToLower(args[0])
		args = args[1:]
		var err error
		selected = selected || name != "-spf" && name != "-fps"
		switch name {
		case "-agc":
			level := 100
			args, err = optionalCount(name, args, &level, 100)
			e.level = float32(level) * unit
		case "-denoise":
			e.attenuation = 15
			args, err = optionalCount(name, args, &e.attenuation, 100)
		case "-dereverb": // The library has no code for this function.
		case "-spf":
			e.size = 0
			if args, err = optionalCount(name, args, &e.size, 1e7); e.size == 0 && err == nil {
				err = fmt.Errorf("%s needs a number", name)
			}
		case "-fps":
			e.perSecond = 0
			if args, err = optionalCount(name, args, &e.perSecond, 100); e.perSecond == 0 && err == nil {
				err = fmt.Errorf("%s needs a number", name)
			}
		default:
			err = effect.ErrUsage
		}
		if err != nil {
			return nil, err
		}
	}
	if !selected {
		e.level = 100 * unit
	}
	return e, nil
}

// optionalCount reads the number after an option, if the next argument is not an option. It returns the remaining arguments.
//
// Parameters:
//   - name: the option, for the error.
//   - args: the arguments after the option.
//   - count: receives the number. It does not change if there is no number.
//   - highest: the highest number.
func optionalCount(name string, args []string, count *int, highest uint64) ([]string, error) {
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return args, nil
	}
	value, err := strconv.ParseUint(args[0], 0, 32)
	if err != nil || value < 1 || value > highest {
		return nil, fmt.Errorf("the number for %s must be from 1 to %d, not %q", name, highest, args[0])
	}
	*count = int(value)
	return args[1:], nil
}

// Start implements [effect.Effect].
func (e *speech) Start(c *effect.Context) ([]effect.Processor, error) {
	size := e.size
	if size == 0 {
		size = int(c.In.Rate / float64(e.perSecond))
	}
	if size == 0 {
		return nil, fmt.Errorf("%d frames per second are too many for a sample rate of %g Hz", e.perSecond, c.In.Rate)
	}
	c.Out.Precision = 16
	return effect.PerChannel(c, func(int) effect.Processor {
		return &speechProcessor{
			context: c, frame: make([]int16, size), read: size,
			speex: speex.New(size, int(c.In.Rate+.5), e.level, e.attenuation),
		}
	}), nil
}

// speechProcessor collects the samples of one channel in frames.
type speechProcessor struct {
	context *effect.Context
	speex   *speex.Preprocessor
	frame   []int16 // Input samples up to the position "written", and output samples from the position "read".
	written int
	read    int
}

// Flow implements [effect.Processor].
func (p *speechProcessor) Flow(in, out []int32) (read, written int, err error) {
	for {
		written += p.take(out[written:])
		if p.read < len(p.frame) {
			return read, written, nil
		}
		n := min(len(p.frame)-p.written, len(in)-read)
		for _, v := range in[read : read+n] {
			p.frame[p.written] = p.narrow(v)
			p.written++
		}
		if read += n; p.written < len(p.frame) {
			return read, written, nil
		}
		p.speex.Process(p.frame)
		p.read, p.written = 0, 0
	}
}

// take copies output samples and returns their number.
//
// Parameters:
//   - out: receives the samples.
func (p *speechProcessor) take(out []int32) int {
	n := min(len(out), len(p.frame)-p.read)
	for i, v := range p.frame[p.read:][:n] {
		out[i] = int32(v) << 16
	}
	p.read += n
	return n
}

// narrow returns a sample with 16 bits.
//
// Parameters:
//   - v: the sample.
func (p *speechProcessor) narrow(v int32) int16 {
	const half = 1 << 15
	if v > effect.MaxSample-half {
		p.context.Clips++
		return effect.MaxSample >> 16
	}
	return int16((v + half) >> 16)
}

// Drain implements [effect.Drainer].
func (p *speechProcessor) Drain(out []int32) (int, error) {
	if n := p.written; n > 0 {
		clear(p.frame[n:])
		p.speex.Process(p.frame)
		p.frame, p.read, p.written = p.frame[:n], 0, 0
	}
	return p.take(out), nil
}
