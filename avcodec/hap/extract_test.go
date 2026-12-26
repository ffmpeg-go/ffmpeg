// Tests for the filter hapqa_extract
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

package hap

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// TestExtract gets the textures from a packet of Hap Q Alpha.
func TestExtract(t *testing.T) {
	const (
		color  = "\x05\x00\x00\xAFcolor"
		alpha  = "\x02\x00\x00\xA1al"
		packet = "\x0F\x00\x00\x0D" + color + alpha
	)
	for _, c := range []struct{ name, texture, in, want string }{
		{"the color", "color", packet, color},
		{"the transparency", "alpha", packet, alpha},
		{"the other order", "color", "\x0F\x00\x00\x0D" + alpha + color, color},
		{"no such texture", "alpha", "\x12\x00\x00\x0D" + color + color, ""},
		{"a packet with one texture", "color", color, ""},
		{"a packet that is too short", "color", packet[:9], ""},
		{"a large section", "color", "\x00\x00\x00\x0D\xFF\xFF\xFF\xFF" + color, ""},
		{"an empty packet", "color", "", ""},
	} {
		format := &avcodec.BitstreamFormat{Parameters: avcodec.Parameters{ID: "hap"}}
		f, err := avcodec.NewBitstreamFilter("hapqa_extract", format, map[string]string{"texture": c.texture})
		if err != nil {
			t.Fatal(err)
		}
		var got string
		err = f.Filter(&avcodec.Packet{Data: []byte(c.in)}, func(p *avcodec.Packet) error {
			got = string(p.Data)
			return nil
		})
		if got != c.want || (err != nil) != (c.want == "") {
			t.Errorf("%s: got %q and the error %v, want %q", c.name, got, err, c.want)
		}
	}
}
