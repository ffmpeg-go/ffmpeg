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
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/reftest"
)

// encoderOptions has the options for each video encoder in [TestVideoEncodersAgainstFFmpeg]. The name "mpeg2video mpeg4" is for
// options that the two encoders have.
var encoderOptions = map[string][]string{
	"mpeg2video mpeg4": {
		"", "-bf 2 -b:v 1M", "-flags +ildct+ilme -bf 2", "-mbd rd -bf 2", "-mbd bits -trellis 2 -bf 2", "-bf 2",
		"-cmp satd -subcmp satd -mbcmp satd -bf 3 -b_strategy 1", "-b_strategy 2 -bf 3", "-maxrate 1M -minrate 1M -b:v 1M -bufsize 400k",
		"-motion_est zero", "-motion_est xone", "-dia_size 2", "-dia_size 3", "-dia_size 5", "-dia_size -1", "-dia_size -3", "-dia_size 257",
		"-dia_size 514", "-dia_size 768", "-dia_size 1028", "-cmp sse -subcmp sse -mbcmp sse", "-cmp dct", "-subcmp psnr", "-subcmp bit", "-subcmp rd",
		"-cmp vsad", "-cmp vsse", "-cmp nsse -mbcmp nsse -mbd rd", "-cmp zero", "-subcmp dctmax", "-cmp msad", "-cmp sad+chroma -subcmp sad+chroma",
		"-last_pred 2", "-me_range 8", "-bf 2 -bidir_refine 4 -flags +ilme+ildct -b:v 3M",
		"-mpv_flags +mv0+naq -lumi_mask 0.1 -dark_mask 0.1 -tcplx_mask 0.1 -scplx_mask 0.1 -p_mask 0.1 -border_mask 0.1",
		"-mpv_flags +qp_rd+skip_rd -mbd rd -bf 2", "-mpv_flags +cbp_rd+strict_gop -mbd rd -trellis 1 -bf 2 -g 10", "-quantizer_noise_shaping 2 -bf 1",
		"-quantizer_noise_shaping 2 -bf 1 -trellis 1", "-noise_reduction 200 -q:v 5", "-luma_elim_threshold 4 -chroma_elim_threshold -5",
		"-ps 300 -error_rate 5 -strict -1", "-skip_threshold 100 -skip_factor 200 -skip_exp 2 -q:v 20", "-flags +cgop -sc_threshold 1000000000 -bf 2 -g 9",
		"-sc_threshold 100", "-flags +gray", "-flags +psnr -bf 2", "-flags +bitexact -intra_penalty 100 -mepc 200", "-g 0 -b:v 4M", "-r 60", "-r 7.5",
		"-rc_eq tex -qcomp 0.8 -qblur 0.7 -qmin 5 -qmax 20 -qdiff 5", "-slices 5 -threads 2",
		"-rc_init_cplx 1000 -qsquish 1 -rc_qmod_amp 0.3 -rc_qmod_freq 5",
	},
	"mpeg1video": {
		"-q:v 5", "-g 5 -maxrate 500k -bufsize 100k -b:v 400k",
	},
	"mpeg2video": {
		"-pix_fmt yuv422p -bf 2", "-intra_vlc 1 -non_linear_quant 1 -qmax 28 -alternate_scan 1 -intra_dc_precision 2",
		"-mepre 2 -pre_dia_size 2 -last_pred 1", "-flags +low_delay -strict -1", "-gop_timecode 01:02:03:04 -scan_offset 1",
		"-r 30000/1001 -gop_timecode 01:02:03;04",
	},
	"mpeg4": {
		"-flags +mv4 -b:v 600k -bf 2", "-flags +mv4+qpel+aic -b:v 600k -bf 2 -mbd rd -trellis 1", "-flags +mv4+qpel -b:v 600k -bf 2 -mbd bits",
		"-flags +mv4+qpel -b:v 600k -bf 2", "-flags +aic -b:v 600k -bf 2 -mbd bits", "-flags +aic -lumi_mask 0.3 -scplx_mask 0.2 -bf 2 -b:v 500k",
		"-flags +mv4+aic -lumi_mask 0.3 -scplx_mask 0.2 -bf 2 -b:v 500k -mbd rd",
		"-flags +mv4+aic -mpv_flags +qp_rd+cbp_rd+skip_rd+mv0 -trellis 1 -mbd rd -bf 2", "-flags +qpel+ilme+ildct -bf 2 -mbd rd",
		"-flags +mv4+ilme+ildct+aic -bf 2 -mbd simple -alternate_scan 1", "-data_partitioning 1 -bf 2 -ps 200 -flags +aic+mv4",
		"-data_partitioning 1 -bf 2 -ps 200 -flags +aic+mv4 -mbd rd", "-ps 100 -flags +aic+mv4 -bf 1",
		"-ps 100 -error_rate 10 -flags +aic+mv4 -bf 1 -threads 3", "-mpeg_quant 1 -trellis 1 -bf 2", "-mpeg_quant 1 -flags +bitexact -mbd rd -qscale 2",
		"-profile mpeg4_asp -level 5 -bf 1", "-profile 0 -level 3", "-aspect 16:9", "-vf setsar=1000/999", "-vf setsar=12/11", "-r 30000/1001 -bf 2",
		"-r 1 -g 1", "-flags +qpel -subq 1 -bf 1", "-flags +qpel+mv4 -subcmp satd -cmp satd -mbcmp rd -subq 8 -bf 2 -b_strategy 2",
		"-flags +qpel+mv4 -subcmp bit+chroma -cmp sad+chroma -mbcmp bit -bf 2 -b_strategy 1", "-qscale 1 -flags +aic",
		"-qscale 1 -flags +mv4+qpel -trellis 1", "-qscale 31 -flags +mv4 -bf 3",
		"-intra_matrix 8,16,19,22,26,27,29,34,16,16,22,24,27,29,34,37,19,22,26,27,29,34,34,38,22,22,26,27,29,34,37,40,22,26,27,29,32,35,40,48,26,27,29,32,35,40,48,58,26,27,29,34,38,46,56,69,27,29,35,38,46,56,69,83 -mpeg_quant 1",
		"-strict 2", "-flags +global_header -bf 1", "-maxrate 800k -b:v 700k -g 5 -bf 2",
		"-b:v 300k -maxrate 300k -bufsize 60k -minrate 300k -bf 1 -flags +mv4",
	},
}

