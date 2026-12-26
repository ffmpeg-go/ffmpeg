// RIFF common functions and data
// Copyright (c) 2000 Fabrice Bellard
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

// Ported to Go from libavformat/riff.c, libavformat/riffdec.c and libavformat/riffenc.c in FFmpeg 9.1.

package riff

import (
	"encoding/binary"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// InfoNames gives the general names of the tags in a LIST INFO chunk.
var InfoNames = []avutil.TagName{
	{Native: "IART", Generic: "artist"},
	{Native: "ICMT", Generic: "comment"},
	{Native: "ICOP", Generic: "copyright"},
	{Native: "ICRD", Generic: "date"},
	{Native: "IGNR", Generic: "genre"},
	{Native: "ILNG", Generic: "language"},
	{Native: "INAM", Generic: "title"},
	{Native: "IPRD", Generic: "album"},
	{Native: "IPRT", Generic: "track"},
	{Native: "ITRK", Generic: "track"},
	{Native: "ISFT", Generic: "encoder"},
	{Native: "ISMP", Generic: "timecode"},
	{Native: "ITCH", Generic: "encoded_by"},
}

// infoTags lists the tags that a file can have, in the order for writing.
var infoTags = strings.Fields("IARL IART IAS1 IAS2 IAS3 IAS4 IAS5 IAS6 IAS7 IAS8 IAS9 ICMS ICMT ICOP ICRD ICRP " +
	"IDIM IDPI IENG IGNR IKEY ILGT ILNG IMED INAM IPLT IPRD IPRT ITRK ISBJ ISFT ISHP ISMP ISRC ISRF ITCH")

// maxInfoText is the longest text that ReadInfo accepts when the size of the file is not known.
const maxInfoText = 1 << 20

// ReadInfo reads the contents of a LIST INFO chunk into the metadata. It ignores damaged parts.
//
// Parameters:
//   - in: the input. Its reader is after the name "INFO".
//   - size: the number of bytes until the end of the chunk.
func ReadInfo(in *avformat.Input, size int64) {
	r := in.Reader
	end := r.Tell() + size
	for r.Tell() <= end-8 {
		start := r.Tell()
		// tooLong tells if a tag goes past the end of the chunk.
		tooLong := func(length int64) bool { return length > end || end-length < start || length == math.MaxUint32 }

		tag, length := r.Tag(), int64(r.Uint32(binary.LittleEndian))
		if r.EOF() {
			return
		}
		if tooLong(length) {
			// Some programs write an odd size without a padding byte. Thus try the position before this one.
			r.Skip(-9)
			tag, length = r.Tag(), int64(r.Uint32(binary.LittleEndian))
			if tooLong(length) {
				in.Warn("too big INFO subchunk")
				return
			}
		}
		length += length & 1
		if tag == "\x00\x00\x00\x00" {
			if r.Skip(length) != nil {
				return
			}
			continue
		}
		if r.Size() < 0 && length > maxInfoText || r.Size() >= 0 && length > r.Size() {
			in.Warn(fmt.Sprintf("INFO tag %s is too long", tag))
			return
		}
		text := make([]byte, length)
		if n := r.Read(text); n < len(text) {
			in.Warn("premature end of file while reading INFO tag")
		}
		in.Metadata.Set(cString(tag), cString(string(text)))
	}
}

// cString returns the part of a text before the first zero byte.
//
// Parameters:
//   - s: the text.
func cString(s string) string {
	s, _, _ = strings.Cut(s, "\x00")
	return s
}

// WriteInfo writes a LIST INFO chunk if there is metadata for it.
//
// Parameters:
//   - out: the output. The keys of its metadata change to the names in RIFF files.
func WriteInfo(out *avformat.Output) {
	out.Metadata.ToNative(InfoNames)
	w := out.Writer
	list := int64(-1)
	for _, tag := range infoTags {
		text, found := out.Metadata.GetExact(tag)
		if !found {
			continue
		}
		if list < 0 {
			list = StartChunk(w, "LIST")
			w.WriteString("INFO")
		}
		if text != "" {
			chunk := StartChunk(w, tag)
			w.WriteString(text + "\x00")
			EndChunk(w, chunk)
		}
	}
	if list >= 0 {
		EndChunk(w, list)
	}
}
