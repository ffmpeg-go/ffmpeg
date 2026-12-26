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

package jpegxl_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/pictureparse"
	_ "github.com/avsuite-go/ffmpeg/avformat/jpegxl"
)

// files lists the files in testdata. A script made them. They have correct headers, but the pictures are not correct.
var files = []string{"frames.jxl", "parts.jxl"}

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", files...) }

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "jpegxl_anim", nil, formattest.Load(f, files[0]), formattest.Load(f, files[1]))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "jpegxl_anim", formattest.Load(b, files[0]))
}
