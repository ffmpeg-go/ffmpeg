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
	"cmp"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// madeFile is a file that the C version makes for a test of a demuxer.
type madeFile struct {
	name    string
	inputs  string   // The inputs. If it is empty, they are a video of 2 seconds and a sound.
	options string   // The options for the output.
	always  string   // The options for the input in all comparisons.
	read    []string // More options for the input. Each element is one more comparison.
	noPipe  bool     // The results can be different if the input is not seekable.
	ignore  string   // The start of the lines of the result that can be different.
}

// compareDemuxers makes files with the C version and compares the packets that the demuxers find. It reads the files from the
// start, after a seek operation and from a pipe.
//
// Parameters:
//   - t: the test.
//   - files: the files.
func compareDemuxers(t *testing.T, files []madeFile) {
	t.Helper()
	input := t.TempDir()
	var all []comparison
	for _, f := range files {
		inputs := cmp.Or(f.inputs, "-f lavfi -i testsrc2=s=128x96:r=25:d=2 -f lavfi -i sine=440:d=2:r=44100")
		args := strings.Fields(inputs + " -bitexact -threads 1 -metadata title=T " + f.options)
		reftest.FFmpeg(t, append(args, filepath.Join(input, f.name))...)
		for _, options := range append([]string{"", "-ss 0.7", "-ss 1.9"}, f.read...) {
			all = append(all, comparison{args: f.always + " " + options + " -i " + f.name + " -map 0 -c copy -f framecrc -", ignore: f.ignore})
		}
		if !f.noPipe {
			all = append(all, comparison{args: f.always + " -i pipe: -map 0 -c copy -f framecrc -", stdin: f.name, ignore: f.ignore})
		}
	}
	compareAll(t, input, all)
}

// TestFLVAgainstFFmpeg compares the FLV demuxer with the C version.
func TestFLVAgainstFFmpeg(t *testing.T) {
	const (
		first  = "-stream_loop 9 -i ../../avcodec/vp9/testdata/altref.ivf "
		second = "-stream_loop 9 -i ../../avcodec/vp9/testdata/lossless.ivf "
		sound  = "-f lavfi -i sine=440:d=2:r=44100 "
	)
	options := []string{"-flv_metadata 1", "-flv_full_metadata 1", "-flv_ignore_prevtag 1", "-fflags ignidx"}
	compareDemuxers(t, []madeFile{
		{name: "adpcm.flv", inputs: first + sound, options: "-map 0 -c:v copy -map 1 -c:a adpcm_swf", read: options},
		{name: "keyframes.flv", inputs: second + sound, options: "-map 0 -c:v copy -map 1 -c:a pcm_s16le -flvflags add_keyframe_index", read: options},
		{name: "aac.flv", inputs: first + sound, options: "-map 0 -c:v copy -map 1 -c:a aac -ac 2", read: options},
		{name: "tracks.flv", inputs: second + first, options: "-map 1 -map 0 -c copy", read: options},
		{name: "enhanced.flv", options: "-map 1 -map 1 -c:a:0 ac3 -c:a:1 flac -strict -2 -ac 6"},
		{name: "surround.flv", options: "-map 1 -c:a eac3 -ac 6"},
		{name: "alaw.flv", options: "-map 1 -c:a pcm_alaw -ar 8000"},
		{name: "bytes.flv", options: "-map 1 -c:a pcm_u8 -ar 11025"},
	})
}

// TestAVIAgainstFFmpeg compares the AVI demuxer with the C version.
func TestAVIAgainstFFmpeg(t *testing.T) {
	compareDemuxers(t, []madeFile{
		{name: "mpeg4.avi", options: "-c:v mpeg4 -g 9 -bf 2 -c:a mp2", read: []string{"-fflags ignidx", "-use_odml 0", "-fflags sortdts"}},
		{name: "raw.avi", options: "-c:v rawvideo -pix_fmt bgr24 -c:a pcm_s16le -r 5"},
		{name: "palette.avi", options: "-c:v rawvideo -pix_fmt pal8 -c:a adpcm_ima_wav -r 5"},
		{name: "ac3.avi", options: "-c:v mjpeg -c:a ac3 -ac 6"},
		{name: "aac.avi", options: "-c:v msmpeg4v3 -c:a aac"},
		{name: "tracks.avi", options: "-map 1 -map 0 -map 1 -c:v huffyuv -c:a:0 pcm_mulaw -c:a:1 flac"},
		{name: "small.amv", options: "-s 160x120 -r 15 -c:v amv -pix_fmt yuvj420p -strict -1 -c:a adpcm_ima_amv -ar 22050 -ac 1 -block_size 1470"},
	})
}

