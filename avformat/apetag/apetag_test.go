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

package apetag

import (
	"bytes"
	"encoding/binary"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// field makes one field.
//
// Parameters:
//   - flags: the flags of the field.
//   - key, value: the contents.
func field(flags uint32, key, value string) []byte {
	b := binary.LittleEndian.AppendUint32(nil, uint32(len(value)))
	b = binary.LittleEndian.AppendUint32(b, flags)
	return append(append(append(b, key...), 0), value...)
}

// footer makes a footer.
//
// Parameters:
//   - number: the version, the size of the tag, the number of fields and the flags.
func footer(number ...uint32) []byte {
	b := []byte(magic)
	for _, n := range number {
		b = binary.LittleEndian.AppendUint32(b, n)
	}
	return append(b, make([]byte, 8)...)
}

// read reads the tag of a file.
//
// Parameters:
//   - file: the contents of the file.
func read(file []byte) (*avformat.Input, int64) {
	in := &avformat.Input{Reader: avformat.NewReader(&testmedia.Memory{Data: file}), Warn: func(string) {}}
	return in, Read(in)
}

// TestRead reads texts, a picture and an attachment.
func TestRead(t *testing.T) {
	fields := bytes.Join([][]byte{
		field(0, "Title", "text\x00rest"),
		field(isBinary, "Cover Art (Front)", "front.JPG\x00picture"),
		field(isBinary, "empty", "name.png\x00"),
		field(isBinary, "file", "font.ttf\x00font"),
	}, nil)
	size := uint32(len(fields) + footerSize)
	for _, tt := range []struct {
		name  string
		start []byte
		flags uint32
	}{{"with header", footer(version, size, 4, hasHeader|isHeader), hasHeader}, {"without header", nil, 0}} {
		file := bytes.Join([][]byte{make([]byte, 100), tt.start, fields, footer(version, size, 4, tt.flags)}, nil)
		in, position := read(file)
		if position != 100 || in.Reader.Tell() != 0 {
			t.Errorf("%s: the tag is at %d, and the reader at %d", tt.name, position, in.Reader.Tell())
		}
		if title, _ := in.Metadata.Get("title"); title != "text" {
			t.Errorf("%s: got the title %q", tt.name, title)
		}
		if len(in.Streams) != 2 || in.Streams[0].ID != "mjpeg" || in.Streams[1].Type != avcodec.Attachment || string(in.Streams[1].Extradata) != "font" {
			t.Fatalf("%s: got the streams %+v", tt.name, in.Streams)
		}
		if name, _ := in.Streams[0].Metadata.Get("Cover Art (Front)"); name != "front.JPG" {
			t.Errorf("%s: got the name %q", tt.name, name)
		}
	}
}

// TestDamaged makes sure that the function ignores incorrect tags.
func TestDamaged(t *testing.T) {
	good := field(0, "key", "value")
	size := uint32(len(good) + footerSize)
	for name, file := range map[string][]byte{
		"short":       []byte(magic),
		"no magic":    make([]byte, 100),
		"version":     append(good, footer(version+1, size, 1, 0)...),
		"small size":  append(good, footer(version, 10, 1, 0)...),
		"large size":  append(good, footer(version, size+1, 1, 0)...),
		"largest":     append(good, footer(version, 1<<31, 1, 0)...),
		"many fields": append(good, footer(version, size, largestFields+1, 0)...),
		"header":      append(good, footer(version, size, 1, isHeader)...),
	} {
		if in, position := read(file); position != 0 || in.Metadata.Len() > 0 {
			t.Errorf("%s: found a tag at %d", name, position)
		}
	}
	for name, data := range map[string][]byte{
		"key":            field(0, "k\xE9y", "value"),
		"size":           append([]byte{255, 255, 255, 255}, good[4:]...),
		"too many bytes": append([]byte{255}, good[1:]...),
	} {
		if in, _ := read(append(data, footer(version, uint32(len(data)+footerSize), 9, 0)...)); in.Metadata.Len() > 1 {
			t.Errorf("%s: got %d entries", name, in.Metadata.Len())
		}
	}
}
