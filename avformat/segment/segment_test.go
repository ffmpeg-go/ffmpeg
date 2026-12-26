// Tests of the segment muxer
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

package segment

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
)

func init() { new(formattest.Recorder).Register() }

// summary returns the first line, the first packet and the last line of a segment from the recorder.
//
// Parameters:
//   - t: the test.
//   - path: the file.
func summary(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	return strings.Join([]string{lines[0], lines[min(1, len(lines)-1)], lines[len(lines)-1]}, "|")
}

// TestSegments writes 5 seconds of video and audio, and examines the segments and the lists.
func TestSegments(t *testing.T) {
	const codecs = "header h264 aac"
	for _, test := range []struct {
		name, options, list string
		segments            []string
	}{
		{"time", "segment_time=2", "", []string{
			codecs + "|0 0 frame key|trailer", codecs + "|0 50 frame key|trailer", codecs + "|0 100 frame key|trailer",
		}},
		{"times", "segment_times=1,3 reset_timestamps=1", "", []string{
			codecs + "|0 0 frame key|trailer", codecs + "|0 0 frame key|trailer", codecs + "|0 0 frame key|trailer",
		}},
		{"frames", "segment_frames=50 segment_format_options=label=x", "", []string{
			"x h264 aac|0 0 frame key|trailer", "x h264 aac|0 50 frame key|trailer",
		}},
		{"no headers", "segment_time=3 individual_header_trailer=0", "", []string{
			codecs + "|0 0 frame key|1 74 frame key", "0 75 frame key|1 75 frame key|trailer",
		}},
		{"audio", "segment_time=2.5 reference_stream=a", "", []string{
			codecs + "|0 0 frame key|trailer", codecs + "|1 63 frame key|trailer",
		}},
		{"csv", "segment_time=2 segment_list=LIST", "0.record,0.000000,2.000000\n1.record,2.000000,4.000000\n2.record,4.000000,5.000000\n", nil},
		{"flat", "segment_time=2 segment_list=LIST segment_list_type=flat segment_list_size=1", "2.record\n", nil},
		{"concat", "segment_time=4 segment_list=LIST segment_list_type=ffconcat",
			"ffconcat version 1.0\nfile 0.record\nfile 1.record\n", nil},
		{"m3u8", "segment_time=4 segment_list=LIST segment_list_type=m3u8 segment_list_entry_prefix=a/",
			"#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-ALLOW-CACHE:YES\n#EXT-X-TARGETDURATION:4\n" +
				"#EXTINF:4.000000,\na/0.record\n#EXTINF:1.000000,\na/1.record\n#EXT-X-ENDLIST\n", nil},
	} {
		t.Run(test.name, func(t *testing.T) {
			directory := t.TempDir()
			options := map[string]string{"segment_list_type": "csv"}
			for option := range strings.FieldsSeq(strings.Replace(test.options, "LIST", filepath.Join(directory, "list"), 1)) {
				name, value, _ := strings.Cut(option, "=")
				options[name] = value
			}
			out, err := formattest.StartStreams(t, "segment", filepath.Join(directory, "%d.record"), options, avcodec.H264, avcodec.AAC)
			if err != nil {
				t.Fatal(err)
			}
			if err := formattest.WriteStreams(out, 5*formattest.FrameRate, nil); err != nil {
				t.Fatal(err)
			}
			for i, want := range test.segments {
				if got := summary(t, filepath.Join(directory, string(rune('0'+i))+".record")); got != want {
					t.Errorf("segment %d: got %q, want %q", i, got, want)
				}
			}
			if count := strings.Count(formattest.ListFiles(t, directory), ".record"); test.segments != nil && count != len(test.segments) {
				t.Errorf("got %d segments, want %d", count, len(test.segments))
			}
			if test.list != "" {
				got, err := os.ReadFile(filepath.Join(directory, "list"))
				if err != nil || string(got) != test.list {
					t.Errorf("%v: got the list\n%s\nwant\n%s", err, got, test.list)
				}
			}
		})
	}
}

// TestIncorrectOptions examines combinations that are not possible.
func TestIncorrectOptions(t *testing.T) {
	for _, options := range []map[string]string{
		{"segment_time": "1", "segment_times": "2"}, {"segment_times": "3,2"}, {"segment_frames": "0"}, {"min_seg_duration": "9"},
		{"reference_stream": "s:0"}, {"segment_atclocktime": "1", "segment_time": "-1"}, {"segment_format": "segment"},
		{"segment_format_options": "unknown=1"},
	} {
		out, err := formattest.StartStreams(t, "segment", filepath.Join(t.TempDir(), "%d.record"), options, avcodec.H264)
		if err == nil {
			t.Errorf("%v: got no error", options)
		}
		out.Writer.Close()
	}
}
