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
func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }

// BenchmarkRead measures the speed of a demuxer for uncompressed audio and for ADPCM audio.
func BenchmarkRead(b *testing.B) {
	all := formattest.Archive(b, files)
	for _, name := range []string{"pcm.fsb", "thp4.fsb", "large.vag"} {
		b.Run(name, func(b *testing.B) { formattest.BenchmarkRead(b, "", all[name]) })
	}
}
