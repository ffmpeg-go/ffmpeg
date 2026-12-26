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

package avcodec

import (
	"bytes"
	"math"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// TestSideDataLayout examines the bytes of side data, which must be the same as the bytes of the C structures.
func TestSideDataLayout(t *testing.T) {
	light := ContentLight{Max: 1000, MaxAverage: 400}
	data := PackSideData(light)
	if want := []byte{0xE8, 3, 0, 0, 0x90, 1, 0, 0}; !bytes.Equal(data, want) {
		t.Errorf("got % x, want % x", data, want)
	}
	if got, correct := UnpackSideData[ContentLight](data); !correct || got != light {
		t.Errorf("got %+v, %v", got, correct)
	}
	if _, correct := UnpackSideData[ContentLight](data[:7]); correct {
		t.Error("the function accepts data that is too short")
	}
	for name, size := range map[string][2]int{
		"stereo 3D": {len(PackSideData(Stereo3D{})), 36}, "spherical": {len(PackSideData(Spherical{})), 36},
		"mastering display": {len(PackSideData(MasteringDisplay{})), 88}, "matrix": {len(PackSideData(DisplayMatrix{})), 36},
		"Dolby Vision": {len(PackSideData(DolbyVision{})), 9},
	} {
		if size[0] != size[1] {
			t.Errorf("%s: %d bytes, want %d", name, size[0], size[1])
		}
	}
}

// TestDisplayMatrix makes matrices for rotations and calculates the angles again.
func TestDisplayMatrix(t *testing.T) {
	for _, angle := range []float64{0, 45, 90, -135, 180, -30.5} {
		m := NewRotation(angle)
		if got := m.Rotation(); math.Abs(math.Remainder(got+angle, 360)) > 1e-3 {
			t.Errorf("the rotation of %g degrees gives %g", angle, got)
		}
	}
	m := NewRotation(0)
	m.Flip(true, false)
	if m[0] >= 0 || m[4] <= 0 {
		t.Errorf("the matrix after a horizontal flip is %v", m)
	}
	if empty := (DisplayMatrix{}); !math.IsNaN(empty.Rotation()) {
		t.Error("an empty matrix has a rotation")
	}
}

// TestStringSideData examines the metadata in a packet.
func TestStringSideData(t *testing.T) {
	var metadata avutil.Dict
	metadata.Set("title", "One")
	metadata.Set("empty", "")
	data := PackStrings(&metadata)
	if want := "title\x00One\x00empty\x00\x00"; string(data) != want {
		t.Errorf("got %q, want %q", data, want)
	}
	got, err := UnpackStrings(data)
	if title, _ := got.Get("title"); err != nil || got.Len() != 2 || title != "One" {
		t.Errorf("got %v, %v", got, err)
	}
	if _, err := UnpackStrings(data[:3]); err == nil {
		t.Error("the function accepts data without the last zero")
	}
}
