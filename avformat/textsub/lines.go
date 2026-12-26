// Subtitle files that have one subtitle in each line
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

// Ported to Go from libavformat/mpl2dec.c, libavformat/pjsdec.c, libavformat/stldec.c, libavformat/subviewer1dec.c and
// libavformat/vplayerdec.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"iter"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// lineEvent is the subtitle in a line.
type lineEvent struct {
	start, duration int64 // A negative duration is not known.
	text            string
}

// lineFormat is a format that has one subtitle in each line.
type lineFormat struct {
	name, longName string
	extensions     []string
	base           avutil.Rational
	hasMark        bool // The file can start with a byte order mark.
	probe          func(start []byte) int
	parse          func(line string) (e lineEvent, ok bool) // The result ok is false if the line has no subtitle.
}

func init() {
	for _, f := range []lineFormat{
		{"mpl2", "MPL2 subtitles", []string{"txt", "mpl2"}, deciseconds, true, probeMPL2, parseMPL2},
		{"pjs", "PJS (Phoenix Japanimation Society) subtitles", []string{"pjs"}, deciseconds, false, probePJS, parsePJS},
		{"stl", "Spruce subtitle format", []string{"stl"}, centiseconds, false, probeSpruce, parseSpruce},
		{"vplayer", "VPlayer subtitles", []string{"txt"}, centiseconds, false, probeVPlayer, parseVPlayer},
	} {
		register(f.name, f.longName, f.extensions, f.probe, f.open)
	}
	register("subviewer1", "SubViewer v1 subtitle format", []string{"sub"}, probeSubViewer1, openSubViewer1)
}

// register adds a demuxer to the list of demuxers.
//
// Parameters:
//   - name, longName: the names of the format.
//   - extensions: the ends of the file names, or nil.
//   - probe, open: the functions of the demuxer.
//   - options: the names of the options.
func register(name, longName string, extensions []string, probe func([]byte) int, open openFunc, options ...string) {
	avformat.RegisterDemuxer(&avformat.DemuxerDescriptor{
		Descriptor: avformat.Descriptor{Name: name, LongName: longName, Extensions: extensions, Options: options}, Probe: probe, Open: open,
	})
}

// openFunc is the Open function of a demuxer.
type openFunc = func(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error)

// open reads a file.
//
// Parameters:
//   - in: the input.
func (f lineFormat) open(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	addStream(in, avcodec.ID(f.name), f.base)
	q := &queue{}
	if f.hasMark {
		skipMark(in.Reader)
	}
	for position, line := range lines(in.Reader, longestLine) {
		if e, ok := f.parse(string(trimBreak(line))); ok {
			q.add([]byte(e.text), position, e.start, e.duration)
		}
	}
	q.complete(in)
	return q, nil
}

// lines returns the lines of a file and their positions. It stops at the end of the file, or at a line that starts with a zero
// byte. A line is valid until the next one, and it has one character of its line break.
//
// Parameters:
//   - in: the file.
//   - most: the largest number of bytes in a line. The function ignores the bytes after them.
func lines(in *avformat.Reader, most int) iter.Seq2[int64, []byte] {
	return func(yield func(int64, []byte) bool) {
		var line []byte
		for {
			position := in.Tell()
			if line = readLine(in, line, most); len(line) == 0 || !yield(position, line) {
				return
			}
		}
	}
}

// skipMark goes to the first byte after the byte order mark at the start of a file, if there is one.
//
// Parameters:
//   - in: the file.
func skipMark(in *avformat.Reader) {
	if string(in.Peek(len(byteOrderMark))) == byteOrderMark {
		in.Next(len(byteOrderMark))
	}
}

// byteOrderMark is the mark for UTF-8.
const byteOrderMark = "\uFEFF"

// readLine reads a line with one character of its line break. The function ignores the end of a line that is too long. The result
// is empty at the end of the file.
//
// Parameters:
//   - in: the file.
//   - line: the memory for the line.
//   - most: the largest number of bytes in the result.
func readLine(in *avformat.Reader, line []byte, most int) []byte {
	line = line[:0]
	for {
		c := in.Byte()
		if c == 0 {
			return line
		}
		if len(line) < most {
			line = append(line, c)
		}
		if c == '\r' {
			if next := in.Peek(1); len(next) > 0 && next[0] == '\n' {
				in.Byte()
			}
		}
		if isLineBreak(c) {
			return line
		}
	}
}

// trimBreak removes the line break from a line.
//
// Parameters:
//   - line: the line.
func trimBreak(line []byte) []byte { return bytes.TrimRight(line, "\r\n") }

// probeMPL2 is the Probe function for MPL2. The first two lines must have the times.
//
// Parameters:
//   - start: the first bytes of the file.
func probeMPL2(start []byte) int {
	text := string(bytes.TrimPrefix(start, []byte(byteOrderMark)))
	for range 2 {
		if _, ok := parseMPL2(text); !ok {
			return 0
		}
		_, rest := cutLine([]byte(text))
		if text = string(rest); text == "" {
			return 0
		}
	}
	return avformat.ProbeScoreMax
}

// parseMPL2 reads a line of an MPL2 file. The end of the subtitle can be empty.
//
// Parameters:
//   - line: the line.
func parseMPL2(line string) (e lineEvent, ok bool) {
	var start, end int64
	var c byte
	size := 0
	duration := int64(-1)
	if cscan.Scan(line, "[%d][]%c%n", &start, &c, &size) < 2 {
		if cscan.Scan(line, "[%d][%d]%c%n", &start, &end, &c, &size) < 3 {
			return e, false
		}
		duration = difference(start, end)
	}
	return lineEvent{start, duration, line[size-1:]}, true
}

