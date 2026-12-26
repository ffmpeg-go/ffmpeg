// Subtitle files with tags: SAMI and RealText
// Copyright (c) 2012 Clément Bœsch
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

// Ported to Go from libavformat/samidec.c, libavformat/realtextdec.c and libavformat/subtitles.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

func init() {
	register("sami", "SAMI subtitle format", []string{"smi", "sami"}, probeSAMI, openSAMI)
	register("realtext", "RealText subtitle format", []string{"rt"}, probeRealText, openRealText)
}

// tagReader divides a text into tags and the text between them.
type tagReader struct {
	*textReader
	next byte // The first byte of the next part, or zero if the program did not read it.
}

// part returns the next tag, or the text before the next tag. The result is empty at the end of the file.
//
// Parameters:
//   - part: the memory for the result.
//
// The second result is the position of the part in the file.
func (r *tagReader) part(part []byte) ([]byte, int64) {
	part = part[:0]
	position := r.position()
	c := r.next
	if c == 0 {
		c = r.read()
	} else {
		position--
	}
	if c == 0 {
		return part, position
	}
	isTag, end := c == '<', byte('<')
	if isTag {
		end = '>'
	}
	for {
		part = append(part, c)
		if c = r.read(); c == end || c == 0 {
			break
		}
	}
	if r.next = c; isTag {
		part, r.next = append(part, '>'), 0 // The tag also gets its end if the file has no more bytes.
	}
	return part, position
}

// attribute returns the text after the name of an attribute, without the quotation mark at its start. The result found is false
// if the tag does not have the attribute.
//
// Parameters:
//   - tag: the tag.
//   - name: the name.
func attribute(tag []byte, name string) (value string, found bool) {
	const spaces = " \t\n\v\f\r"
	quoted := false
	for i := 0; i < len(tag); i++ {
		if c := tag[i]; c == '"' {
			quoted = !quoted
		} else if quoted || bytes.IndexByte([]byte(spaces), c) < 0 {
			continue
		} else {
			tag = bytes.TrimLeft(tag[i:], spaces)
			i = -1
			if hasPrefixFold(tag, name+"=") {
				return string(bytes.TrimPrefix(tag[len(name)+1:], []byte{'"'})), true
			}
		}
	}
	return "", false
}

// probeSAMI is the Probe function for SAMI.
//
// Parameters:
//   - start: the first bytes of the file.
func probeSAMI(start []byte) int {
	if r := newProbeReader(start); startsWith(r, "<SAMI>", false) {
		return avformat.ProbeScoreMax
	}
	return 0
}

// startsWith tells if the next characters agree with a text.
//
// Parameters:
//   - r: the reader.
//   - text: the text, in small letters if fold is true.
//   - fold: the case is not important.
func startsWith(r *textReader, text string, fold bool) bool {
	for i := range len(text) {
		c := r.read()
		if fold && c >= 'A' && c <= 'Z' {
			c |= 0x20
		}
		if c != text[i] {
			return false
		}
	}
	return true
}

// openSAMI reads a SAMI file. A packet has all tags and the text from one SYNC tag to the next SYNC tag. The part of the file
// before the first SYNC tag is the extradata.
//
// Parameters:
//   - in: the input.
func openSAMI(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	s := addStream(in, "sami", milliseconds)
	q := &queue{}
	r := tagReader{textReader: newTextReader(in.Reader)}
	header := []byte{}
	started := false
	var part []byte
	for !r.atEnd() {
		var position int64
		part, position = r.part(part)
		if len(part) == 0 || hasPrefixFold(part, "</BODY") {
			break
		}
		switch isEvent := hasPrefixFold(part, "<SYNC"); {
		case isEvent:
			started = true
			value, _ := attribute(part, "Start")
			start, _, _ := cscan.Cut(value)
			if start <= math.MinInt64/2 || start >= math.MaxInt64/2 {
				return nil, fmt.Errorf("sami: the time %d: %w", start, avutil.ErrUnsupported)
			}
			q.add(part, position, start, -1)
		case started:
			q.extend(part)
		default:
			header = append(header, part...)
		}
	}
	s.Extradata = header
	q.complete(in)
	return q, nil
}

// probeRealText is the Probe function for RealText.
//
// Parameters:
//   - start: the first bytes of the file.
func probeRealText(start []byte) int {
	if r := newProbeReader(start); startsWith(r, "<window", true) {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// realTextTime reads a time, such as "1:02:03.45", "2:03.4" or "12". The fraction is a number of centiseconds.
//
// Parameters:
//   - text: the time.
func realTextTime(text string) int64 {
	var a, b, c, d int
	var clock [4]int
	switch {
	case cscan.Scan(text, "%u:%u:%u.%u", &a, &b, &c, &d) == 4:
		clock = [4]int{a, b, c, d}
	case cscan.Scan(text, "%u:%u:%u", &a, &b, &c) == 3:
		clock = [4]int{a, b, c, 0}
	case cscan.Scan(text, "%u:%u.%u", &a, &b, &c) == 3:
		clock = [4]int{0, a, b, c}
	case cscan.Scan(text, "%u:%u", &a, &b) == 2:
		clock = [4]int{0, a, b, 0}
	case cscan.Scan(text, "%u.%u", &a, &b) == 2:
		clock = [4]int{0, 0, a, b}
	default:
		seconds, _, _ := cscan.Cut(text)
		return seconds * 100
	}
	for i := range clock { // As in FFmpeg, the parts have 32 bits and a sign.
		clock[i] = int(int32(clock[i]))
	}
	return clockTime(clock, 100)
}

// openRealText reads a RealText file. A packet has all tags and the text from one TIME tag to the next TIME tag. The WINDOW tag is
// the extradata.
//
// Parameters:
//   - in: the input.
func openRealText(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	s := addStream(in, "realtext", centiseconds)
	q := &queue{}
	r := tagReader{textReader: newTextReader(in.Reader)}
	usual := realTextTime("60") // The duration of a subtitle without an end.
	var part []byte
	for !r.atEnd() {
		var position int64
		if part, position = r.part(part); len(part) == 0 {
			break
		}
		switch {
		case hasPrefixFold(part, "<window"):
			if s.Extradata != nil {
				return nil, fmt.Errorf("realtext: more than one window: %w", avutil.ErrInvalidData)
			}
			if duration, found := attribute(part, "duration"); found {
				usual = realTextTime(duration)
			}
			s.Extradata = append(bytes.Clone(part), 0)
		case hasPrefixFold(part, "<time"):
			begin, _ := attribute(part, "begin")
			start, duration := realTextTime(begin), usual
			if value, found := attribute(part, "end"); found {
				if d := difference(start, realTextTime(value)); d > 0 {
					duration = d
				}
			}
			q.add(part, position, start, duration)
		default:
			q.extend(part)
		}
	}
	q.complete(in)
	return q, nil
}
