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
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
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

// TestUnpack separates packets that have two pictures. FFmpeg gives the same packets.
func TestUnpack(t *testing.T) {
	const (
		picture = "\x00\x00\x01\xB6"
		big     = picture + "a picture with real contents"
		text    = "\x00\x00\x01\xB2DivX503b1393"
	)
	for _, c := range []struct {
		name     string
		in, want []string
		warnings int
	}{
		{"usual packets", []string{big, picture + "1"}, []string{big, picture + "1"}, 0},
		{"text", []string{text + "p\x00" + big, big}, []string{text + "\x00\x00" + big, big}, 0},
		{"packed", []string{picture + "1" + picture + "2", picture + "0", picture + "3"}, []string{picture + "1", picture + "2", picture + "3"}, 0},
		{"a real picture after a packed one", []string{picture + "1" + picture + "2", big, picture}, []string{picture + "1", picture + "2", big}, 0},
		{"three pictures", []string{picture + "1" + picture + "2" + picture + "3"}, []string{picture + "1"}, 1},
		{"no empty picture", []string{picture + "1" + picture + "2", picture + "3" + picture + "4", picture}, []string{picture + "1", picture + "3", picture + "4"}, 1},
	} {
		warnings := 0
		format := &avcodec.BitstreamFormat{Warn: func(string) { warnings++ }}
		format.ID, format.Extradata = avcodec.MPEG4, []byte(text+"p\x00")
		f, err := avcodec.NewBitstreamFilter("mpeg4_unpack_bframes", format, nil)
		if err != nil {
			t.Fatal(err)
		}
		if string(format.Extradata) != text+"\x00\x00" {
			t.Errorf("got the extradata %q", format.Extradata)
		}
		var got []string
		for _, data := range c.in {
			if err := f.Filter(&avcodec.Packet{Data: []byte(data)}, func(p *avcodec.Packet) error {
				got = append(got, string(p.Data))
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		}
		if !slices.Equal(got, c.want) || warnings != c.warnings {
			t.Errorf("%s: got %q and %d messages, want %q and %d messages", c.name, got, warnings, c.want, c.warnings)
		}
	}
}
