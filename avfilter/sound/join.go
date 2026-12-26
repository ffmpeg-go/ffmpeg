// Filters that join and split channels
// Copyright (c) 2011 Nicolas George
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

// Ported to Go from libavfilter/af_amerge.c, libavfilter/af_join.c and libavfilter/af_channelsplit.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "amerge", Description: "Merge two or more audio streams into a single multi-channel stream.",
		Options: []string{"inputs", "layout_mode"}, Outputs: avfilter.AudioPads, New: newMerge,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "join", Description: "Join multiple audio streams into multi-channel output.",
		Options: []string{"inputs", "channel_layout", "map"}, Outputs: avfilter.AudioPads, New: newJoin,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "channelsplit", Description: "Split audio into per-channel streams.",
		Options: []string{"channel_layout", "channels"}, Inputs: avfilter.AudioPads, New: newChannelSplit,
	})
}

// maxMerged is the largest number of channels that the filter amerge can make.
const maxMerged = 64

// mergeLayout selects the channel layout of the output of amerge.
type mergeLayout int

const (
	mergeLegacy mergeLayout = iota // The channels in the usual order, if they are all different.
	mergeReset                     // No positions.
	mergeNormal                    // The channels in the order of the inputs.
)

// merge puts the channels of all inputs next to each other.
type merge struct {
	context *avfilter.Context
	mode    mergeLayout
	routes  []int // The position in the output of each input channel.
}

// newMerge makes the filter amerge.
func newMerge(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	c.SetInputs(avfilter.NumberedPads("in", avutil.MediaAudio, o.Int("inputs", 2, 1, maxMerged)))
	return &merge{context: c, mode: avutil.Choice(o, "layout_mode", mergeLegacy, map[string]mergeLayout{
		"legacy": mergeLegacy, "reset": mergeReset, "normal": mergeNormal})}, nil
}

// Negotiate implements [avfilter.Negotiator]. The layout of the output depends on the layouts of the inputs.
func (m *merge) Negotiate() error {
	c := m.context
	var channels []avutil.Channel
	for _, in := range c.Inputs {
		if in.From.Layouts == nil || len(in.From.Layouts.Values()) == 0 {
			return avfilter.ErrAgain
		}
		layout := in.From.Layouts.Values()[0]
		in.To.Layouts = avfilter.NewList(layout)
		channels = append(channels, layout.List()...)
	}
	if len(channels) > maxMerged {
		return fmt.Errorf("the output has more than %d channels", maxMerged)
	}
	c.Outputs[0].From.Layouts = avfilter.NewList(m.arrange(channels))
	c.SetCommon(avfilter.Formats{Rates: avfilter.AnyRate(), SampleFormats: avfilter.NewList(
		avutil.SampleU8, avutil.SampleS16, avutil.SampleS32, avutil.SampleFloat, avutil.SampleDouble)})
	return nil
}

// arrange selects the layout of the output and the positions of the channels in it.
//
// Parameters:
//   - channels: the channels of all inputs.
func (m *merge) arrange(channels []avutil.Channel) avutil.ChannelLayout {
	m.routes = make([]int, len(channels))
	mask := uint64(0)
	for i, channel := range channels {
		m.routes[i] = i
		if channel >= 0 && channel < 64 {
			mask |= 1 << channel
		}
	}
	switch {
	case m.mode == mergeReset:
		return avutil.ChannelLayout{Channels: len(channels)}
	case m.mode == mergeNormal:
		return avutil.OrderedLayout(channels)
	case bits.OnesCount64(mask) == len(channels):
		for i, channel := range channels {
			m.routes[i] = bits.OnesCount64(mask & (1<<channel - 1))
		}
		return avutil.LayoutFromMask(mask)
	}
	if layout := avutil.DefaultLayout(len(channels)); layout.Known() {
		return layout
	}
	return avutil.LayoutFromMask(math.MaxUint64 >> (64 - len(channels)))
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *merge) ConfigureOutput(out *avfilter.Link) error {
	out.TimeBase = m.context.Inputs[0].TimeBase
	return nil
}

// Activate implements [avfilter.Activator].
func (m *merge) Activate() error {
	c := m.context
	if c.StopIfClosed() {
		return nil
	}
	samples := c.Inputs[0].QueuedSamples()
	for _, in := range c.Inputs {
		samples = min(samples, in.QueuedSamples())
	}
	if samples > 0 {
		if err := m.push(samples); err != nil {
			return err
		}
	}
	for _, in := range c.Inputs {
		if in.QueuedSamples() > 0 {
			continue
		}
		if status, pts := in.Status(); status != nil {
			c.Outputs[0].Finish(status, pts)
			return nil
		}
		if c.Outputs[0].Wanted() {
			in.Request()
			return nil
		}
	}
	return nil
}

