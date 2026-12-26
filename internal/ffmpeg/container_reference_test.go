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
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cbstest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// TestStreamOptionsAgainstFFmpeg compares the options for the metadata, the dispositions and the selection of streams. The
// input is an Ogg file with three streams and three chapters.
func TestStreamOptionsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "tags.txt", []byte(";FFMETADATA1\ntitle=T\nBPS=5\nCHAPTER000=00:00:00.000\nCHAPTER000NAME=One\n"+
		"CHAPTER001=00:00:00.200\nCHAPTER001NAME=Two\nCHAPTER002=00:00:00.600\n"))
	reftest.FFmpeg(t, "-i", filepath.Join(input, "in.wav"), "-i", filepath.Join(input, "tags.txt"),
		"-map", "0", "-map", "0", "-map", "0", "-map_metadata", "1", "-c", "flac", "-bitexact",
		"-metadata:s:0", "title=First", "-metadata:s:1", "language=ger", "-metadata:s:1", "NUMBER_OF_BYTES=7",
		"-disposition:2", "default+forced", filepath.Join(input, "in.ogg"))
	var all []comparison
	for _, options := range []string{
		"-c copy", "-c copy -map 0", "-map 0 -c copy -metadata title=New -metadata:s title=All -metadata:s:a:1 title=",
		"-map 0 -c copy -metadata:c:1 title=Changed", "-map 0 -c copy -map_chapters -1", "-c copy -map 0 -map_metadata -1",
		"-c copy -map 0 -map_metadata 0:s:0", "-c copy -map 0 -map_metadata:s:2 0:s:1", "-c copy -map 0 -map_metadata:s 0:g",
		"-c copy -map 0:m:language:ger", "-c copy -map 0:m:title", "-c copy -map 0:1 -map 0:a:2",
		"-c copy -map 0:u -map -0:0?", "-c copy -map 0:i:5?", "-c copy -map 0:i:99?", "-map 0 -c copy -t 0.5", "-map 0 -c copy -ss 0.3 -to 0.7",
		"-map 0 -c flac", "-map 0 -c flac -keep_metadata BPS", "-map 0 -c flac -keep_metadata:s NUMBER_OF_BYTES",
		"-map 0 -c:0 flac -c:1 copy -c:2 flac -metadata:s:1 BPS=3", "-map 0 -c copy -serial_offset 5", "-map 0 -c copy -page_duration 0",
		"-map 0 -c copy -page_duration 100000", "-c copy -map 0 -bsf:0 noise=drop=not(mod(n\\,3))", "-c copy -map 0 -bsf null,noise=amount=3",
	} {
		all = append(all, comparison{args: "-i in.ogg " + options + " -bitexact OUT/out.ogg", out: "out.ogg"})
	}
	for _, options := range []string{
		"-map 0:v", "-map 0 -map -0", "-c copy -map 0:u:0", "-c copy -map 0 -map_metadata 1", "-c copy -map 0 -map_chapters 3", "-c copy -metadata:x a=b", "-c copy -metadata:c:9 a=b",
		"-c copy -map 0 -map_metadata:c:0 0:c:1", "-c copy -map 0 -bsf nosuch", "-c copy -map 0 -disposition nosuch", "-c copy -map 0 -map_metadata 0:s:9", "-c copy -metadata:p:0 a=b",
	} {
		all = append(all, comparison{args: "-i in.ogg " + options + " OUT/out.ogg", out: "out.ogg", failure: true})
	}
	for _, options := range []string{"-bsf null", "-bsf:0 noise=drop=eq(n\\,2)", "-bsf noise=drop=-3", "-bsf noise=dropamount=2", "-bsf noise=drop=-n:amount=if(mod(n\\,2)\\,-1\\,10)",
		"-bsf chomp", "-bsf dump_extra", "-bsf dump_extra=all", "-bsf setts=PTS*2", "-bsf setts=time_base=1/1000", "-bsf setts=time_base=1/1000:prescale=1",
		"-bsf setts=ts=TS+N*10+TB*8000:pts=NEXT_PTS-PREV_INDURATION:dts=PREV_INDTS+STARTDTS:duration=if(eq(N\\,2)\\,SR\\,NEXT_DURATION)", "-discard:0 all", "-ss 0.4", "-itsoffset 0.5"} {
		all = append(all, comparison{args: options + " -i in.ogg -map 0 -c copy -bitexact -f framecrc -"})
	}
	compareAll(t, input, all)
}

