// APE tags
// Copyright (c) 2007 Benjamin Zores <ben@geexbox.org>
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

// Ported to Go from libavformat/apetag.c in FFmpeg 9.1.

// Package apetag reads and writes APE tags, which are at the end of some audio files.
package apetag

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/cover"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	magic      = "APETAGEX"
	version    = 2000
	footerSize = 32 // The header has the same size.

	largestTag    = 16 << 20
	largestKey    = 1023
	largestName   = 1024
	largestFields = 65536
)

// These are the flags of a tag and of a field.
const (
	hasHeader = 1 << 31
	isHeader  = 1 << 29
	isBinary  = 1 << 1
)

// Read reads the tag at the end of a file into the metadata. The position of the reader does not change.
//
// Parameters:
//   - in: the input.
//
// The result is the position of the tag, or zero if the file has no correct tag.
func Read(in *avformat.Input) int64 {
	r := in.Reader
	size := r.Size()
	if !r.Seekable() || size < footerSize {
		return 0
	}
	position := r.Tell()
	defer r.SeekTo(position)
	var footer [footerSize]byte
	if r.SeekTo(size-footerSize) != nil || r.Read(footer[:]) < footerSize || string(footer[:len(magic)]) != magic {
		return 0
	}
	number := func(at int) uint32 { return binary.LittleEndian.Uint32(footer[at:]) }
	tagSize, fields, flags := int64(number(12)), number(16), number(20)
	switch {
	case number(8) > version:
		in.Warn(fmt.Sprintf("Unsupported tag version. (>=%d)", version))
	case tagSize < footerSize || tagSize-footerSize > largestTag:
		in.Warn("Tag size is way too big")
	case tagSize > size-footerSize:
		in.Warn(fmt.Sprintf("Invalid tag size %d.", tagSize))
	case fields > largestFields:
		in.Warn(fmt.Sprintf("Too many tag fields (%d)", fields))
	case flags&isHeader != 0:
		in.Warn("APE Tag is a header")
	case r.SeekTo(size-tagSize) == nil:
		for ; fields > 0 && readField(in); fields-- {
		}
		if flags&hasHeader != 0 {
			tagSize += footerSize
		}
		return size - tagSize
	}
	return 0
}

// readField reads one field.
//
// Parameters:
//   - in: the input. A text goes into its metadata. A file becomes a picture or an attachment.
//
// The result is false if the function cannot read the fields after this one.
func readField(in *avformat.Input) bool {
	r := in.Reader
	size, flags := int64(r.Uint32(binary.LittleEndian)), r.Uint32(binary.LittleEndian)
	var key []byte
	for c := r.Byte(); c != 0; c = r.Byte() {
		if c < 0x20 || c > 0x7E || len(key) == largestKey {
			in.Warn(fmt.Sprintf("Invalid APE tag key '%s'.", key))
			return false
		}
		key = append(key, c)
	}
	if size > math.MaxInt32 {
		in.Warn("APE tag size too large.")
		return false
	}
	if r.EOF() {
		return false
	}
	// The size can be larger than the file.
	start := r.Tell()
	data := make([]byte, min(size, max(r.Size()-r.Tell(), 0)))
	r.Read(data)
	text, contents, _ := bytes.Cut(data, []byte{0})
	if flags&isBinary == 0 {
		in.Metadata.Set(string(key), string(text))
		return !r.EOF()
	}
	if len(contents) == 0 {
		in.Warn(fmt.Sprintf("Skipping binary tag '%s'.", key))
		return true
	}
	name := string(text[:min(len(text), largestName-1)])
	var s *avformat.Stream
	if id := cover.CodecForName(name); id != "" {
		s = in.AddPicture(id, contents)
		s.Picture.Position = start + int64(len(data)-len(contents))
	} else {
		s = in.AddStream(avcodec.Parameters{Type: avcodec.Attachment, Extradata: contents}, avutil.Rational{Num: 1, Den: 90000})
	}
	s.Metadata.Set(string(key), name)
	return true
}

// Write writes the metadata of an output as a tag. The function writes nothing if there is no metadata.
//
// Parameters:
//   - out: the output.
func Write(out *avformat.Output) {
	out.NormalizeCreationTime()
	var fields []byte
	count := uint32(0)
	for key, value := range out.Metadata.All() {
		if bytes.ContainsFunc([]byte(key), func(c rune) bool { return c < 0x20 || c > 0x7E }) {
			out.Warn("Non ASCII keys are not allowed")
			continue
		}
		fields = binary.LittleEndian.AppendUint32(fields, uint32(len(value)))
		fields = append(fields, 0, 0, 0, 0) // The flags.
		fields = append(append(fields, key...), 0)
		fields = append(fields, value...)
		count++
	}
	if count == 0 {
		return
	}
	// mark writes the header or the footer.
	mark := func(flags uint32) {
		w := out.Writer
		w.WriteString(magic)
		w.Uint32(version)
		w.Uint32(uint32(len(fields) + footerSize))
		w.Uint32(count)
		w.Uint32(flags)
		w.Zeros(8)
	}
	mark(hasHeader | isHeader)
	out.Writer.Write(fields)
	mark(hasHeader)
}
