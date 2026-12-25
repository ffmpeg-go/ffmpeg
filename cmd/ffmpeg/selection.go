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
	"iter"
	"slices"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/cmdutil"
)

// streamMap is one stream that the option -map selects.
type streamMap struct {
	stream  *inputStream
	label   string // The label of the output of a filter graph. If it is not empty, it has priority.
	removed bool   // True if a later option such as "-map -0:1" removed the stream.
}

// selectStreams adds the streams of an output file. The user can select them with the option -map. If not, the function
// selects the best stream of each type.
func (f *outputFile) selectStreams() error {
	c, o := f.conversion, f.options
	automatic := map[avcodec.MediaType]bool{}
	for _, kind := range []avcodec.MediaType{avcodec.Video, avcodec.Audio, avcodec.Subtitle, avcodec.Data} {
		automatic[kind] = !o.disabled(kind)
	}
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
	var maps []streamMap
	for _, given := range o.optionSet["map"] {
		var err error
		if maps, err = c.addMap(maps, given.text); err != nil {
			return err
		}
	}
	if len(maps) == 0 {
		return f.selectAutomatically(automatic)
	}
	for _, m := range maps {
		var err error
		switch {
		case m.removed:
		case m.label != "":
			out := c.findOutput(m.label)
			if out == nil {
				return fmt.Errorf("Output with label '%s' does not exist in any defined filter graph, or was already used elsewhere.", m.label)
			}
			err = f.addStream(nil, out)
		case m.stream.off:
			err = fmt.Errorf("Stream #%d:%d is disabled and cannot be mapped.", m.stream.file.index, m.stream.index)
		case m.stream.Type == avcodec.Unknown && !c.command.flag("copy_unknown", false):
			if !c.command.flag("ignore_unknown", false) {
				err = fmt.Errorf("Cannot map stream #%d:%d - unsupported type. "+
					"Use -ignore_unknown to ignore such streams, or -copy_unknown to copy them", m.stream.file.index, m.stream.index)
			}
		case !o.disabled(m.stream.Type):
			err = f.addStream(m.stream, nil)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// selectAutomatically adds the best video stream, the best audio stream, the first subtitles and all data.
//
// Parameters:
//   - kinds: tells which types of streams to add.
func (f *outputFile) selectAutomatically(kinds map[avcodec.MediaType]bool) error {
	var selected []*inputStream
	for _, kind := range []avcodec.MediaType{avcodec.Video, avcodec.Audio} {
		if s := f.bestStream(kind); s != nil && kinds[kind] {
			selected = append(selected, s)
		}
	}
	if s := f.firstSubtitles(); s != nil && kinds[avcodec.Subtitle] {
		selected = append(selected, s)
	}
	if codec := f.format.UsualCodec(avcodec.Data); codec != "" && kinds[avcodec.Data] {
		for s := range f.conversion.inputStreams(avcodec.Data) {
			if s.ID == codec {
				selected = append(selected, s)
			}
		}
	}
	for _, s := range selected {
		if err := f.addStream(s, nil); err != nil {
			return err
		}
	}
	return nil
}

// inputStreams returns all input streams of a type that the user did not disable.
//
// Parameters:
//   - kind: the type.
func (c *conversion) inputStreams(kind avcodec.MediaType) iter.Seq[*inputStream] {
	return func(yield func(*inputStream) bool) {
		for _, f := range c.inputs {
			for _, s := range f.streams {
				if !s.off && s.Type == kind && !yield(s) {
					return
				}
			}
		}
	}
}

// bestStream returns the best input stream of a type, or nil. The best stream of a file is usually its default stream.
// But this property does not make a stream better than the streams of the other files.
//
// Parameters:
//   - kind: the type.
func (f *outputFile) bestStream(kind avcodec.MediaType) *inputStream {
	const forDefault, forPackets = 5_000_000, 100_000_000
	if f.format.UsualCodec(kind) == "" {
		return nil
	}
	// score returns the quality of a stream, with and without the value for the default stream.
	score := func(s *inputStream) (inFile, total int) {
		if kind == avcodec.Audio {
			total = s.Layout.Channels
		} else {
			total = s.Width * s.Height
		}
		if s.HasPackets() {
			total += forPackets
		}
		if kind == avcodec.Video && s.Attached() && !f.format.OnlyPictures {
			return 1, 1
		}
		if inFile = total; s.Disposition&avformat.DispositionDefault != 0 {
			inFile += forDefault
		}
		return inFile, total
	}
	best := map[*inputFile]*inputStream{}
	for s := range f.conversion.inputStreams(kind) {
		if s.ID.Has(avcodec.Enhancement) || kind == avcodec.Video && f.format.OnlyPictures && !s.Attached() {
			continue
		}
		present, limit := best[s.file], 0
		if present != nil {
			limit, _ = score(present)
		}
		if value, _ := score(s); value > limit {
			best[s.file] = s
		}
	}
	var result *inputStream
	limit := 0
	for _, file := range f.conversion.inputs {
		if s := best[file]; s != nil {
			if _, total := score(s); total > limit {
				result, limit = s, total
			}
		}
	}
	return result
}

// firstSubtitles returns the first subtitles that the program can write to the file, or nil.
func (f *outputFile) firstSubtitles() *inputStream {
	const kinds = avcodec.TextSubtitle | avcodec.BitmapSubtitle
	codec, selected := "", false
	for _, given := range f.options.optionSet["c"] {
		if given.specifier.IsKind(avcodec.Subtitle) || given.specifier.IsKind(avcodec.Unknown) {
			codec, selected = given.text, selected || given.specifier.IsKind(avcodec.Subtitle)
		}
	}
	usual := f.format.UsualCodec(avcodec.Subtitle)
	if usual == "" && !selected {
		return nil
	}
	for s := range f.conversion.inputStreams(avcodec.Subtitle) {
		from, to := s.ID.Info().Properties, usual.Info().Properties
		// Teletext has no property. An encoder for text or for images can be correct for it.
		if !selected && from&to&kinds == 0 && from != 0 && to != 0 {
			continue
		}
		if _, err := findEncoder(codec, f.format, avcodec.Subtitle); err != nil && codec != "copy" && !selected {
			f.out.Warn(fmt.Sprintf("ignoring the subtitles in stream #%d:%d: %v; use -c:s copy to copy them", s.file.index, s.index, err))
			return nil
		}
		return s
	}
	return nil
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
// The result can be empty, because a value with "?" at its end can match no streams.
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
		for i := range maps {
			if m := &maps[i]; m.label == "" && m.stream.file == f && specifier.Matches(&f.in.Contents, m.stream.index) {
				m.removed = true
			}
		}
		return maps, nil
	}
	found, disabled := false, false
	for i, s := range f.streams {
		if !specifier.Matches(&f.in.Contents, i) {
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
	target := f.out.AddStream(avcodec.Parameters{Type: kind}, avutil.Rational{})
	base := streamBase{
		file: f, target: target, index: target.Index, most: unlimited, last: avutil.NoTimestamp, progress: noInstant,
		rescaler: avutil.DeltaRescaler{Next: avutil.NoTimestamp},
	}
	if err := base.selectOptions(input); err != nil {
		return fmt.Errorf("stream %s: %w", base.name(), err)
	}
	if err := base.readOptions(); err != nil {
		return fmt.Errorf("stream %s: %w", base.name(), err)
	}
	var stream outputStream
	var err error
	codec, _ := base.options.text("c")
	isMedia := kind == avcodec.Audio || kind == avcodec.Video || kind == avcodec.Subtitle
	switch {
	case !isMedia && codec != "" && codec != "copy":
		return fmt.Errorf("Encoder '%s' specified, but only '-codec copy' supported for %s streams", codec, kind)
	case !isMedia || codec == "copy":
		stream, err = newCopiedStream(base, input)
	default:
		stream, err = newEncodedStream(base, codec, input, graph)
	}
	if err != nil {
		return fmt.Errorf("stream %s: %w", base.name(), err)
	}
	f.streams = append(f.streams, stream)
	return nil
}

// selectOptions finds the options for the stream. A stream specifier can depend on the disposition, thus the function sets
// it for a picture before the search.
//
// Parameters:
//   - input: the input stream, or nil.
func (s *streamBase) selectOptions(input *inputStream) error {
	file := &s.file.out.Contents
	if s.target.Type == avcodec.Video {
		if input != nil {
			s.target.Disposition = input.Disposition
		}
		if text, given := s.file.options.forStream(file, s.index).text("disposition"); given {
			disposition, err := avformat.ParseDisposition(text, s.target.Disposition)
			if err != nil {
				return err
			}
			s.target.Disposition = disposition
		}
		s.target.Disposition &= avformat.DispositionAttachedPicture
	}
	for _, given := range s.file.options.optionSet["streamid"] {
		if stream, code, _ := parseStreamCode(given.text); stream == int64(s.index) {
			s.target.Code = int(code)
		}
	}
	s.options = s.file.options.forStream(file, s.index)
	return nil
}

// parseTag reads the code of a codec.
//
// Parameters:
//   - text: a number, or the four letters.
func parseTag(text string) uint32 {
	if number, rest, err := cmdutil.LeadingNumber(text); err == nil && rest == "" {
		return uint32(number)
	}
	return avformat.MakeTag(text)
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
		s.target.TimeBase = base
	}
	if text, given := o.text("tag"); given {
		s.target.Tag = parseTag(text)
	}
	if text, given := o.text("aspect"); given && s.target.Type == avcodec.Video {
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
	isVideo := func(s outputStream) bool { return s.common().target.Type == avcodec.Video }
	if !f.options.flag("shortest", false) || !slices.ContainsFunc(f.streams, isVideo) {
		return
	}
	for _, stream := range f.streams {
		if s, ok := stream.(*encodedStream); ok && !isVideo(stream) {
			s.output.options.pad, s.output.options.hasPad = s.options.text("apad")
		}
	}
}
