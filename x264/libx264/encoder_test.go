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

package libx264

import (
	"bytes"
	"crypto/md5"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/ffmpeg"
	"github.com/avsuite-go/ffmpeg/x264/internal/x264test"
)

// envCommand makes the test program operate as the ffmpeg command.
const envCommand = "FFMPEG_GO_TEST_COMMAND"

// source is the video of the tests.
const source = "-f lavfi -i testsrc2=s=192x160:d=1"

// TestMain runs the tests, or the command if the environment variable is set.
func TestMain(m *testing.M) {
	if os.Getenv(envCommand) != "" {
		ffmpeg.Main()
	}
	os.Exit(m.Run())
}

// port prepares the ffmpeg command with the encoders of this package.
//
// Parameters:
//   - tb: the test.
//   - args: the arguments of the command.
func port(tb testing.TB, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(tb.Context(), os.Args[0], append([]string{"-v", "error"}, args...)...)
	cmd.Env = append(os.Environ(), envCommand+"=1")
	return cmd
}

// checksums has the results of the C version of FFmpeg and x264 for some options. A result is the MD5 value of the list with the
// times, the sizes and the checksums of all packets.
var checksums = []struct{ options, want string }{
	{"", "54b2abda911e9a1e7bdfd239aef01975"},
	{"-preset ultrafast", "201a033f098c46e198bec18f091052d3"},
	{"-preset slower -crf 20 -bf 5", "894c645387fded080312944f3c61885e"},
	{"-preset veryslow -tune grain -b:v 300k", "28bb49b3c38231a33d983da8aa6da1c5"},
	{"-qp 0", "ba83eba9a660d65be97010c35eac0ef8"},
	{"-flags +ildct -vf setfield=tff", "686de54cb564512968839e50e0e756f8"},
	{"-coder cavlc -trellis 2 -8x8dct 0", "c6f37fe9580b251997608f62145d0907"},
	{"-b:v 300k -maxrate 300k -bufsize 200k -nal-hrd cbr", "e63675e3c969abd2099546d2a00261c5"},
	{"-pix_fmt yuv422p10le -preset fast", "35bd98c5a3264921906e2181b851b770"},
	{"-pix_fmt yuv444p -motion-est esa", "36f2dc8fa46f0cb3e3c0501d5c6215b6"},
	{"-pix_fmt gray", "95760be2843050e7750886851e737244"},
	{"-intra-refresh 1 -slice-max-size 400", "f0ac73804c743afddea0838ff8b3f6d3"},
	{"-threads 3 -b:v 300k", "12cee0e690554ebb7a8da6557af9142e"},
	{"-threads 3 -thread_type slice", "e5b6455bb9b72450d20e8567cfd807da"},
}

// TestChecksums compares the packets with the results of the C version. It does not need the C program.
func TestChecksums(t *testing.T) {
	for _, c := range checksums {
		t.Run(c.options, func(t *testing.T) {
			t.Parallel()
			args := source + ",noise=alls=10:allf=t -c:v libx264 -threads 1 " + c.options + " -f framemd5 -"
			out, err := port(t, strings.Fields(args)...).Output()
			if err != nil {
				t.Fatal(err)
			}
			sum := md5.Sum(out)
			if got := hex.EncodeToString(sum[:]); got != c.want {
				t.Errorf("got %s, want %s\n%s", got, c.want, out)
			}
		})
	}
}

