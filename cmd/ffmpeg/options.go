// ffmpeg option parsing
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

// Ported to Go from fftools/ffmpeg_opt.c and fftools/cmdutils.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// unlimited is the value of a time or a count without a limit.
const unlimited = math.MaxInt64

// fileOptions contains the options that a user gives before a file name.
type fileOptions struct {
	path   string
	format string

	// These options are for one type of stream. The key is "a" or "v".
	codecs   map[string]string
	frames   map[string]int64
	disabled map[string]bool

	start    int64 // In microseconds, or avutil.NoTimestamp.
	duration int64 // In microseconds, or unlimited.
	end      int64 // In microseconds, or unlimited.

	// This map has the texts of the options for the format of audio and video, such as "ar" and "pix_fmt".
	media map[string]string

	metadata    [][2]string
	keep        []string // The metadata of the input to keep after encoding.
	dropInput   bool     // Do not copy the metadata of the input.
	bitExact    bool
	private     map[string]string
	privateName map[string]bool // The private options that a component used.
}

// newFileOptions returns the default options.
func newFileOptions() *fileOptions {
	return &fileOptions{
		codecs: map[string]string{}, frames: map[string]int64{}, disabled: map[string]bool{},
		media: map[string]string{}, private: map[string]string{}, privateName: map[string]bool{},
		start: avutil.NoTimestamp, duration: unlimited, end: unlimited,
	}
}

// length returns the duration from the options -t and -to.
func (f *fileOptions) length() (int64, error) {
	if f.duration != unlimited || f.end == unlimited {
		return f.duration, nil // The option -t has priority.
	}
	start := int64(0)
	if f.start != avutil.NoTimestamp {
		start = f.start
	}
	if f.end <= start {
		return 0, errors.New("the value of -to is smaller than the value of -ss")
	}
	return f.end - start, nil
}

// privateFor selects the private options that a component has.
//
// Parameters:
//   - d: the component.
func (f *fileOptions) privateFor(d *avformat.Descriptor) map[string]string {
	selected := map[string]string{}
	for name, value := range f.private {
		if d.HasOption(name) {
			selected[name] = value
			f.privateName[name] = true
		}
	}
	return selected
}

// checkPrivate returns an error if a private option is not for one of the components of the file.
func (f *fileOptions) checkPrivate() error {
	for name := range f.private {
		if !f.privateName[name] {
			return fmt.Errorf("option %s not found", name)
		}
	}
	return nil
}

// commandLine is the result of [parseArguments].
type commandLine struct {
	input, output *fileOptions
	overwrite     bool
	level         logLevel
	show          string // The name of a list to show, or empty.
}

// option describes an option of the command.
type option struct {
	hasValue bool
	set      func(c *commandLine, f *fileOptions, stream, value string) error
}

// flag makes an option without a value.
//
// Parameters:
//   - set: the function that changes the options.
func flag(set func(c *commandLine, f *fileOptions)) option {
	return option{set: func(c *commandLine, f *fileOptions, _, _ string) error {
		set(c, f)
		return nil
	}}
}

// duration makes an option that has a time as its value.
//
// Parameters:
//   - field: a function that returns the field for the time.
func duration(field func(f *fileOptions) *int64) option {
	return option{true, func(_ *commandLine, f *fileOptions, _, value string) (err error) {
		*field(f), err = avutil.ParseDuration(value)
		return err
	}}
}

// media makes an option for the format of audio or video.
//
// Parameters:
//   - name: the usual name of the option.
func media(name string) option {
	return option{true, func(_ *commandLine, f *fileOptions, _, value string) error {
		f.media[name] = value
		return nil
	}}
}

// codec makes an option that selects a codec.
//
// Parameters:
//   - streams: the types of streams, or empty if the user gives the type after the name of the option.
func codec(streams string) option {
	return option{true, func(_ *commandLine, f *fileOptions, stream, value string) error {
		return forStreams(streams+stream, func(t string) { f.codecs[t] = value })
	}}
}

// show makes an option that shows a list and stops the program.
//
// Parameters:
//   - name: the name of the list.
func show(name string) option {
	return flag(func(c *commandLine, _ *fileOptions) { c.show = name })
}

// options contains all options that are not private options of a component. It gets its contents in init,
// because the help text uses it.
var options map[string]option

