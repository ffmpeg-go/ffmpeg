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
	"encoding/binary"
	"fmt"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avutil"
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

// Append writes the metadata at the end of a buffer.
//
// Parameters:
//   - dst: the buffer.
//   - tags: the metadata. The names of its tags change to the names in the file.
//   - vendor: the name of the program.
func Append(dst []byte, tags *avutil.Dict, vendor string) []byte {
	tags.ToNative(Names)
	dst = appendText(dst, vendor)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(tags.Len()))
	for key, value := range tags.All() {
		dst = appendText(dst, key+"="+value)
	}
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
