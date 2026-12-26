// Captions of TED talks
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavformat/tedcaptionsdec.c in FFmpeg 9.1.

package textsub

import (
	"bytes"
	"fmt"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register("tedcaptions", "TED Talks captions", nil, probeTED, openTED, "start_time")
}

const tedSpaces = " \t\r\n"

// probeTED is the Probe function for the captions of TED talks. It counts the names that a JSON file must have.
//
// Parameters:
//   - start: the first bytes of the file.
func probeTED(start []byte) int {
	start = cText(start)
	if text := bytes.TrimLeft(start, tedSpaces); len(text) == 0 || text[0] != '{' {
		return 0
	}
	names := []string{"captions", "duration", "content", "startOfParagraph", "startTime"}
	count := 0
	for _, name := range names {
		_, rest, _ := bytes.Cut(start, []byte(`"`+name+`"`))
		if bytes.HasPrefix(bytes.TrimLeft(rest, tedSpaces), []byte{':'}) {
			count++
		}
	}
	switch count {
	case 0:
		return 0
	case len(names):
		return avformat.ProbeScoreMax
	}
	return avformat.ProbeScoreExtension
}

// tedReader reads the subset of JSON that the captions use. After an error, all functions do nothing.
type tedReader struct {
	in  *avformat.Reader
	c   int // The next byte, or tedEnd.
	err error
}

// tedEnd is the value of tedReader.c at the end of the file.
const tedEnd = -1

// advance reads the next byte.
func (r *tedReader) advance() {
	if r.c = int(r.in.Byte()); r.in.EOF() {
		r.c = tedEnd
	}
}

// fail sets the error for text that is not correct.
func (r *tedReader) fail() {
	switch {
	case r.err != nil:
	case r.c == tedEnd:
		r.err = io.ErrUnexpectedEOF
	default:
		r.err = fmt.Errorf("tedcaptions: syntax error near the byte %d: %w", r.in.Tell(), avutil.ErrInvalidData)
	}
}

// skipSpaces goes to the first byte that is not a space.
func (r *tedReader) skipSpaces() {
	for r.c == ' ' || r.c == '\t' || r.c == '\r' || r.c == '\n' {
		r.advance()
	}
}

// accept reads one byte if it has the correct value.
//
// Parameters:
//   - c: the value.
func (r *tedReader) accept(c byte) bool {
	if r.skipSpaces(); r.err != nil || r.c != int(c) {
		return false
	}
	r.advance()
	return true
}

// expect reads one byte, which must have the correct value.
//
// Parameters:
//   - c: the value.
func (r *tedReader) expect(c byte) {
	if !r.accept(c) {
		r.fail()
	}
}

// text reads a text in quotation marks.
//
// Parameters:
//   - text: the function adds the text to this text.
func (r *tedReader) text(text []byte) []byte {
	r.expect('"')
	for r.err == nil && r.c > 0 && r.c != '"' {
		if r.c != '\\' {
			text = append(text, byte(r.c))
			r.advance()
			continue
		}
		switch r.advance(); {
		case r.c == tedEnd:
			r.fail()
		case r.c|0x20 == 'u':
			text = appendCode(text, r.code())
		default:
			text = append(text, byte(r.c))
		}
		r.advance()
	}
	r.expect('"')
	return text
}

// code reads the four digits of a character. As in FFmpeg, all letters are digits. After the function, the last digit is the next
// byte.
func (r *tedReader) code() (code uint32) {
	const digits = 4
	for range digits {
		r.advance()
		switch c := r.c | 0x20; {
		case r.c >= '0' && r.c <= '9':
			code = code<<4 + uint32(r.c-'0')
		case r.c != tedEnd && c >= 'a' && c <= 'z':
			code = code<<4 + uint32(c-'a') + 10
		default:
			r.fail()
			return 0
		}
	}
	return code
}

// appendCode adds a character in UTF-8 to a text. The character can also be a half of a surrogate pair. Thus the functions of the
// package utf8 are not applicable.
//
// Parameters:
//   - text: the text.
//   - code: the character.
func appendCode(text []byte, code uint32) []byte {
	if code <= 0x7F {
		return append(text, byte(code))
	}
	more := (bits.Len32(code) - 3) / 5 // The number of bytes after the first byte.
	text = append(text, byte(code>>(6*more)|0xFF80>>more))
	for more--; more >= 0; more-- {
		text = append(text, byte(code>>(6*more))&0x3F|0x80)
	}
	return text
}

// boolean reads and ignores one of the words "false" and "true".
func (r *tedReader) boolean() {
	r.skipSpaces()
	word := "true"
	if r.c == 'f' {
		word = "false"
	}
	for i := range len(word) {
		if r.c != int(word[i]) {
			r.fail()
			return
		}
		r.advance()
	}
	if c := r.c | 0x20; r.c != tedEnd && c >= 'a' && c <= 'z' {
		r.fail()
	}
}

// integer reads an integer that is not negative.
func (r *tedReader) integer() (value int64) {
	r.skipSpaces()
	if r.c < '0' || r.c > '9' {
		r.fail()
	}
	for r.err == nil && r.c >= '0' && r.c <= '9' {
		digit := int64(r.c - '0')
		if value > math.MaxInt32/10-digit {
			r.fail()
			break
		}
		value = value*10 + digit
		r.advance()
	}
	return value
}

// label reads the name of a value.
func (r *tedReader) label() string {
	name := r.text(nil)
	r.expect(':')
	return string(cText(name))
}

// caption reads one subtitle and adds it to a queue.
//
// Parameters:
//   - q: the queue.
func (r *tedReader) caption(q *queue) {
	r.expect('{')
	position := r.in.Tell() - 1
	start, duration := int64(avutil.NoTimestamp), int64(avutil.NoTimestamp)
	var content []byte
	for more := true; more && r.err == nil; more = r.accept(',') {
		switch r.label() {
		case "startOfParagraph":
			r.boolean()
		case "content":
			content = r.text(content)
		case "startTime":
			start = r.integer()
		case "duration":
			duration = r.integer()
		default:
			r.fail()
		}
	}
	r.expect('}')
	if start == avutil.NoTimestamp || duration == avutil.NoTimestamp {
		r.fail()
	}
	q.add(content, position, start, duration)
}

// openTED reads a file with the captions of a TED talk. The times start after the introduction of the video, whose usual duration
// is 15 seconds.
//
// Parameters:
//   - in: the input.
//   - options: the options of the demuxer.
func openTED(in *avformat.Input, options *avutil.Options) (avformat.Demuxer, error) {
	introduction := int64(options.Int("start_time", 15000, math.MinInt64, math.MaxInt64))
	s := addStream(in, avcodec.Text, milliseconds)
	q := &queue{}
	r := tedReader{in: in.Reader}
	r.advance()
	r.expect('{')
	if r.label() != "captions" {
		r.fail()
	}
	r.expect('[')
	for more := true; more && r.err == nil; more = r.accept(',') {
		r.caption(q)
	}
	r.expect(']')
	r.expect('}')
	if r.skipSpaces(); r.c != tedEnd {
		r.fail()
	}
	if r.err != nil {
		return nil, r.err
	}
	q.complete(in)
	for i := range q.subtitles {
		q.subtitles[i].PTS += introduction
	}
	last := &q.subtitles[len(q.subtitles)-1]
	s.Start, s.Duration = 0, last.PTS+last.Duration
	return q, nil
}
