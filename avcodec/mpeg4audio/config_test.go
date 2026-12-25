// Tests for the configuration of MPEG-4 audio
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

package mpeg4audio

import "testing"

// TestParse reads configurations of AAC and of its extensions.
func TestParse(t *testing.T) {
	for _, c := range []struct {
		name string
		data []byte
		want Config
	}{
		{"stereo", []byte{0x12, 0x10}, Config{Object: AACLC, RateIndex: 4, SampleRate: 44100, ChannelConfig: 2, Channels: 2, SBR: Unknown}},
		{"with SBR after it", []byte{0x13, 0x08, 0x56, 0xE5, 0x9D, 0x48, 0x80}, Config{
			Object: AACLC, RateIndex: 6, SampleRate: 24000, ChannelConfig: 1, Channels: 1, SBR: Present, PS: Present,
			Extension: SBR, ExtensionIndex: 3, ExtensionRate: 48000,
		}},
		{"with SBR before it", []byte{0x2B, 0x09, 0x88, 0x00}, Config{
			Object: AACLC, RateIndex: 6, SampleRate: 24000, ChannelConfig: 1, Channels: 1, SBR: Present, PS: Unknown,
			Extension: SBR, ExtensionIndex: 3, ExtensionRate: 48000,
		}},
	} {
		got, err := Parse(c.data, true)
		c.want.Size, c.want.FrameLength, c.want.ShortFrames = got.Size, got.FrameLength, got.ShortFrames
		if err != nil || got != c.want {
			t.Errorf("%s: got %+v and %v, want %+v", c.name, got, err, c.want)
		}
	}
	if _, err := Parse(nil, true); err == nil {
		t.Error("an empty configuration is correct")
	}
}