// TestLayersAgainstFFmpeg writes a video stream and an LCEVC stream that belong together.
func TestLayersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	const count, frame = 10, 3600
	units := cbstest.LCEVC(t, 1, count, false)
	write(t, input, "lcevc.ts", formattest.Write(t, "mpegts", formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.LCEVC}, avutil.Rational{Num: 1, Den: 90000})
		},
		Packets: formattest.Packets(0, count, frame, func(i int) ([]byte, bool) {
			return cbstest.Join(t, avcodec.LCEVC, units[i:i+1]), i == 0
		}),
	}))
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc=s=64x48:r=25:d=0.4", "-c:v", "mpeg2video", "-bitexact", filepath.Join(input, "video.ts"))
	const inputs = "-i video.ts -i lcevc.ts -c copy -bitexact "
	compareAll(t, input, []comparison{
		{args: inputs + "-map 0 -map 1 -stream_group type=lcevc:st=0:st=1 OUT/out.ts", out: "out.ts"},
		{args: inputs + "-map 1 -map 0 -stream_group type=lcevc:st=1:st=0 -streamid 0:300 -streamid 1:301 OUT/out.ts", out: "out.ts"},
		{args: inputs + "-map 0 -map 1 -map 1 -stream_group type=lcevc:st=0:st=1:st=2 OUT/out.ts", failure: true},
	})

	// The packets of the base stream in the group get the data of the LCEVC stream.
	reftest.FFmpeg(t, "-i", filepath.Join(input, "video.ts"), "-i", filepath.Join(input, "lcevc.ts"), "-c", "copy", "-map", "0", "-map", "1",
		"-stream_group", "type=lcevc:st=0:st=1", filepath.Join(input, "both.ts"))
	var all []comparison
	for _, streams := range []string{"-map 0", "-map 0:0", "-map 0:1", "-map 0:1 -map 0:0"} {
		all = append(all, comparison{args: "-i both.ts -c copy " + streams + " -f framecrc -"})
	}
	compareAll(t, input, all)
}

// TestStreamProperties examines the dispositions, the programs and the attachments, which an Ogg file cannot store.
func TestStreamProperties(t *testing.T) {
	c, err := parseArguments(strings.Fields("-i a -streamid 1:33 -program title=x:program_num=7:st=0:st=1 -disposition:a:1 dub+forced b"))
	if err != nil {
		t.Fatal(err)
	}
	o := c.outputs[0]
	if stream, code, err := parseStreamCode(o.optionSet["streamid"][0].text); stream != 1 || code != 33 || err != nil {
		t.Errorf("the option -streamid gives %d, %d and %v", stream, code, err)
	}
	for _, value := range []string{"1", "1:", "a:1", "1:2:3"} {
		if _, _, err := parseStreamCode(value); err == nil {
			t.Errorf("the option -streamid accepts %q", value)
		}
	}
}

// TestMatroskaAgainstFFmpeg compares the files that the muxers for Matroska and WebM write, and the contents that the
// demuxer finds in files of the C version.
func TestMatroskaAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "s.srt", []byte("1\n00:00:00,100 --> 00:00:00,500\nHello\n\n2\n00:00:00,600 --> 00:00:00,900\n<i>World</i>\n"))
	write(t, input, "tags.txt", []byte(";FFMETADATA1\ntitle=T\nartist=A\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=500\ntitle=One\n"))
	in := func(name string) string { return filepath.Join(input, name) }
	reftest.FFmpeg(t, "-i", in("in.wav"), "-i", in("s.srt"), "-i", in("tags.txt"), "-f", "lavfi", "-i", "testsrc=s=64x48:r=25:d=1",
		"-map", "3", "-map", "0", "-map", "0", "-map", "1", "-c:v", "rawvideo", "-pix_fmt", "yuv420p", "-c:a:0", "flac", "-c:a:1", "pcm_s16le",
		"-c:s", "ass", "-map_metadata", "2", "-map_chapters", "2", "-metadata:s:1", "language=ger", "-disposition:2", "forced",
		"-attach", in("s.srt"), "-metadata:s:t", "mimetype=text/plain", "-bitexact", in("in.mkv"))
	reftest.FFmpeg(t, "-i", in("in.mkv"), "-map", "0:v", "-map", "0:a", "-c", "copy", "-bitexact", "-live", "1", in("live.mkv"))
	reftest.FFmpeg(t, "-i", in("in.mkv"), "-map", "0:v", "-map", "0:a", "-c", "copy", "-bitexact", "-map_metadata", "-1", "-cues_to_front", "1", in("front.mkv"))

	var all []comparison
	for _, options := range []string{
		"", "-live 1", "-cues_to_front 1", "-reserve_index_space 3000", "-cluster_size_limit 9000",
		"-cluster_time_limit 200", "-write_crc32 0", "-metadata_header_padding 500", "-default_mode infer", "-default_mode infer_no_subs",
		"-default_mode passthrough", "-allow_raw_vfw 1", "-flipped_raw_rgb 1", "-metadata title=New -metadata:s:0 DURATION=5",
		"-disposition:1 original+comment", "-metadata:s:v stereo_mode=left_right", "-ss 0.3 -t 0.4", "-output_ts_offset 5", "-map -0:t",
		"-color_trc smpte2084 -color_primaries 9 -colorspace bt2020nc -color_range tv", "-sar 4:3", "-chroma_sample_location topleft",
		"-field_order tt", "-avoid_negative_ts make_zero -output_ts_offset -1",
	} {
		all = append(all, comparison{args: "-i in.mkv -map 0 -c copy " + options + " -bitexact OUT/out.mkv", out: "out.mkv"})
	}
	for _, name := range []string{"in.mkv", "live.mkv", "front.mkv"} {
		for _, options := range []string{"", "-ss 0.5", "-ss 0.9", "-ss 5"} {
			all = append(all, comparison{args: options + " -i " + name + " -map 0 -c copy -f framecrc -"})
		}
		all = append(all, comparison{args: "-i pipe: -map 0 -c copy -f framecrc -", stdin: name})
	}
	all = append(all,
		comparison{args: "-i in.mkv -map 0 -c copy -bitexact -f matroska -"},
		comparison{args: "-i in.mkv -map 0:a -c copy -bitexact OUT/out.mka", out: "out.mka"},
		comparison{args: "-i in.wav -c:a flac -bitexact OUT/out.mka", out: "out.mka"},
		comparison{args: "-i in.mkv -map 0 -c copy OUT/out.webm", out: "out.webm", failure: true},
		comparison{args: "-i in.mkv -map 0 -c copy -reserve_index_space 40 OUT/out.mkv", out: "out.mkv", failure: true},
		comparison{args: "-i in.mkv -map 0 -c copy -cues_to_front 1 -live 1 -bitexact OUT/out.mkv", out: "out.mkv"},
	)
	compareAll(t, input, all)
}

