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

package ffmpeg

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/subtest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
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
		// An MP4 file cannot have a subtitle whose end is not known.
		hasNoEnd := format == "sami" || format == "vplayer" || format == "subviewer1"
		all = append(all, comparison{args: in + " -c:s mov_text -bitexact OUT/out.mp4", out: "out.mp4", failure: hasNoEnd})
		add(in+" -bitexact OUT/out.ttml", "out.ttml")
	}
	const captions = " -map 0 -c copy -creation_time 2020-02-03T10:20:30 -override_time_code_rate 30 -bitexact -f "
	for _, out := range []struct{ input, format string }{
		{"example.jss", "jacosub"}, {"example.lrc", "lrc"}, {"example-microdvd.sub", "microdvd"}, {"example.scc", "rcwt"},
	} {
		add("-i "+out.input+" -map 0 -c copy -bitexact -f "+out.format+" OUT/out", "out")
	}
	add("-i example.scc"+captions+"mcc OUT/out.mcc", "out.mcc")
	add("-keep_ass_markup 1 -i example.srt -bitexact OUT/out.ass", "out.ass")
	add("-sub_charenc latin1 -i example.srt -bitexact OUT/out.ass", "out.ass")
	add("-i example.ass -ignore_readorder 1 -bitexact OUT/out.ass", "out.ass")
	add("-itsoffset 2 -i example.srt -metadata:s language=eng -bitexact OUT/out.mkv", "out.mkv")
	add("-i in.wav -i example.srt -map 0 -map 1 -map 1 -c:s:0 copy -c:s:1 webvtt -c:a pcm_s16le -bitexact OUT/out.mkv", "out.mkv")
	add("-i example.srt -map 0 -map 0 -c:s:0 ass -c:s:1 text -bitexact -f framemd5 -", "")
	compareAll(t, input, all)
}

// TestPictureSubtitlesAgainstFFmpeg converts and copies subtitles that are images.
func TestPictureSubtitlesAgainstFFmpeg(t *testing.T) {
	const source = "../../avcodec/bitmapsub/testdata/"
	input := t.TempDir()
	for _, name := range []string{"pictures.sup", "pictures.idx", "pictures.sub"} {
		data, err := os.ReadFile(source + name)
		if err != nil {
			t.Fatal(err)
		}
		write(t, input, name, data)
	}
	var all []comparison
	for _, name := range []string{"pictures.sup", "pictures.idx"} {
		in := "-i " + name + " -map 0 -c:s "
		for _, codec := range []string{"copy", "dvdsub", "dvbsub"} {
			for _, extension := range []string{".mkv", ".ts", ".vob"} {
				if codec == "dvbsub" && extension == ".vob" || strings.HasSuffix(name, "sup") && codec == "copy" && extension == ".vob" {
					continue // A program stream can have only the subtitles of a DVD.
				}
				all = append(all, comparison{args: in + codec + " -bitexact OUT/out" + extension, out: "out" + extension})
			}
		}
		all = append(all, comparison{args: "-ss 4 " + in + "copy -bitexact -f framecrc -"})
	}
	all = append(all, comparison{args: "-i pictures.idx -c:s xsub -bitexact OUT/out.avi", out: "out.avi"},
		comparison{args: "-i pictures.sup -map 0 -c copy -bitexact OUT/out.sup", out: "out.sup"})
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
			all = append(all, comparison{args: "-f " + format + " -i " + damaged + " -bitexact OUT/out.ass", out: "out.ass", damaged: true})
		}
	}
	compareAll(t, input, all)
}

// addCaptions puts captions into an H.264 file.
//
// Parameters:
//   - video: the file. Each picture must have only one slice.
//   - captions: the caption bytes. Each picture gets two of them.
func addCaptions(video, captions []byte) (file []byte) {
	start := []byte{0, 0, 1}
	for _, unit := range bytes.Split(video, start)[1:] {
		if kind := unit[0] & 31; (kind == 1 || kind == 5) && len(captions) > 1 {
			message := append([]byte("\xB5\x00\x31GA94\x03\xC1\xFF\xFC"), captions[0], captions[1], 0xFF)
			file = append(append(file, start...), 6, 4, byte(len(message)))
			file = append(append(file, message...), 0x80)
			captions = captions[2:]
		}
		file = append(append(file, start...), unit...)
	}
	return file
}

// TestVideoCaptionsAgainstFFmpeg gets the captions of the pictures with a filter graph.
func TestVideoCaptionsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	video, err := os.ReadFile("../../avcodec/h264/testdata/baseline.h264")
	if err != nil {
		t.Fatal(err)
	}
	write(t, input, "video.h264", addCaptions(video, []byte("\x94\x25\x94\xAD\x94\x70\xC8\xE5\xEC\xEC\xEF\x80\x94\xAD\xC8\x80")))
	write(t, input, "sound.wav", testmedia.WAVE(8000, 1, testmedia.Audio(8000*2, 1)))
	var all []comparison
	for _, args := range []string{
		"-f lavfi -i movie=video.h264[out0+subcc] -map 0:1 -f ass -bitexact -",
		"-real_time 1 -f lavfi -i movie=video.h264[out0+subcc] -map 0:1 -f srt -bitexact -",
		"-f lavfi -i movie=video.h264[out+subcc] -map 0:1 -c copy -f scc -",
		"-f lavfi -i movie=video.h264[out+subcc] -map 0 -c:s copy -f framecrc -",
		"-f lavfi -i movie=video.h264:loop=3:discontinuity=0.1 -f framecrc -",
		"-f lavfi -i amovie=sound.wav:sp=0.5 -f framecrc -",
		"-f lavfi -i movie=sound.wav:s=da:f=wav -f framecrc -",
		"-f lavfi -i movie=sound.wav:s=0:loop=2:discontinuity=1 -f framecrc -",
	} {
		all = append(all, comparison{args: args})
	}
	compareAll(t, input, all)
	for _, args := range []string{
		"movie=missing.wav", "movie=sound.wav", "movie", "movie=sound.wav:s=0+0[out0][out1]", "movie=sound.wav:s=9", "movie=sound.wav:s=x",
		"movie=sound.wav:s=0+0:loop=2[out0][out1]", "sine[out0+cc]",
	} {
		command := port(t, "-f", "lavfi", "-i", args, "-f", "null", "-")
		command.Dir = input
		if output, err := command.CombinedOutput(); err == nil {
			t.Errorf("%s gives no error: %s", args, output)
		}
	}
}
