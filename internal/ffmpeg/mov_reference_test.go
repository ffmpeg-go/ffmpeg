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
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// makeMovies writes the input files for [TestMOVAgainstFFmpeg] with the C version:
//   - in.mov: MPEG-4 video with B-frames, AAC audio and subtitles, with chapters and metadata.
//   - pcm.mov: two mono tracks and one stereo track without compression.
//   - av.mkv: AC-3, E-AC-3 and FLAC audio, uncompressed video and Motion JPEG.
//
// Parameters:
//   - t: the test.
//   - input: the directory for the files.
func makeMovies(t *testing.T, input string) {
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "s.srt", []byte("1\n00:00:00,100 --> 00:00:00,500\nHello\n\n2\n00:00:00,600 --> 00:00:00,900\n<i>World</i>\n"))
	write(t, input, "tags.txt", []byte(";FFMETADATA1\ntitle=T\nartist=A\ndate=2024\n"+
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=500\ntitle=One\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=500\nEND=1000\ntitle=Two\n"))
	in := func(name string) string { return filepath.Join(input, name) }
	reftest.FFmpeg(t, "-f", "lavfi", "-i", "testsrc=s=64x48:r=25:d=1", "-i", in("in.wav"), "-i", in("s.srt"), "-i", in("tags.txt"),
		"-map", "0", "-map", "1", "-map", "2", "-map_metadata", "3", "-c:v", "mpeg4", "-g", "10", "-bf", "2", "-c:a", "aac",
		"-c:s", "mov_text", "-metadata:s:a", "language=ger", "-bitexact", in("in.mov"))
	reftest.FFmpeg(t, "-i", in("in.wav"), "-filter_complex", "[0]channelsplit[a][b]", "-map", "[a]", "-map", "[b]", "-map", "0",
		"-c", "pcm_s24le", "-bitexact", in("pcm.mov"))
	reftest.FFmpeg(t, "-i", in("in.wav"), "-f", "lavfi", "-i", "testsrc=s=62x48:r=5:d=1", "-map", "0", "-map", "0", "-map", "0", "-map", "1", "-map", "1",
		"-ar", "48000", "-c:a:0", "ac3", "-c:a:1", "eac3", "-c:a:2", "flac", "-c:v:0", "v210", "-c:v:1", "mjpeg", "-bitexact", in("av.mkv"))
}

// TestMOVAgainstFFmpeg compares the files that the muxers of the MOV family write.
func TestMOVAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	makeMovies(t, input)
	const key = "-encryption_scheme cenc-aes-ctr -encryption_key 00112233445566778899aabbccddeeff -encryption_kid ffeeddccbbaa99887766554433221100"
	var all []comparison
	for _, options := range []string{
		"", "-movflags +faststart", "-movflags +frag_keyframe", "-movflags +empty_moov+frag_every_frame", "-movflags +frag_keyframe+delay_moov",
		"-movflags +cmaf+frag_keyframe", "-movflags +dash+global_sidx -frag_duration 300000", "-movflags +frag_keyframe+separate_moof",
		"-movflags +frag_keyframe+omit_tfhd_offset+skip_trailer", "-movflags +hybrid_fragmented", "-movflags +default_base_moof -frag_size 2000 -frag_interleave 2",
		"-movflags +negative_cts_offsets", "-movflags +use_metadata_tags -metadata custom=value", "-movflags +disable_chpl+write_gama+prefer_icc",
		"-movflags +skip_sidx+cmaf+frag_discont -fragment_index 5", "-moov_size 5000", "-use_editlist 0", "-use_editlist 1 -ss 0.3", "-brand test",
		"-movie_timescale 600 -video_track_timescale 90000", "-write_btrt 0 -empty_hdlr_name 1", "-skip_iods 0", "-write_prft pts -movflags +cmaf",
		"-streamid 0:7 -streamid 1:9 -streamid 2:11 -use_stream_ids_as_track_ids 1", key + " -map -0:s", key + " -map -0:a -map -0:s -movflags +frag_keyframe+empty_moov",
		"-metadata timecode=01:02:03:04", "-metadata timecode=01:02:03:04 -write_tmcd 0", "-map_chapters -1 -map_metadata -1",
		"-metadata creation_time=2024-05-06T07:08:09Z -metadata location=+27.5916+086.5640/ -metadata title-ger=Titel -metadata track=3/9",
		"-metadata:s:0 handler_name=Handler -metadata:s:0 encoder=Coder -disposition:a 0 -disposition:s forced", "-sar 4:3", "-tag:v xvid", "-tag:v nope",
		"-color_trc smpte2084 -color_primaries 9 -colorspace bt2020nc -color_range tv -movflags +write_colr", "-field_order tt", "-map 0:a",
	} {
		for _, format := range []string{"mov", "mp4"} {
			name := "out." + format
			all = append(all, comparison{args: "-i in.mov -map 0 -map -0:d -c copy " + options + " -bitexact OUT/" + name, out: name, failure: strings.Contains(options, "nope") || strings.Contains(options, "xvid") && format == "mp4"})
		}
	}
	const metadata = " -metadata title=T -metadata album=B -metadata track=4 -metadata date=2020 -metadata genre=G -metadata location=+27.5916-086.5640/"
	for _, options := range []string{
		"-f 3gp" + metadata, "-f 3g2" + metadata, "-f psp" + metadata, "-f ipod" + metadata, "-f f4v" + metadata, "-f ismv" + metadata,
		"-f ismv -ism_lookahead 2", "-f ismv -movflags +isml+frag_keyframe",
	} {
		all = append(all, comparison{args: "-i in.mov -map 0:v -map 0:a -c copy " + options + " -bitexact OUT/out", out: "out", failure: strings.HasPrefix(options, "-f f4v")})
	}
	for _, options := range []string{
		"-i pcm.mov -map 0 -c copy", "-i pcm.mov -map 0 -c copy -movflags +frag_keyframe", "-i av.mkv -map 0 -map -0:2 -c copy", "-i in.wav -c:a pcm_f32le",
		"-i in.wav -c:a pcm_s16be", "-i in.wav -c:a pcm_u8", "-i in.wav -c:a pcm_alaw", "-i in.wav -c:a flac", "-i in.wav -c:a mp2", "-i in.wav -ar 48000 -c:a ac3_fixed -movflags +empty_moov+delay_moov",
	} {
		for _, format := range []string{"mov", "mp4"} {
			name := "out." + format
			// The formats do not permit the same codecs. The error messages can be different.
			failure := format == "mov" && strings.Contains(options, "flac") || format == "mp4" && (strings.Contains(options, "av.mkv") || strings.Contains(options, "alaw") || strings.Contains(options, "u8"))
			all = append(all, comparison{args: options + " -bitexact OUT/" + name, out: name, failure: failure})
		}
	}
	all = append(all,
		comparison{args: "-i in.mov -map 0 -map -0:d -c copy -movflags +empty_moov+frag_keyframe -bitexact -f mp4 -"},
		comparison{args: "-i in.mov -map 0 -map -0:d -c copy -movflags +dash+delay_moov+frag_keyframe -bitexact -f mov -"},
		comparison{args: "-i in.mov -map 0 -map -0:d -c copy -f mp4 -", failure: true},
		comparison{args: "-f lavfi -i testsrc=s=51x40:r=5:d=1 -pix_fmt pal8 -c:v rawvideo -bitexact OUT/out.mov", out: "out.mov"},
		comparison{args: "-f lavfi -i testsrc=s=51x40:r=5:d=1 -pix_fmt gray -c:v rawvideo -bitexact OUT/out.mov", out: "out.mov"},
		comparison{args: "-f lavfi -i testsrc=s=51x40:r=5:d=1 -pix_fmt rgb555be -c:v rawvideo -movflags +write_gama+write_colr -bitexact OUT/out.mov", out: "out.mov"},
	)
	compareAll(t, input, all)
}
