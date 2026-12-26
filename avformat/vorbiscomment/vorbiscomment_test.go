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

package vorbiscomment

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestRoundTrip writes metadata and reads it again.
func TestRoundTrip(t *testing.T) {
	var tags, got avutil.Dict
	want := map[string]string{"title": "A = title", "album_artist": "Somebody", "disc": "3", "comment": "Something"}
	for key, value := range want {
		tags.Set(key, value)
	}
	block := Append(nil, &tags, "vendor")
	special := 0
	count, err := Read(&got, block, func(key, _ string) bool {
		if key == "TITLE" || key == "title" {
			special++
		}
		return false
	})
	if err != nil || count != len(want) || special != 1 {
		t.Fatalf("got %d comments, %d titles and the error %v; want %d comments and 1 title", count, special, err, len(want))
	}
	for key, value := range want {
		if text, _ := got.Get(key); text != value {
			t.Errorf("%s is %q, want %q", key, text, value)
		}
	}
}

// TestRepeatedTag reads a tag that occurs two times.
func TestRepeatedTag(t *testing.T) {
	block := appendText(nil, "vendor")
	block = append(block, 3, 0, 0, 0)
	for _, comment := range []string{"ARTIST=one", "no value", "artist=two"} {
		block = appendText(block, comment)
	}
	var tags avutil.Dict
	if _, err := Read(&tags, block, nil); err != nil {
		t.Fatal(err)
	}
	if text, _ := tags.Get("artist"); text != "one;two" {
		t.Errorf("the artist is %q, want %q", text, "one;two")
	}
}

// FuzzRead gives damaged blocks to the reader.
func FuzzRead(f *testing.F) {
	var tags avutil.Dict
	tags.Set("title", "text")
	f.Add(Append(nil, &tags, "vendor"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var tags avutil.Dict
		if count, _ := Read(&tags, data, nil); count > len(data)/4 {
			t.Errorf("got %d comments from %d bytes", count, len(data))
		}
	})
}
