// Stream specifiers of the command line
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

// Ported to Go from fftools/cmdutils.c and fftools/ffmpeg_opt.c in FFmpeg 9.1.

// Package cmdutil contains the functions that the commands have in common.
package cmdutil

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// StreamSpecifier selects streams of a file. The text after the colon in "-c:a:1" is a stream specifier.
type StreamSpecifier struct {
	index  int // The number of the stream in the streams that satisfy the other conditions, or -1 for all.
	kind   avcodec.MediaType
	other  bool // The type of the stream is one that the program does not support yet.
	never  bool // The specifier is for a property that no stream has yet, such as a program or a tag.
	usable bool // Only streams with a known format.
	id     int64
	hasID  bool
}

// errRepeated shows that a specifier has two conditions of the same type.
var errRepeated = errors.New("the stream specifier has the same type of condition two times")

// ParseSpecifier reads a stream specifier.
//
// Parameters:
//   - text: the text. It can be empty.
//
// The rest is the text after the specifier.
func ParseSpecifier(text string) (s StreamSpecifier, rest string, err error) {
	s.index = -1
	hasKind, hasList := false, false
	// list reads the number that selects a list of streams.
	list := func(text string) (int64, string, error) {
		if hasList {
			return 0, "", errRepeated
		}
		hasList = true
		return LeadingNumber(text)
	}
	for text != "" {
		next := byte(0)
		if len(text) > 1 {
			next = text[1]
		}
		switch first := text[0]; {
		case first >= '0' && first <= '9':
			index, rest, err := LeadingNumber(text)
			s.index = int(index)
			return s, strings.TrimPrefix(rest, ":"), err
		case strings.IndexByte("vasdtV", first) >= 0 && !isAlphanumeric(next):
			if hasKind {
				return s, "", errRepeated
			}
			hasKind = true
			switch first {
			case 'v', 'V':
				s.kind = avcodec.Video
			case 'a':
				s.kind = avcodec.Audio
			default:
				s.other = true
			}
			text = text[1:]
		case (first == 'g' || first == 'p') && next == ':':
			s.never = true
			text = strings.TrimPrefix(strings.TrimPrefix(text[2:], "#"), "i:")
			if _, text, err = list(text); err != nil {
				return s, "", err
			}
		case strings.HasPrefix(text, "disp:"):
			s.never = true
			text = strings.TrimLeftFunc(text[5:], func(c rune) bool { return c == '_' || c == '+' || c < 128 && isAlphanumeric(byte(c)) })
		case first == '#' || first == 'i' && next == ':':
			s.id, rest, err = list(strings.TrimPrefix(strings.TrimPrefix(text, "#"), "i:"))
			s.hasID = true
			return s, strings.TrimPrefix(rest, ":"), err
		case first == 'm' && next == ':':
			s.never = true
			_, rest = avutil.NextToken(text[2:], ":")
			if strings.HasPrefix(rest, ":") {
				_, rest = avutil.NextToken(rest[1:], ":")
			}
			return s, strings.TrimPrefix(rest, ":"), nil
		case first == 'u' && (next == 0 || next == ':'):
			s.usable = true
			return s, strings.TrimPrefix(text[1:], ":"), nil
		default:
			return s, text, nil
		}
		text = strings.TrimPrefix(text, ":")
	}
	return s, "", nil
}

// isAlphanumeric tells if a character is an ASCII letter or a digit.
//
// Parameters:
//   - c: the character.
func isAlphanumeric(c byte) bool {
	return c >= '0' && c <= '9' || c|0x20 >= 'a' && c|0x20 <= 'z'
}

// LeadingNumber reads the number at the start of a text.
//
// Parameters:
//   - text: the text. The number can be hexadecimal, such as "0x100".
func LeadingNumber(text string) (number int64, rest string, err error) {
	end := 0
	if strings.HasPrefix(text, "0x") {
		end = 2
	} else if strings.HasPrefix(text, "-") {
		end = 1
	}
	for end < len(text) && (text[end] >= '0' && text[end] <= '9' || strings.HasPrefix(text, "0x") && isAlphanumeric(text[end])) {
		end++
	}
	if number, err = strconv.ParseInt(text[:end], 0, 64); err != nil {
		return 0, text, fmt.Errorf("a number is necessary at %q", text)
	}
	return number, text[end:], nil
}

// Matches tells if the specifier selects a stream.
//
// Parameters:
//   - streams: the streams of the file.
//   - index: the number of the stream.
func (s *StreamSpecifier) Matches(streams []*avcodec.Parameters, index int) bool {
	if !s.accepts(streams[index]) {
		return false
	}
	if s.index < 0 {
		return true
	}
	before := 0
	for _, p := range streams[:index] {
		if s.accepts(p) {
			before++
		}
	}
	return before == s.index
}

// accepts tells if a stream satisfies all conditions but the number.
//
// Parameters:
//   - p: the format of the stream.
func (s *StreamSpecifier) accepts(p *avcodec.Parameters) bool {
	switch {
	case s.never || s.other || s.hasID && s.id != 0: // The identifier of each stream is zero in the present formats.
		return false
	case s.kind != avcodec.Unknown && s.kind != p.Type:
		return false
	case !s.usable:
		return true
	case p.Type == avcodec.Audio:
		return p.SampleRate > 0 && p.Layout.Channels > 0 && p.SampleFormat != avutil.SampleNone
	case p.Type == avcodec.Video:
		return p.Width > 0 && p.Height > 0 && p.PixelFormat != avutil.PixelNone
	}
	return false
}
