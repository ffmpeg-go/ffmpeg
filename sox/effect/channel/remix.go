// libSoX effects: remix, channels and oops
// Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/remix.c in sox_ng 14.9.0.1.

// Package channel has the effects that mix, move and delay channels.
package channel

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(
		&effect.Descriptor{Name: "remix", Usage: "[-a|-m] [-p] <0|in-chan[(v|p|i)[volume]]{,in-chan[(v|p|i)[volume]]}>",
			Gain: true, New: newRemix},
		&effect.Descriptor{Name: "oops", Gain: true, New: func(args []string) (effect.Effect, error) {
			if len(args) > 0 {
				return nil, effect.ErrUsage
			}
			return newRemix([]string{"1,2i", "1,2i"}) // The difference of the two channels.
		}},
		&effect.Descriptor{Name: "channels", Usage: "number", New: newChannels},
	)
}

// source is an input channel of a mixer with its factor.
type source struct {
	channel int
	factor  float64
}

// mixer is a processor that adds input channels. It has a list of sources for each output channel.
type mixer struct {
	context *effect.Context
	sources [][]source
}

// Flow implements [effect.Processor].
func (m *mixer) Flow(in, out []int32) (int, int, error) {
	channels := m.context.In.Channels
	frames := min(len(in)/channels, len(out)/len(m.sources))
	for i, sources := range m.sources {
		to := i
		for from := 0; from < frames*channels; from += channels {
			frame := in[from:][:channels]
			var sum float64
			for _, s := range sources {
				sum += float64(float64(frame[s.channel]) * s.factor)
			}
			out[to] = effect.Round(sum, &m.context.Clips)
			to += len(m.sources)
		}
	}
	return frames * channels, frames * len(m.sources), nil
}

// remix is the effect "remix". Each output channel is a sum of input channels.
type remix struct {
	manual    bool // Do not change factors that the user did not give.
	automatic bool // Change them also if the user gave some factors.
	power     bool // Keep the power, not the voltage.
	texts     []string
}

// newRemix makes the effect "remix".
func newRemix(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	r := &remix{}
	r.manual = a.Flag("-m")
	r.automatic = a.Flag("-a")
	r.power = a.Flag("-p")
	if r.texts = a.List; len(r.texts) == 0 {
		return nil, errors.New("give at least one output channel")
	}
	for _, text := range r.texts {
		if _, err := r.parse(text, 1); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// Start implements [effect.Effect].
func (r *remix) Start(c *effect.Context) ([]effect.Processor, error) {
	m := &mixer{context: c}
	maximum, integers := 0., true
	for _, text := range r.texts {
		sources, err := r.parse(text, c.In.Channels)
		if err != nil {
			return nil, err
		}
		sum := 0.
		for _, s := range sources {
			if s.channel >= c.In.Channels {
				return nil, fmt.Errorf("the input has no channel %d", s.channel+1)
			}
			sum += math.Abs(s.factor)
			integers = integers && s.factor == math.Floor(s.factor)
		}
		maximum = max(maximum, sum)
		m.sources = append(m.sources, sources)
	}
	if maximum > 1 {
		c.ReduceHeadroom(maximum)
	}
	if integers {
		c.Out.Precision = c.In.Precision
	}
	c.Out.Channels = len(m.sources)
	return effect.Together(m), nil
}

// parse reads the sources of one output channel, such as "1-2,3v0.5". An empty text or "0" gives a channel without
// sound.
//
// Parameters:
//   - text: the text.
//   - channels: the number of input channels. It is the end of a range such as "2-".
func (r *remix) parse(text string, channels int) ([]source, error) {
	var sources []source
	hasFactor := false
	for i, part := range strings.Split(strings.TrimSuffix(text, ","), ",") {
		channelText, factorText, kind := part, "", byte(0)
		if at := strings.IndexAny(part, "vpi"); at >= 0 {
			channelText, kind, factorText = part[:at], part[at], part[at+1:]
		}
		first, last, isRange := strings.Cut(channelText, "-")
		if i == 0 && (part == "0" || part == "") && !strings.Contains(text, ",") {
			return nil, nil
		}
		low, err := parseChannel(first, 1)
		if err != nil {
			return nil, err
		}
		high := low
		if isRange {
			if high, err = parseChannel(last, channels); err != nil {
				return nil, err
			}
		}
		factor := math.Inf(1) // The final number of sources gives this factor.
		if kind != 0 {
			if factor, err = parseFactor(kind, factorText); err != nil {
				return nil, err
			}
			hasFactor = true
		}
		low, high = min(low, high), max(low, high)
		if high-low >= maxChannels {
			return nil, fmt.Errorf("the range %q is too large", channelText)
		}
		for channel := low; channel <= high; channel++ {
			sources = append(sources, source{channel - 1, factor})
		}
	}

	usual := 1.
	if r.automatic || !r.manual && !hasFactor {
		usual = 1 / float64(len(sources))
		if r.power {
			usual = 1 / math.Sqrt(float64(len(sources)))
		}
	}
	for i := range sources {
		if math.IsInf(sources[i].factor, 1) {
			sources[i].factor = usual
		}
	}
	return sources, nil
}

// maxChannels is the maximum number of channels in a range or at the output of the effect "channels".
const maxChannels = 1 << 16

// parseChannel reads the number of a channel.
//
// Parameters:
//   - text: the text.
//   - usual: the result for an empty text.
func parseChannel(text string, usual int) (int, error) {
	if text == "" {
		return usual, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("the channel %q is not correct", text)
	}
	if n == 0 {
		return 0, errors.New("the silent channel 0 cannot be a part of a range or of a sum")
	}
	return n, nil
}

// parseFactor reads the factor of a source.
//
// Parameters:
//   - kind: "v" for a factor, "p" for decibels, or "i" for decibels with the opposite sign of the samples.
//   - text: the number. It can be empty.
func parseFactor(kind byte, text string) (float64, error) {
	value := 0.
	if kind == 'v' {
		value = 1
	}
	if text != "" {
		var err error
		if value, err = effect.ParseNumber("factor", text); err != nil {
			return 0, err
		}
	}
	switch kind {
	case 'p':
		return effect.FromDecibels(value), nil
	case 'i':
		return -effect.FromDecibels(value), nil
	}
	return value, nil
}

// channels is the effect "channels". It changes the number of channels.
type channels struct{ count int }

// newChannels makes the effect "channels".
func newChannels(args []string) (effect.Effect, error) {
	switch len(args) {
	case 0:
		return channels{}, nil
	case 1:
		n, err := strconv.Atoi(args[0])
		if err != nil || n < 1 || n > maxChannels {
			return nil, fmt.Errorf("the number of channels %q is not correct", args[0])
		}
		return channels{n}, nil
	}
	return nil, effect.ErrUsage
}

// Start implements [effect.Effect].
func (e channels) Start(c *effect.Context) ([]effect.Processor, error) {
	in, out := c.In.Channels, e.count
	if out == 0 {
		out = c.Wanted.Channels
	}
	if out == 0 || in == out {
		return nil, nil
	}
	m := &mixer{context: c, sources: make([][]source, out)}
	for i := range m.sources {
		if in < out { // Use the channels again.
			m.sources[i] = []source{{i % in, 1}}
			continue
		}
		count := (in + out - 1 - i) / out
		for j := range count {
			m.sources[i] = append(m.sources[i], source{j*out + i, 1 / float64(count)})
		}
	}
	if in < out {
		c.Out.Precision = c.In.Precision
	}
	c.Out.Channels = out
	return effect.Together(m), nil
}