// TestFLVMuxerAgainstFFmpeg compares the files that the FLV muxer writes. The inputs have the codecs of FLV and of enhanced RTMP.
func TestFLVMuxerAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	in := func(name string) string { return filepath.Join(input, name) }
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc=s=61x47:r=25:d=1", "-f", "lavfi", "-i", "sine=d=1:r=44100", "-bf", "2", "-g", "10",
		"-c:v", "mpeg4", "-c:a", "aac", "-metadata", "title=T", "-bitexact", in("in.mkv"))
	for _, codec := range []string{"pcm_u8", "pcm_s16be", "pcm_s16le", "pcm_alaw", "adpcm_swf", "aac", "flac", "ac3", "eac3"} {
		reftest.FFmpeg(t, "-f", "lavfi", "-i", "sine=d=0.3:r=44100", "-ac", "2", "-c", codec, "-strict", "-2", in(codec+".nut"))
	}
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "sine=d=0.3:r=48000", "-ac", "6", "-c", "aac", in("surround.nut"))

	const h264, hevc, vp9 = "h264.ts", "hevc.ts", "altref.ivf"
	for _, name := range []string{"avformat/mpegts/testdata/" + h264, "avformat/mpegts/testdata/" + hevc, "avcodec/vp9/testdata/" + vp9} {
		data, err := os.ReadFile(filepath.Join("../..", name))
		if err != nil {
			t.Fatal(err)
		}
		write(t, input, filepath.Base(name), data)
	}
	var all []comparison
	add := func(options string, failure bool) {
		all = append(all, comparison{args: options + " -c copy -bitexact OUT/out.flv", out: "out.flv", failure: failure})
	}
	for _, options := range []string{
		"", "-flvflags add_keyframe_index", "-flvflags no_metadata", "-flvflags no_duration_filesize+no_sequence_end",
		"-flvflags no_duration_filesize+add_keyframe_index", "-flvflags aac_seq_header_detect", "-ss 0.3 -metadata stereo=no",
		"-metadata creation_time=2024-05-06T07:08:09Z",
	} {
		add("-i in.mkv -strict -1 "+options, false)
	}
	for _, codec := range []string{"pcm_u8", "pcm_s16be", "pcm_s16le", "pcm_alaw", "adpcm_swf", "aac", "flac", "ac3", "eac3", "surround"} {
		add("-i "+codec+".nut", false)
	}
	for _, name := range []string{h264, hevc, vp9} {
		add("-i "+name, false)
		add("-i "+name+" -flvflags add_keyframe_index", false)
	}
	add("-i "+h264+" -i "+hevc+" -i "+vp9+" -i aac.nut -i flac.nut -map 0:v -map 1:v -map 2 -map 3 -map 4 -map 3", false)
	add("-i in.mkv", true)
	add("-i in.mkv -i in.mkv -map 0:v -map 1:v -strict -1", true)
	add("-i "+vp9+" -i "+vp9+" -map 0 -map 1 -flvflags add_keyframe_index", true)
	add("-i pcm_u8.nut -i pcm_u8.nut -map 0 -map 1", true)
	all = append(all, comparison{args: "-i in.mkv -strict -1 -c copy -bitexact -f flv -"})
	compareAll(t, input, all)
}