// push sends one frame.
//
// Parameters:
//   - samples: the number of samples in the frame.
func (m *merge) push(samples int) error {
	out := m.context.Outputs[0]
	result := out.NewAudioFrame(samples)
	size, routes := out.SampleFormat.Size(), m.routes
	for i, in := range m.context.Inputs {
		frame := in.NextSamples(samples, samples)
		if i == 0 {
			result.PTS = frame.PTS
		}
		channels := in.Layout.Channels
		for c, route := range routes[:channels] {
			switch size {
			case 1:
				copyChannel(result.Data[0][route:], frame.Data[0][c:], out.Layout.Channels, channels, samples)
			case 2:
				copyChannel(avutil.View[int16](result.Data[0])[route:], avutil.View[int16](frame.Data[0])[c:], out.Layout.Channels, channels, samples)
			case 4:
				copyChannel(avutil.View[int32](result.Data[0])[route:], avutil.View[int32](frame.Data[0])[c:], out.Layout.Channels, channels, samples)
			default:
				copyChannel(avutil.View[int64](result.Data[0])[route:], avutil.View[int64](frame.Data[0])[c:], out.Layout.Channels, channels, samples)
			}
		}
		routes = routes[channels:]
		frame.Release()
	}
	return out.Push(result)
}

// copyChannel copies the samples of one channel between packed frames.
//
// Parameters:
//   - dst, src: the samples. The first sample is for the channel.
//   - dstStep, srcStep: the numbers of channels in the frames.
//   - count: the number of samples.
func copyChannel[T any](dst, src []T, dstStep, srcStep, count int) {
	for i := range count {
		dst[i*dstStep] = src[i*srcStep]
	}
}

// planarFormats returns the sample formats in which each channel has its own plane.
func planarFormats() *avfilter.List[avutil.SampleFormat] {
	return avfilter.NewList(slices.DeleteFunc(avutil.SampleFormats(), func(f avutil.SampleFormat) bool { return !f.Planar() })...)
}

// joinSource is the origin of an output channel. Before the configuration, a field can have the value of noSource.
type joinSource struct {
	input, index int
	channel      avutil.Channel // The name of the channel if the user did not give its index.
}

// noSource shows that the user did not select an input or a channel.
const noSource = -1

// join makes one stream from selected channels of the inputs.
type join struct {
	context *avfilter.Context
	layout  avutil.ChannelLayout
	sources []joinSource    // The origin of each output channel.
	frames  []*avutil.Frame // The frames of the inputs that the output needs next.
	ended   bool
	end     int64 // The time of the end of the last output frame.
}

// newJoin makes the filter join.
func newJoin(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	count := o.Int("inputs", 2, 1, math.MaxInt16)
	c.SetInputs(avfilter.NumberedPads("input", avutil.MediaAudio, count))
	j := &join{
		context: c, frames: make([]*avutil.Frame, count),
		layout: avutil.Option(o, "channel_layout", avutil.Stereo, avutil.ParseLayout),
	}
	j.sources = slices.Repeat([]joinSource{{noSource, noSource, noSource}}, j.layout.Channels)
	for _, text := range strings.Split(o.String("map", ""), "|") {
		if text == "" {
			continue
		}
		if err := j.parseSource(text); err != nil {
			return nil, err
		}
	}
	return j, nil
}

// parseSource reads the origin of one output channel.
//
// Parameters:
//   - text: the input, a dot, the channel or its index, a hyphen and the output channel, such as "0.FL-FR".
func (j *join) parseSource(text string) error {
	source, target, _ := strings.Cut(text, "-")
	channel, err := avutil.ParseChannel(target)
	output := slices.Index(j.layout.List(), channel)
	if err != nil || output < 0 {
		return fmt.Errorf("Invalid output channel: %q.", target)
	}
	if j.sources[output].input != noSource {
		return fmt.Errorf("Multiple maps for output channel '%s'.", target)
	}
	input, name, _ := strings.Cut(source, ".")
	s := joinSource{index: noSource, channel: noSource}
	if s.input, err = strconv.Atoi(input); err != nil || s.input < 0 || s.input >= len(j.frames) {
		return fmt.Errorf("Invalid input stream index: %q.", input)
	}
	if s.index, err = strconv.Atoi(name); err != nil {
		if s.channel, err = avutil.ParseChannel(name); err != nil {
			return fmt.Errorf("Invalid input channel: %q.", name)
		}
	} else if s.index < 0 {
		return fmt.Errorf("Invalid input channel index: %d", s.index)
	}
	j.sources[output] = s
	return nil
}

// Negotiate implements [avfilter.Negotiator].
func (j *join) Negotiate() error {
	j.context.Outputs[0].From.Layouts = avfilter.NewList(j.layout)
	for _, in := range j.context.Inputs {
		in.To.Layouts = avfilter.AnyKnownLayout()
	}
	j.context.SetCommon(avfilter.Formats{SampleFormats: planarFormats(), Rates: avfilter.AnyRate()})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer]. It selects a channel for each output channel without an origin.
