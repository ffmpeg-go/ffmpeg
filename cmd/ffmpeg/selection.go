// The selection of the streams for an output file
// Copyright (c) 2000-2003 Fabrice Bellard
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

// Ported to Go from fftools/ffmpeg_mux_init.c and fftools/ffmpeg_opt.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/cmdutil"
)

// streamMap is one stream that the option -map selects.
type streamMap struct {
	stream *inputStream
	label  string // The label of the output of a filter graph. If it is not empty, it has priority.
}

// selectStreams adds the streams of an output file. The user can select them with the option -map. If not, the function
// selects the best stream of each type.
func (f *outputFile) selectStreams() error {
	c, o := f.conversion, f.options
	automatic := map[avcodec.MediaType]bool{avcodec.Video: !o.disabled(avcodec.Video), avcodec.Audio: !o.disabled(avcodec.Audio)}
	for _, g := range c.graphs {
		for _, out := range g.outputs {
			if g.simple || out.label != "" || out.bound {
				continue
			}
			automatic[out.kind] = false
			if err := f.addStream(nil, out); err != nil {
				return err
			}
		}
	}
	if len(o.optionSet["map"]) == 0 {
		for _, kind := range []avcodec.MediaType{avcodec.Video, avcodec.Audio} {
			if !automatic[kind] || f.format.UsualCodec(kind) == "" {
				continue
			}
			if s := c.bestStream(kind); s != nil {
				if err := f.addStream(s, nil); err != nil {
					return err
				}
			}
		}
		return nil
	}

	var maps []streamMap
	for _, given := range o.optionSet["map"] {
		var err error
		if maps, err = c.addMap(maps, given.text); err != nil {
			return err
		}
	}
	for _, m := range maps {
		var err error
		switch {
		case m.label != "":
			out := c.findOutput(m.label)
			if out == nil {
				return fmt.Errorf("Output with label '%s' does not exist in any defined filter graph, or was already used elsewhere.", m.label)
			}
			err = f.addStream(nil, out)
		case m.stream.off:
			err = fmt.Errorf("Stream #%d:%d is disabled and cannot be mapped.", m.stream.file.index, m.stream.index)
		case !o.disabled(m.stream.Type):
			err = f.addStream(m.stream, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// bestStream returns the best input stream of a type, or nil.
//
// Parameters:
//   - kind: the type.
func (c *conversion) bestStream(kind avcodec.MediaType) *inputStream {
	var best *inputStream
	bestScore := 0
	for _, f := range c.inputs {
		for _, s := range f.streams {
			if s.off || s.Type != kind {
				continue
			}
			score := s.Layout.Channels
			if kind == avcodec.Video {
				score = s.Width * s.Height
			}
			if score > bestScore {
				best, bestScore = s, score
			}
		}
	}
	return best
}

// findOutput returns the output of a complex filter graph that has a label, or nil.
//
// Parameters:
//   - label: the label.
func (c *conversion) findOutput(label string) *graphOutput {
	for _, g := range c.graphs {
		for _, out := range g.outputs {
			if !g.simple && !out.bound && out.label == label {
				return out
			}
		}
	}
	return nil
}

// addMap reads the value of an option -map.
//
// Parameters:
//   - maps: the streams from the options before this one.
//   - text: the value, such as "0:a:1", "-0:v", "1?" or "[label]".
//
// The result contains the streams that are still in use.
func (c *conversion) addMap(maps []streamMap, text string) ([]streamMap, error) {
	if label, isLabel := strings.CutPrefix(strings.TrimPrefix(text, "-"), "["); isLabel {
		label, _ = avutil.NextToken(label, "]")
		if label == "" {
			return nil, fmt.Errorf("Invalid output link label: %s.", text)
		}
		return append(maps, streamMap{label: label}), nil
	}
	rest, negative := strings.CutPrefix(text, "-")
	index, rest, err := cmdutil.LeadingNumber(rest)
	if err != nil {
		index = 0 // As in FFmpeg, the specifier is then for the first file.
	}
	if index < 0 || index >= int64(len(c.inputs)) {
		return nil, fmt.Errorf("Invalid input file index: %d.", index)
	}
	specifier, rest, err := cmdutil.ParseSpecifier(strings.TrimPrefix(rest, ":"))
	if err != nil {
		return nil, fmt.Errorf("Invalid stream specifier: %s: %w", text, err)
	}
	if rest != "" && rest != "?" {
		return nil, fmt.Errorf("Trailing garbage after stream specifier: %s", rest)
	}
	f := c.inputs[index]
	if negative {
		if len(maps) == 0 && rest == "" {
			return nil, fmt.Errorf("Stream map '%s' matches no streams.", text)
		}
		return slices.DeleteFunc(maps, func(m streamMap) bool {
			return m.label == "" && m.stream.file == f && specifier.Matches(f.parameters, m.stream.index)
		}), nil
	}
	found, disabled := false, false
	for i, s := range f.streams {
		if !specifier.Matches(f.parameters, i) {
			continue
		}
		if s.off {
			disabled = true
			continue
		}
		found = true
		maps = append(maps, streamMap{stream: s})
	}
	switch {
	case found || rest == "?":
		return maps, nil
	case disabled:
		return nil, fmt.Errorf("Stream map '%s' matches disabled streams. To ignore this, add a trailing '?' to the map.", text)
	}
	return nil, fmt.Errorf("Stream map '%s' matches no streams. To ignore this, add a trailing '?' to the map.", text)
}

// addStream adds a stream to the file.
//
// Parameters:
//   - input: the input stream, or nil.
//   - graph: the output of a complex filter graph, or nil.
func (f *outputFile) addStream(input *inputStream, graph *graphOutput) error {
	kind := avcodec.Unknown
	if input != nil {
		kind = input.Type
	} else {
		kind = graph.kind
	}
	base := streamBase{
		file: f, index: len(f.streams), last: avutil.NoTimestamp, progress: noInstant,
		rescaler: avutil.DeltaRescaler{Next: avutil.NoTimestamp},
	}
	base.parameters.Type = kind
	// The stream specifiers of the options need the types of the streams before this one.
	var types []*avcodec.Parameters
	for _, s := range f.streams {
		types = append(types, &s.common().parameters)
	}
	base.options = f.options.forStream(append(types, &base.parameters), base.index)
	if err := base.readOptions(); err != nil {
		return fmt.Errorf("stream %s: %w", base.name(), err)
	}
	var stream outputStream
	var err error
	if codec, _ := base.options.text("c"); codec == "copy" {
		stream, err = newCopiedStream(base, input)
	} else {
		stream, err = newEncodedStream(base, codec, input, graph)
	}
	if err != nil {
		return fmt.Errorf("stream %s: %w", base.name(), err)
	}
	f.streams = append(f.streams, stream)
	return nil
}

// readOptions reads the options that apply to all types of streams.
func (s *streamBase) readOptions() error {
	o := s.options
	s.most = o.integer("frames", unlimited)
	if text, given := o.text("time_base"); given {
		base, err := parseRatio(text)
		if err != nil {
			return fmt.Errorf("Invalid time base: %s", text)
		}
		s.base = base
	}
	if text, given := o.text("aspect"); given && s.parameters.Type == avcodec.Video {
		aspect, err := parseRatio(text)
		if err != nil {
			return fmt.Errorf("Invalid aspect ratio: %s", text)
		}
		s.aspect = aspect
	}
	return nil
}

// parseRatio reads a positive fraction. The separator can also be a colon.
//
// Parameters:
//   - text: the text, such as "16:9".
func parseRatio(text string) (avutil.Rational, error) {
	return avutil.ParseRational(strings.Replace(text, ":", "/", 1))
}

// rates returns the frame rate and the largest frame rate that the user gave. They can be zero.
func (s *streamBase) rates() (rate, largest avutil.Rational, err error) {
	text, hasRate := s.options.text("r")
	if hasRate {
		if rate, err = avutil.ParseFrameRate(text); err != nil {
			return rate, largest, fmt.Errorf("Invalid framerate value: %s", text)
		}
	}
	text, hasLargest := s.options.text("fpsmax")
	if hasLargest {
		if largest, err = avutil.ParseFrameRate(text); err != nil {
			return rate, largest, fmt.Errorf("Invalid maximum framerate value: %s", text)
		}
	}
	if hasRate && hasLargest {
		return rate, largest, errors.New("Only one of -fpsmax and -r can be set for a stream.")
	}
	return rate, largest, nil
}

// addPadding applies the option -apad. As in FFmpeg, it operates only together with -shortest and a video stream.
func (f *outputFile) addPadding() {
	isVideo := func(s outputStream) bool { return s.common().parameters.Type == avcodec.Video }
	if !f.options.flag("shortest", false) || !slices.ContainsFunc(f.streams, isVideo) {
		return
	}
	for _, stream := range f.streams {
		if s, ok := stream.(*encodedStream); ok && !isVideo(stream) {
			s.source.options.pad, s.source.options.hasPad = s.options.text("apad")
		}
	}
}
