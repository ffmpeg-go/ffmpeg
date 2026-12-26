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

package gif_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/pictureparse"
	_ "github.com/avsuite-go/ffmpeg/avformat/gif"
)

// name is a file that FFmpeg made with the options -loop 3 and -final_delay 50.
const name = "loop.gif"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", name) }

// TestLoop shows the pictures as frequently as the file tells.
func TestLoop(t *testing.T) {
	if _, packets := formattest.Read(t, "gif", formattest.Load(t, name), map[string]string{"ignore_loop": "0"}); len(packets) != 12 {
		t.Errorf("the file has 4 pictures and 3 repetitions, got %d packets", len(packets))
	}
}

// TestWrite writes the same files as FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckCopy(t, "gif", map[string]string{"loop": "3", "final_delay": "50"}, name)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.Fuzz(f, "gif", nil, formattest.Load(f, name)) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "gif", formattest.Load(b, name)) }

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "gif", formattest.Load(b, name), nil)
	formattest.BenchmarkWrite(b, "gif", formattest.Copy(in, packets, nil))
}
