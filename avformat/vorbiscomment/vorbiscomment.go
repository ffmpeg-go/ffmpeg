// VorbisComment writer
// Copyright (c) 2009 James Darnley
// Copyright (C) 2005  Michael Ahlberg, Måns Rullgård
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

// Ported to Go from libavformat/vorbiscomment.c and libavformat/oggparsevorbis.c in FFmpeg 9.1.

// Package vorbiscomment reads and writes the metadata that FLAC, Ogg and Matroska files contain.
package vorbiscomment

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/flacpicture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// Names gives the general names of some tags.
var Names = []avutil.TagName{
	{Native: "ALBUMARTIST", Generic: "album_artist"},
	{Native: "TRACKNUMBER", Generic: "track"},
	{Native: "DISCNUMBER", Generic: "disc"},
	{Native: "DISCSUBTITLE", Generic: "disc_subtitle"},
	{Native: "DESCRIPTION", Generic: "comment"},
}

// Read adds the comments in a block to the metadata. A tag that occurs more than one time gets all values, with a
// semicolon between them.
//
// Parameters:
//   - tags: the metadata.
//   - data: the block.
//   - special: a function that examines each comment first. If the result is true, the comment is not metadata. It can
//     be nil.
//
// The result is the number of comments that are metadata.
func Read(tags *avutil.Dict, data []byte, special func(key, value string) bool) (int, error) {
	// next removes a field from the start of data. The first 4 bytes are its size.
	next := func() ([]byte, bool) {
		if len(data) < 4 {
			return nil, false
		}
		size := int64(binary.LittleEndian.Uint32(data))
		if size > int64(len(data)-4) {
			return nil, false
		}
		field := data[4:][:size]
		data = data[4+size:]
		return field, true
	}
	if _, found := next(); !found || len(data) < 4 {
		return 0, fmt.Errorf("the start of the comments is damaged: %w", avutil.ErrInvalidData)
	}
	count, added := binary.LittleEndian.Uint32(data), 0
	data = data[4:]
	for ; count > 0; count-- {
		comment, found := next()
		if !found {
			break
		}
		key, value, found := bytes.Cut(comment, []byte{'='})
		if !found || len(key) == 0 || len(value) == 0 {
			continue
		}
		// The C version uses texts that end at the first zero.
		k, v := cString(key), cString(value)
		if special != nil && special(k, v) {
			continue
		}
		if old, exists := tags.Get(k); exists {
			v = old + ";" + v
		}
		tags.Set(k, v)
		added++
	}
	tags.ToGeneric(Names)
	return added, nil
}

// cString returns the part of a text before the first zero byte.
//
// Parameters:
//   - s: the text.
func cString(s []byte) string {
	text, _, _ := strings.Cut(string(s), "\x00")
	return text
}

// maxChapters is the largest number of chapters in a block.
const maxChapters = 1000

// Append writes the metadata at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - tags: the metadata. The names of its tags change to the names in the file.
//   - vendor: the name of the program.
//   - chapters: the chapters. The function does not write them if there is no metadata, as FFmpeg does.
func Append(dst []byte, tags *avutil.Dict, vendor string, chapters ...*avformat.Chapter) []byte {
	tags.ToNative(Names)
	dst = appendText(dst, vendor)
	position, count := len(dst), 0
	dst = binary.LittleEndian.AppendUint32(dst, 0)
	add := func(key, value string) {
		dst = appendText(dst, key+"="+value)
		count++
	}
	for key, value := range tags.All() {
		add(key, value)
	}
	if count > 0 {
		for i, chapter := range chapters[:min(len(chapters), maxChapters)] {
			name := fmt.Sprintf("CHAPTER%03d", i)
			start := avutil.RescaleTime(chapter.Start, chapter.TimeBase, avutil.Rational{Num: 1, Den: 1000})
			seconds := avutil.Rescale(chapter.Start, int64(chapter.TimeBase.Num), int64(chapter.TimeBase.Den), avutil.RoundNearest)
			add(name, fmt.Sprintf("%02d:%02d:%02d.%03d", seconds/3600, seconds/60%60, seconds%60, start%1000))
			for key, value := range chapter.Metadata.All() {
				if key == "title" {
					key = "NAME"
				}
				add(name+key, value)
			}
		}
	}
	binary.LittleEndian.PutUint32(dst[position:], uint32(count))
	return dst
}

// appendText writes the size of a text and the text.
//
// Parameters:
//   - dst: the buffer.
//   - s: the text.
func appendText(dst []byte, s string) []byte {
	return append(binary.LittleEndian.AppendUint32(dst, uint32(len(s))), s...)
}

// Pictures returns a function for the parameter special of [Read]. It adds the pictures and the chapters in the comments to
// a file.
//
// Parameters:
//   - in: the file.
func Pictures(in *avformat.Input) func(key, value string) bool {
	chapters := Chapters(in)
	return func(key, value string) bool {
		if !strings.EqualFold(key, "METADATA_BLOCK_PICTURE") {
			return chapters(key, value)
		}
		block, err := base64.RawStdEncoding.DecodeString(strings.TrimRight(value, "="))
		if err == nil && len(block) > 0 {
			err = flacpicture.Read(in, block, false)
		}
		if err != nil {
			in.Warn("Failed to parse cover art block.")
		}
		return true
	}
}

// Chapters returns a function for the parameter special of [Read]. It adds the chapters in the comments to a file.
//
// Parameters:
//   - in: the file.
func Chapters(in *avformat.Input) func(key, value string) bool {
	return func(key, value string) bool {
		key = strings.ToUpper(key)
		number, found := strings.CutPrefix(key, "CHAPTER")
		var code int64
		if _, err := fmt.Sscanf(number, "%3d", &code); !found || len(number) < 2 || err != nil {
			return false
		}
		if len(number) <= 3 {
			var hours, minutes, seconds, milliseconds int64
			if _, err := fmt.Sscanf(value, "%2d:%2d:%2d.%3d", &hours, &minutes, &seconds, &milliseconds); err != nil {
				return false
			}
			start := milliseconds + 1000*(seconds+60*(minutes+60*hours))
			in.AddChapter(code, avutil.Rational{Num: 1, Den: 1000}, start, avutil.NoTimestamp, "")
			return true
		}
		if !strings.HasSuffix(key, "NAME") {
			return false
		}
		for _, chapter := range in.Chapters {
			if chapter.Code == code {
				chapter.Metadata.Set("title", value)
				return true
			}
		}
		return false
	}
}
