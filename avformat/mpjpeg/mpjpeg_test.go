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

package mpjpeg_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/mpjpeg"
)

// files lists the files in testdata. FFmpeg made the first file. The second one does not give the sizes of the pictures.
var files = []string{"parts.mjpg", "nosize.mjpg"}

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "mpjpeg", files...) }

// TestStrict examines that the demuxer uses the correct boundary if the program asks for it.
func TestStrict(t *testing.T) {
	_, packets := formattest.Read(t, "mpjpeg", formattest.Load(t, files[0]), map[string]string{"strict_mime_boundary": "1"})
	if len(packets) != 3 {
		t.Errorf("got %d packets, want 3", len(packets))
	}
}

// pictures returns the pictures of the first file. The decoder finds their size, but this test does not include it.
//
// Parameters:
//   - tb: the test.
//   - options: the options of the muxer.
func pictures(tb testing.TB, options map[string]string) formattest.File {
	in, packets := formattest.Read(tb, "mpjpeg", formattest.Load(tb, files[0]), nil)
	in.Streams[0].Width, in.Streams[0].Height = 32, 16
	return formattest.Copy(in, packets, options)
}

// TestWrite writes the same file as FFmpeg.
func TestWrite(t *testing.T) {
	if got := formattest.Write(t, "mpjpeg", pictures(t, nil)); !bytes.Equal(got, formattest.Load(t, files[0])) {
		t.Errorf("the file is different: %.200q", got)
	}
}

// TestBoundary examines the option of the muxer.
func TestBoundary(t *testing.T) {
	got := formattest.Write(t, "mpjpeg", pictures(t, map[string]string{"boundary_tag": "limit"}))
	if n := strings.Count(string(got), "\r\n--limit\r\n"); n != 3 {
		t.Errorf("got %d boundaries: %.200q", n, got)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "mpjpeg", nil, formattest.Load(f, files[0]), formattest.Load(f, files[1]))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "mpjpeg", formattest.Load(b, files[0]))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	formattest.BenchmarkWrite(b, "mpjpeg", pictures(b, nil))
}