// TestCAFAgainstFFmpeg compares the files that the CAF muxer writes, and the packets that the demuxer finds in files of the C
// version.
func TestCAFAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	in := func(name string) string { return filepath.Join(input, name) }
	var all []comparison
	for _, codec := range []string{
		"pcm_s8", "pcm_s16le", "pcm_s16be", "pcm_s24le", "pcm_s32be", "pcm_f32le", "pcm_f64be", "pcm_alaw", "pcm_mulaw",
		"alac", "flac", "adpcm_ima_qt", "adpcm_ima_wav", "adpcm_ms",
	} {
		name := codec + ".caf"
		reftest.FFmpeg(t, "-i", in("in.wav"), "-c", codec, "-metadata", "title=T", "-metadata", "creation_time=2026-01-02", in(name))
		all = append(all,
			comparison{args: "-i " + name + " -c copy OUT/out.caf", out: "out.caf"},
			comparison{args: "-i pipe: -c copy -f framecrc -", stdin: name, failure: codec == "alac" || codec == "flac"},
			comparison{args: "-i " + name + " -c copy -f framecrc -"},
			comparison{args: "-ss 0.4 -i " + name + " -c copy -t 0.2 -f framecrc -"},
		)
	}
	for _, layout := range []string{"mono", "5.1", "5.1(side)", "4.1", "7.1", "hexagonal", "7.1.4", "4c"} {
		all = append(all, comparison{args: "-f s16le -ch_layout " + layout + " -i in.wav -c copy OUT/out.caf", out: "out.caf"})
	}
	all = append(all,
		comparison{args: "-i in.wav -bitexact OUT/out.caf", out: "out.caf"},
		comparison{args: "-i in.wav -bitexact -f caf -"},
		comparison{args: "-i flac.caf -c copy -f caf -", failure: true},
		comparison{args: "-i in.wav -c pcm_u8 OUT/out.caf", failure: true},
	)
	compareAll(t, input, all)
}

// TestNUTAgainstFFmpeg compares the files that the NUT muxer writes, and the packets that the demuxer finds in files of the C
// version.
func TestNUTAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	in := func(name string) string { return filepath.Join(input, name) }
	write(t, input, "tags.txt", []byte(";FFMETADATA1\ntitle=T\nartist=A\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=500\ntitle=One\n"))
	var all []comparison
	for _, file := range []struct{ name, options string }{
		{"mpeg4", "-c:v mpeg4 -bf 2 -c:a mp2 -disposition:a dub"},
		{"many", "-map 0 -map 1 -map 1 -c:v ffv1 -c:a:0 flac -c:a:1 pcm_s24le"},
		{"raw", "-c:v rawvideo -pix_fmt yuv422p10le -c:a vorbis -ac 2 -strict -2"},
		{"none", "-c:v mpeg4 -c:a pcm_s16le -syncpoints none -strict -2"},
		{"noindex", "-c:v mpeg4 -c:a ac3 -write_index 0"},
		{"timestamped", "-c:v mjpeg -c:a adpcm_ms -syncpoints timestamped -strict -2"},
	} {
		name := file.name + ".nut"
		arguments := []string{"-f", "lavfi", "-i", "testsrc2=s=128x96:r=25:d=2", "-f", "lavfi", "-i", "sine=440:d=2:r=48000", "-i", in("tags.txt"),
			"-map_metadata", "2", "-map_chapters", "2"}
		reftest.FFmpeg(t, append(append(arguments, strings.Fields(file.options)...), in(name))...)
		for _, options := range []string{"", "-write_index 0", "-syncpoints none -strict -2", "-t 1.3 -bitexact"} {
			all = append(all, comparison{args: "-i " + name + " -map 0 -c copy " + options + " OUT/out.nut", out: "out.nut"})
		}
		for _, options := range []string{"", "-ss 0.3", "-ss 1.9"} {
			all = append(all, comparison{args: options + " -i " + name + " -map 0 -c copy -f framecrc -"})
		}
		all = append(all, comparison{args: "-i pipe: -map 0 -c copy -f framecrc -", stdin: name})
	}
	all = append(all, comparison{args: "-i raw.nut -c copy -syncpoints none OUT/out.nut", out: "out.nut", failure: true})
	compareAll(t, input, all)
}