// TestASFAgainstFFmpeg compares the ASF demuxer and the ASF muxers with the C version.
func TestASFAgainstFFmpeg(t *testing.T) {
	compareDemuxers(t, []madeFile{
		{name: "usual.wmv", options: "-c:v wmv2 -g 9 -c:a wmav2", read: []string{"-no_resync_search 1"}},
		{name: "tracks.asf", options: "-map 1 -map 0 -map 1 -c:v msmpeg4v3 -g 5 -c:a:0 mp2 -c:a:1 wmav1 -packet_size 900 -aspect 16:9 " +
			"-metadata title=T -metadata album=A -metadata:s:0 language=eng -metadata:s:2 language=ger"},
		{name: "reorder.asf", options: "-c:v mpeg4 -bf 2 -c:a pcm_s16le"},
		{name: "small.wma", options: "-vn -c:a wmav2 -packet_size 100"},
	})
	var all []comparison
	for _, options := range []string{
		"-c:v mpeg4 -g 5 -c:a pcm_s16le", "-c:v mpeg4 -bf 1 -c:a mp2 -packet_size 1000 -metadata creation_time=2020-02-03T04:05:06",
		"-c:v mpeg2video -r 25 -c:a ac3 -metadata:s:a language=fre -metadata comment=C -metadata title=T", "-vn -c:a flac -packet_size 100",
	} {
		for _, format := range []string{"asf", "asf_stream"} {
			all = append(all, comparison{args: "-f lavfi -i testsrc=s=64x64:d=2 -f lavfi -i sine=440:d=2 -bitexact " + options + " -f " + format + " OUT/a.asf"})
		}
	}
	compareAll(t, "../../avformat/asf/testdata", all)
}

// TestRealMediaAgainstFFmpeg compares the demuxer and the muxer for RealMedia files with the C version.
func TestRealMediaAgainstFFmpeg(t *testing.T) {
	compareDemuxers(t, []madeFile{
		{name: "usual.rm", options: "-c:v rv10 -g 9 -c:a ac3 -b:a 128k -metadata author=A -metadata comment=C"},
		{name: "large.rm", options: "-map 1 -map 0 -c:v rv20 -g 5 -s 704x576 -b:v 4M -c:a ac3 -ac 6 -ar 48000"},
		{name: "audio.ra", options: "-vn -c:a ac3 -ar 32000 -f rm"},
	})
	compareAll(t, "../../avformat/rm/testdata", []comparison{
		{args: "-i usual.rm -map 0 -c copy -bitexact -metadata title=New OUT/a.rm"},
		{args: "-i usual.rm -map 0:v -map 0:v -c copy -bitexact OUT/a.rm"},
		{args: "-i usual.rm -map 0 -c copy -bitexact -f rm pipe:1"},
		{args: "-i frames.ra -c copy -bitexact -f rm OUT/a.ra"},
		{args: "-i frames.ra -c copy -f framecrc -"},
		{args: "-i old.ra -c copy -f framecrc -"},
	})
}

