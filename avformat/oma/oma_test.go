// Tests for the files of portable players of Sony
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

package oma_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/oma"
)

// files is an archive with small files that have all variants of the formats. A script made them, because FFmpeg has no muxer for
// most of the formats.
const files = "files.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite compares the files that the muxers make with the files of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "r1.oma", Format: "oma", Sum: "dfb44808e1f7e5b916252a40e55ce522"},
		{File: "leaf.oma", Format: "oma", Sum: "47a145e805527316c9064d4c76a3c367"},
		{File: "ch5.oma", Format: "oma", Sum: "fdd11ad54ac7d45979d4c3f5d401f15a"},
	})
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of a demuxer for uncompressed audio and for ADPCM audio.
func BenchmarkRead(b *testing.B) {
	all := formattest.Archive(b, files)
	for _, name := range []string{"leaf.oma", "al.oma"} {
		b.Run(name, func(b *testing.B) { formattest.BenchmarkRead(b, "", all[name]) })
	}
}
