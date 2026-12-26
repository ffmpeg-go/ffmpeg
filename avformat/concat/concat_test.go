// Tests for the demuxer that reads several files as one file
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

package concat_test

import (
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/avcodec/h264"
	_ "github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	_ "github.com/avsuite-go/ffmpeg/avformat/concat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	_ "github.com/avsuite-go/ffmpeg/avformat/mov"
	_ "github.com/avsuite-go/ffmpeg/avformat/mpegts"
)

// scripts lists the scripts in testdata.
var scripts = []string{
	"join.ffconcat",  // H.264 streams from MP4 files, whose durations are not in the script.
	"parts.ffconcat", // Parts of a file, and metadata for the packets.
	"codes.ffconcat", // Streams with their numbers in the file, and chapters.
}

// TestRead compares the packets and the streams with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, name := range scripts {
		formattest.CheckAddress(t, "", name)
	}
}

// TestMetadata examines the metadata in the packets of a file.
func TestMetadata(t *testing.T) {
	options := avformat.InputOptions{Private: map[string]string{"segment_time_metadata": "1"}}
	in, err := avformat.OpenInput(filepath.Join("testdata", scripts[1]), options)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	tags, err := avcodec.UnpackStrings(formattest.Next(t, in).SideData.Get(avcodec.SideStrings))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"key": "a  value", "lavf.concatdec.start_time": "0", "lavf.concatdec.duration": "300000"} {
		if got, _ := tags.Get(name); got != want {
			t.Errorf("%s: got %q, want %q", name, got, want)
		}
	}
}

// TestChapters examines the chapters that the option chapter_per_file adds.
func TestChapters(t *testing.T) {
	options := avformat.InputOptions{Private: map[string]string{"chapter_per_file": "1"}}
	in, err := avformat.OpenInput(filepath.Join("testdata", scripts[1]), options)
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	want := []int64{0, 300_000, 900_000}
	if len(in.Chapters) != len(want) {
		t.Fatalf("got %d chapters, want %d", len(in.Chapters), len(want))
	}
	for i, c := range in.Chapters {
		if title, _ := c.Metadata.Get("title"); c.Start != want[i] || title != "One" {
			t.Errorf("chapter %d starts at %d with the title %q, want %d", i, c.Start, title, want[i])
		}
	}
}

// TestErrors reads scripts with errors. The program must not open files outside of the directory of the script.
func TestErrors(t *testing.T) {
	const start = "ffconcat version 1.0\n"
	for script, want := range map[string]string{
		start:                                   "",
		start + "file ../secret":                "not safe",
		start + "file /etc/passwd":              "not safe",
		start + "file http://host/file":         "not safe",
		start + "file .hidden":                  "not safe",
		start + "file a\noption x y":            "safe 0",
		start + "file nothing":                  "impossible to open",
		start + "file":                          "string required",
		start + "other":                         "unknown keyword",
		start + "duration 1":                    "no file before",
		start + "stream_meta a b":               "no stream before",
		start + "stream\nstream_codec none":     "not found",
		start + "file a\ninpoint x":             "line 3",
		start + "file a\nin":                    "unknown keyword",
		start + "file a\ninpoint 2\noutpoint 1": "before its start",
		"ffconcat version 2.0\n":                "",
	} {
		_, err := avformat.NewInput(avformat.NewMemoryResource([]byte(script)), "", avformat.InputOptions{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: got the error %v, want %q", script, err, want)
		}
	}
}

// FuzzScript reads scripts that the fuzzer makes.
func FuzzScript(f *testing.F) {
	for _, name := range scripts {
		f.Add(formattest.Load(f, name))
	}
	f.Fuzz(func(t *testing.T, script []byte) { formattest.CheckDamaged(t, "concat", script, false) })
}

// BenchmarkRead measures the speed to open and to read the files of a script.
func BenchmarkRead(b *testing.B) {
	for b.Loop() {
		in, err := avformat.OpenInput(filepath.Join("testdata", scripts[1]), avformat.InputOptions{HeaderOnly: true})
		if err != nil {
			b.Fatal(err)
		}
		p := &avcodec.Packet{}
		for err = in.ReadPacket(p); err == nil; err = in.ReadPacket(p) {
			p.Release()
		}
		if err != io.EOF {
			b.Fatal(err)
		}
		in.Close()
	}
}
