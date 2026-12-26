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
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// writeInputs makes the input files of the tests in a new directory, which becomes the current directory.
//
// Parameters:
//   - t: the test.
func writeInputs(t *testing.T) {
	t.Helper()
	groups, err := os.ReadFile("../../avformat/mov/testdata/quicktime.mov") // It has a track with timecodes.
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	info := []byte("INFO")
	for _, tag := range [][2]string{
		{"INAM", "a \"b\" <c> & 'd' \\ é \x01\t`$x\r\n"}, {"IART", "bad \xff\xc3( \xed\xa0\x80 \xc0\x80 \xf8\x88\x80\x80\x80 end\xe2\x82"},
		{"ICMT", "x=y;z:|,#"},
	} {
		info = append(info, testmedia.Chunk(tag[0], append([]byte(tag[1]), 0))...)
	}
	for name, data := range map[string][]byte{
		"tags.wav":   testmedia.WAVE(8000, 1, testmedia.Audio(8000, 1)[:16000], testmedia.Chunk("LIST", info)),
		"three.wav":  testmedia.WAVE(8000, 3, testmedia.Noise(48000)),
		"video.yuv":  testmedia.Video(2), // Each picture has 352x288 pixels.
		"groups.mov": groups,
		"bad.wav":    []byte("not a file with sound"),
		"empty.wav":  nil,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
}

// writeChapters writes the file chapters.ogg, which has two streams with metadata and two chapters, the file bits.aac,
// which shows its bit rate only in its frames, and the files immersive.iamf and immersive.mp4 with IAMF sound.
func writeChapters(t *testing.T) {
	t.Helper()
	reftest.FFmpeg(t, "-i", "tags.wav", "-map", "0", "-map", "0", "-c", "flac", "-bitexact", "-metadata:s", "language=ger",
		"-metadata:s:0", "CHAPTER001=00:00:00.000", "-metadata:s:0", "CHAPTER001NAME=One", "-metadata:s:0", "CHAPTER002=00:00:00.700",
		"-disposition:1", "default", "-serial_offset", "1", "chapters.ogg")
	reftest.FFmpeg(t, "-i", "tags.wav", "-c", "aac", "-bitexact", "bits.aac")
	for _, name := range []string{"immersive.iamf", "immersive.mp4"} {
		reftest.FFmpeg(t, "-i", "tags.wav", "-filter_complex", "[0]asplit=4[a][b][c][d];[a]aformat=cl=stereo[x];[b]aformat=cl=stereo[y]",
			"-map", "[x]", "-map", "[y]", "-map", "[c]", "-map", "[d]", "-c:a", "flac",
			"-bitexact", "-streamid", "0:0", "-streamid", "1:1", "-streamid", "2:2", "-streamid", "3:3",
			"-stream_group", "type=iamf_audio_element:id=5:st=0:st=1:st=2:st=3:default_w=3,demixing=parameter_id=998:dmixp_mode=2,"+
				"recon_gain=parameter_id=101,layer=ch_layout=stereo,layer=ch_layout=5.1(side):flags=recon_gain:output_gain_flags=FL:output_gain=0.5",
			"-stream_group", "type=iamf_mix_presentation:id=9:stg=0:annotations=en-us=Mix,submix=parameter_id=100:parameter_rate=8000:default_mix_gain=0.7|"+
				"element=stg=0:parameter_id=100:annotations=en-us=Part|layout=sound_system=stereo:integrated_loudness=1.0:true_peak=0.3|layout=layout_type=binaural",
			name)
	}
}

// TestAgainstFFprobe compares the output and the exit code with the C version. The first word in a line can be "FAIL",
// which shows that the C version must fail.
func TestAgainstFFprobe(t *testing.T) {
	const video = " -f rawvideo -pixel_format yuv420p10le -video_size 176x144 video.yuv"
	tests := strings.Split(strings.TrimSpace(`
-show_format -show_streams tags.wav -pretty
-show_format -show_streams three.wav
-show_streams -unit three.wav
-show_format -show_streams -prefix three.wav
-show_format -byte_binary_prefix -prefix three.wav
-show_streams -count_frames -count_packets -sexagesimal three.wav
-show_packets three.wav -read_intervals 0.5%+0.2,0.1%+#3
-show_packets three.wav -read_intervals %+#2,0.5%0.8 -of csv
-show_frames three.wav -read_intervals 0.7 -of compact=nk=1:p=0
FAIL -show_packets three.wav -read_intervals +0.25%0.5 -of json
FAIL -show_packets three.wav -read_intervals 1,
FAIL -show_error nofile.wav
FAIL -show_error -show_format bad.wav -of xml
FAIL -show_error empty.wav -of json
-show_entries stream=codec_name,channels:format=duration three.wav -of csv=p=0
-show_entries format_tags=title tags.wav
-show_entries tags tags.wav -of flat=s=_:h=0
-show_entries stream_disposition=default,dub tags.wav -of json
-show_entries packet=pts_time,size -select_streams a:0 tags.wav -of csv
-show_entries packet=size -select_streams v tags.wav
FAIL -show_entries STREAM tags.wav
FAIL -show_entries nosuch=x tags.wav
-show_entries stream= tags.wav
-show_format tags.wav -of csv=e=none
-show_format tags.wav -of csv=e=c:s=;
-show_format tags.wav -of compact=e=csv:s=x
FAIL -show_format tags.wav -of compact=s=xy
FAIL -show_format tags.wav -of csv=e=x
-show_format tags.wav -of ini=h=0
-show_format tags.wav -of xml=q=1
-show_format tags.wav -of xml=x=1
FAIL -show_format tags.wav -of xml=x=1 -unit
-show_format -show_streams -show_packets tags.wav -of json=compact=1
-show_format tags.wav -of default=nw=1:nk=1
-show_format tags.wav -of json=sv=ignore
-show_format tags.wav -of json=sv=replace:svr=?
FAIL -show_format tags.wav -of json=sv=fail
FAIL -show_format tags.wav -of nosuch
FAIL -show_format tags.wav -of json=nosuch=1
FAIL -show_format tags.wav -of json=c
-show_format -show_streams -show_optional_fields never tags.wav
-show_format -show_streams -show_optional_fields always tags.wav -of json
-show_packets -show_streams -show_data tags.wav
-show_packets -show_data -data_dump_format base64 tags.wav
-show_packets -show_data_hash sha512/224 tags.wav -of xml
-show_packets -show_data_hash CRC32 tags.wav -of csv
FAIL -show_packets -show_data_hash nosuch tags.wav
-show_pixel_formats
-show_pixel_formats -of json
-show_entries pixel_format_flags=alpha -of csv
-show_library_versions -of ini
FAIL -show_versions -bitexact
-show_chapters -show_programs -show_stream_groups tags.wav -of json
-show_chapters -show_programs -show_stream_groups tags.wav -of xml
-show_streams -bitexact`+video+`
-show_streams -analyze_frames`+video+`
-show_frames -show_packets -bitexact -framerate 30000/1001 -of json`+video+`
-show_format -show_streams -show_packets -f s16le -sample_rate 8000 -ch_layout stereo video.yuv
-show_format -show_streams -f lavfi -i testsrc2=d=0.1,setsar=4/3[out0];sine=d=0.1[out1]
-show_frames -show_packets -show_format -f lavfi -i sine=d=0.1 -of json
-show_format tags.wav -print_filename other.wav
FAIL -show_streams tags.wav -c:a pcm_s24le
FAIL -show_streams tags.wav -c pcm_s16le
FAIL -show_format tags.wav three.wav
FAIL -show_format
FAIL -nosuchoption 1 tags.wav
-show_format -noprivate -- tags.wav
-show_format -show_streams -show_chapters -show_packets chapters.ogg
-show_format -show_streams bits.aac
-show_entries stream=index:stream_tags:stream_disposition chapters.ogg -of json
-show_entries packet=pos,flags -select_streams m:language:ger chapters.ogg
FAIL -show_entries stream=index -select_streams disp:default chapters.ogg
-show_frames -select_streams i:1 -threads 1 chapters.ogg
-show_packets -read_intervals 0.5%+0.3 chapters.ogg
-show_stream_groups -show_format -bitexact groups.mov
-show_stream_groups -bitexact groups.mov -of json
-show_entries stream=index -select_streams g:0 groups.mov
-show_entries stream=index -select_streams g:0:1 groups.mov
-show_entries stream=index -select_streams g:0:v groups.mov
-show_entries stream=index -select_streams g:#5 groups.mov
-show_entries stream=index -select_streams g:i:0x5:v groups.mov
FAIL -show_entries stream=index -select_streams g:#7 groups.mov
FAIL -show_entries stream=index -select_streams g:9 groups.mov
-show_stream_groups -show_streams -show_format immersive.iamf
-show_stream_groups -show_packets immersive.iamf -of json
-show_stream_groups -show_streams -show_format immersive.mp4
-show_packets -show_data_hash md5 -select_streams g:0:1 immersive.mp4
-sections`), "\n")
	for _, format := range []string{"default", "compact", "csv", "flat", "ini", "json", "xml"} {
		tests = append(tests, "-show_format -show_streams -show_packets -show_frames tags.wav -of "+format,
			"-show_format -show_streams -show_packets -show_frames -of "+format+video)
	}
	writeInputs(t)
	writeChapters(t)
	for _, test := range tests {
		arguments, failure := strings.CutPrefix(test, "FAIL ")
		t.Run(strings.ReplaceAll(arguments, "/", "_"), func(t *testing.T) {
			t.Parallel()
			fields := strings.Fields(arguments)
			want, err := reftest.Probe(t, fields...).Output()
			if failure != (err != nil) {
				t.Fatalf("the C version of FFmpeg: %v", err)
			}
			var got, messages bytes.Buffer
			if code := run(append([]string{"-v", "error"}, fields...), &got, &messages); failure != (code != 0) {
				t.Fatalf("exit code %d\n%s", code, &messages)
			}
			if bytes.Equal(got.Bytes(), want) {
				return
			}
			gotLines, wantLines := strings.Split(got.String(), "\n"), strings.Split(string(want), "\n")
			for i := range min(len(gotLines), len(wantLines)) {
				if gotLines[i] != wantLines[i] {
					t.Fatalf("line %d: got %q, want %q", i+1, gotLines[i], wantLines[i])
				}
			}
			t.Fatalf("got %d lines, want %d", len(gotLines), len(wantLines))
		})
	}
}

// TestRun does operations that do not agree with the C version, or that change files.
func TestRun(t *testing.T) {
	writeInputs(t)
	// probe runs the command and returns its output.
	probe := func(arguments string) (output string, code int) {
		var stdout, stderr strings.Builder
		code = run(append([]string{"-v", "error"}, strings.Fields(arguments)...), &stdout, &stderr)
		return stdout.String() + stderr.String(), code
	}
	for arguments, want := range map[string]string{
		"-h":                    "Usage: ffprobe",
		"-version":              "ffprobe version",
		"-demuxers":             "wav",
		"-show_program_version": "compiler_ident=go",
		"-show_entries stream_group=nb_streams,type:stream=index groups.mov": "nb_streams=2\ntype=Track Reference",
		// FFmpeg shows the size of a C structure.
		"-show_entries packet=size:frame=pkt_size,width -f lavfi testsrc=d=0.04": "size=0\n[/PACKET]\n[FRAME]\npkt_size=0\nwidth=320",
	} {
		if got, code := probe(arguments); code != 0 || !strings.Contains(got, want) {
			t.Errorf("%s: exit code %d, got %q, want %q", arguments, code, got, want)
		}
	}
	if output, code := probe("-show_log 1 tags.wav"); code != 1 || !strings.Contains(output, "not supported yet") {
		t.Errorf("-show_log: exit code %d, output %q", code, output)
	}
	if output, code := probe("-show_entries format=nb_streams -o out.txt tags.wav"); code != 0 || output != "" {
		t.Errorf("-o: exit code %d, output %q", code, output)
	}
	if data, err := os.ReadFile("out.txt"); err != nil || string(data) != "[FORMAT]\nnb_streams=1\n[/FORMAT]\n" {
		t.Errorf("-o: got %q, %v", data, err)
	}
}

// FuzzArguments makes sure that no arguments cause a panic. It does not open files.
func FuzzArguments(f *testing.F) {
	f.Add("-show_entries stream=a,b:format -of csv=p=0 -read_intervals 1%+#5 x")
	f.Add("-c:a pcm_s16le -show_data_hash md5 -select_streams v:0 -- -x")
	f.Fuzz(func(_ *testing.T, arguments string) {
		_, _ = parseArguments(strings.Fields(arguments))
	})
}
