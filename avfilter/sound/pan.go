// Audio panning filter (channels mixing)
// Copyright (c) 2002 Anders Johansson <ajh@atri.curtin.edu.au>
// Copyright (c) 2011 Clément Bœsch <u pkh me>
// Copyright (c) 2011 Nicolas George <nicolas.george@normalesup.org>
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

// Ported to Go from libavfilter/af_pan.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/swresample"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "pan", Description: "Remix channels with coefficients (panning).", Options: []string{"args"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newPan,
	})
}

// panChannels is the largest number of channels of the filter pan.
const panChannels = 64

// pan makes each output channel from a sum of input channels.
type pan struct {
	context *avfilter.Context
	layout  avutil.ChannelLayout
	named   bool        // The first index of the inputs in gains is the number of the channel type, not its position.
	scaled  []bool      // For each output channel: divide the gains by their sum.
	gains   [][]float64 // The gain for each output and input channel.

	// sources gives the input channel for each output channel if each output channel is an exact copy of one input channel.
	// If it is nil, the filter uses the converter.
	sources   []int
	converter *swresample.Context
}

// These expressions find the parts of the option.
var (
	panChannel = regexp.MustCompile(`^\s*(?:([A-Z]{1,7})|c(\d+))`)
	panGain    = regexp.MustCompile(`^\s*([+-]?(?:\d+\.?\d*|\.\d+)(?:[eE][+-]?\d+)?)(?:\s*\*)?`)
)

// newPan makes the filter pan.
func newPan(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	parts := strings.FieldsFunc(o.String("args", ""), func(c rune) bool { return c == '|' })
	if len(parts) == 0 {
		return nil, errors.New("pan filter needs a channel layout and a set of channel definitions as parameter")
	}
	layout, err := avutil.ParseLayout(parts[0])
	if err != nil {
		return nil, err
	}
	if layout.Channels > panChannels {
		return nil, fmt.Errorf("more than %d channels: %w", panChannels, avutil.ErrUnsupported)
	}
	p := &pan{context: c, layout: layout, scaled: make([]bool, layout.Channels), gains: make([][]float64, layout.Channels)}
	var kinds [2]bool // The user gave input channels by their position, and by their name.
	for _, text := range parts[1:] {
		if err := p.parse(text, &kinds); err != nil {
			return nil, fmt.Errorf("%q: %w", text, err)
		}
	}
	for i := range p.gains {
		if p.gains[i] == nil {
			p.gains[i] = make([]float64, panChannels)
		}
	}
	p.named = kinds[1]
	return p, nil
}

// parse reads the gains for one output channel.
//
// Parameters:
//   - text: the gains, such as "FL=0.5*c0+c2". With the character "<", the sum of the gains becomes 1.
//   - kinds: it tells if there are input channels with positions, and with names.
func (p *pan) parse(text string, kinds *[2]bool) error {
	channel, named, text, err := parsePanChannel(text)
	if err != nil {
		return err
	}
	if named {
		channel = slices.Index(p.layout.List(), avutil.Channel(channel))
	}
	if channel < 0 || channel >= p.layout.Channels {
		return errors.New("the output channel does not exist in the layout")
	}
	if p.gains[channel] != nil {
		return fmt.Errorf("Can not reference out channel %d twice", channel)
	}
	text = strings.TrimLeft(text, " \t\n\r")
	if text == "" || text[0] != '=' && text[0] != '<' {
		return errors.New("Syntax error after channel name")
	}
	p.scaled[channel] = text[0] == '<'
	gains, used := make([]float64, panChannels), make([]bool, panChannels)
	p.gains[channel] = gains
	for sign := 1.0; text != ""; {
		text = text[1:] // Remove the equals sign or the sign of the gain.
		gain := 1.0
		if found := panGain.FindStringSubmatch(text); found != nil {
			if gain, err = strconv.ParseFloat(found[1], 64); err != nil {
				return err
			}
			text = text[len(found[0]):]
		}
		var source int
		if source, named, text, err = parsePanChannel(text); err != nil {
			return err
		}
		if named {
			kinds[1] = true
		} else {
			kinds[0] = true
		}
		switch {
		case kinds[0] && kinds[1]:
			return errors.New("Can not mix named and numbered channels")
		case source < 0 || source >= panChannels:
			return fmt.Errorf("Input channel id %d is not supported", source)
		case used[source]:
			return fmt.Errorf("Can not reference in channel %d twice", source)
		}
		used[source], gains[source] = true, sign*gain
		text = strings.TrimLeft(text, " \t\n\r")
		switch {
		case strings.HasPrefix(text, "-"):
			sign = -1
		case strings.HasPrefix(text, "+"):
			sign = 1
		case text != "":
			return fmt.Errorf("Syntax error near %q", text)
		}
	}
	return nil
}