// TestMXFAgainstFFmpeg compares the MXF demuxer with the C version.
func TestMXFAgainstFFmpeg(t *testing.T) {
	const studio = "-f lavfi -i testsrc2=s=720x576:r=25:d=0.5 -f lavfi -i sine=440:d=0.4:r=48000 "
	compareDemuxers(t, []madeFile{
		{name: "usual.mxf", options: "-map 0 -map 1 -map 1 -c:v mpeg2video -g 9 -bf 2 -c:a:0 pcm_s16le -c:a:1 pcm_s24le -ar 48000 -timecode 01:02:03:04"},
		{name: "ntsc.mxf", options: "-c:v mpeg2video -r 30000/1001 -c:a pcm_s16le -ar 48000"},
		{name: "cinema.mxf", options: "-c:v jpeg2000 -an -r 24"},
		{name: "sound.mxf", options: "-vn -c:a pcm_s16le -ar 48000 -f mxf_opatom"},
		{name: "tape.mxf", inputs: studio, options: "-vf scale=720:608,noise=alls=30:allf=t -c:v mpeg2video -g 1 -flags +ildct+low_delay -dc 2 -non_linear_quant 1 -intra_vlc 1 -qscale 1 -ps 1 " +
			"-qmin 1 -qmax 12 -rc_max_vbv_use 1 -rc_min_vbv_use 1 -pix_fmt yuv422p -minrate 30000k -maxrate 30000k -b:v 30000k -bufsize 1200000 " +
			"-rc_init_occupancy 1200000 -c:a pcm_s16le -ac 2 -f mxf_d10", read: []string{"-ss 0.2"}},
	})
	const result = " -map 0 -c copy -f framecrc -"
	compareAll(t, "../../avformat/mxf/testdata", []comparison{
		{args: "-i features.mxf" + result},
		{args: "-eia608_extract 1 -i features.mxf" + result},
		{args: "-ss 0.2 -i features.mxf" + result},
		{args: "-ss 0.05 -i clip.mxf" + result},
		{args: "-i containers.mxf" + result},
		{args: "-i intra.mxf" + result},
		{args: "-cryptokey 000102030405060708090a0b0c0d0e0f -i encrypted.mxf" + result},
	})
}

// needDecoder lists the small files for which a seek operation needs information from a decoder that does not exist yet, such as the
// bit rate or the picture size. The value is true if a copy from the start of the file also needs the decoder.
var needDecoder = map[string]bool{
	"two.derf": false, "a.dfpwm": false, "tgq.ea": false, "a.sga": false, "quiet.sga": false, "sectors.sga": false, "myth.nuv": false,
	"a.mxg": false, "junk.mxg": false, "sound.lml": false, "two.pmp": true, "tgv.ea": true, "codecs.swf": true,
}

// cannotCopy lists the names or the extensions of the small files that the program cannot copy. AC-4 and SMPTE 337M files do not contain the
// sample rate. The other files have no streams.
var cannotCopy = map[string]bool{".ac4": true, ".s337m": true, "bad.txd": true, "none.scd": true, "none.nsp": true, "badtable.usm": true,
	"badmap.gxf": true, "badver.gxf": true, "type24.gxf": true, "far.swf": true, "jpgcut2.swf": true, "bmppal.swf": true,
	"badaxis.fits": true, "badbits.fits": true, "bs0.fits": true, "gcneg.fits": true, "huge.fits": true, "neg.fits": true,
	"nodata.fits": true, "noend.fits": true, "noend2.fits": true, "nonum.fits": true, "order.fits": true}

// TestSmallFilesAgainstFFmpeg compares the demuxers for old and rare formats with the C version.
func TestSmallFilesAgainstFFmpeg(t *testing.T) {
	const reference = ".txt"
	archives := []string{"astc/files", "fits/files", "gameaudio/files", "gxf/files", "mpf/files", "oldvideo/files", "oldvideo/rare", "oma/files", "rareaudio/files", "rawaudio/files", "recorder/files", "sbg/files", "swf/files", "tak/files", "textscreen/files", "wtv/files"}
	for _, name := range archives {
		directory, archive := filepath.Split(name)
		input := t.TempDir()
		var all []comparison
		files := formattest.Archive(t, "../../../avformat/"+directory+"testdata/"+archive+".zip")
		for _, file := range slices.Sorted(maps.Keys(files)) {
			// The archive has the results in text files. Both versions must refuse a file if its text starts with an error.
			if strings.HasSuffix(file, reference) || strings.HasPrefix(string(files[file+reference]), "error") {
				continue
			}
			base := filepath.Base(file)
			if err := os.WriteFile(filepath.Join(input, base), files[file], 0o600); err != nil {
				t.Fatal(err)
			}
			from := "-i "
			if format := filepath.Dir(file); format != "." {
				from = "-f " + format + " -i " // The program cannot find the format from the data.
			}
			if strings.HasSuffix(base, ".scd") {
				from = "-strict experimental " + from
			}
			from += base + " -c copy -copyinkf -f framecrc -"
			c := comparison{args: from, failure: cannotCopy[base] || cannotCopy[filepath.Ext(base)]}
			switch directory {
			case "fits/", "oldvideo/", "swf/", "textscreen/":
				c.ignore = "#dimensions" // For some formats only the decoder knows the picture size, and most decoders do not exist yet.
			}
			startNeeds, seekNeeds := needDecoder[base]
			if !startNeeds {
				all = append(all, c)
			}
			if !seekNeeds {
				c.args = "-ss 0.1 " + from
				all = append(all, c)
			}
		}
		compareAll(t, input, all)
	}
}

