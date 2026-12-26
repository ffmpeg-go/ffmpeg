// Tests for the files of sound recorders and samplers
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

package recorder_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/bsf"
	_ "github.com/avsuite-go/ffmpeg/avcodec/pcm"
	_ "github.com/avsuite-go/ffmpeg/avformat/recorder"
)

// files is an archive with small files that have all variants of the formats. A script made them, because FFmpeg has no muxer for
// most of the formats.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// FuzzDemuxer reads files that the fuzzer makes.
// TestWrite compares the files that the muxers make with the files of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "a.mmf", Format: "mmf", Sum: "4b7794b4406c0fbbe7ce70e7a3d815c0"},
		{File: "le.sox", Format: "sox", Sum: "1a9978d2d619a13422a9392d748059bb"},
		{File: "be.sox", Format: "sox", Sum: "d649a3affeebf84a48c18903e49c7064"},
		{File: "rso/a.rso", Format: "rso", Sum: "46c119f8719df6ec28f5975573b68a12"},
		{File: "daud/a.302", Format: "daud", Sum: "b0b66c1f1cc8822992f9eb3099d80a15"},
	})
}

func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of a demuxer for uncompressed audio and for ADPCM audio.
func BenchmarkRead(b *testing.B) {
	all := formattest.Archive(b, files)
	for _, name := range []string{"le.paf", "b14.sds", "var.qcp"} {
		b.Run(name, func(b *testing.B) { formattest.BenchmarkRead(b, "", all[name]) })
	}
}
