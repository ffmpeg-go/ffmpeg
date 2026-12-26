// The options of ffprobe
// Copyright (c) 2007-2010 Stefano Sabatini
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

// Ported to Go from fftools/ffprobe.c in FFmpeg 9.1.

package main

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/hash"
	"github.com/avsuite-go/ffmpeg/internal/cmdutil"
	"github.com/avsuite-go/ffmpeg/internal/textformat"
)

// commandLine is the result of [parseArguments].
type commandLine struct {
	input, output string  // Empty if the user did not give the file.
	shownInput    *string // The name of the input to show, or nil for its real name.
	list          string  // The name of a list to show, or empty.
	level         cmdutil.LogLevel

	format       string // The output format with its options.
	text         textformat.Options
	selection    selection
	bitExact     bool
	private      bool // Show the values that the decoders have for the user.
	showData     bool
	countFrames  bool
	countPackets bool
	analyze      bool
	banner       bool // This has no effect. The port shows no banner.
	streamInfo   bool // Read packets to find the properties of the streams that are not in the header.

	demuxer  *avformat.DemuxerDescriptor
	hints    map[string]string // The private options of the demuxers.
	codec    map[string]string // The options of the decoders.
	decoders map[avcodec.MediaType]*avcodec.DecoderDescriptor
	streams  *cmdutil.StreamSpecifier // It is nil for all streams.
	reads    []interval
}

// flags contains the options without a value. The prefix "no" sets a flag to false.
var flags = map[string]func(c *commandLine) *bool{
	"unit":               func(c *commandLine) *bool { return &c.text.Unit },
	"prefix":             func(c *commandLine) *bool { return &c.text.Prefix },
	"byte_binary_prefix": func(c *commandLine) *bool { return &c.text.BinaryPrefix },
	"sexagesimal":        func(c *commandLine) *bool { return &c.text.Sexagesimal },
	"show_data":          func(c *commandLine) *bool { return &c.showData },
	"count_frames":       func(c *commandLine) *bool { return &c.countFrames },
	"count_packets":      func(c *commandLine) *bool { return &c.countPackets },
	"analyze_frames":     func(c *commandLine) *bool { return &c.analyze },
	"bitexact":           func(c *commandLine) *bool { return &c.bitExact },
	"private":            func(c *commandLine) *bool { return &c.private },
	"show_private_data":  func(c *commandLine) *bool { return &c.private },
	"find_stream_info":   func(c *commandLine) *bool { return &c.streamInfo },
	"hide_banner":        func(c *commandLine) *bool { return &c.banner },
}

// shownSections contains the options without a value that select sections.
var shownSections = map[string][]string{
	"show_chapters": {"chapters"}, "show_error": {"error"}, "show_format": {"format"}, "show_frames": {"frames"},
	"show_library_versions": {"library_versions"}, "show_packets": {"packets"}, "show_pixel_formats": {"pixel_formats"},
	"show_program_version": {"program_version"}, "show_programs": {"programs"}, "show_stream_groups": {"stream_groups"},
	"show_streams": {"streams"}, "show_versions": {"program_version", "library_version"},
}

// values contains the options with a value.
var values = map[string]func(c *commandLine, value string) error{
	"f": func(c *commandLine, value string) (err error) {
		c.demuxer, err = avformat.DemuxerByName(value)
		return err
	},
	"i": (*commandLine).setInput,
	"o": func(c *commandLine, value string) error {
		if c.output != "" {
			return fmt.Errorf("Argument '%s' provided as output filename, but '%s' was already specified", value, c.output)
		}
		c.output = address(value)
		return nil
	},
	"print_filename": func(c *commandLine, value string) error { c.shownInput = &value; return nil },
	"output_format":  func(c *commandLine, value string) error { c.format = value; return nil },
	"v": func(c *commandLine, value string) (err error) {
		c.level, err = cmdutil.ParseLogLevel(value)
		return err
	},
	"select_streams": func(c *commandLine, value string) error {
		if strings.Contains(":"+value, ":disp:") {
			return errors.New("ffprobe cannot select streams by their disposition")
		}
		specifier, rest, err := cmdutil.ParseSpecifier(value)
		if err == nil && rest != "" {
			err = fmt.Errorf("Trailing garbage at the end of a stream specifier: %s", rest)
		}
		c.streams = &specifier
		return err
	},
	"data_dump_format": func(c *commandLine, value string) error {
		c.text.Base64 = value == "base64"
		if !c.text.Base64 && value != "xxd" {
			return fmt.Errorf("Unknown data dump format with name '%s'", value)
		}
		return nil
	},
	"show_data_hash": func(c *commandLine, value string) (err error) {
		c.text.Hash, err = hash.New(value)
		return err
	},
	"show_entries":         (*commandLine).showEntries,
	"show_optional_fields": (*commandLine).setOptional,
	"read_intervals":       (*commandLine).setIntervals,
	"show_log": func(*commandLine, string) error {
		return avutil.ErrUnsupported
	},
}