// difference returns the duration between two times. It is -1 if it is negative, or too large for an integer.
//
// Parameters:
//   - start, end: the times.
func difference(start, end int64) int64 {
	if end < start || uint64(end)-uint64(start) > math.MaxInt64 {
		return -1
	}
	return end - start
}

// probePJS is the Probe function for PJS. A line has the times and a text in quotation marks.
//
// Parameters:
//   - start: the first bytes of the file.
func probePJS(start []byte) int {
	var from, to int64
	var c byte
	text := string(start)
	line, _, _ := strings.Cut(text, "\n")
	line, _, _ = strings.Cut(line, "\r")
	if cscan.Scan(text, "%d,%d,%c", &from, &to, &c) == 3 && strings.Count(line, `"`) >= 2 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// parsePJS reads a line of a PJS file.
//
// Parameters:
//   - line: the line.
func parsePJS(line string) (e lineEvent, ok bool) {
	var from, to int64
	if cscan.Scan(line, "%d,%d", &from, &to) != 2 || to < from || uint64(to-from) > math.MaxInt32 {
		return e, false
	}
	_, text, _ := strings.Cut(line, `"`)
	text, _, _ = strings.Cut(text, `"`)
	return lineEvent{from, to - from, text}, true
}

// probeSpruce is the Probe function for the Spruce format. The function ignores the comments and the commands.
//
// Parameters:
//   - start: the first bytes of the file.
func probeSpruce(start []byte) int {
	start = bytes.TrimPrefix(start, []byte(byteOrderMark))
	for len(start) > 0 && (isLineBreak(start[0]) || start[0] == '$' || bytes.HasPrefix(start, []byte("//"))) {
		_, start = cutLine(start)
	}
	var c byte
	if cscan.Scan(string(start), "%*d:%*d:%*d:%*d , %*d:%*d:%*d:%*d , %c", &c) == 1 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// parseSpruce reads a line of a Spruce file.
//
// Parameters:
//   - line: the line.
func parseSpruce(line string) (e lineEvent, ok bool) {
	var from, to [4]int
	size := 0
	cscan.Scan(line, "%2d:%2d:%2d:%2d , %2d:%2d:%2d:%2d , %n",
		&from[0], &from[1], &from[2], &from[3], &to[0], &to[1], &to[2], &to[3], &size)
	if size == 0 {
		return e, false
	}
	start := clockTime(from, 100)
	return lineEvent{start, clockTime(to, 100) - start, line[size:]}, true
}

// vPlayerSeparators are the characters that can be between the time and the text of a VPlayer file.
const vPlayerSeparators = ": ="

// probeVPlayer is the Probe function for VPlayer.
//
// Parameters:
//   - start: the first bytes of the file.
func probeVPlayer(start []byte) int {
	var c byte
	text := string(start[:min(len(start), longestLine)])
	if (cscan.Scan(text, "%*3d:%*2d:%*2d.%*2d%c", &c) == 1 || cscan.Scan(text, "%*3d:%*2d:%*2d%c", &c) == 1) &&
		strings.IndexByte(vPlayerSeparators, c) >= 0 {
		return avformat.ProbeScoreMax
	}
	return 0
}

// parseVPlayer reads a line of a VPlayer file. The format has no durations.
//
// Parameters:
//   - line: the line.
func parseVPlayer(line string) (e lineEvent, ok bool) {
	var clock [4]int
	var c byte
	size := 0
	if cscan.Scan(line, "%d:%d:%d.%d%c%n", &clock[0], &clock[1], &clock[2], &clock[3], &c, &size) < 5 {
		clock[3] = 0
		if cscan.Scan(line, "%d:%d:%d%c%n", &clock[0], &clock[1], &clock[2], &c, &size) < 4 {
			return e, false
		}
	}
	if strings.IndexByte(vPlayerSeparators, c) < 0 {
		return e, false
	}
	return lineEvent{clockTime(clock, 100), -1, line[size:]}, true
}

// probeSubViewer1 is the Probe function for SubViewer 1.
//
// Parameters:
//   - start: the first bytes of the file.
func probeSubViewer1(start []byte) int {
	if bytes.Contains(start, []byte("******** START SCRIPT ********")) {
		return avformat.ProbeScoreExtension
	}
	return 0
}

// openSubViewer1 reads a SubViewer 1 file. A line with a time comes before each text. A time with an empty text is the end of the
// subtitle before it.
//
// Parameters:
//   - in: the input.
func openSubViewer1(in *avformat.Input, _ *avutil.Options) (avformat.Demuxer, error) {
	addStream(in, "subviewer1", avutil.Rational{Num: 1, Den: 1})
	q := &queue{}
	var line []byte
	delay := 0
	for {
		if line = readLine(in.Reader, line, longestLine); len(line) == 0 {
			break
		}
		if bytes.HasPrefix(line, []byte("[DELAY]")) {
			line = readLine(in.Reader, line, longestLine)
			cscan.Scan(string(line), "%d", &delay)
		}
		var clock [4]int
		if cscan.Scan(string(line), "[%d:%d:%d]", &clock[0], &clock[1], &clock[2]) != 3 {
			continue
		}
		position, start := in.Reader.Tell(), clockTime(clock, 1)+int64(delay)
		line = readLine(in.Reader, line, longestLine)
		if text := trimBreak(line); len(text) > 0 {
			// As in FFmpeg, the packet has a zero character instead of the line break.
			q.add(append(text, make([]byte, len(line)-len(text))...), position, start, -1)
		} else if last := len(q.subtitles) - 1; last >= 0 {
			q.subtitles[last].Duration = start - q.subtitles[last].PTS
		}
	}
	q.complete(in)
	return q, nil
}