func init() {
	ignore := flag(func(*commandLine, *fileOptions) {})
	bitExact := option{true, func(_ *commandLine, f *fileOptions, _, value string) error {
		// The usual value is "+bitexact". The other flags have no effect on the formats of this version.
		for name := range strings.FieldsFuncSeq(value, func(c rune) bool { return c == '+' }) {
			if name != "bitexact" {
				return fmt.Errorf("flag %q: %w", name, avutil.ErrUnsupported)
			}
			f.bitExact = true
		}
		return nil
	}}
	level := option{true, func(c *commandLine, _ *fileOptions, _, value string) (err error) {
		c.level, err = parseLogLevel(value)
		return err
	}}
	options = map[string]option{
		"y":           flag(func(c *commandLine, _ *fileOptions) { c.overwrite = true }),
		"n":           flag(func(c *commandLine, _ *fileOptions) { c.overwrite = false }),
		"hide_banner": ignore,
		"nostdin":     ignore,
		"stats":       ignore,
		"nostats":     ignore,
		"v":           level,
		"loglevel":    level,

		"h":         show("help"),
		"help":      show("help"),
		"version":   show("version"),
		"formats":   show("formats"),
		"muxers":    show("muxers"),
		"demuxers":  show("demuxers"),
		"encoders":  show("encoders"),
		"decoders":  show("decoders"),
		"protocols": show("protocols"),
		"pix_fmts":  show("pix_fmts"),

		"f": {true, func(_ *commandLine, f *fileOptions, _, value string) error {
			f.format = value
			return nil
		}},
		"c":      codec(""),
		"codec":  codec(""),
		"acodec": codec("a"),
		"vcodec": codec("v"),
		"an":     flag(func(_ *commandLine, f *fileOptions) { f.disabled["a"] = true }),
		"vn":     flag(func(_ *commandLine, f *fileOptions) { f.disabled["v"] = true }),
		"ss":     duration(func(f *fileOptions) *int64 { return &f.start }),
		"t":      duration(func(f *fileOptions) *int64 { return &f.duration }),
		"to":     duration(func(f *fileOptions) *int64 { return &f.end }),
		"frames": {true, func(_ *commandLine, f *fileOptions, stream, value string) error {
			count, err := strconv.ParseInt(value, 10, 64)
			if err != nil || count < 0 {
				return fmt.Errorf("%q is not a number of frames", value)
			}
			return forStreams(stream, func(t string) { f.frames[t] = count })
		}},

		"ar":             media("ar"),
		"ac":             media("ac"),
		"ch_layout":      media("ch_layout"),
		"channel_layout": media("ch_layout"),
		"sample_fmt":     media("sample_fmt"),
		"s":              media("s"),
		"r":              media("r"),
		"pix_fmt":        media("pix_fmt"),

		"metadata": {true, func(_ *commandLine, f *fileOptions, _, value string) error {
			key, text, found := strings.Cut(value, "=")
			if !found || key == "" {
				return fmt.Errorf("%q does not have the form key=value", value)
			}
			f.metadata = append(f.metadata, [2]string{key, text})
			return nil
		}},
		"map_metadata": {true, func(_ *commandLine, f *fileOptions, _, value string) error {
			if value != "0" && value != "-1" {
				return fmt.Errorf("value %q: %w", value, avutil.ErrUnsupported)
			}
			f.dropInput = value == "-1"
			return nil
		}},
		"keep_metadata": {true, func(_ *commandLine, f *fileOptions, _, value string) error {
			f.keep = append(f.keep, value)
			return nil
		}},
		"bitexact": flag(func(_ *commandLine, f *fileOptions) { f.bitExact = true }),
		"fflags":   bitExact,
		"flags":    bitExact,
	}
}

// forStreams calls a function for each type of stream that a stream specifier selects.
//
// Parameters:
//   - specifier: the text after the colon in the name of an option, such as "a", "v:0" or an empty text.
//   - set: the function. It gets "a" or "v".
func forStreams(specifier string, set func(t string)) error {
	switch strings.TrimSuffix(specifier, ":0") {
	case "", "0":
		set("a")
		set("v")
	case "a":
		set("a")
	case "v":
		set("v")
	default:
		return fmt.Errorf("stream specifier %q: %w", specifier, avutil.ErrUnsupported)
	}
	return nil
}

// isPrivate tells if a component has a private option.
//
// Parameters:
//   - name: the name of the option.
func isPrivate(name string) bool {
	for d := range avformat.Demuxers() {
		if d.HasOption(name) {
			return true
		}
	}
	for m := range avformat.Muxers() {
		if m.HasOption(name) {
			return true
		}
	}
	return false
}

// parseArguments reads the arguments of the command. The options before a file name are for that file.
//
// Parameters:
//   - arguments: the arguments without the name of the program.
func parseArguments(arguments []string) (*commandLine, error) {
	c := &commandLine{level: logInfo}
	f := newFileOptions()
	for i := 0; i < len(arguments); i++ {
		argument := arguments[i]
		if len(argument) < 2 || argument[0] != '-' {
			if c.output != nil {
				return nil, fmt.Errorf("more than one output file: %w", avutil.ErrUnsupported)
			}
			f.path = argument
			c.output, f = f, newFileOptions()
			continue
		}
		// value returns the next argument.
		value := func() (string, error) {
			i++
			if i == len(arguments) {
				return "", fmt.Errorf("missing argument for option '%s'", argument[1:])
			}
			return arguments[i], nil
		}
		if argument == "-i" {
			if c.input != nil {
				return nil, fmt.Errorf("more than one input file: %w", avutil.ErrUnsupported)
			}
			path, err := value()
			if err != nil {
				return nil, err
			}
			f.path = path
			c.input, f = f, newFileOptions()
			continue
		}

		name, stream, _ := strings.Cut(argument[1:], ":")
		o, known := options[name]
		if !known {
			if !isPrivate(name) {
				return nil, fmt.Errorf("unrecognized option '%s'. This version has only some of the FFmpeg options; -h shows them", name)
			}
			text, err := value()
			if err != nil {
				return nil, err
			}
			f.private[name] = text
			continue
		}
		var text string
		if o.hasValue {
			var err error
			if text, err = value(); err != nil {
				return nil, err
			}
		}
		if err := o.set(c, f, stream, text); err != nil {
			return nil, fmt.Errorf("option -%s: %w", name, err)
		}
	}
	if c.show != "" {
		return c, nil
	}
	if c.input == nil {
		return nil, errors.New("no input file; -h shows how to use the command")
	}
	if c.output == nil {
		return nil, errors.New("at least one output file must be specified")
	}
	return c, nil
}
