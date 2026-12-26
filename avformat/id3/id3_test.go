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

package id3

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// newInput returns an input for data.
//
// Parameters:
//   - data: the contents of the file.
//   - warn: the function that gets the messages.
func newInput(data []byte, warn func(string)) *avformat.Input {
	return &avformat.Input{Reader: avformat.NewReader(&testmedia.Memory{Data: data}), Warn: warn}
}

// frame makes a frame with a size of 32 bits, as in version 3.
//
// Parameters:
//   - name: the name.
//   - flags: the second byte of the flags.
//   - contents: the data.
func frame(name string, flags byte, contents string) string {
	size := binary.BigEndian.AppendUint32(nil, uint32(len(contents)))
	return name + string(size) + "\x00" + string(flags) + contents
}

// tag makes a tag.
//
// Parameters:
//   - version: the version.
//   - flags: the flags.
//   - frames: the contents.
func tag(version, flags byte, frames string) []byte {
	header := []byte{'I', 'D', '3', version, 0, flags, 0, 0, 0, 0}
	putSize7(header[6:], len(frames))
	return append(header, frames...)
}

// TestRoundTrip writes tags of the two versions and reads them again.
func TestRoundTrip(t *testing.T) {
	metadata := map[string]string{
		"title": "Title", "artist": "Künstler 音楽", "album": "Album", "track": "3/12", "date": "2026-12-25",
		"custom": "some value", "comment": "a comment", "id3v2_priv.owner": `a\x00b`,
	}
	for _, version := range []int{3, 4} {
		out := &avformat.Output{Warn: func(message string) { t.Error(message) }}
		for key, value := range metadata {
			out.Metadata.Set(key, value)
		}
		chapter := avformat.Chapter{TimeBase: avutil.Rational{Num: 1, Den: 10}, Start: 5, End: 20}
		chapter.Metadata.Set("title", "First")
		out.Chapters = append(out.Chapters, &chapter)
		w := NewWriter(version, "ID3")
		if err := w.AddMetadata(out); err != nil {
			t.Fatal(err)
		}
		cover := &avformat.Stream{Parameters: avcodec.Parameters{ID: avcodec.PNG}}
		cover.Metadata.Set("title", "Bild ü")
		cover.Metadata.Set("comment", "Cover (back)")
		if err := w.AddPicture(cover, []byte("data")); err != nil {
			t.Fatal(err)
		}
		data := append(w.Finish(100), "audio"...)

		in := newInput(data, func(message string) { t.Error(message) })
		got := Read(in, "ID3")
		got.Apply(in)
		if rest := string(in.Reader.Peek(10)); rest != "audio" {
			t.Errorf("version %d: %q is after the tag", version, rest)
		}
		in.Metadata.Merge(&got.Metadata)
		for key, want := range metadata {
			if value, _ := in.Metadata.Get(key); value != want {
				t.Errorf("version %d: %s is %q, not %q", version, key, value, want)
			}
		}
		if len(got.Pictures) != 1 || got.Pictures[0].Description != "Bild ü" || got.Pictures[0].Type != "Cover (back)" ||
			got.Pictures[0].ID != avcodec.PNG || string(got.Pictures[0].Data) != "data" {
			t.Errorf("version %d: the pictures are %q", version, got.Pictures)
		}
		if len(in.Chapters) != 1 || in.Chapters[0].Start != 500 || in.Chapters[0].End != 2000 {
			t.Fatalf("version %d: the chapters are %+v", version, in.Chapters)
		}
		if title, _ := in.Chapters[0].Metadata.Get("title"); title != "First" {
			t.Errorf("version %d: the title of the chapter is %q", version, title)
		}
	}
}

// TestRead reads tags that the writer cannot make.
func TestRead(t *testing.T) {
	var packed bytes.Buffer
	z := zlib.NewWriter(&packed)
	z.Write([]byte("\x00Packed"))
	z.Close()
	for name, test := range map[string]struct {
		data       []byte
		key, value string
	}{
		"version 2":         {tag(2, 0, "TT2\x00\x00\x06\x00Title"), "title", "Title"},
		"little UTF-16":     {tag(3, 0, frame("TPE1", 0, "\x01\xFF\xFEA\x00\xFC\x00")), "artist", "Aü"},
		"big UTF-16":        {tag(4, 0, frame("TPE1", 0, "\x02\x00A\x00\xFC")), "artist", "Aü"},
		"Latin":             {tag(3, 0, frame("TALB", 0, "\x00\xFC")), "album", "ü"},
		"genre":             {tag(3, 0, frame("TCON", 0, "\x00(17)")), "genre", "Rock"},
		"compression":       {tag(4, 0, frame("TIT2", 0x09, "\x00\x00\x00\x07"+packed.String())), "title", "Packed"},
		"unsynchronisation": {tag(3, 0x80, frame("TIT2", 0, "\x00\xFF\x00\xE0")), "title", "ÿà"},
		"date":              {tag(3, 0, frame("TYER", 0, "\x002026")+frame("TDAT", 0, "\x002512")), "date", "2026-12-25"},
		"two tags":          {slices.Concat(tag(3, 0, frame("TIT2", 0, "\x00One")), tag(4, 0, frame("TPE1", 0, "\x00Two"))), "artist", "Two"},
	} {
		got := Read(newInput(test.data, func(message string) { t.Errorf("%s: %s", name, message) }), "ID3")
		if value, _ := got.Metadata.Get(test.key); value != test.value {
			t.Errorf("%s: got %q, want %q", name, value, test.value)
		}
	}
}

// TestOld writes an ID3v1 tag and reads it again.
func TestOld(t *testing.T) {
	var metadata avutil.Dict
	for _, tag := range [][2]string{{"TIT2", "Title"}, {"TPE1", "Artist"}, {"TYER", "1999"}, {"TRCK", "7"}, {"TCON", "Rock"}} {
		metadata.Set(tag[0], tag[1])
	}
	data := append(make([]byte, 50), Old(&metadata)...)
	in := newInput(data, nil)
	ReadOld(in)
	for key, want := range map[string]string{"title": "Title", "artist": "Artist", "date": "1999", "track": "7", "genre": "Rock"} {
		if value, _ := in.Metadata.Get(key); value != want {
			t.Errorf("%s is %q, not %q", key, value, want)
		}
	}
	if in.Reader.Tell() != 0 {
		t.Errorf("the position is %d", in.Reader.Tell())
	}
	if got := Old(&avutil.Dict{}); got != nil {
		t.Errorf("got the tag %q for no metadata", got)
	}
}

// FuzzRead reads damaged tags.
func FuzzRead(f *testing.F) {
	f.Add(tag(2, 0, "PIC\x00\x00\x09\x00JPG\x03A\x00xy"))
	f.Add(tag(3, 0x80, frame("APIC", 0, "\x00image/png\x00\x03\x00xy")+frame("GEOB", 0, "\x00a\x00b\x00c\x00d")))
	f.Add(tag(4, 0, frame("CHAP", 0, "ch0\x00\x00\x00\x00\x00\x00\x00\x00\x09\xFF\xFF\xFF\xFF\xFF\xFF\xFF\xFF"+frame("TIT2", 0, "\x03A"))+frame("PRIV", 1, "\x00\x00\x00\x03a\x00b")))
	f.Add(tag(4, 0, frame("COMM", 2, "\x01eng\xFF\xFEa\x00\x00\x00\xFF\xFEb\x00")+frame("TXXX", 0, "\x00a\x00b")))
	f.Fuzz(func(t *testing.T, data []byte) {
		in := newInput(data, func(string) {})
		Read(in, "ID3").Apply(in)
	})
}