// TestSmallAudioMuxersAgainstFFmpeg compares the muxers for the audio files of games, telephones and portable players with the C
// version.
func TestSmallAudioMuxersAgainstFFmpeg(t *testing.T) {
	const sound = "-f lavfi -i sine=440:d=2:r="
	input := t.TempDir()
	var all []comparison
	for _, file := range []struct {
		format, encoding string
		options          []string // Each text makes one more copy.
		noPipe           bool     // The muxer must go back in the file.
	}{
		{"alp", "22050", []string{"", "-type pcm"}, false},
		{"apm", "22050 -ac 2", []string{""}, true},
		{"aptx", "48000 -ac 2", []string{""}, false},
		{"aptx_hd", "48000 -ac 2", []string{""}, false},
		{"argo_asf", "22050 -c:a adpcm_argo", []string{"", "-version_major 1 -version_minor 1 -name abc", "-metadata title=averylongtitle"}, true},
		{"ast", "32000 -ac 2", []string{"", "-loopstart 500 -loopend 1500"}, false},
		{"daud", "96000 -ac 6", []string{""}, false},
		{"dfpwm", "48000", []string{"-copyinkf"}, false},
		{"g723_1", "8000 -b:a 6300", []string{""}, false},
		{"kvag", "22050 -ac 2", []string{""}, true},
		{"mmf", "8000", []string{"", "-bitexact"}, false},
		{"rso", "22050", []string{""}, true},
		{"sox", "44100", []string{"", "-metadata comment=odd"}, false},
		{"wsaud", "22050 -ac 2", []string{""}, true},
	} {
		reftest.FFmpeg(t, append(strings.Fields(sound+strings.Replace(file.encoding, " ", " -bitexact ", 1)+" -f "+file.format), filepath.Join(input, file.format))...)
		for _, options := range file.options {
			args := "-f " + file.format + " -i " + file.format + " -c copy " + options + " -f " + file.format
			all = append(all, comparison{args: args + " OUT/x", out: "x"}, comparison{args: args + " -", failure: file.noPipe})
		}
	}
	compareAll(t, input, all)
}

// TestScriptsAgainstFFmpeg compares the concat demuxer and the files with metadata with the C version.
func TestScriptsAgainstFFmpeg(t *testing.T) {
	var all []comparison
	for _, name := range []string{"join", "parts", "codes"} {
		for _, options := range []string{"", "-ss 0.3 ", "-segment_time_metadata 1 -auto_convert 0 ", "-chapter_per_file 1 -ss 0.7 "} {
			all = append(all, comparison{args: options + "-i " + name + ".ffconcat -map 0:v -map 0:a? -c copy -f framecrc -"})
		}
		all = append(all, comparison{args: "-chapter_per_file 1 -i " + name + ".ffconcat -bitexact -f ffmetadata -"})
	}
	compareAll(t, "../../avformat/concat/testdata", all)
	compareAll(t, "../../avformat/ffmetadata/testdata", []comparison{
		{args: "-i usual.ffmeta -map 0 -c copy -bitexact -f ffmetadata -"},
		{args: "-i crlf.ffmeta -bitexact -f ffmetadata -"},
	})
}

// TestDVAgainstFFmpeg compares the DV demuxer with the C version.
func TestDVAgainstFFmpeg(t *testing.T) {
	const size = "#dimensions" // The decoder gives the size, and there is no DV decoder yet.
	compareDemuxers(t, []madeFile{
		{name: "pal.dv", options: "-s 720x576 -r 25 -pix_fmt yuv420p -c:a pcm_s16le -ar 48000 -ac 2 -t 0.8 -timecode 01:02:03:04", ignore: size},
		{name: "ntsc.dv", options: "-s 720x480 -r 30000/1001 -pix_fmt yuv411p -c:a pcm_s16le -ar 48000 -ac 2 -t 0.8", ignore: size},
		{name: "silent.dv", options: "-s 720x480 -r 30000/1001 -pix_fmt yuv422p -an -t 0.8", ignore: size},
	})
}