func (j *join) ConfigureOutput(*avfilter.Link) error {
	free := make([][]avutil.Channel, len(j.context.Inputs)) // The channels of each input that the output does not use.
	take := func(input, index int) { free[input] = slices.Delete(free[input], index, index+1) }
	for i, in := range j.context.Inputs {
		if in.Layout.Known() {
			free[i] = in.Layout.List()
		}
	}
	for i := range j.sources {
		s := &j.sources[i]
		if s.input == noSource {
			continue
		}
		list := j.context.Inputs[s.input].Layout.List()
		if s.channel != noSource {
			s.index = slices.Index(list, s.channel)
		}
		if s.index < 0 || s.index >= len(list) {
			return fmt.Errorf("the channel for output channel %d is not in input %d", i, s.input)
		}
		if index := slices.Index(free[s.input], list[s.index]); index >= 0 {
			take(s.input, index)
		}
	}
	// First use the channels with the same name, and then all others.
	for _, anyName := range []bool{false, true} {
		for i, channel := range j.layout.List() {
			for input := 0; input < len(free) && j.sources[i].input == noSource; input++ {
				index := slices.Index(free[input], channel)
				if anyName && len(free[input]) > 0 {
					index = 0
				}
				if index >= 0 {
					list := j.context.Inputs[input].Layout.List()
					j.sources[i] = joinSource{input: input, index: slices.Index(list, free[input][index])}
					take(input, index)
				}
			}
		}
	}
	for i, s := range j.sources {
		if s.input == noSource {
			return fmt.Errorf("Could not find input channel for output channel %d.", i)
		}
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (j *join) Activate() error {
	c := j.context
	if c.StopIfClosed() {
		return nil
	}
	if first := c.Inputs[0]; j.frames[0] == nil {
		if j.frames[0] = first.Next(); j.frames[0] == nil {
			status, _ := first.Status()
			j.ended = j.ended || status == io.EOF
			if !j.ended && c.Outputs[0].Wanted() {
				first.Request()
				return nil
			}
		}
	}
	if j.frames[0] != nil {
		samples := j.frames[0].Samples
		for i, in := range c.Inputs[1:] {
			if j.frames[i+1] != nil {
				continue
			}
			j.frames[i+1] = in.NextSamples(samples, samples)
			status, _ := in.Status()
			j.ended = j.ended || status == io.EOF
			if !j.ended && j.frames[i+1] == nil {
				in.Request()
				return nil
			}
		}
	}
	return j.push()
}

// push sends one frame if all inputs have one.
func (j *join) push() error {
	out := j.context.Outputs[0]
	samples := math.MaxInt
	for i, frame := range j.frames {
		if frame != nil {
			samples = min(samples, frame.Samples)
			continue
		}
		if j.ended && j.context.Inputs[i].QueuedSamples() == 0 {
			out.Finish(io.EOF, j.end)
			return nil
		}
		samples = 0
	}
	if samples == 0 {
		return nil
	}
	result := out.NewAudioFrame(samples)
	result.PTS = j.frames[0].PTS
	for i, source := range j.sources {
		copy(result.Data[i], j.frames[source.input].Data[source.index])
	}
	j.Close()
	j.end = result.PTS + avutil.RescaleTime(int64(samples), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
	return out.Push(result)
}

// Close implements [avfilter.Closer].
func (j *join) Close() {
	for i, frame := range j.frames {
		if frame != nil {
			frame.Release()
			j.frames[i] = nil
		}
	}
}

// channelSplit sends each channel to a different output.
type channelSplit struct {
	context *avfilter.Context
	layout  avutil.ChannelLayout
	sources []int // The position of the input channel for each output.
}

// newChannelSplit makes the filter channelsplit.
func newChannelSplit(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &channelSplit{context: c, layout: avutil.Option(o, "channel_layout", avutil.Stereo, avutil.ParseLayout)}
	names := s.layout.List()
	text := o.String("channels", "all")
	channels, all := names, text == "all"
	if !all {
		layout, err := avutil.ParseLayout(text)
		if err != nil {
			return nil, err
		}
		channels = layout.List()
	}
	var pads []avfilter.Pad
	for i, channel := range channels {
		if !all {
			i = slices.Index(names, channel)
		}
		if i < 0 {
			return nil, fmt.Errorf("Channel name '%s' not present in channel layout '%s'.", channel, s.layout)
		}
		s.sources = append(s.sources, i)
		pads = append(pads, avfilter.Pad{Name: channel.String(), Type: avutil.MediaAudio})
	}
	if pads == nil {
		return nil, errors.New("the filter has no outputs")
	}
	c.SetOutputs(pads)
	return s, nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *channelSplit) Negotiate() error {
	names := s.layout.List()
	for i, out := range s.context.Outputs {
		out.From.Layouts = avfilter.NewList(avutil.OrderedLayout(names[s.sources[i]:][:1]))
	}
	s.context.Inputs[0].To.Layouts = avfilter.NewList(s.layout)
	s.context.SetCommon(avfilter.Formats{SampleFormats: planarFormats(), Rates: avfilter.AnyRate()})
	return nil
}

// Activate implements [avfilter.Activator].
func (s *channelSplit) Activate() error {
	return s.context.Distribute(func(output int, frame *avutil.Frame) (*avutil.Frame, error) {
		source, channel := s.sources[output], frame.Share()
		channel.Data, channel.Layout = channel.Data[source:source+1], s.context.Outputs[output].Layout
		return channel, nil
	})
}
