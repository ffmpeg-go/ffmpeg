// SubViewer files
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

// Ported to Go from libavformat/subviewerdec.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	longestSubViewer     = 2047
	subViewerInformation = "[INFORMATION]"
)

func init() {
	register("subviewer", "SubViewer subtitle format", []string{"sub"}, probeSubViewer, openSubViewer)
}

// probeSubViewer is the Probe function for SubViewer.
//
// Parameters:
//   - start: the first bytes of the file.
func probeSubViewer(start []byte) int {
	text := string(bytes.TrimPrefix(start, []byte(byteOrderMark)))
	var c byte
	if cscan.Scan(text, "%*u:%*u:%*u.%*u,%*u:%*u:%*u.%*u%c", &c) == 1 {
		return avformat.ProbeScoreExtension
	}
	if strings.HasPrefix(text, subViewerInformation) {
		return avformat.ProbeScoreMax / 3
	}
	return 0
}

// openSubViewer reads a SubViewer file. The file starts with a header that has the metadata. A line with the times comes before
// each text.
//
// Parameters:
//   - in: the input.
func openSubViewer(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	s := addStream(in, "subviewer", milliseconds)
	skipMark(in.Reader)
	q := &queue{}
	var header []byte
	start, duration := int64(avutil.NoTimestamp), int64(-1)
	inText := false // The last line was a part of a text.
	for _, full := range lines(in.Reader, longestSubViewer) {
		line := trimBreak(full)
		text := string(line)
		if strings.HasPrefix(text, "[") && !strings.HasPrefix(text, "[br]") {
			if s.Extradata != nil || isSubViewerStyle(text) {
				continue
			}
			header = append(append(header, line...), '\n')
			if strings.HasPrefix(text, "[END INFORMATION]") || strings.HasPrefix(text, "[SUBTITLE]") {
				s.Extradata = header
			} else if !strings.HasPrefix(text, subViewerInformation) {
				in.Metadata.Set(subViewerTag(text[1:]))
			}
			continue
		}
		if from, length, ok := parseSubViewerTimes(text); ok {
			start, duration, inText = from, length, false
			continue
		}
		if text == "" {
			continue
		}
		if start == avutil.NoTimestamp {
			return nil, fmt.Errorf("subviewer: a text without a time: %w", avutil.ErrInvalidData)
		}
		q.addLine(line, inText, 0, start, duration)
		inText = true
	}
	q.complete(in)
	return q, nil
}

// isSubViewerStyle tells if a line has the style of the subtitles after it. The port ignores such lines.
//
// Parameters:
//   - line: the line.
func isSubViewerStyle(line string) bool {
	for _, tag := range []string{"[COLF]", "[SIZE]", "[FONT]", "[STYLE]"} {
		if strings.Contains(line, tag) {
			return true
		}
	}
	return false
}

// subViewerTag reads a metadata tag of the header, such as "[TITLE]My film".
//
// Parameters:
//   - line: the line without the first bracket.
func subViewerTag(line string) (key, value string) {
	const longestKey, longestValue = 30, 127
	size := strings.IndexByte(line, ']')
	if size < 0 {
		size = len(line)
	}
	size = min(size, longestKey)
	value = strings.TrimLeft(strings.TrimPrefix(line[size:], "]"), " ")
	value, _, _ = strings.Cut(value, "]")
	return lowerASCII(line[:size]), value[:min(len(value), longestValue)]
}

// lowerASCII changes the letters from A to Z to small letters. It does not change other bytes, thus the character set of the text
// is not important.
//
// Parameters:
//   - text: the text.
func lowerASCII(text string) string {
	result := []byte(text)
	for i, c := range result {
		if c >= 'A' && c <= 'Z' {
			result[i] = c | 0x20
		}
	}
	return string(result)
}

// parseSubViewerTimes reads the line with the times of a subtitle.
//
// Parameters:
//   - line: the line.
//
// The result ok is false if the line has no times.
func parseSubViewerTimes(line string) (start, duration int64, ok bool) {
	var from, to [4]int
	var first, last [2]int // The positions at the start and at the end of the two fractions.
	if cscan.Scan(line, "%u:%u:%u.%n%u%n,%u:%u:%u.%n%u%n", &from[0], &from[1], &from[2], &first[0], &from[3], &first[1],
		&to[0], &to[1], &to[2], &last[0], &to[3], &last[1]) != 8 {
		return 0, 0, false
	}
	units := [...]int{1: 100, 2: 10, 3: 1} // The number of milliseconds in the last digit of a fraction.
	digits, lastDigits := first[1]-first[0], last[1]-last[0]
	if digits >= len(units) || lastDigits >= len(units) {
		return 0, 0, false
	}
	for _, clock := range []*[4]int{&from, &to} { // As in FFmpeg, the parts have 32 bits and a sign.
		for i := range clock {
			clock[i] = int(int32(clock[i]))
		}
	}
	from[3], to[3] = int(int32(from[3]*units[digits])), int(int32(to[3]*units[lastDigits]))
	start = clockTime(from, 1000)
	return start, int64(int32(clockTime(to, 1000) - start)), true
}