// fateEncoders has the options of the FATE tests for the encoders, in the group vsynth.
var fateEncoders = []string{
	"-c:v mpeg1video -bitexact -qscale 10",
	"-c:v mpeg1video -bitexact -qscale 8 -bf 3 -ps 200",
	"-c:v mpeg2video -bitexact -qscale 10 -alternate_scan 1",
	"-c:v mpeg2video -bitexact -b:v 1000k -bf 2 -trellis 1 -flags +ildct+ilme -mpv_flags +qp_rd+mv0 -intra_vlc 1 -mbd rd -pix_fmt yuv422p",
	"-c:v mpeg2video -bitexact -qscale 10 -flags +ildct+ilme",
	"-c:v mpeg2video -bitexact -b:v 500k -bf 2 -trellis 1 -mpv_flags +qp_rd+mv0 -intra_vlc 1 -cmp 2 -subcmp 2 -mbd rd",
	"-c:v mpeg2video -bitexact -qscale 10 -bf 2 -flags +ildct+ilme -threads 2 -slices 2",
	"-c:v mpeg2video -bitexact -qscale 10 -bf 2 -flags +ildct+ilme -intra_vlc 1 -threads 2 -slices 2",
	"-c:v mpeg4 -bitexact -qscale 10 -flags +mv4 -mbd bits",
	"-c:v mpeg4 -bitexact -b 550k -bf 2 -flags +mv4 -trellis 1 -cmp 1 -subcmp 2 -mbd rd -scplx_mask 0.3 -mpv_flags +mv0",
	"-c:v mpeg4 -bitexact -qscale 9 -flags +mv4+aic -data_partitioning 1 -trellis 1 -mbd bits -ps 200",
	"-c:v mpeg4 -bitexact -qscale 7 -flags +mv4+aic -data_partitioning 1 -mbd rd -ps 250 -error_rate 10",
	"-c:v mpeg4 -bitexact -qscale 8 -flags +mv4 -mbd rd -noise_reduction 200",
	"-c:v mpeg4 -bitexact -qscale 7 -cmp nsse -subcmp nsse -mbcmp nsse -precmp nsse -skip_cmp nsse",
	"-c:v mpeg4 -bitexact -qscale 7 -flags +mv4+qpel -mbd 2 -bf 2 -cmp 1 -subcmp 2",
	"-c:v mpeg4 -bitexact -b 450k -bf 2 -trellis 1 -flags +mv4 -mpv_flags +qp_rd+mv0 -cmp 2 -subcmp 2 -mbd rd",
	"-c:v mpeg4 -bitexact -b 400k -bf 2 -mpeg_quant 1",
	"-c:v mpeg4 -bitexact -b 500k -flags +mv4+aic -data_partitioning 1 -trellis 1 -mbd bits -ps 200 -bf 2 -threads 2 -slices 2",
}

