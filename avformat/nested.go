// Muxers that use other muxers
// Copyright (c) 2000, 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavformat/hlsenc.c and libavformat/mux.c in FFmpeg 9.1.

package avformat

import (
	"slices"
	"strconv"
	"strings"
)

// Nested makes an output that writes to memory. A muxer that writes a stream as many files uses it for the contents of the
// files. The method Contents of the writer returns the data.
//
// Parameters:
//   - format: the format of the files.
func (out *Output) Nested(format *MuxerDescriptor) *Output {
	inner := NewOutput(nil, format)
	inner.Writer, inner.InOrder = NewMemoryWriter(), true
	inner.Access, inner.BitExact, inner.Warn = out.Access, out.BitExact, out.Warn
	return inner
}

// Copy adds a stream that has the same format as the stream of a different output.
//
// Parameters:
//   - source: the stream.
func (out *Output) Copy(source *Stream) *Stream {
	s := out.AddStream(source.Parameters, source.TimeBase)
	s.Aspect, s.Code = source.Aspect, source.Code
	s.Metadata.Merge(&source.Metadata)
	out.adaptTag(s)
	return s
}

// adaptTag removes the code of the codec if it is for a different format. Then the muxer selects the code.
//
// Parameters:
//   - s: the stream.
func (out *Output) adaptTag(s *Stream) {
	if tags := out.Format.Tags; len(tags) > 0 && tags.Codec(s.Tag) != s.ID {
		if _, possible := tags.Tag(s.ID); possible {
			s.Tag = 0
		}
	}
}

// StartNested writes the header of an output from [Output.Nested].
//
// Parameters:
//   - inner: the output with all its streams.
//   - options: the options of its muxer. The function completes the general options.
func (out *Output) StartNested(inner *Output, options map[string]string) error {
	for name := range options {
		if !inner.Format.HasOption(name) && !slices.Contains(OutputOptionNames, name) {
			return &unknownOption{name, inner.Format.Name}
		}
	}
	flags := options["fflags"]
	if flags == "" || strings.ContainsRune("+-", rune(flags[0])) {
		options["fflags"] = strconv.Itoa(int(out.Flags)) + flags
	}
	usual := func(name string, value int64) {
		if _, given := options[name]; !given {
			options[name] = strconv.FormatInt(value, 10)
		}
	}
	usual("strict", int64(out.Strict))
	if out.MaxDelay >= 0 {
		usual("max_delay", out.MaxDelay)
	}
	return inner.WriteHeader(options)
}

// TakeFilter moves the bitstream filter of a nested stream to this stream. A muxer then gets the packets in the form that the
// nested output needs.
//
// Parameters:
//   - nested: the stream that has the filter, or no filter.
func (s *Stream) TakeFilter(nested *Stream) {
	s.write.filter, s.write.filterBase = nested.write.filter, nested.write.filterBase
	nested.write.filter = nil
}

// unknownOption is the error for an option that a format does not have.
type unknownOption struct{ option, format string }

// Error implements [error].
func (e *unknownOption) Error() string {
	return "the format " + e.format + " does not have the option " + e.option
}
