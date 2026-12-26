// Comparison of the outputs with many files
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
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// TestDividedOutputsAgainstFFmpeg compares all files that these muxers write: segments, HDS, Smooth Streaming, tee and fifo.
func TestDividedOutputsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	in := func(name string) string { return filepath.Join(input, name) }
	reftest.FFmpeg(t, "-i", "../../avcodec/h264/testdata/cabac.h264", "-c", "copy", "-bsf", "setts=ts=N*48000", "-bitexact", in("short.mp4"))
	reftest.FFmpeg(t, "-stream_loop", "99", "-i", in("short.mp4"), "-c", "copy", "-t", "8", "-bitexact", in("v.mp4"))
	reftest.FFmpeg(t, "-i", in("v.mp4"), "-f", "lavfi", "-i", "sine=d=8:r=44100", "-c:v", "copy", "-b:a", "64k", "-bitexact", in("av.mp4"))
	reftest.FFmpeg(t, "-i", in("av.mp4"), "-c", "copy", "-bitexact", in("av.ts"))
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc=s=64x48:r=25:d=5", "-timecode", "01:02:03:04", "-c:v", "mpeg2video", "-g", "25",
		"-bitexact", in("tc.mov"))

	var all []comparison
	// Without "-map 0", FFmpeg selects the streams from the codecs of the inner format.
	add := func(streams, output string, failure bool) {
		all = append(all, comparison{args: streams + " -c copy -fflags +bitexact " + output, out: ".", failure: failure})
	}
	const mp4, ts = "-i av.mp4 -map 0", "-i av.ts -map 0"
	for _, output := range []string{
		"-segment_list OUT/l.m3u8 OUT/%03d.ts", "-segment_list OUT/l.csv -reset_timestamps 1 OUT/%d.mp4",
		"-segment_wrap 2 -segment_start_number 5 -segment_wrap_number 2 -segment_list OUT/l.m3u8 -segment_list_size 3 OUT/%d.ts",
		"-individual_header_trailer 0 OUT/%d.mkv", "-write_header_trailer 0 OUT/%d.mkv", "-segment_header_filename OUT/h.mkv OUT/%d.mkv",
		"-segment_format mp4 -segment_format_options movflags=+frag_keyframe+empty_moov OUT/%d.xx",
		"-min_seg_duration 0.05 -write_empty_segments 1 OUT/%d.ts", "-initial_offset 3 OUT/%d.ts",
		"-break_non_keyframes 1 -reference_stream a:0 -segment_time_delta 0.02 OUT/%d.ts",
	} {
		add(mp4, "-f segment -segment_time 2 "+output, false)
	}
	add("-i av.mp4", "-f segment -segment_times 1,3.5,5 -segment_list OUT/l.ffconcat OUT/%d.mkv", false)
	add(mp4, "-f segment -segment_frames 30,60,170 -segment_list OUT/l.txt OUT/%d.nut", false)
	add("-i tc.mov -map 0:v", "-f segment -segment_time 2 -increment_tc 1 OUT/%d.mov", false)
	add(mp4+":a", "-f stream_segment -segment_time 1.5 -segment_format adts OUT/%d.xx", false)
	add(mp4, "-f segment -segment_time 3 -segment_times 3 OUT/%d.ts", true)
	add(mp4, "-f segment -segment_time 1 OUT/none.ts", true)

	for _, output := range []string{
		"OUT/a.ts|OUT/b.mp4|[f=mpegts:select=v]OUT/c.xx", "[select=a:f=adts]OUT/a.aac|OUT/b.mov", "[onfail=ignore]OUT/none/a.ts|OUT/b.mp4",
		"[bsfs/v=h264_mp4toannexb:f=h264:select=v]OUT/b.h264|OUT/c.mp4", "[f=segment:segment_time=2:segment_list=OUT/l.m3u8]OUT/%d.ts|OUT/b.ts",
		"[use_fifo=1:f=mp4:movflags=+faststart]OUT/a.xx|OUT/b.ts",
	} {
		add(mp4, "-f tee "+output, false)
	}
	add(ts, "-f tee [bsfs/v=dump_extra=freq=k:select=v:f=h264]OUT/a.264|[bsfs/a=null]OUT/b.ts", false)
	for _, output := range []string{"OUT/none/a.ts|OUT/b.mp4", "OUT/a.nut", "[f=]OUT/a.ts", "[bogus=1]OUT/a.ts", "[select=q]OUT/a.ts"} {
		add(mp4, "-f tee "+output, true)
	}

	for _, output := range []string{
		"OUT/o.ts", "-fifo_format mp4 -format_opts movflags=faststart -queue_size 3 OUT/o.xx", "-timeshift 0.1 OUT/o.mp4",
	} {
		add(mp4, "-f fifo "+output, false)
	}
	add(mp4, "-f fifo OUT/none/o.ts", true)
	add(mp4, "-f fifo -recovery_wait_streamtime 1 OUT/o.ts", true)

	for _, format := range []string{"-f hds ", "-f smoothstreaming "} {
		for _, options := range []string{
			"", "-min_frag_duration 1000000", "-min_frag_duration 0 -window_size 2 -extra_window_size 1", "-remove_at_exit 1",
		} {
			add(mp4, format+options+" OUT/o", false)
		}
		add(mp4+":a", format+"-min_frag_duration 1000000 OUT/o", false)
		add("-i av.mp4 -map 0:v -map 0:a -map 0:v", format+"-min_frag_duration 2000000 OUT/o", false)
		add(mp4, format+"OUT/none/o", true)
	}
	add(mp4, "-b:v 0 -f smoothstreaming -min_frag_duration 1000000 OUT/o", false)
	add(mp4, "-b:v 0 -f hds OUT/o", true)
	add(mp4, "-f smoothstreaming -min_frag_duration 500000 -lookahead_count 5 -window_size 1 -extra_window_size 0 OUT/o", false)
	compareAll(t, input, all)
}