// TestMPEGPSAgainstFFmpeg compares the demuxer for MPEG program streams with the C version.
func TestMPEGPSAgainstFFmpeg(t *testing.T) {
	compareDemuxers(t, []madeFile{
		{name: "one.mpg", options: "-c:v mpeg1video -bf 2 -c:a mp2 -f mpeg"},
		{name: "two.mpg", options: "-map 1 -map 0 -map 1 -c:v mpeg2video -g 5 -c:a:0 mp2 -c:a:1 ac3 -f vob"},
		{name: "disc.vob", options: "-c:v mpeg2video -c:a dca -strict -2 -ar 48000 -ac 2 -b:a 512k -f dvd"},
		{name: "part.mpg", options: "-c:v mpeg4 -c:a mp2 -f mpeg", read: []string{"-ss 1.2 -t 0.3"}},
	})
}

// TestVideoMuxersAgainstFFmpeg compares the AVI muxer and the muxers for MPEG program streams with the C version.
func TestVideoMuxersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	for _, options := range []string{
		"-c:v mpeg1video -bf 2 -c:a mp2 one.nut", "-c:v mpeg2video -g 5 -c:a ac3 two.nut", "-c:v mpeg4 -c:a pcm_s16le three.nut",
	} {
		at := strings.LastIndex(options, " ") + 1
		args := "-f lavfi -i testsrc2=s=128x96:r=25:d=2 -f lavfi -i sine=r=48000:d=2 -bitexact -threads 1 " + options[:at]
		reftest.FFmpeg(t, append(strings.Fields(args), filepath.Join(input, options[at:]))...)
	}
	var all []comparison
	for _, name := range []string{"one.nut", "two.nut"} {
		for _, format := range []string{"mpeg", "vcd", "vob", "svcd", "dvd", "avi"} {
			all = append(all, comparison{args: "-i " + name + " -c copy -f " + format + " OUT/x", out: "x"})
		}
	}
	for _, options := range []string{"-f avi", "-reserve_index_space 1000 -f avi", "-an -vtag XVID -f avi", "-muxrate 3000000 -packetsize 1500 -f vob"} {
		all = append(all, comparison{args: "-i three.nut -i two.nut -map 0:v -map 1:a -c copy " + options + " OUT/x", out: "x"})
	}
	compareAll(t, input, all)
}

// TestRawStreamsAgainstFFmpeg compares the demuxers for video without a container with the C version.
func TestRawStreamsAgainstFFmpeg(t *testing.T) {
	compareDemuxers(t, []madeFile{
		{name: "plain.y4m", options: "-pix_fmt yuv420p"},
		{name: "deep.y4m", options: "-pix_fmt yuv422p10le -strict -1 -aspect 16:9"},
		{name: "gray.y4m", options: "-pix_fmt gray"},
		{name: "a.v210", options: "-c:v v210 -f rawvideo", always: "-f v210 -video_size 128x96", read: []string{"-framerate 10"}},
		{name: "a.yuv10", options: "-c:v v210 -f rawvideo", always: "-f v210x -video_size 128x96"},
		{name: "a.uyvy", options: "-pix_fmt uyvy422 -f rawvideo", always: "-f bitpacked -pixel_format uyvy422 -video_size 128x96"},
		{name: "a.bitpacked", options: "-pix_fmt yuv422p10le -c:v bitpacked -f rawvideo", always: "-f bitpacked -pixel_format yuv422p10le -video_size 128x96"},
	})
}

// TestYUV4MPEGMuxerAgainstFFmpeg compares the YUV4MPEG muxer with the C version.
func TestYUV4MPEGMuxerAgainstFFmpeg(t *testing.T) {
	var all []comparison
	for _, options := range []string{
		"", "-pix_fmt yuv411p", "-pix_fmt yuv444p", "-pix_fmt gray", "-pix_fmt yuv420p12le -strict -1", "-pix_fmt yuva444p -strict -1",
	} {
		all = append(all, comparison{args: "-i altref.ivf -frames:v 5 " + options + " -f yuv4mpegpipe -", plain: true})
	}
	all = append(all, comparison{args: "-i altref.ivf -pix_fmt yuv420p12le -f yuv4mpegpipe -", failure: true})
	compareAll(t, "../../avcodec/vp9/testdata", all)
}