// sameOptions has options that must give the same packets as the C version.
var sameOptions = []string{
	"", "-preset ultrafast", "-preset superfast -tune zerolatency", "-preset veryfast -profile:v main", "-preset slower -crf 18",
	"-preset placebo -tune film", "-tune grain -profile:v high", "-tune animation -profile baseline",
	"-tune stillimage -level 3.1", "-tune psnr -flags +psnr", "-tune ssim -ssim 1",
	"-crf 30 -crf_max 35 -maxrate 300k -bufsize 300k", "-qp 0", "-qp 30", "-q:v 5", "-b:v 400k",
	"-b:v 400k -minrate 400k -maxrate 400k -bufsize 400k -nal-hrd cbr",
	"-b:v 400k -maxrate 500k -bufsize 400k -nal-hrd vbr -rc_init_occupancy 200000",
	"-b:v 300k -qcomp 0.8 -qblur 0.9 -cplxblur 10 -qdiff 8 -qmin 10 -qmax 40", "-aq-mode none",
	"-aq-mode autovariance -aq-strength 1.5", "-aq-mode autovariance-biased", "-psy 0", "-psy-rd 0.5:0.3", "-rc-lookahead 5",
	"-rc-lookahead 0", "-weightb 0", "-weightp none", "-weightp simple", "-wpredp 1", "-intra-refresh 1",
	"-bluray-compat 1 -maxrate 1M -bufsize 1M -level 4.1", "-b-bias 50 -b_strategy 2 -bf 5", "-b-pyramid none",
	"-b-pyramid strict -bf 4", "-mixed-refs 0 -refs 4", "-8x8dct 0", "-fast-pskip 0", "-aud 1", "-mbtree 0", "-deblock -1:-1",
	"-partitions p8x8,i4x4", "-partitions all", "-partitions none", "-direct-pred none", "-direct-pred temporal",
	"-direct-pred spatial", "-direct-pred auto", "-slice-max-size 500", "-slices 4", "-motion-est dia",
	"-me_method umh -me_range 24", "-motion-est esa", "-motion-est tesa -subq 10 -trellis 2", "-forced-idr 1", "-coder vlc",
	"-coder cavlc -trellis 1", "-coder ac", "-chromaoffset 3", "-chromaoffset -4", "-sc_threshold 0", "-noise_reduction 300",
	"-x264-params keyint=10:min-keyint=2:bframes=1:ref=2", "-x264-params vbv-maxrate=300:vbv-bufsize=300",
	"-x264-params crf=30:sar=4/3", "-x264-params nonsense=3:keyint=5", "-x264-params annexb=0", "-x264opts keyint=7:no-cabac",
	"-x264-params repeat-headers=1", "-g 5 -keyint_min 2", "-g 5 -flags -cgop", "-flags +cgop -g 5", "-flags +ildct",
	"-flags +ilme+ildct -bf 2", "-vf setfield=tff -flags +ildct", "-vf setfield=bff -flags +ildct", "-flags +global_header",
	"-flags +global_header -x264-params annexb=0", "-flags +loop", "-flags +bitexact -bitexact", "-i_qfactor 0.7 -b_qfactor 1.5",
	"-cmp chroma", "-cmp sad", "-cmp sad+chroma", "-cmp 256", "-thread_type slice", "-pix_fmt yuv422p", "-pix_fmt yuv444p",
	"-pix_fmt yuvj420p", "-pix_fmt yuvj444p", "-pix_fmt nv12", "-pix_fmt nv21", "-pix_fmt nv16", "-pix_fmt yuv420p10le",
	"-pix_fmt yuv422p10le -profile:v high422", "-pix_fmt yuv444p10le -profile:v high444", "-pix_fmt nv20le", "-pix_fmt gray",
	"-pix_fmt gray10le", "-level 1b", "-color_range pc",
	"-color_range tv -colorspace bt709 -color_primaries bt709 -color_trc bt709",
	"-colorspace bt2020nc -color_primaries bt2020 -color_trc smpte2084 -pix_fmt yuv420p10le", "-chroma_sample_location topleft",
	"-aspect 16:9", "-vf setsar=1000/999", "-vf setsar=5000/4999", "-vf setsar=12/11", "-r 30000/1001", "-r 7.5",
	"-r 60 -level 1.1", "-vf fps=12.5", "-fps_mode vfr -vf select=not(mod(n\\,3))", "-udu_sei 1", "-a53cc 0", "-mb_info 1",
	"-strict -2", "-global_quality 100", "-avcintra-class 100 -s 1920x1080 -pix_fmt yuv422p10le -flags +ildct -r 25 -frames:v 2",
	"-avcintra-class 300 -s 3840x2160 -pix_fmt yuv422p10le -r 50 -frames:v 1", "-vf addroi=x=0:y=0:w=64:h=64:qoffset=-1/5",
	"-vf addroi=x=0:y=0:w=64:h=64:qoffset=1/2,addroi=x=32:y=32:w=100:h=50:qoffset=-1/3",
	"-vf addroi=x=10:y=20:w=64:h=64:qoffset=-1/5 -flags +ildct", "-vf addroi=x=10:y=20:w=64:h=64:qoffset=-1/5 -aq-mode 0",
	"-s 102x68", "-s 16x16", "-s 2x2",
}

// badOptions has options that both versions must refuse.
var badOptions = []string{
	"-avcintra-class 50 -s 1920x1080 -pix_fmt yuv420p10le -flags +ildct -r 25 -frames:v 2", "-level 9.9",
	"-pix_fmt yuv444p -profile:v high", "-preset wrong", "-profile:v wrong", "-s 101x67", "-tune wrong", "-x264opts nonsense=3",
	"-x264opts ref=abc",
}

