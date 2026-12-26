// Tests for ASTC and KTX files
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

package astc_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/astc"
)

// files is an archive with small files that have all variants of the format. A script made them.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite compares the files that the muxer makes with earlier results. Files with the same contents were equal to those of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "olu.ktx", Format: "ktx", Sum: "0d40eaee9dee89cc4f12cf807e85c9b3"},
		{File: "k0.ktx", Format: "ktx", Sum: "0dd791345bdf8b0cbf3f06e564f51d79"},
		{File: "a65_47_8_5.astc", Format: "ktx", Sum: "f0a28412b0cbae87144b2b7b01f8b99a"},
		{File: "a33_20_7_3.astc", Format: "astc", Sum: "5a61570b1a25d079240986c2baca6de8"},
		{File: "k0.ktx", Format: "astc", Sum: "2d220ba8b7aa5a535a21d2eebefe28ec"},
	})
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "", formattest.Archive(b, files)["k0.ktx"])
}
