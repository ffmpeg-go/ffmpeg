// WebVTT subtitles
// Copyright (c) 2012 Clément Bœsch
// Copyright (c) 2014 Aman Gupta <ffmpeg@tmm1.net>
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

// Ported to Go from libavcodec/webvttdec.c and libavcodec/webvttenc.c in FFmpeg 9.1.

package textsub

import (
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/ass"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

// webVTTEntities converts the characters that have a special meaning in WebVTT or in ASS.
var webVTTEntities = [...][2]string{
	{"{", `\{{}`}, {`\`, "\\\u2060"}, // Prevent ASS markup.
	{"&gt;", ">"}, {"&lt;", "<"},
	{"&lrm;", "\u200E"}, {"&rlm;", "\u200F"},
	{"&amp;", "&"}, {"&nbsp;", `\h`},
}

// webVTTTags gives the ASS markup for the start of each tag. The decoder ignores all other tags.
var webVTTTags = [...][2]string{
	{"i", `{\i1}`}, {"/i", `{\i0}`}, {"b", `{\b1}`}, {"/b", `{\b0}`}, {"u", `{\u1}`}, {"/u", `{\u0}`},
}

// milliseconds is the time base for the times in the text.
var milliseconds = avutil.Rational{Num: 1, Den: 1000}

// convertWebVTT is the [ass.Converter] for WebVTT.
//
// Parameters:
//   - p: the packet.
func convertWebVTT(p *avcodec.Packet) (text string, ok bool, err error) {
	if len(p.Data) == 0 {
		return "", false, nil
	}
	var start, end int64 // The function ignores all times in the text if the packet has no time.
	if p.PTS != avutil.NoTimestamp && p.TimeBase.Num != 0 {
		start = avutil.RescaleTime(p.PTS, p.TimeBase, milliseconds)
		end = start + avutil.RescaleTime(p.Duration, p.TimeBase, milliseconds)
	}
	c := cue{start: start, end: end, last: -1}
	c.read(ass.BeforeZero(string(p.Data)))
	return string(c.out), true, nil
}

// cue converts one WebVTT subtitle to ASS markup. Times in the text divide it into parts for karaoke.
type cue struct {
	out        []byte
	part       []byte // The text after the last time.
	start, end int64  // The times of the subtitle in milliseconds.
	last       int64  // The last time in the text, or -1.
	partStart  int64  // The start of the part in units of 10 milliseconds after the start of the subtitle.
}

// read converts the text of a subtitle.
//
// Parameters:
//   - text: the text.
func (c *cue) read(text string) {
	for text != "" {
		if text[0] == '<' {
			tag, rest, found := strings.Cut(text[1:], ">")
			if !found {
				break
			}
			text = rest
			if !c.readTime(tag) {
				c.replaceTag(tag)
				text = c.replaceEntity(text)
			}
			continue
		}
		if rest := c.replaceEntity(text); len(rest) < len(text) {
			text = rest
			continue
		}
		if text[0] == '\n' && len(text) > 1 {
			c.part = append(c.part, `\N`...)
		} else if text[0] != '\r' {
			c.part = append(c.part, text[0])
		}
		text = text[1:]
	}
	duration := int64(0)
	if c.last >= 0 {
		duration = (c.end-c.start+5)/10 - c.partStart
	}
	c.flush(duration)
}

// replaceTag adds the ASS markup for a tag.
//
// Parameters:
//   - tag: the tag without its brackets.
func (c *cue) replaceTag(tag string) {
	for _, known := range webVTTTags {
		if strings.HasPrefix(tag, known[0]) {
			c.part = append(c.part, known[1]...)
			return
		}
	}
}

// replaceEntity converts a special character at the start of the text. The result is the text after it.
//
// Parameters:
//   - text: the text.
func (c *cue) replaceEntity(text string) string {
	for _, entity := range webVTTEntities {
		if rest, found := strings.CutPrefix(text, entity[0]); found {
			c.part = append(c.part, entity[1]...)
			return rest
		}
	}
	return text
}

// flush adds the last part to the output.
//
// Parameters:
//   - duration: the duration in units of 10 milliseconds. If it is not positive, the part is not for karaoke.
func (c *cue) flush(duration int64) {
	if duration > 0 {
		c.out = append(c.out, `{\kf`...)
		c.out = strconv.AppendInt(c.out, duration, 10)
		c.out = append(c.out, '}')
	}
	c.out, c.part = append(c.out, c.part...), c.part[:0]
}

// readTime reads a tag with a time. The times must become larger, and they must be between the start and the end of the
// subtitle. The result is false if the tag is not such a time.
//
// Parameters:
//   - tag: the tag without its brackets.
func (c *cue) readTime(tag string) bool {
	if tag == "" || !isDigit(tag[0]) || strings.Trim(tag, "0123456789:.") != "" {
		return false
	}
	time := parseTime(tag)
	if time <= c.start || time >= c.end || c.last >= 0 && time <= c.last {
		return false
	}
	end := (time - c.start + 5) / 10
	c.flush(end - c.partStart)
	c.partStart, c.last = end, time
	return true
}

// parseTime reads a time, such as "01:02:03.456" or "02:03.456". The result is in milliseconds, or -1 after an error.
//
// Parameters:
//   - text: the text.
func parseTime(text string) int64 {
	var hours, minutes, seconds, fraction int
	if cscan.Scan(text, "%d:%2d:%2d.%3d", &hours, &minutes, &seconds, &fraction) != 4 {
		if hours = 0; cscan.Scan(text, "%2d:%2d.%3d", &minutes, &seconds, &fraction) != 3 {
			return -1
		}
	}
	if minutes > 59 || seconds > 59 {
		return -1
	}
	return int64(hours)*3600000 + int64(minutes*60000+seconds*1000+fraction)
}

// webVTTWriter writes the markup of WebVTT.
type webVTTWriter struct {
	tagWriter
	start, end int64 // The times of the subtitle in milliseconds.
	now        int64 // The time of the present text.
	last       int64 // The last time in the text, or -1.
	duration   int64 // The duration of the present text for karaoke, or zero.
}

// startPacket implements [writer].
func (w *webVTTWriter) startPacket(f *avutil.Frame) {
	w.start, w.end = 0, 0
	// Times that become larger are not possible for several independent regions.
	if f.PTS != avutil.NoTimestamp && len(f.Subtitle.Regions) == 1 {
		w.start = avutil.RescaleTime(f.PTS, avutil.Microseconds, milliseconds)
		w.end = w.start + int64(f.Subtitle.End)
	}
	w.now, w.last, w.duration = w.start, -1, 0
}

// startEvent implements [writer].
func (w *webVTTWriter) startEvent(script *ass.Script, style string) {
	w.script = script
	w.apply(style)
}

// apply writes the tags for a style.
//
// Parameters:
//   - name: the name of the style.
func (w *webVTTWriter) apply(name string) {
	if s := w.script.Style(name); s != nil {
		w.startStyle(s)
	}
}

// Switch implements [ass.Receiver].
func (w *webVTTWriter) Switch(property byte, state ass.State) {
	if property != 's' { // WebVTT has no strikeout.
		w.tagWriter.Switch(property, state)
	}
}

// Reset implements [ass.Receiver].
func (w *webVTTWriter) Reset(style string) {
	w.closeFrom(0)
	w.apply(style)
}

// Karaoke implements [ass.Receiver].
func (w *webVTTWriter) Karaoke(duration int) {
	w.writeTime()
	w.duration = int64(duration) * 10
}

// End implements [ass.Receiver].
func (w *webVTTWriter) End() {
	w.writeTime()
	w.tagWriter.End()
}

// writeTime writes the time at the end of the present text for karaoke.
func (w *webVTTWriter) writeTime() {
	if w.duration <= 0 {
		return
	}
	next := int64(math.MaxInt64)
	if w.now <= math.MaxInt64-w.duration {
		next = w.now + w.duration
	}
	if next > w.start && next < w.end && next > w.last {
		w.buffer = append(w.buffer, '<')
		if hours := next / 3600000; hours > 0 {
			w.printf("%02d:", hours)
		}
		w.printf("%02d:%02d.%03d>", next/60000%60, next/1000%60, next%1000)
		w.last = next
	}
	w.now, w.duration = next, 0
}
