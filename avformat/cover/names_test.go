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

package cover

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
)

// TestCodecForName examines the names of some files.
func TestCodecForName(t *testing.T) {
	for name, want := range map[string]avcodec.ID{"a/front.JPG": "mjpeg", "b.c.png": "png", "font.ttf": "", "png": "", "": ""} {
		if got := CodecForName(name); got != want {
			t.Errorf("%q: got %q, want %q", name, got, want)
		}
	}
}
