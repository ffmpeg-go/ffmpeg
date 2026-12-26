// Tests of subtitle streams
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
	"os"
	"path/filepath"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
	"github.com/ffmpeg-go/ffmpeg/internal/subtest"
	"github.com/ffmpeg-go/ffmpeg/internal/testmedia"
)

// TestSubtitles converts subtitles without a filter graph.
func TestSubtitles(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, "in.srt", []byte("1\n00:00:01,000 --> 00:00:03,000\n<b>One</b>\n\n2\n00:00:02,000 --> 00:00:04,000\nTwo\n\n3\n00:00:05,000 --> 00:00:06,000\nThree\n"))
	const (
		one   = "00:01.000 --> 00:03.000\n<b>One</b>\n"
		two   = "00:02.000 --> 00:04.000\nTwo\n"
		three = "00:05.000 --> 00:06.000\nThree\n"
	)
	for _, test := range []struct{ input, output, want string }{
		{"", "", one + "\n" + two + "\n" + three},
		{"", "-t 3", one + "\n" + two},
		{"", "-ss 2", "00:00.000 --> 00:02.000\nTwo\n\n00:03.000 --> 00:04.000\nThree\n"},
		{"", "-frames:s 1", one},
		// As in FFmpeg, the last subtitle does not go to the output.
		{"-fix_sub_duration", "", "00:01.000 --> 00:02.000\n<b>One</b>\n\n" + two},
	} {
		mustRun(t, dir, "-y "+test.input+" -i in.srt "+test.output+" out.vtt")
		got, err := os.ReadFile(filepath.Join(dir, "out.vtt"))
		if err != nil {
			t.Fatal(err)
		}
		if want := "WEBVTT\n\n" + test.want; string(got) != want {
			t.Errorf("%s -i in.srt %s:\ngot:\n%s\nwant:\n%s", test.input, test.output, got, want)
		}
	}
	if output, err := port(t, "-y", "-i", filepath.Join(dir, "in.srt"), "-c:s", "nosuch", filepath.Join(dir, "out.vtt")).CombinedOutput(); err == nil {
		t.Errorf("an unknown encoder gives no error: %s", output)
	}
}

// TestSubtitlesAgainstFFmpeg compares the conversion of each example to each format, and the options for subtitles.
func TestSubtitlesAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 1, testmedia.Audio(8000*7, 1)))
	var all []comparison
	add := func(args, out string) { all = append(all, comparison{args: args, out: out}) }
	for name, format := range subtest.Samples {
		write(t, input, name, subtest.Load(t, name))
		in := "-f " + format + " -i " + name
		for _, out := range []string{"out.ass", "out.srt", "out.vtt"} {
			add(in+" -bitexact OUT/"+out, out)
			add("-fix_sub_duration "+in+" -bitexact OUT/"+out, out)
			add(in+" -ss 2 -t 5 -bitexact OUT/"+out, out)
		}
		add("-ss 3 "+in+" -c:s copy -bitexact -f framecrc -", "")
		add(in+" -c:s text -bitexact -f framecrc -", "")
		add(in+" -c:s ass -frames:s 2 -bitexact -f framecrc -", "")
		add(in+" -c:s srt -bitexact OUT/out.mkv", "out.mkv")
	}
	add("-keep_ass_markup 1 -i example.srt -bitexact OUT/out.ass", "out.ass")
	add("-sub_charenc latin1 -i example.srt -bitexact OUT/out.ass", "out.ass")
	add("-i example.ass -ignore_readorder 1 -bitexact OUT/out.ass", "out.ass")
	add("-itsoffset 2 -i example.srt -metadata:s language=eng -bitexact OUT/out.mkv", "out.mkv")
	add("-i in.wav -i example.srt -map 0 -map 1 -map 1 -c:s:0 copy -c:s:1 webvtt -c:a pcm_s16le -bitexact OUT/out.mkv", "out.mkv")
	add("-i example.srt -map 0 -map 0 -c:s:0 ass -c:s:1 text -bitexact -f framemd5 -", "")
	compareAll(t, input, all)
}

// TestDamagedSubtitlesAgainstFFmpeg converts files with errors.
func TestDamagedSubtitlesAgainstFFmpeg(t *testing.T) {
	reftest.FFmpeg(t, "-version")
	input := t.TempDir()
	var all []comparison
	for name, format := range subtest.Samples {
		file := subtest.Load(t, name)
		for i, change := range []string{"\n\n", "<", "\\N{\\b1", "99999", " --> ", "\r\n1\r\n", "\"", "&lt"} {
			at := len(file) * (2*i + 3) / 20
			damaged := string(rune('a'+i)) + name
			write(t, input, damaged, []byte(string(file[:at])+change+string(file[at+2:])))
			all = append(all, comparison{args: "-f " + format + " -i " + damaged + " -bitexact OUT/out.ass", out: "out.ass"})
		}
	}
	compareAll(t, input, all)
}
