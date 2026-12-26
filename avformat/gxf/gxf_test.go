// Tests for GXF files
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

package gxf_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/bsf"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegvideo"
	_ "github.com/avsuite-go/ffmpeg/avformat/gxf"
)

// files is an archive with small files from the muxer of FFmpeg. A script changed most of them to get the other variants of the format.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite compares the files that the muxer makes with earlier results. Files with the same contents were equal to those of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "two.gxf", Format: "gxf", Sum: "2d8f2afa717f4b912e4d5bfae4109c67"},
		{File: "pal.gxf", Format: "gxf", Sum: "827a4941a39e98e1ce24091caeee2092"},
		{File: "m1.gxf", Format: "gxf", Sum: "85512c0507771bb0b83a0973fc005957"},
		{File: "mj.gxf", Format: "gxf", Sum: "0f0c5a9134c4b1deab16d053c9269b2b"},
		{File: "order.gxf", Format: "gxf", Sum: "9810ca4ac876f6765be7d3db1dff2577"},
	})
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "", formattest.Archive(b, files)["two.gxf"])
}
