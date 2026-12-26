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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// streamList is the list from which a [StreamSpecifier] selects streams.
type streamList int

const (
	listAll             streamList = iota // All streams of the file.
	listProgram                           // The streams of a program.
	listIdentifier                        // The streams with an identifier.
	listGroup                             // The streams of the group with a number.
	listGroupIdentifier                   // The streams of the group with an identifier.
)

// StreamSpecifier selects streams of a file. The text after the colon in "-c:a:1" is a stream specifier.
type StreamSpecifier struct {
	index       int // The number of the stream in the streams that satisfy the other conditions, or -1 for all.
	kind        avcodec.MediaType
	noPictures  bool // Do not select a stream that is only one picture.
	usable      bool // Only streams with a known format.
	disposition avformat.Disposition
	list        streamList
	number      int64  // The number of the program or the group, or the identifier of the stream or the group.
	key, value  string // The stream has this metadata. An empty value permits all values.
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
	hasKind := false
	// readList reads the number of a list of streams.
	readList := func(list streamList, text string) (rest string, err error) {
		if s.list != listAll {
			return "", errRepeated
		}
		s.list = list
		s.number, rest, err = LeadingNumber(text)
		return rest, err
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
		case streamKinds[first] != avcodec.Unknown && !isAlphanumeric(next):
			if hasKind {
				return s, "", errRepeated
			}
			hasKind = true
			s.kind, s.noPictures = streamKinds[first], first == 'V'
			text = text[1:]
		case first == 'g' && next == ':':
			list := listGroup
			number := strings.TrimPrefix(strings.TrimPrefix(text[2:], "#"), "i:")
			if len(number) != len(text)-2 {
				list = listGroupIdentifier
			}
			if text, err = readList(list, number); err != nil {
				return s, "", err
			}
		case first == 'p' && next == ':':
			if text, err = readList(listProgram, text[2:]); err != nil {
				return s, "", err
			}
		case strings.HasPrefix(text, "disp:"):
			if s.disposition != 0 {
				return s, "", errRepeated
			}
			text = text[5:]
			after := strings.TrimLeftFunc(text, func(c rune) bool { return c == '_' || c == '+' || c < 128 && isAlphanumeric(byte(c)) })
			if s.disposition, err = avformat.ParseDisposition(text[:len(text)-len(after)], 0); err != nil {
				return s, "", err
			}
			text = after
		case first == '#' || first == 'i' && next == ':':
			rest, err = readList(listIdentifier, strings.TrimPrefix(strings.TrimPrefix(text, "#"), "i:"))
			return s, strings.TrimPrefix(rest, ":"), err
		case first == 'm' && next == ':':
			s.key, rest = avutil.NextToken(text[2:], ":")
			if strings.HasPrefix(rest, ":") {
				s.value, rest = avutil.NextToken(rest[1:], ":")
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

// streamKinds gives the letter of each type of stream.
var streamKinds = map[byte]avcodec.MediaType{
	'v': avcodec.Video, 'V': avcodec.Video, 'a': avcodec.Audio, 's': avcodec.Subtitle, 'd': avcodec.Data, 't': avcodec.Attachment,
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

// IsKind tells if the specifier is only the letter of a type, such as "s".
//
// Parameters:
//   - kind: the type.
func (s *StreamSpecifier) IsKind(kind avcodec.MediaType) bool {
	return *s == StreamSpecifier{index: -1, kind: kind}
}

// Matches tells if the specifier selects a stream.
//
// Parameters:
//   - file: the contents of the file.
//   - stream: the position of the stream.
func (s *StreamSpecifier) Matches(file *avformat.Contents, stream int) bool {
	if s.index < 0 && (s.list == listAll || s.list == listIdentifier) {
		return s.accepts(file.Streams[stream])
	}
	before := 0
	for _, i := range s.candidates(file) {
		if !s.accepts(file.Streams[i]) {
			continue
		}
		if i == stream {
			return s.index < 0 || s.index == before
		}
		before++
	}
	return false
}

// HasGroup tells if the file contains the group that the specifier names. It is true if the specifier does not name a group.
//
// Parameters:
//   - file: the contents of the file.
func (s *StreamSpecifier) HasGroup(file *avformat.Contents) bool {
	return s.list != listGroup && s.list != listGroupIdentifier || s.group(file) != nil
}

// group returns the group that the specifier names, or nil if the file does not contain it.
//
// Parameters:
//   - file: the contents of the file.
func (s *StreamSpecifier) group(file *avformat.Contents) *avformat.StreamGroup {
	for i, g := range file.Groups {
		if s.list == listGroup && int64(i) == s.number || s.list == listGroupIdentifier && int64(g.Code) == s.number {
			return g
		}
	}
	return nil
}

// candidates returns the positions of the streams in the list of the specifier.
//
// Parameters:
//   - file: the contents of the file.
func (s *StreamSpecifier) candidates(file *avformat.Contents) []int {
	switch s.list {
	case listProgram:
		for _, p := range file.Programs {
			if int64(p.Code) == s.number {
				return p.Streams
			}
		}
		return nil
	case listGroup, listGroupIdentifier:
		if g := s.group(file); g != nil {
			return g.Streams()
		}
		return nil
	}
	all := make([]int, len(file.Streams))
	for i := range all {
		all[i] = i
	}
	return all
}

// accepts tells if a stream satisfies all conditions but the number, the program and the group.
//
// Parameters:
//   - stream: the stream.
func (s *StreamSpecifier) accepts(stream *avformat.Stream) bool {
	switch {
	case s.list == listIdentifier && s.number != int64(stream.Code):
		return false
	case s.kind != avcodec.Unknown && s.kind != stream.Type || s.noPictures && stream.Attached():
		return false
	case stream.Disposition&s.disposition != s.disposition:
		return false
	}
	if s.key != "" {
		value, found := stream.Metadata.Get(s.key)
		if !found || s.value != "" && s.value != value {
			return false
		}
	}
	if !s.usable {
		return true
	}
	switch stream.Type {
	case avcodec.Audio:
		return stream.SampleRate > 0 && stream.Layout.Channels > 0 && stream.SampleFormat != avutil.SampleNone
	case avcodec.Video:
		return stream.Width > 0 && stream.Height > 0 && stream.PixelFormat != avutil.PixelNone
	}
	return stream.Type != avcodec.Unknown
}
