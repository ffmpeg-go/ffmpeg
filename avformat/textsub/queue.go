// Lists of subtitles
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

// Ported to Go from libavformat/subtitles.c in FFmpeg 9.1.

// Package textsub contains the demuxers and the muxers for files with text subtitles.
//
// The files are small, and the subtitles can be in an incorrect order. Thus a demuxer reads the full file, and puts the
// subtitles into the order of time.
package textsub

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the time bases of the formats.
var (
	milliseconds = avutil.Rational{Num: 1, Den: 1000}
	centiseconds = avutil.Rational{Num: 1, Den: 100}
	deciseconds  = avutil.Rational{Num: 1, Den: 10}
)

// queue is a demuxer that has all subtitles of its file in memory.
type queue struct {
	subtitles []avcodec.Packet
	next      int
}

// add adds a subtitle.
//
// Parameters:
//   - text: the text. The function makes a copy.
//   - position: the position in the file.
//   - start, duration: the times. A negative duration is not known.
//
// The result is valid until the next call.
func (q *queue) add(text []byte, position, start, duration int64) *avcodec.Packet {
	q.subtitles = append(q.subtitles, avcodec.Packet{
		Data: bytes.Clone(text), PTS: start, DTS: start, Duration: duration, Position: position, Key: true,
	})
	return &q.subtitles[len(q.subtitles)-1]
}

// extend adds text to the last subtitle. If there is no subtitle, the function adds a subtitle that starts at zero.
//
// Parameters:
//   - text: the text.
//
// The result is valid until the next call.
func (q *queue) extend(text []byte) *avcodec.Packet {
	if len(q.subtitles) == 0 {
		return q.add(text, -1, 0, 0)
	}
	last := &q.subtitles[len(q.subtitles)-1]
	last.Data = append(last.Data, text...)
	return last
}

// cText returns the bytes before the first zero byte, which is the end of a text in C.
//
// Parameters:
//   - data: the bytes.
func cText(data []byte) []byte {
	text, _, _ := bytes.Cut(data, []byte{0})
	return text
}

// hasPrefixFold tells if a text starts with a prefix. The case is not important.
//
// Parameters:
//   - text: the text.
//   - prefix: the prefix.
func hasPrefixFold(text []byte, prefix string) bool {
	return len(text) >= len(prefix) && strings.EqualFold(string(text[:len(prefix)]), prefix)
}

// complete prepares the queue for the output. It also removes a subtitle that is equal to the subtitle before it. As in FFmpeg,
// it compares only the text before the first zero byte.
//
// Parameters:
//   - in: gets a warning if there are such subtitles.
func (q *queue) complete(in *avformat.Input) {
	q.sort(byTime)
	before := len(q.subtitles)
	q.subtitles = slices.CompactFunc(q.subtitles, func(a, b avcodec.Packet) bool {
		return a.PTS == b.PTS && a.Duration == b.Duration && a.Stream == b.Stream && bytes.Equal(cText(a.Data), cText(b.Data))
	})
	if removed := before - len(q.subtitles); removed > 0 {
		in.Warn(fmt.Sprintf("Dropping %d duplicated subtitle events", removed))
	}
}

// byTime compares the times of two subtitles, and then their positions.
//
// Parameters:
//   - a, b: the subtitles.
func byTime(a, b avcodec.Packet) int {
	return cmp.Or(cmp.Compare(a.PTS, b.PTS), cmp.Compare(a.Position, b.Position))
}

// sort puts the subtitles into order, and calculates the durations that are not known.
//
// Parameters:
//   - compare: the function that compares two subtitles.
func (q *queue) sort(compare func(a, b avcodec.Packet) int) {
	slices.SortStableFunc(q.subtitles, compare)
	for i := range q.subtitles[:max(len(q.subtitles)-1, 0)] {
		s := &q.subtitles[i]
		if difference := q.subtitles[i+1].PTS - s.PTS; s.Duration < 0 && difference >= 0 {
			s.Duration = difference
		}
	}
}

// ReadPacket implements [avformat.Demuxer].
func (q *queue) ReadPacket(p *avcodec.Packet) error {
	if q.next == len(q.subtitles) {
		return io.EOF
	}
	*p = *q.subtitles[q.next].Share()
	p.DTS = p.PTS // A demuxer can change the time after it adds the subtitle.
	q.next++
	return nil
}

// errNoSubtitle is the error if there is no subtitle in the range of a seek.
var errNoSubtitle = errors.New("no subtitle has a time in the range")

// SeekRange implements [avformat.RangeSeeker].
func (q *queue) SeekRange(s *avformat.Stream, low, time, high int64, flags avformat.SeekFlags) error {
	if flags&avformat.SeekByte != 0 {
		return avutil.ErrUnsupported
	}
	if len(q.subtitles) == 0 {
		return errNoSubtitle
	}
	// of tells if a subtitle belongs to the stream.
	of := func(i int) bool { return s == nil || q.subtitles[i].Stream == s.Index }
	found := q.search(time)
	for i := found; i < len(q.subtitles) && q.subtitles[i].PTS < low; i++ {
		if of(i) {
			found = i
		}
	}
	for i := found; i > 0 && q.subtitles[i].PTS > high; i-- {
		if of(i) {
			found = i
		}
	}
	selected := q.subtitles[found].PTS
	if selected < low || selected > high {
		return errNoSubtitle
	}
	// A subtitle before this one can still be on the screen.
	for i := found - 1; i >= 0; i-- {
		before := &q.subtitles[i]
		if before.Duration <= 0 || !of(i) {
			continue
		}
		if before.PTS < low || before.PTS <= selected-before.Duration {
			break
		}
		found = i
	}
	if s == nil {
		for found > 0 && q.subtitles[found-1].PTS == q.subtitles[found].PTS {
			found--
		}
	}
	q.next = found
	return nil
}

// search returns the position of a subtitle near a time. The list must not be empty.
//
// Parameters:
//   - time: the time.
func (q *queue) search(time int64) int {
	first, last := 0, len(q.subtitles)-1
	for last-first > 1 {
		if middle := (first + last) / 2; q.subtitles[middle].PTS <= time {
			first = middle
		} else {
			last = middle
		}
	}
	return first
}

// addStream adds the stream of a file.
//
// Parameters:
//   - in: the input.
//   - id: the codec.
//   - base: the time base.
func addStream(in *avformat.Input, id avcodec.ID, base avutil.Rational) *avformat.Stream {
	return in.AddStream(avcodec.Parameters{Type: avcodec.Subtitle, ID: id}, base)
}

// addLine adds a line of text to the last subtitle, or starts a new subtitle.
//
// Parameters:
//   - line: the line without its line break.
//   - continues: the line is a part of the last subtitle. The function ignores the other parameters.
//   - position, start, duration: refer to [queue.add].
func (q *queue) addLine(line []byte, continues bool, position, start, duration int64) {
	if continues {
		q.extend([]byte{'\n'})
		q.extend(line)
	} else {
		q.add(line, position, start, duration)
	}
}
