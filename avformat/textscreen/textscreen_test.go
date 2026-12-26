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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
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

// TestImages shows a picture in a terminal.
func TestImages(t *testing.T) {
	file := formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MJPEG}, avutil.Rational{Num: 1, Den: 25})
		},
		Packets: formattest.Packets(0, 1, 1, func(int) ([]byte, bool) { return []byte("picture"), true }),
		Options: map[string]string{"display_width": "10", "display_height": "50%", "keep_aspect": "0"},
	}
	const start, end = "\x1b[?2026h\x1b7\x1b[H", "\x1b8\x1b[?2026l\x1b[999H\n"
	const size, data = "MultipartFile=inline=1;size=7;width=10;height=50%;preserveAspectRatio=0", "FilePart=cGljdHVyZQ=="
	for tmux, around := range map[string][2]string{"0": {"\x1b]1337;", "\a"}, "1": {"\x1bPtmux;\x1b\x1b]1337;", "\a\x1b\\"}} {
		file.Options["tmux"] = tmux
		want := start
		for _, command := range []string{size, data, "FileEnd"} {
			want += around[0] + command + around[1]
		}
		want += end
		if got := string(formattest.Write(t, "iterm2", file)); got != want {
			t.Errorf("tmux=%s: got %q, want %q", tmux, got, want)
		}
	}
}