// aliases gives the full names of options that have more than one name.
var aliases = map[string]string{"of": "output_format", "print_format": "output_format", "loglevel": "v", "help": "h", "codec": "c"}

// address returns the address for a file name. The name "-" is the standard input or output.
//
// Parameters:
//   - name: the file name.
func address(name string) string {
	if name == "-" {
		return "fd:"
	}
	return name
}

// setInput stores the name of the input file.
//
// Parameters:
//   - name: the name.
func (c *commandLine) setInput(name string) error {
	if c.input != "" {
		return fmt.Errorf("Argument '%s' provided as input filename, but '%s' was already specified", name, c.input)
	}
	c.input = address(name)
	return nil
}

// setOptional reads the option -show_optional_fields.
//
// Parameters:
//   - value: a name or a number.
func (c *commandLine) setOptional(value string) error {
	names := map[string]textformat.Optional{
		"always": textformat.OptionalAlways, "never": textformat.OptionalNever, "auto": textformat.OptionalAuto,
		"1": textformat.OptionalAlways, "0": textformat.OptionalNever, "-1": textformat.OptionalAuto,
	}
	optional, found := names[strings.ToLower(value)]
	if !found {
		return fmt.Errorf("invalid value '%s'. The values are always, never and auto", value)
	}
	c.text.Optional = optional
	return nil
}

// showEntries reads the option -show_entries, which has the form SECTION=FIELD,FIELD:SECTION=FIELD. A section without
// fields selects all its contents.
//
// Parameters:
//   - text: the value.
func (c *commandLine) showEntries(text string) error {
	for text != "" {
		var name string
		var fields []string
		name, text = avutil.NextToken(text, "=:")
		if strings.HasPrefix(text, "=") {
			fields = []string{}
			for text = text[1:]; text != "" && text[0] != ':'; text = strings.TrimPrefix(text, ",") {
				var field string
				field, text = avutil.NextToken(text, ",:")
				fields = append(fields, field)
			}
		}
		if err := c.selection.addNamed(name, fields); err != nil {
			return err
		}
		text = strings.TrimPrefix(text, ":")
	}
	return nil
}

// setDecoder reads the option -c.
//
// Parameters:
//   - kind: the text after the colon, which starts with the letter of the type of stream.
//   - name: the name of the decoder.
func (c *commandLine) setDecoder(kind, name string) error {
	if kind == "" {
		return errors.New("no media specifier was specified. Use -c:a, -c:v, -c:s or -c:d")
	}
	types := map[byte]avcodec.MediaType{'a': avcodec.Audio, 'v': avcodec.Video, 's': avcodec.Subtitle, 'd': avcodec.Data}
	media, found := types[kind[0]]
	if !found {
		return fmt.Errorf("invalid media specifier '%s'. The specifiers are a, v, s and d", kind)
	}
	decoder, err := cmdutil.FindDecoder(name)
	if err != nil {
		return err
	}
	c.decoders[media] = decoder
	return nil
}

// interval is a part of the file to read. Its times are in microseconds.
type interval struct {
	start, end         int64 // They are avutil.NoTimestamp if the user did not give them.
	fromHere, duration bool  // The start or the end is relative to the last position.
	packets            bool  // The end is a number of packets.
}

// setIntervals reads the option -read_intervals. Each interval has the form [START|+START][%[END|+END|+#PACKETS]].
//
// Parameters:
//   - text: the intervals, with a comma between them.
func (c *commandLine) setIntervals(text string) error {
	c.reads = nil
	for part := range strings.SplitSeq(text, ",") {
		if part == "" {
			return errors.New("invalid empty interval specification")
		}
		i := interval{start: avutil.NoTimestamp, end: avutil.NoTimestamp}
		start, end, _ := strings.Cut(part, "%")
		var err error
		if start != "" {
			start, i.fromHere = strings.CutPrefix(start, "+")
			if i.start, err = avutil.ParseDuration(start); err != nil {
				return fmt.Errorf("invalid interval start: %w", err)
			}
		}
		if end != "" {
			if end, i.duration = strings.CutPrefix(end, "+"); i.duration {
				end, i.packets = strings.CutPrefix(end, "#")
			}
			if i.packets {
				i.end, err = strconv.ParseInt(end, 10, 64)
				if err == nil && i.end < 0 {
					err = fmt.Errorf("%d is negative", i.end)
				}
			} else {
				i.end, err = avutil.ParseDuration(end)
			}
			if err != nil {
				return fmt.Errorf("invalid interval end: %w", err)
			}
		}
		c.reads = append(c.reads, i)
	}
	return nil
}