// parsePanChannel reads the start of a text as a channel.
//
// Parameters:
//   - text: the text, which starts with a name such as "FL", or a position such as "c2".
//
// The results are the type of the channel or its position, the information if it was a name, and the text after the channel.
func parsePanChannel(text string) (channel int, named bool, rest string, err error) {
	found := panChannel.FindStringSubmatch(text)
	if found == nil {
		return 0, false, text, fmt.Errorf("Expected channel name, got %q", text)
	}
	rest = text[len(found[0]):]
	if found[1] != "" {
		c, err := avutil.ParseChannel(found[1])
		return int(c), true, rest, err
	}
	if channel, err = strconv.Atoi(found[2]); err == nil && channel >= panChannels {
		err = fmt.Errorf("the channel %d is larger than %d", channel, panChannels-1)
	}
	return channel, false, rest, err
}

// Negotiate implements [avfilter.Negotiator].
func (p *pan) Negotiate() error {
	p.context.Inputs[0].To.Layouts = avfilter.AnyLayout()
	p.context.Outputs[0].From.Layouts = avfilter.NewList(p.layout)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (p *pan) ConfigureInput(in *avfilter.Link) (err error) {
	channels := in.Layout.Channels
	if channels > panChannels {
		return fmt.Errorf("more than %d channels: %w", panChannels, avutil.ErrUnsupported)
	}
	matrix := make([][]float64, len(p.gains))
	for i, gains := range p.gains {
		if p.named {
			gains = byPosition(gains, in.Layout)
		}
		matrix[i] = slices.Clone(gains[:channels])
	}
	if p.converter, p.sources = nil, p.copies(matrix); p.sources != nil {
		return nil
	}
	for i, gains := range matrix {
		sum := 0.0
		for _, g := range gains {
			sum += math.Abs(g)
		}
		if p.scaled[i] && sum >= 1e-5 {
			for j := range gains {
				gains[j] /= sum
			}
		}
	}
	options := swresample.DefaultOptions()
	options.Matrix = matrix
	from := swresample.Format{Sample: in.SampleFormat, Rate: in.SampleRate, Layout: in.Layout}
	to := from
	to.Layout = p.layout
	p.converter, err = swresample.New(to, from, in.TimeBase, options)
	return err
}

// byPosition changes gains for types of channels to gains for the positions of the input channels.
//
// Parameters:
//   - gains: the gains. The indexes are the types.
//   - layout: the layout of the input.
func byPosition(gains []float64, layout avutil.ChannelLayout) []float64 {
	sorted, channels := make([]float64, panChannels), layout.List()
	i := 0
	for c, gain := range gains {
		if slices.Contains(channels, avutil.Channel(c)) {
			sorted[i] = gain
			i++
		}
	}
	return sorted
}

// copies returns the input channel for each output channel, or -1 if the channel is silent. The result is nil if an output
// channel is not the copy of one input channel.
//
// Parameters:
//   - matrix: the gains for each output and input channel.
func (p *pan) copies(matrix [][]float64) []int {
	for _, gains := range p.gains {
		for _, gain := range gains {
			if gain != 0 && gain != 1 {
				return nil
			}
		}
		if i := slices.Index(gains, 1); i >= 0 && slices.Contains(gains[i+1:], 1) {
			return nil
		}
	}
	sources := make([]int, len(matrix))
	for i, gains := range matrix {
		sources[i] = slices.Index(gains, 1)
	}
	return sources
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *pan) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	out := p.context.Outputs[0]
	if p.sources != nil {
		return pushChannels(out, frame, p.sources)
	}
	defer frame.Release()
	result := &avutil.Frame{}
	result.CopyProperties(frame)
	if err := p.converter.Convert(result, frame); err != nil {
		return err
	}
	result.PTS, result.Layout = frame.PTS, out.Layout
	return out.Push(result)
}
