// Tests of the HDS muxer
// Copyright (c) 2026 The ffmpeg-go authors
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

package hds

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// TestFiles writes 5 seconds and examines the names and the sizes of the files. The comparison with FFmpeg examines the contents.
func TestFiles(t *testing.T) {
	for _, test := range []struct {
		name    string
		options map[string]string
		ids     []avcodec.ID
		want    string
	}{
		{"all", map[string]string{"min_frag_duration": "2000000"}, []avcodec.ID{avcodec.H264, avcodec.AAC},
			"index.f4m stream0.abst stream0Seg1-Frag1 stream0Seg1-Frag2 stream0Seg1-Frag3"},
		{"window", map[string]string{"min_frag_duration": "0", "window_size": "1", "extra_window_size": "1"}, []avcodec.ID{avcodec.H264},
			"index.f4m stream0.abst stream0Seg1-Frag4 stream0Seg1-Frag5"},
		{"groups", nil, []avcodec.ID{avcodec.H264, avcodec.AAC, avcodec.H264},
			"index.f4m stream0.abst stream0Seg1-Frag1 stream1.abst stream1Seg1-Frag1"},
		{"remove", map[string]string{"remove_at_exit": "1"}, []avcodec.ID{avcodec.AAC}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			directory := filepath.Join(parent, "o")
			out, err := formattest.StartStreams(t, "hds", directory, test.options, test.ids...)
			if err != nil {
				t.Fatal(err)
			}
			if err := formattest.WriteStreams(out, 5*formattest.FrameRate, nil); err != nil {
				t.Fatal(err)
			}
			var names []string
			for line := range strings.Lines(formattest.ListFiles(t, parent)) {
				names = append(names, strings.TrimPrefix(line[:strings.LastIndexByte(line, ' ')], "o/"))
			}
			if got := strings.Join(names, " "); got != test.want {
				t.Fatalf("got the files %s, want %s", got, test.want)
			}
			if test.want == "" {
				return
			}
			manifest, err := os.ReadFile(filepath.Join(directory, "index.f4m"))
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range []string{"<id>o</id>", "<streamType>recorded<", "<duration>4.960000<", `url="stream0.abst"`} {
				if !strings.Contains(string(manifest), part) {
					t.Errorf("the manifest does not have %s:\n%s", part, manifest)
				}
			}
		})
	}
}

// TestIncorrectStreams examines streams that the format cannot have.
func TestIncorrectStreams(t *testing.T) {
	if _, err := formattest.StartStreams(t, "hds", filepath.Join(t.TempDir(), "o"), nil, avcodec.AAC, "unknown"); err == nil {
		t.Error("got no error for an unknown codec")
	}
	if _, err := formattest.StartStreams(t, "hds", filepath.Join(t.TempDir(), "none", "o"), nil, avcodec.AAC); err == nil {
		t.Error("got no error for a directory that does not exist")
	}
}

// TestHeader reads FLV headers that are not correct.
func TestHeader(t *testing.T) {
	const file = "FLV\x01\x05\x00\x00\x00\x09\x00\x00\x00\x00"
	const script = "\x12\x00\x00\x01\x00\x00\x00\x00\x00\x00\x00x\x00\x00\x00\x0C"
	audio := "\x08" + script[1:]
	for data, correct := range map[string]bool{
		file + script + audio: true, file: false, file[:5]: false, file + script + script: false, file + script + audio + audio + audio: false,
		file + "\x12\x00\x00\x09" + script[4:]: false,
	} {
		if err := new(rendition).readHeader([]byte(data)); (err == nil) != correct {
			t.Errorf("%q: got the error %v", data, err)
		}
	}
}
