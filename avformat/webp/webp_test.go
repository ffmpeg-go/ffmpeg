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

package webp_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/webp"
)

// name is a file with 6 frames, an ICC profile, EXIF data and XMP data. The pictures are not correct.
const name = "anim.webp"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", name) }

// TestLoop shows the pictures as frequently as the file tells.
func TestLoop(t *testing.T) {
	_, packets := formattest.Read(t, "webp_anim", formattest.Load(t, name), map[string]string{"ignore_loop": "0"})
	if len(packets) != 18 {
		t.Errorf("the file has 6 pictures and 3 repetitions, got %d packets", len(packets))
	}
}

// frames returns a file with some of the pictures in testdata.
//
// Parameters:
//   - tb: the test.
//   - names: the names of the pictures.
func frames(tb testing.TB, names ...string) formattest.File {
	file := formattest.File{Options: map[string]string{"loop": "7"}, Setup: func(out *avformat.Output) {
		out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: "webp", Width: 16, Height: 12}, avutil.Rational{Num: 1, Den: 5})
	}}
	file.Packets = formattest.Packets(0, len(names), 1, func(i int) ([]byte, bool) { return formattest.Load(tb, names[i]), true })
	return file
}

// TestWrite writes the same files as FFmpeg.
func TestWrite(t *testing.T) {
	if got := formattest.Write(t, "webp", frames(t, "1.webp", "2.webp", "3.webp")); !bytes.Equal(got, formattest.Load(t, "muxed.webp")) {
		t.Errorf("the animation is different: %q", got)
	}
	if got := formattest.Write(t, "webp", frames(t, "1.webp")); !bytes.Equal(got, formattest.Load(t, "1.webp")) {
		t.Errorf("the picture is different: %q", got)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.Fuzz(f, "webp_anim", nil, formattest.Load(f, name)) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "webp_anim", formattest.Load(b, name)) }

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	formattest.BenchmarkWrite(b, "webp", frames(b, "1.webp", "2.webp", "3.webp"))
}