// TestAudioFilesAgainstFFmpeg compares the demuxers for common audio files with the C version.
func TestAudioFilesAgainstFFmpeg(t *testing.T) {
	const sound = "-f lavfi -i sine=440:d=3:r=44100"
	var files []madeFile
	for name, options := range map[string]string{
		"plain.aiff": "-ac 2 -c:a pcm_s16be", "float.aiff": "-ac 6 -c:a pcm_f32be", "ima.aifc": "-c:a adpcm_ima_qt -f aiff",
		"plain.au": "-ac 2 -c:a pcm_s24be", "g726.au": "-ar 8000 -c:a adpcm_g726le -b:a 24k",
		"plain.w64": "-ac 2 -c:a pcm_s16le", "ms.w64": "-ac 2 -c:a adpcm_ms", "mp2.w64": "-c:a mp2",
		"plain.voc": "-ac 2 -c:a pcm_s16le", "bytes.voc": "-c:a pcm_u8", "plain.sf": "-ac 2 -c:a pcm_s16le",
		"stereo.wv": "-ac 2 -c:a wavpack", "surround.wv": "-ac 6 -c:a wavpack", "stereo.tta": "-ac 2 -c:a tta",
	} {
		// The demuxer goes back in the file to find the channels of WavPack.
		files = append(files, madeFile{name: name, inputs: sound, options: options, noPipe: name == "surround.wv"})
	}
	compareDemuxers(t, files)
}

// TestAudioMuxersAgainstFFmpeg compares the muxers for common audio files with the C version.
func TestAudioMuxersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	writeAudio(t, input)
	const tags = " -metadata title=T -metadata artist=A -metadata comment=odd "
	var all []comparison
	for _, options := range []string{
		"-f aiff", "-f aiff -write_id3v2 1", "-c:a pcm_f32be -f aiff", "-c:a pcm_alaw -f au", "-f au", "-f w64", "-c:a pcm_f32le -f w64",
		"-f voc", "-c:a pcm_u8 -f voc", "-f ircam", "-c:a pcm_f32le -f ircam",
	} {
		all = append(all,
			comparison{args: "-i sound.wav" + tags + options + " OUT/a", out: "a"}, comparison{args: "-i sound.wav" + tags + options + " -"})
	}
	compareAll(t, input, all)
	for _, file := range []struct{ name, format string }{
		{"amr/testdata/nb.amr", "amr"}, {"aea/testdata/stereo.aea", "aea"}, {"tta/testdata/stereo.tta", "tta"}, {"wavpack/testdata/surround.wv", "wv"},
	} {
		compareAll(t, "../../avformat", []comparison{{args: "-i " + file.name + " -c copy" + tags + "-f " + file.format + " OUT/a", out: "a"}})
	}
}

// TestPicturesAgainstFFmpeg compares the demuxers and the parsers for pictures with the C version. The first lines of the
// result contain the dimensions, which can come from a decoder that the port does not have.
func TestPicturesAgainstFFmpeg(t *testing.T) {
	const pictures = "-f lavfi -i testsrc2=s=48x32:r=10:d=1.2"
	var files []madeFile
	for _, name := range strings.Fields("a.bmp a.dpx a.hdr a.exr a.j2k a.jls a.jpg a.pam a.pbm a.pcx a.pfm a.pgm a.pgmyuv a.phm a.png a.ppm a.qoi a.ras a.sgi a.tif a.xbm a.xwd") {
		files = append(files, madeFile{
			name: name, inputs: pictures, options: "-strict -1 -f image2pipe -c:v " + pictureCodecs[strings.TrimPrefix(name, "a.")], ignore: "#",
			read: []string{"-framerate 5", "-f image2pipe -frame_size 1000"}, noPipe: name == "a.pam",
		})
	}
	files = append(files,
		madeFile{name: "loop.gif", inputs: pictures, options: "-loop 2 -final_delay 30", ignore: "#", read: []string{"-ignore_loop 0"}},
		madeFile{name: "once.gif", inputs: pictures, options: "-loop -1 -gifflags -offsetting", ignore: "#", read: []string{"-ignore_loop 0"}},
		madeFile{name: "a.apng", inputs: pictures, options: "-plays 3", ignore: "#", read: []string{"-max_fps 5", "-default_fps 7"}},
		madeFile{name: "a.mjpg", inputs: pictures, options: "-f mpjpeg", always: "-f mpjpeg", ignore: "#", read: []string{"-strict_mime_boundary 1"}},
		madeFile{name: "a.ico", inputs: pictures + " " + pictures, options: "-map 0 -map 1 -c:v:0 bmp -c:v:1 png -pix_fmt:v:1 rgba -frames:v 1", ignore: "#", noPipe: true},
	)
	compareDemuxers(t, files)
}

