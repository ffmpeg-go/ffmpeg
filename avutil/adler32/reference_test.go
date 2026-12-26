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

package adler32

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// TestUpdateAgainstFFmpeg compares the checksum of each video frame with the framecrc output of the C version.
func TestUpdateAgainstFFmpeg(t *testing.T) {
	const (
		width, height = 176, 144
		frameSize     = width * height * 3 / 2 // The yuv420p format has 1.5 bytes for each pixel.
		frames        = 10
	)
	data := sampleData(frames * frameSize)
	input := filepath.Join(t.TempDir(), "input.yuv")
	if err := os.WriteFile(input, data, 0o600); err != nil {
		t.Fatal(err)
	}
	out := reftest.FFmpeg(t, "-f", "rawvideo", "-pixel_format", "yuv420p", "-video_size", fmt.Sprintf("%dx%d", width, height),
		"-i", input, "-c", "copy", "-f", "framecrc", "-")

	// The checksum is the last field of each line that is not a comment.
	var want []string
	for line := range strings.Lines(string(out)) {
		if fields := strings.Split(strings.TrimSpace(line), ","); !strings.HasPrefix(line, "#") {
			want = append(want, strings.TrimSpace(fields[len(fields)-1]))
		}
	}
	if len(want) != frames {
		t.Fatalf("ffmpeg gave %d frames, want %d:\n%s", len(want), frames, bytes.TrimSpace(out))
	}
	for name, update := range updates.All() {
		for i := range frames {
			got := fmt.Sprintf("0x%08x", update(0, data[i*frameSize:(i+1)*frameSize]))
			if got != want[i] {
				t.Errorf("%s: frame %d: got %s, want %s", name, i, got, want[i])
			}
		}
	}
}
