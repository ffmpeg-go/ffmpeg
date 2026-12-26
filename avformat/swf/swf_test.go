// Tests for SWF files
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

package swf_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	_ "github.com/avsuite-go/ffmpeg/avformat/swf"
)

// files is an archive with small files that have all variants of the format. A script made them.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite compares the files that the muxer makes with earlier results. Files with the same contents were equal to those of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "c.swf", Format: "swf", Sum: "765183dfd8ed93d00e239d4b3d2548bb"},
		{File: "c.swf", Format: "avm2", Sum: "af0ea7944921357002055250a09e1069"},
		{File: "jpgnew.swf", Format: "swf", Sum: "a85ba677f7cb9d368e75ccda01e30977"},
		{File: "e.swf", Format: "swf", Sum: "7fd2a7e2f892d478d7dea7a7b9be9830"},
	})
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "", formattest.Archive(b, files)["a.swf"])
}
