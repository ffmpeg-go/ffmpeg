// Tests of the formats for web players against the C version of FFmpeg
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

package main

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
)

// streamingInput makes a file with one video stream and two audio streams, a file with subtitles, and files with a key.
//
// Parameters:
//   - t: the test.
func streamingInput(t *testing.T) string {
	input := t.TempDir()
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc=s=64x48:r=25:d=8", "-f", "lavfi", "-i", "sine=d=8:r=44100",
		"-f", "lavfi", "-i", "sine=d=8:r=48000:f=880", "-map", "0", "-map", "1", "-map", "2", "-bf", "2", "-g", "25", "-b:v", "100k",
		"-c:v", "mpeg4", "-c:a", "aac", "-b:a:0", "64k", "-b:a:1", "96k", "-bitexact", filepath.Join(input, "in.mp4"))
	write(t, input, "in.srt", []byte("1\n00:00:00,500 --> 00:00:01,000\nOne\n\n2\n00:00:03,200 --> 00:00:04,500\nTwo\n"))
	write(t, input, "key", []byte("0123456789abcdef"))
	write(t, input, "info", []byte("http://localhost/key\nkey\n"))
	write(t, input, "infoiv", []byte("http://localhost/key\nkey\n00112233445566778899aabbccddeeff\n"))
	return input
}

// TestHLSMuxerAgainstFFmpeg compares all files that the HLS muxer writes.
func TestHLSMuxerAgainstFFmpeg(t *testing.T) {
	input := streamingInput(t)
	var all []comparison
	add := func(streams, options, name string, failure bool) {
		all = append(all, comparison{args: "-i in.mp4 -i in.srt " + streams + " -c copy -c:s webvtt -bitexact " + options + " OUT/" + name, out: ".", failure: failure})
	}
	const av = "-map 0:v -map 0:a:0"
	for _, options := range []string{
		"", "-hls_playlist_type vod", "-hls_playlist_type event -hls_time 3", "-hls_list_size 0 -hls_flags single_file",
		"-hls_segment_filename OUT/s%%_%03d.ts -hls_base_url http://localhost/ -start_number 7 -hls_allow_cache 0",
		"-hls_list_size 2 -hls_flags delete_segments", "-hls_list_size 2 -hls_time 1 -hls_delete_threshold 3 -hls_flags delete_segments+temp_file",
		"-hls_flags round_durations+discont_start+omit_endlist+independent_segments", "-hls_flags split_by_time+iframes_only -hls_time 0.5",
		"-hls_list_size 2 -hls_init_time 1 -hls_time 2", "-hls_list_size 0 -hls_segment_size 60000",
		"-hls_key_info_file info", "-hls_key_info_file infoiv", "-hls_key_info_file info -hls_flags periodic_rekey",
		"-hls_segment_options pat_period=0.5:mpegts_start_pid=300", "-hls_segment_type fmp4 -hls_list_size 0",
		"-hls_segment_type fmp4 -hls_flags single_file", "-hls_segment_type fmp4 -hls_fmp4_init_resend 1 -hls_fmp4_init_filename i.mp4",
		"-cc_stream_map ccgroup:cc,instreamid:CC1,language:en␠ccgroup:cc,instreamid:SERVICE4 -master_pl_name m.m3u8",
	} {
		add(av, options, "o.m3u8", false)
	}
	add("-map 0:a", "-hls_list_size 0 -var_stream_map a:0␠a:1", "o%v.m3u8", false)
	add("-map 0:v -map 1", "", "o.m3u8", false)
	add("-map 0:v -map 1", "-hls_list_size 2 -hls_time 1 -hls_flags delete_segments", "o.m3u8", false)
	add("-map 0:v -map 1", "-hls_flags single_file", "o.m3u8", false)
	for _, options := range []string{
		"-var_stream_map v:0,agroup:g␠a:0,agroup:g,language:eng,default:1␠a:1,agroup:g,default:0",
		"-var_stream_map v:0,a:0,name:high␠a:1,name:low -hls_segment_type fmp4",
		"-var_stream_map v:0,a:0␠a:1 -hls_segment_type fmp4 -hls_fmp4_init_filename x_%v.mp4 -master_pl_publish_rate 2",
		"-var_stream_map v:0,a:0,s:0,sgroup:s,language:en,sname:English␠a:1",
	} {
		streams := "-map 0"
		if strings.Contains(options, "s:0") {
			streams = "-map 0 -map 1"
		}
		for _, name := range []string{"o_%v.m3u8", "d%v/o.m3u8"} {
			add(streams, options+" -master_pl_name m.m3u8", name, false)
		}
	}
	for _, options := range []string{
		"-hls_segment_filename OUT/x.ts", "-var_stream_map v:0,x:1", "-var_stream_map v:0␠a:0", "-hls_flags second_level_segment_index",
		"-cc_stream_map ccgroup:c,instreamid:CC7", "-hls_segment_options unknown=1", "-hls_segment_type fmp4 -hls_key_info_file info",
		"-hls_segment_type fmp4 -hls_segment_size 1000", "-hls_key_info_file none",
	} {
		add(av, options, "o.m3u8", true)
	}
	compareAll(t, input, all)
}