// TestVideoEncodersAgainstFFmpeg compares the packets of the video encoders for many options. FFmpeg uses one thread, because its
// output is not always the same with more threads. It uses only its C code, because the vector code rounds the transforms
// differently.
func TestVideoEncodersAgainstFFmpeg(t *testing.T) {
	const source = "-f lavfi -i testsrc2=s=192x160:d=0.6"
	var all []comparison
	add := func(args string) { all = append(all, comparison{args: args, plain: true}) }
	for names, list := range encoderOptions {
		for _, name := range strings.Fields(names) {
			for _, options := range list {
				add(source + " -c:v " + name + " -threads 1 " + options + " -f framemd5 -")
			}
		}
	}
	for _, options := range fateEncoders {
		add(source + " " + options + " -f framemd5 -")
	}
	// Several slices, and sizes that are not a multiple of a macroblock.
	for _, name := range []string{"mpeg1video", "mpeg2video", "mpeg4"} {
		add(source + " -c:v " + name + " -threads 3 -bf 2 -f framemd5 -")
		for _, size := range []string{"101x67", "2x2", "16x16", "96x2900"} {
			add("-f lavfi -i testsrc2=s=" + size + ":d=0.3 -c:v " + name + " -threads 1 -bf 1 -f framemd5 -")
		}
	}
	add("-f lavfi -i testsrc2=s=101x67:d=0.6 -c:v mpeg4 -threads 1 -flags +mv4+aic+qpel+ilme+ildct -f framemd5 -")
	add("-f lavfi -i testsrc=s=336x144:d=0.5,noise=alls=40:allf=t -c:v mpeg4 -threads 1 -flags +mv4+aic+qpel+ilme+ildct -b:v 3M -f framemd5 -")
	compareAll(t, t.TempDir(), all)
}

// TestVideoFilesAgainstFFmpeg compares complete files with video from the encoders.
func TestVideoFilesAgainstFFmpeg(t *testing.T) {
	var all []comparison
	for format, names := range map[string]string{
		"mp4": "mpeg4 mpeg2video", "mov": "mpeg4 mpeg2video", "matroska": "mpeg4 mpeg2video mpeg1video", "nut": "mpeg4 mpeg1video",
		"mpegts": "mpeg4 mpeg2video mpeg1video", "m4v": "mpeg4", "mpeg2video": "mpeg2video", "mpeg1video": "mpeg1video",
	} {
		for _, name := range strings.Fields(names) {
			for _, options := range []string{"", "-bf 2", "-flags +ildct+ilme -bf 1", "-flags bitexact"} {
				if name != "mpeg1video" || !strings.Contains(options, "ildct") {
					all = append(all, comparison{
						args: "-f lavfi -i testsrc2=s=160x128:d=0.6 -threads 1 -c:v " + name + " " + options + " -bitexact -f " + format + " OUT/out", out: "out", plain: true,
					})
				}
			}
		}
	}
	compareAll(t, t.TempDir(), all)
}

// TestTwoPassesAgainstFFmpeg compares the statistics of the first pass and the packets of the two passes.
func TestTwoPassesAgainstFFmpeg(t *testing.T) {
	plain := func(tb testing.TB, args ...string) *exec.Cmd {
		return reftest.Command(tb, append([]string{"-cpuflags", "0"}, args...)...)
	}
	for _, options := range []string{
		"mpeg2video -b:v 500k -bf 2", "mpeg1video -b:v 1500k", "mpeg2video -b:v 600k -maxrate 900k -bufsize 400k -mbd rd",
		"mpeg2video -flags +ildct+ilme -bf 1 -qblur 1 -rc_eq tex^0.7", "mpeg4 -b:v 400k -bf 2 -flags +mv4+aic",
		"mpeg4 -b:v 400k -b_strategy 1 -bf 3", "mpeg4 -b:v 400k -qblur 0 -qcomp 1 -lumi_mask 0.1 -trellis 1",
	} {
		t.Run(options, func(t *testing.T) {
			t.Parallel()
			var results [2][]byte
			for i, command := range []func(testing.TB, ...string) *exec.Cmd{plain, port} {
				dir := t.TempDir()
				for _, pass := range []string{"1", "2"} {
					cmd := command(t, strings.Fields("-f lavfi -i testsrc2=s=192x160:d=1 -c:v "+options+" -pass "+pass+" -passlogfile log -f framemd5 -")...)
					cmd.Dir = dir
					out, err := cmd.Output()
					if err != nil {
						t.Fatal(err)
					}
					results[i] = append(results[i], out...)
				}
				statistics, err := os.ReadFile(filepath.Join(dir, "log-0.log"))
				if err != nil {
					t.Fatal(err)
				}
				results[i] = append(results[i], statistics...)
			}
			if !bytes.Equal(results[0], results[1]) {
				t.Errorf("the results are different: got\n%s\nwant\n%s", results[1], results[0])
			}
		})
	}
}
