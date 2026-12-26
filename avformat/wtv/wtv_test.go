// Tests for WTV files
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

package wtv_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/ac3"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegvideo"
	_ "github.com/avsuite-go/ffmpeg/avformat/wtv"
)

// files is an archive with small files that have all variants of the format. A script made them.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite compares the files that the muxer makes with earlier results. Files with the same contents were equal to those of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "all.wtv", Format: "wtv", Sum: "71bac807eb07cefce8c472c1ead06aab"},
		{File: "plain.wtv", Format: "wtv", Sum: "eea8a101578fce04937479061ec39748"},
		{File: "mp1a.wtv", Format: "wtv", Sum: "6fcc902bf67d12a9f7f4e9258a12040c"},
		{File: "stream2late.wtv", Format: "wtv", Sum: "a9ca4662b000f5d1f140f653442c8906"},
		{File: "tagp.wtv", Format: "wtv", Sum: "3f10fb004ec9da2dc667f1a825097bda"},
	})
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "", formattest.Archive(b, files)["plain.wtv"])
}
