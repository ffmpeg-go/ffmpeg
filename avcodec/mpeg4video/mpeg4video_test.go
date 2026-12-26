// Tests for the MPEG-4 video headers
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

package mpeg4video

import (
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// TestUserData finds the text of the encoder DivX.
func TestUserData(t *testing.T) {
	for _, c := range []struct {
		text            string
		hasDivX, packed bool
	}{
		{"DivX503b1393p", true, true}, {"DivX500Build413", true, false}, {"DivX", false, false}, {"XviD0050", false, false},
		{"Lavc63.16.100p", false, false},
	} {
		var h Headers
		data := append([]byte{0, 0, 1, 0xB2}, c.text...)
		if err := h.Read(&avcodec.Parameters{}, append(data, 0, 0, 1), true); err != nil {
			t.Errorf("%s: %v", c.text, err)
		}
		if h.hasDivX != c.hasDivX || h.Packed != c.packed {
			t.Errorf("%s: got %v and %v", c.text, h.hasDivX, h.Packed)
		}
	}
}

// TestTimes calculates the times of pictures that are not in the order of the display.
func TestTimes(t *testing.T) {
	h := Headers{FrameRate: avutil.Rational{Num: 25, Den: 1}}
	h.layer.timeBits = 5
	stream := &avcodec.Parameters{}
	for i, c := range []struct {
		first, second byte
		kind          avutil.PictureType
		time          int64
	}{
		{0x10, 0xC0, avutil.PictureI, 1},      // Type 0, no full second, 1 unit.
		{0x51, 0xC0, avutil.PictureP, 3},      // Type 1, 3 units.
		{0x91, 0x40, avutil.PictureB, 2},      // Type 2, 2 units.
		{0x68, 0xE0, avutil.PictureP, 25 + 3}, // Type 1, one more second, 3 units.
	} {
		if err := h.Read(stream, []byte{0, 0, 1, 0xB6, c.first, c.second, 0xFF}, false); err != nil {
			t.Fatal(err)
		}
		if h.Picture != c.kind || h.Time != c.time {
			t.Errorf("picture %d: got %v at %d, want %v at %d", i, h.Picture, h.Time, c.kind, c.time)
		}
	}
}
