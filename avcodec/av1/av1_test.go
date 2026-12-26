// Tests for the units of AV1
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

package av1

import (
	"encoding/hex"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestSequence reads the header of a stream from the samples of FFmpeg.
func TestSequence(t *testing.T) {
	data, _ := hex.DecodeString("0a1d040000000400000061780000000a530000035f915f90bbb77e33efe601")
	u, err := ReadUnit(data)
	if err != nil || u.Type != SequenceHeader || len(u.Data) != len(data) {
		t.Fatalf("got %+v and %v", u, err)
	}
	s, err := ParseSequence(u.Payload)
	want := Sequence{BitDepth: 8, HalfWidth: true, HalfHeight: true}
	if s.Primaries != avutil.PrimariesUnspecified || s.HasColor {
		t.Errorf("the header must have no colors: %+v", s)
	}
	s.Primaries, s.Transfer, s.Space = want.Primaries, want.Transfer, want.Space
	if err != nil || s != want {
		t.Errorf("got %+v and %v, want %+v", s, err, want)
	}
	// The function finds the header after a temporal delimiter.
	if found, err := FindSequence(append([]byte{0x12, 0}, data...)); err != nil || found.BitDepth != want.BitDepth {
		t.Errorf("found %+v and %v", found, err)
	}
	if _, err := FindSequence([]byte{0x12, 0}); err == nil {
		t.Error("there is no error for a stream without a header")
	}
	for i := range data {
		_, _ = ParseSequence(data[:i])
		if _, err := ReadUnit(data[:i]); err == nil {
			t.Errorf("a unit with %d bytes is correct", i)
		}
	}
}

// TestStored removes the units that a file must not have.
func TestStored(t *testing.T) {
	// A temporal delimiter, a frame, padding and a frame without a size, which stays without it.
	got, err := AppendStored([]byte{9}, []byte{0x12, 0, 0x32, 2, 5, 6, 0x7A, 1, 0x80, 0x30, 7})
	if want := string([]byte{9, 0x32, 2, 5, 6, 0x30, 7}); err != nil || string(got) != want {
		t.Errorf("got % x and %v, want % x", got, err, want)
	}
}
