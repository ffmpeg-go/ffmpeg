// Tests for the audio files of games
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

package gameaudio_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/pcm"
	_ "github.com/avsuite-go/ffmpeg/avformat/gameaudio"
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
		{File: "pcm.ast", Format: "ast", Sum: "7464c94f9d5b6f2988a1770a21f83c7c"},
		{File: "a.tun", Format: "alp", Sum: "4db5f79b5c8b72426bbf28644a174fc7"},
		{File: "b.alp", Format: "alp", Options: map[string]string{"type": "pcm"}, Sum: "5a39230c855947580149d7c851800606"},
		{File: "a.apm", Format: "apm", Sum: "9ccf5717320911c59f48f427708b95fc"},
		{File: "argo.asf", Format: "argo_asf", Sum: "e9ab6c2b8b27849db6598b403f8484b6"},
		{File: "argo.asf", Format: "argo_asf", Options: map[string]string{"version_major": "1", "version_minor": "1", "name": "abc"}, Sum: "f80794af00df9b90ce3e5f51dbb1d9f1"},
		{File: "argo_cvg/b.cvg", Format: "argo_cvg", Options: map[string]string{"skip_rate_check": "1", "loop": "1"}, Sum: "93ba17579ee34a05798b2b070defd1c9"},
		{File: "argo_cvg/b.cvg", Format: "argo_cvg", Sum: "b7c451dc55d9f4d0cf180a7c1e95a22d"},
	})
}

func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of a demuxer for uncompressed audio and for ADPCM audio.
func BenchmarkRead(b *testing.B) {
	all := formattest.Archive(b, files)
	for _, name := range []string{"pcm.fsb", "thp4.fsb", "large.vag"} {
		b.Run(name, func(b *testing.B) { formattest.BenchmarkRead(b, "", all[name]) })
	}
}
