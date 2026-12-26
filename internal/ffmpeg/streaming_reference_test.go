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

package ffmpeg

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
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

// TestDASHMuxerAgainstFFmpeg compares all files that the DASH muxer writes.
func TestDASHMuxerAgainstFFmpeg(t *testing.T) {
	var all []comparison
	add := func(streams, options string, failure bool) {
		// The two programs can start in different seconds, thus the dates are not equal.
		all = append(all, comparison{args: "-i in.mp4 " + streams + " -c copy -bitexact " + options + " OUT/o.mpd", out: ".", failure: failure,
			ignore: "#EXT-X-PROGRAM-DATE-TIME"})
	}
	for _, options := range []string{
		"", "-seg_duration 2 -use_template 0", "-seg_duration 2 -use_timeline 0 -index_correction 1", "-seg_duration 2 -single_file 1",
		"-seg_duration 2 -single_file 1 -global_sidx 1 -hls_playlist 1", "-single_file_name x-$RepresentationID$-$Bandwidth$.$ext$",
		"-seg_duration 1 -window_size 3 -extra_window_size 2", "-seg_duration 1 -window_size 3 -extra_window_size 2 -use_template 0",
		"-seg_duration 2 -streaming 1", "-seg_duration 2 -streaming 1 -frag_type duration -frag_duration 0.5 -use_timeline 0",
		"-seg_duration 2 -frag_type pframes", "-seg_duration 2 -frag_type pframes -streaming 1 -use_timeline 0 -ldash 1",
		"-seg_duration 2 -init_seg_name i$RepresentationID$.$ext$ -media_seg_name $Time%09d$-$Number$-$RepresentationID$$$$Foo$.$ext$",
		"-mpd_profile dash+dvb_dash -metadata title=a<b>&'c", "-mpd_profile dvb_dash -seg_duration 3",
		"-min_playback_rate 0.96 -max_playback_rate 1.04 -utc_timing_url http://x/y -format_options movflags=cmaf",
		"-avoid_negative_ts make_zero -seg_duration 2",
	} {
		add("-map 0", options, false)
	}
	add("-map 0:a", "-seg_duration 2", false)
	add("-map 0:v -map 0:v -map 0:a", "-adaptation_sets id=0,seg_duration=3,streams=0␠"+
		"id=1,trick_id=0,frag_type=none,streams=1␠id=2,descriptor=<x/>,streams=a", false)
	for _, options := range []string{
		"-adaptation_sets id=0,streams=0", "-frag_type duration -frag_duration 9", "-lhls 1", "-mpd_profile dvb_dash -seg_duration 0.5",
	} {
		add("-map 0", options, true)
	}
	compareAll(t, streamingInput(t), all)
}
