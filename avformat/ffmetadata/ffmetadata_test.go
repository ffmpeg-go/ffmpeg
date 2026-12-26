// Tests for the text files with metadata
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

package ffmetadata_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avformat/ffmetadata"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
)

// files lists the files in testdata.
var files = []string{
	"usual.ffmeta", // Tags with special characters, chapters without a start or an end, and streams.
	"crlf.ffmeta",  // The ends of the lines are those of Windows.
}

// TestRead compares the metadata with that of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) {
	for _, name := range files {
		formattest.CheckAddress(t, "", name)
		formattest.Damage(t, "", formattest.Load(t, name), nil)
	}
}

// TestWrite copies the metadata to a new file. The text is from FFmpeg.
func TestWrite(t *testing.T) {
	in, _ := formattest.Read(t, "", formattest.Load(t, files[0]), nil)
	f := formattest.Copy(in, nil, map[string]string{"fflags": "bitexact"})
	addStreams := f.Setup
	f.Setup = func(out *avformat.Output) {
		addStreams(out)
		out.Metadata.Merge(&in.Metadata)
		out.Chapters = in.Chapters
	}
	if got, want := string(formattest.Write(t, "ffmetadata", f)), string(formattest.Load(t, "copy.txt")); got != want {
		t.Errorf("got\n%swant\n%s", got, want)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "ffmetadata", nil, formattest.Load(f, files[0]), formattest.Load(f, files[1]))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "ffmetadata", formattest.Load(b, files[0]))
}