// pictureCodecs gives the encoder for the extensions of some picture files.
var pictureCodecs = map[string]string{
	"bmp": "bmp", "dpx": "dpx", "exr": "exr", "hdr": "hdr", "j2k": "jpeg2000", "jls": "jpegls", "jpg": "mjpeg", "pam": "pam", "pbm": "pbm",
	"pcx": "pcx", "pfm": "pfm", "pgm": "pgm", "pgmyuv": "pgmyuv", "phm": "phm", "png": "png", "ppm": "ppm", "qoi": "qoi", "ras": "sunrast",
	"sgi": "sgi", "tif": "tiff", "xbm": "xbm", "xwd": "xwd",
}

// TestPictureSequencesAgainstFFmpeg compares the demuxer and the muxer for picture files with a pattern in their names.
func TestPictureSequencesAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	reftest.FFmpeg(t, strings.Fields("-f lavfi -i testsrc2=s=48x32:r=10:d=1.2 -bitexact -threads 1 -start_number 3 "+filepath.Join(input, "p%03d.ppm"))...)
	reftest.FFmpeg(t, strings.Fields("-f lavfi -i testsrc2=s=48x32:r=10:d=1.2 -bitexact -threads 1 "+filepath.Join(input, "a.gif"))...)
	const result = " -c copy -f framecrc -"
	compareAll(t, input, []comparison{
		{args: "-i p%03d.ppm" + result, ignore: "#"},
		{args: "-framerate 7 -ss 0.5 -i p%03d.ppm" + result, ignore: "#"},
		{args: "-start_number 9 -i p%03d.ppm" + result, ignore: "#"},
		{args: "-loop 1 -i p%03d.ppm -frames 30" + result, ignore: "#"},
		{args: "-loop 1 -t 2 -i p005.ppm" + result, ignore: "#"},
		{args: "-pattern_type glob -i p01*.ppm" + result, ignore: "#"},
		{args: "-pattern_type glob -i p*{4,5}.ppm" + result, ignore: "#"},
		{args: "-i p*.ppm" + result, failure: true},
		{args: "-start_number 90 -i p%03d.ppm" + result, failure: true},
		{args: "-i p%03d.ppm -c copy OUT/%d.ppm", out: "12.ppm"},
		{args: "-i p%03d.ppm -c copy -start_number 20 OUT/x%03d.ppm", out: "x031.ppm"},
		{args: "-i p%03d.ppm -c copy -update 1 OUT/one.ppm", out: "one.ppm"},
		{args: "-i p%03d.ppm -c copy -frame_pts 1 OUT/%d.ppm", out: "11.ppm"},
		{args: "-i p%03d.ppm -c copy OUT/one.ppm", failure: true},
		{args: "-i p%03d.ppm -c copy -f image2pipe -"},
		{args: "-i a.gif -c copy -f image2 OUT/%d.gif", out: "12.gif"},
	})
}

// TestPictureMuxersAgainstFFmpeg compares the muxers for pictures with the C version.
func TestPictureMuxersAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	const pictures = "-f lavfi -i testsrc2=s=48x32:r=10:d=1.2 -bitexact -threads 1 "
	for _, options := range []string{"a.gif", "a.apng", "-c:v mjpeg a.nut"} {
		at := strings.LastIndex(options, " ") + 1
		reftest.FFmpeg(t, strings.Fields(pictures+options[:at]+filepath.Join(input, options[at:]))...)
	}
	var all []comparison
	for _, options := range []string{"", "-loop 5", "-loop -1", "-final_delay 70", "-r 3", "-t 0.15"} {
		all = append(all, comparison{args: "-i a.gif -c copy " + options + " -f gif -"})
	}
	for _, options := range []string{"", "-plays 5", "-final_delay 1/3", "-frames 1", "-t 0.15"} {
		all = append(all, comparison{args: "-i a.apng -c copy " + options + " OUT/x.apng", out: "x.apng"})
	}
	all = append(all, comparison{args: "-i a.apng -c copy -f apng -"},
		comparison{args: "-i a.nut -c copy -f mpjpeg -"}, comparison{args: "-i a.nut -c copy -boundary_tag limit -f mpjpeg -"})
	compareAll(t, input, all)
}
