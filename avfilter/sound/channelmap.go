// Audio channel mapping filter
// Copyright (c) 2011 Mina Nagy Zaki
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

// Ported to Go from libavfilter/af_channelmap.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "channelmap", Description: "Remap audio channels.", Options: []string{"map", "channel_layout"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newChannelMap,
	})
}

// channelMap changes the order of the channels. It can also remove channels, or use a channel more than one time.
type channelMap struct {
	context *avfilter.Context
	layout  avutil.ChannelLayout
	names   []avutil.Channel // The input channel for each output channel. It is nil if the user gave the positions.
	sources []int            // The position of the input channel for each output channel.
}

// channelPlace is the name or the position of a channel. A text that starts with a digit is a position.
type channelPlace struct {
	name  avutil.Channel
	index int
}

// newChannelMap makes the filter channelmap.
func newChannelMap(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	m := &channelMap{context: c, layout: avutil.Option(o, "channel_layout", avutil.ChannelLayout{}, avutil.ParseLayout)}
	text := o.String("map", "")
	if text == "" {
		if m.layout.Channels == 0 {
			return nil, errors.New("Output channel layout is not set and cannot be guessed from the maps.")
		}
		for i := range m.layout.Channels {
			m.sources = append(m.sources, i)
		}
		return m, nil
	}
	return m, m.parse(text)
}

// parse reads the option map.
//
// Parameters:
//   - text: a list of input channels with "|" between them, such as "FR|FL". The list can also give the output channels, such
//     as "0-FR|1-FL".
func (m *channelMap) parse(text string) error {
	// The first entry tells if the entries have pairs, and if they contain names or positions.
	first, second, isPair := strings.Cut(text, "-")
	sourceNames, targetNames := !startsWithDigit(first), isPair && !startsWithDigit(second)
	entries := strings.Split(strings.TrimSuffix(text, "|"), "|")
	sources, targets := make([]channelPlace, len(entries)), make([]channelPlace, len(entries))
	var used []avutil.Channel // The output channels.
	for i, entry := range entries {
		source, target, hasTarget := entry, strconv.Itoa(i), true
		if isPair {
			source, target, hasTarget = strings.Cut(entry, "-")
		}
		var err, targetErr error
		sources[i], err = parsePlace(source, sourceNames)
		targets[i], targetErr = parsePlace(target, targetNames)
		if err = errors.Join(err, targetErr); err != nil || !hasTarget {
			return fmt.Errorf("Failed to parse channel map at %q: %w", entry, err)
		}
		if targetNames {
			used = append(used, targets[i].name)
		}
	}
	if m.layout.Channels == 0 {
		m.layout = usualLayout(used, len(entries))
	}
	if m.layout.Channels != len(entries) {
		return fmt.Errorf("Output channel layout %s does not match the number of channels mapped %d.", m.layout, len(entries))
	}

	m.sources = make([]int, len(entries))
	for i := range m.sources {
		m.sources[i] = -1
	}
	if sourceNames {
		m.names = make([]avutil.Channel, len(entries))
	}
	for i, target := range targets {
		if targetNames {
			target.index = slices.Index(m.layout.List(), target.name)
		}
		if target.index < 0 || target.index >= len(entries) {
			return fmt.Errorf("the output layout '%s' does not have the channel %q", m.layout, entries[i])
		}
		if m.sources[target.index] >= 0 {
			return fmt.Errorf("Mapping %d assigns channel #%d twice in output layout '%s'.", i+1, target.index, m.layout)
		}
		if m.sources[target.index] = sources[i].index; sourceNames {
			m.names[target.index] = sources[i].name
		}
	}
	return nil
}

// usualLayout returns the layout for the output if the user did not give one.
//
// Parameters:
//   - names: the output channels in the order of the user, or nil if they have no names.
//   - count: the number of channels.
func usualLayout(names []avutil.Channel, count int) avutil.ChannelLayout {
	mask := uint64(0)
	for _, name := range names {
		if name < 0 || name >= 63 {
			return avutil.DefaultLayout(count)
		}
		mask |= 1 << name
	}
	if mask == 0 {
		return avutil.DefaultLayout(count)
	}
	return avutil.LayoutFromMask(mask)
}

// startsWithDigit tells if the first character of a text is a digit.
//
// Parameters:
//   - text: the text.
func startsWithDigit(text string) bool { return text != "" && text[0] >= '0' && text[0] <= '9' }

// parsePlace reads the name or the position of a channel.
//
// Parameters:
//   - text: the text.
//   - named: true if the text is a name.
func parsePlace(text string, named bool) (p channelPlace, err error) {
	if named {
		p.name, err = avutil.ParseChannel(text)
		return p, err
	}
	if p.index, err = strconv.Atoi(text); err == nil && p.index < 0 {
		err = fmt.Errorf("%q is negative", text)
	}
	return p, err
}

// Negotiate implements [avfilter.Negotiator].
func (m *channelMap) Negotiate() error {
	var planar []avutil.SampleFormat
	for _, f := range avutil.SampleFormats() {
		if f.Planar() {
			planar = append(planar, f)
		}
	}
	m.context.Outputs[0].From.Layouts = avfilter.NewList(m.layout)
	m.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(planar...)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (m *channelMap) ConfigureInput(in *avfilter.Link) error {
	channels := in.Layout.List()
	for i, name := range m.names {
		if m.sources[i] = slices.Index(channels, name); m.sources[i] < 0 {
			return fmt.Errorf("input channel '%s' not available from input layout '%s'", name, in.Layout)
		}
	}
	for _, source := range m.sources {
		if source >= in.Layout.Channels {
			return fmt.Errorf("input channel #%d not available from input layout '%s'", source, in.Layout)
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (m *channelMap) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pushChannels(m.context.Outputs[0], frame, m.sources)
}

// pushChannels sends a frame with some channels of a different frame.
//
// Parameters:
//   - out: the output.
//   - frame: the frame with the samples. The function releases it.
//   - sources: the position of the input channel for each output channel. The output channel is silent if it is negative.
func pushChannels(out *avfilter.Link, frame *avutil.Frame, sources []int) error {
	defer frame.Release()
	result := out.NewAudioFrame(frame.Samples)
	result.CopyProperties(frame)
	if frame.SampleFormat.Planar() {
		for i, source := range sources {
			if source < 0 {
				frame.SampleFormat.Silence(result.Data[i])
			} else {
				copy(result.Data[i], frame.Data[source])
			}
		}
		return out.Push(result)
	}
	size := frame.SampleFormat.Size()
	from, to := frame.Data[0], result.Data[0]
	for i, source := range sources {
		for s := range frame.Samples {
			sample := to[(s*len(sources)+i)*size:][:size]
			if source < 0 {
				frame.SampleFormat.Silence(sample)
			} else {
				copy(sample, from[(s*frame.Layout.Channels+source)*size:])
			}
		}
	}
	return out.Push(result)
}
