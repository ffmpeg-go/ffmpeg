// Tests for the files with old video formats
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

package oldvideo_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files is an archive with small files that have all variants of the formats. A script made them, because FFmpeg has no muxer for
// most of the formats.
const files = "files.zip"

// rare is an archive with files of security cameras, television receivers, scientific cameras and other rare devices.
const rare = "rare.zip"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestReadRare does the same as TestRead for the second archive.
func TestReadRare(t *testing.T) { formattest.CheckArchive(t, rare) }

// TestReadParts reads a recording that has four more files.
func TestReadParts(t *testing.T) { formattest.CheckAddress(t, "mlv", "a.MLV") }

// TestWrite compares the files that the muxers make with the files of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "a.roq", Format: "roq", Sum: "e18398251f609dc01c5a6d5e2d5ff422"},
		{File: "stereo.roq", Format: "roq", Sum: "cb565860ac76dc92464033f02761f480"},
		{File: "silent.roq", Format: "roq", Sum: "836419171c4ca2017969f592d3e0032b"},
		{File: "a.mjpg", Format: "smjpeg", Sum: "25330d06f1ec5408cdf2bc872ad4481f"},
		{File: "raw.cpk", Format: "film_cpk", Sum: "b839f3aff486e3d347608b2cede8082c"},
		{File: "filmstrip/a.flm", Format: "filmstrip", Sum: "d873a5d90ec89058a6d89324568ae17d"},
	})
	formattest.CheckArchiveRemux(t, rare, []formattest.Rewrite{
		{File: "a.pdv", Format: "pdv", Options: map[string]string{"max_frames": "40"}, Sum: "1b74c6f1e70d6647f981268b60fdae7d"},
	})
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// FuzzRareDemuxer does the same as FuzzDemuxer for the second archive.
func FuzzRareDemuxer(f *testing.F) { formattest.FuzzArchive(f, rare) }

// BenchmarkRead measures the speed of demuxers with small packets, with an index and with compressed headers.
func BenchmarkRead(b *testing.B) {
	all := formattest.Archive(b, files)
	for _, name := range []string{"a.roq", "a.cpk", "a.smk", "a.moflex"} {
		b.Run(name, func(b *testing.B) { formattest.BenchmarkRead(b, "", all[name]) })
	}
}