// files has complete commands that must give the same file as the C version. There is no command with threads for slices, because the
// C version sometimes gives a different result with them. [TestChecksums] examines this method.
var files = []string{
	"-threads 1 -f mp4", "-threads 1 -f mov", "-threads 1 -f matroska", "-c:v h264 -threads 1 -f nut", "-c:v libx264 -threads 1 -f mpegts",
	"-c:v libx264 -threads 1 -f h264", "-c:v libx264 -threads 1 -flags +ildct -vf setfield=tff -f mov",
	"-c:v libx264 -threads 1 -f mp4 -x264-params annexb=0", "-c:v libx264 -threads 1 -b:v 500k -maxrate 600k -bufsize 700k -f mp4",
	"-c:v libx264 -threads 1 -color_primaries bt2020 -color_trc smpte2084 -colorspace bt2020nc -pix_fmt yuv420p10le -f matroska",
	"-c:v libx264rgb -threads 1 -f nut", "-c:v libx264rgb -threads 1 -qp 0 -pix_fmt rgb24 -f h264", "-c:v libx264rgb -threads 1 -pix_fmt bgr0 -flags +psnr -f nut",
	"-c:v libx264 -threads 2 -f mp4", "-c:v libx264 -threads 5 -b:v 300k -flags +psnr -ssim 1 -f nut",
}

// convert runs a command in a new directory, and returns the contents of all files that the command makes.
//
// Parameters:
//   - t: the test.
//   - command: makes the command.
//   - args: the arguments of each run.
//
// The second result is true if the command shows an error.
func convert(t *testing.T, command func(testing.TB, ...string) *exec.Cmd, args ...string) (contents []byte, failed bool) {
	t.Helper()
	dir := t.TempDir()
	for _, list := range args {
		cmd := command(t, strings.Fields(list)...)
		cmd.Dir = dir
		if out, err := cmd.CombinedOutput(); err != nil {
			if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) {
				t.Fatal(err)
			}
			t.Logf("%s", out)
			return nil, true
		}
	}
	names, err := filepath.Glob(filepath.Join(dir, "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		contents = append(append(contents, filepath.Base(name)+"\n"...), data...)
	}
	return contents, false
}

// compare runs the C version and the port with the same arguments, and compares the results.
//
// Parameters:
//   - t: the test.
//   - fails: true if the two versions must show an error.
//   - args: the arguments of each run.
func compare(t *testing.T, fails bool, args ...string) {
	t.Helper()
	want, wantFailed := convert(t, x264test.Command, args...)
	got, gotFailed := convert(t, port, args...)
	switch {
	case wantFailed != fails || gotFailed != fails:
		t.Errorf("failure of the C version: %t, of the port: %t, want %t", wantFailed, gotFailed, fails)
	case !bytes.Equal(got, want):
		t.Errorf("the results are different: got %d bytes, want %d bytes", len(got), len(want))
	}
}

// TestAgainstFFmpeg compares packets and files with the C version.
func TestAgainstFFmpeg(t *testing.T) {
	run := func(args string, fails bool) {
		t.Run(strings.ReplaceAll(args, "/", "_"), func(t *testing.T) {
			t.Parallel()
			compare(t, fails, source+" "+args+" -bitexact out")
		})
	}
	const packets = "-c:v libx264 -threads 1 "
	for _, options := range sameOptions {
		run(packets+options+" -f framemd5", false)
	}
	for _, options := range badOptions {
		run(packets+options+" -f framemd5", true)
	}
	for _, args := range files {
		run(args, false)
	}
}

// TestPassesAgainstFFmpeg compares the statistics and the packets of several passes.
func TestPassesAgainstFFmpeg(t *testing.T) {
	for _, options := range []string{"", "-preset slow", "-fastfirstpass 0 -mbtree 0", "-maxrate 400k -bufsize 400k", "-preset veryfast -threads 3"} {
		t.Run(options, func(t *testing.T) {
			t.Parallel()
			args := source + " -c:v libx264 -threads 1 -b:v 300k " + options + " -bitexact -f framemd5"
			compare(t, false, args+" -pass 1 out1", args+" -pass 3 out2", args+" -pass 2 out3")
		})
	}
}

// TestLightAgainstFFmpeg makes a file with the properties of a display for a high dynamic range, and encodes it again. The new
// stream must have the same properties.
func TestLightAgainstFFmpeg(t *testing.T) {
	const codec = " -c:v libx264 -threads 1 -bitexact "
	compare(t, false, source+codec+"-x264-params "+
		"mastering-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):cll=1000,200 first.mkv",
		"-i first.mkv"+codec+"-crf 30 second.mp4")
}
