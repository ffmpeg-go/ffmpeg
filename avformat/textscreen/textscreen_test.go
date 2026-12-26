// Tests for text screens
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

package textscreen_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/textscreen"
)

// files is an archive with small files that have all variants of the format. A script made them.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "tty", formattest.Archive(b, files)["tty/s.nfo"])
}
