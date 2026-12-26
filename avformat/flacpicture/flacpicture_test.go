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

package flacpicture

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// newBlock returns a block with a picture of a front cover.
//
// Parameters:
//   - tb: the test.
//   - picture: the encoded picture.
func newBlock(tb testing.TB, picture []byte) []byte {
	tb.Helper()
	s := &avformat.Stream{Parameters: avcodec.Parameters{ID: avcodec.MJPEG, Width: 30, Height: 20}}
	s.Metadata.Set("comment", "Cover (front)")
	s.Metadata.Set("title", "A cover")
	block, err := Append(nil, s, picture)
	if err != nil {
		tb.Fatal(err)
	}
	return block
}

// TestRoundTrip writes a picture and reads it again. In the second case, the end of the picture is outside of the block.
func TestRoundTrip(t *testing.T) {
	picture := testmedia.Noise(1000)
	block := newBlock(t, picture)
	in := &avformat.Input{Warn: func(message string) { t.Error(message) }}
	if err := Read(in, block, false); err != nil {
		t.Fatal(err)
	}
	s := in.Streams[0]
	kind, _ := s.Metadata.Get("comment")
	title, _ := s.Metadata.Get("title")
	if s.ID != avcodec.MJPEG || s.Width != 30 || s.Height != 20 || kind != "Cover (front)" || title != "A cover" {
		t.Errorf("got %+v", s)
	}
	if !bytes.Equal(s.Picture.Data, picture) {
		t.Error("the picture is different")
	}
}

// TestIncorrectIcon verifies that an icon must have the correct size.
func TestIncorrectIcon(t *testing.T) {
	s := &avformat.Stream{Parameters: avcodec.Parameters{ID: avcodec.PNG, Width: 32, Height: 31}}
	s.Metadata.Set("comment", "32x32 pixels 'file icon'")
	if _, err := Append(nil, s, []byte{1}); err == nil {
		t.Error("an icon of 32x31 pixels gave no error")
	}
	s.ID, s.Height = "h264", 32
	if _, err := Append(nil, s, []byte{1}); err == nil {
		t.Error("a codec without a media type gave no error")
	}
}

// FuzzRead reads damaged blocks.
func FuzzRead(f *testing.F) {
	f.Add(newBlock(f, []byte("picture")), true)
	f.Fuzz(func(t *testing.T, block []byte, truncated bool) {
		in := &avformat.Input{Reader: avformat.NewReader(&testmedia.Memory{Data: block}), Warn: func(string) {}, Start: avutil.NoTimestamp}
		if err := Read(in, block, truncated); err != nil {
			t.Error(err)
		}
	})
}