// isInputOption tells if an option is a general option of the demuxers or a private option of one of them.
//
// Parameters:
//   - name: the name of the option.
func isInputOption(name string) bool {
	if slices.Contains(avformat.InputOptionNames, name) {
		return true
	}
	for d := range avformat.Demuxers() {
		if d.HasOption(name) {
			return true
		}
	}
	return false
}

// isCodecOption tells if an option is a general option of the codecs or a private option of a decoder.
//
// Parameters:
//   - name: the name of the option.
func isCodecOption(name string) bool {
	if slices.Contains(cmdutil.CommonCodecOptions, name) || slices.Contains(avcodec.SubtitleOptions, name) {
		return true
	}
	for d := range avcodec.Decoders() {
		if slices.Contains(d.Options, name) {
			return true
		}
	}
	return false
}

// parseArguments reads the arguments of the command.
//
// Parameters:
//   - arguments: the arguments without the name of the program.
func parseArguments(arguments []string) (*commandLine, error) {
	c := &commandLine{
		level: cmdutil.LogInfo, format: "default", selection: selection{}, hints: map[string]string{}, codec: map[string]string{},
		decoders: map[avcodec.MediaType]*avcodec.DecoderDescriptor{}, private: true, streamInfo: true,
	}
	c.text.Selected = c.selection.field
	onlyNames := false // The argument "--" occurred.
	for len(arguments) > 0 {
		argument := arguments[0]
		arguments = arguments[1:]
		if argument == "--" && !onlyNames {
			onlyNames = true
			continue
		}
		var err error
		if len(argument) < 2 || argument[0] != '-' || onlyNames {
			err = c.setInput(argument)
		} else {
			arguments, err = c.parseOption(argument[1:], arguments)
			if err != nil {
				err = fmt.Errorf("option '%s': %w", argument[1:], err)
			}
		}
		if err != nil || c.list != "" {
			return c, err
		}
	}
	return c, nil
}

// parseOption reads one option.
//
// Parameters:
//   - text: the option without "-".
//   - following: the arguments after the option.
//
// The result contains the arguments that the option does not use.
func (c *commandLine) parseOption(text string, following []string) ([]string, error) {
	name, specifier, _ := strings.Cut(text, ":")
	if full, isAlias := aliases[name]; isAlias {
		name = full
	}
	if name != "c" && specifier != "" {
		return nil, fmt.Errorf("the option does not accept the specifier %q", specifier)
	}
	if name == "h" || name == "sections" || slices.Contains(cmdutil.Lists, name) {
		c.list = name
		return following, nil
	}
	if name == "pretty" {
		c.text.Unit, c.text.Prefix, c.text.BinaryPrefix, c.text.Sexagesimal = true, true, true, true
		return following, nil
	}
	if flag := flags[name]; flag != nil {
		*flag(c) = true
		return following, nil
	}
	if flag := flags[strings.TrimPrefix(name, "no")]; flag != nil {
		*flag(c) = false
		return following, nil
	}
	if names, found := shownSections[name]; found {
		c.selection.addAll(names...)
		return following, nil
	}
	set := values[name]
	switch {
	case set != nil:
	case name == "c":
		set = func(c *commandLine, value string) error { return c.setDecoder(specifier, value) }
	case isInputOption(name) || isCodecOption(name) || avformat.IsProtocolOption(name):
		set = func(c *commandLine, value string) error {
			if !isCodecOption(name) || isInputOption(name) {
				c.hints[name] = value
			}
			if isCodecOption(name) {
				c.codec[name] = value
			}
			return nil
		}
	default:
		return nil, errors.New("unrecognized option. This version has only some of the FFmpeg options; -h shows them")
	}
	if len(following) == 0 {
		return nil, errors.New("the option needs a value")
	}
	return following[1:], set(c, following[0])
}
