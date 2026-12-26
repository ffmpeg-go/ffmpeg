// Tests of the Smooth Streaming muxer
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

package smoothstreaming

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

// TestFiles writes 5 seconds and examines the names of the files and the manifest. The comparison with FFmpeg examines the
// contents.
func TestFiles(t *testing.T) {
	for _, test := range []struct {
		name     string
		options  map[string]string
		ids      []avcodec.ID
		files    int
		manifest []string // Parts of the manifest.
	}{
		{"all", map[string]string{"min_frag_duration": "2000000"}, []avcodec.ID{avcodec.H264, avcodec.AAC}, 13, []string{
			`Duration="50000000">`, `<QualityLevel Index="0" Bitrate="100000" FourCC="H264" MaxWidth="64" MaxHeight="48" ` +
				`CodecPrivateData="000000016742001e0000000168ce" />`,
			"<c n=\"0\" d=\"20000000\" />\n<c n=\"1\" d=\"20000000\" />\n<c n=\"2\" d=\"10000000\" />\n",
			`FourCC="AACL" SamplingRate="48000" Channels="2" BitsPerSample="16" PacketSize="4" AudioTag="255" CodecPrivateData="1190"`,
		}},
		{"window", map[string]string{"min_frag_duration": "0", "window_size": "1", "extra_window_size": "0", "lookahead_count": "1"},
			[]avcodec.ID{avcodec.H264}, 5, []string{`<c t="40000000" d="10000000" />`}},
		{"remove", map[string]string{"remove_at_exit": "1"}, []avcodec.ID{avcodec.AAC}, 0, nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent := t.TempDir()
			directory := filepath.Join(parent, "o")
			out, err := formattest.StartStreams(t, "smoothstreaming", directory, test.options, test.ids...)
			if err != nil {
				t.Fatal(err)
			}
			if err := formattest.WriteStreams(out, 5*formattest.FrameRate, nil); err != nil {
				t.Fatal(err)
			}
			files := formattest.ListFiles(t, parent)
			if got := strings.Count(files, "\n"); got != test.files {
				t.Errorf("got %d files, want %d:\n%s", got, test.files, files)
			}
			if test.manifest == nil {
				return
			}
			manifest, err := os.ReadFile(filepath.Join(directory, "Manifest"))
			if err != nil {
				t.Fatal(err)
			}
			for _, part := range test.manifest {
				if !strings.Contains(string(manifest), part) {
					t.Errorf("the manifest does not have %s:\n%s", part, manifest)
				}
			}
		})
	}
}

// TestLookahead examines that an old fragment gets the time of the fragment after it. Both of its files must have it.
func TestLookahead(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "o")
	options := map[string]string{"min_frag_duration": "2000000", "lookahead_count": "1"}
	out, err := formattest.StartStreams(t, "smoothstreaming", directory, options, avcodec.H264)
	if err != nil {
		t.Fatal(err)
	}
	if err := formattest.WriteStreams(out, 5*formattest.FrameRate, nil); err != nil {
		t.Fatal(err)
	}
	want := binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64([]byte{1}, 20_000_000), 20_000_000)
	for _, name := range []string{"Fragments(video=0)", "FragmentInfo(video=0)"} {
		data, err := os.ReadFile(filepath.Join(directory, "QualityLevels(100000)", name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), string(want)) {
			t.Errorf("%s does not have the time of the subsequent fragment", name)
		}
	}
}

// TestConfiguration reads H.264 configurations, also incorrect ones. The function returns those as they are.
func TestConfiguration(t *testing.T) {
	correct := "\x01\x42\x00\x1E\xFF\xE1\x00\x02\x67\x42\x01\x00\x01\x68"
	for data, want := range map[string]string{
		correct: "\x00\x00\x00\x01\x67\x42\x00\x00\x00\x01\x68", correct[:13]: correct[:13], correct[:9] + "\x01\x02": correct[:9] + "\x01\x02",
		"": "",
	} {
		if got := string(firstParameterSets([]byte(data))); got != want {
			t.Errorf("%q: got %q, want %q", data, got, want)
		}
	}
}

// FuzzFragment examines that incorrect fragments cause only an error.
func FuzzFragment(f *testing.F) {
	f.Add([]byte("\x00\x00\x00\x18moof\x00\x00\x00\x08mfhd\x00\x00\x00\x08traf"))
	f.Fuzz(func(t *testing.T, data []byte) {
		if _, _, size, err := fragmentTimes(data); err == nil && size > len(data) {
			t.Errorf("the header has %d bytes, but the fragment has only %d", size, len(data))
		}
	})
}
