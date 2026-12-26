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
	"crypto/md5"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// envCommand makes the test program operate as the ffmpeg command.
const envCommand = "FFMPEG_GO_TEST_COMMAND"

// TestMain runs the tests, or the command if the environment variable is set.
func TestMain(m *testing.M) {
	if os.Getenv(envCommand) != "" {
		Main()
	}
	os.Exit(m.Run())
}

// port prepares the command for a test.
//
// Parameters:
//   - tb: the test.
//   - args: the arguments of the command.
func port(tb testing.TB, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(tb.Context(), os.Args[0], append([]string{"-v", "error"}, args...)...)
	cmd.Env = append(os.Environ(), envCommand+"=1")
	return cmd
}

// mustRun runs the command in a directory and stops the test after an error.
//
// Parameters:
//   - t: the test.
//   - dir: the directory.
//   - args: the arguments. Spaces separate them.
func mustRun(t *testing.T, dir, args string) {
	t.Helper()
	cmd := port(t, strings.Fields(args)...)
	cmd.Dir = dir
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", args, err, out)
	}
}

// write makes a file.
//
// Parameters:
//   - tb: the test.
//   - dir, name: the directory and the name of the file.
//   - data: the contents.
func write(tb testing.TB, dir, name string, data []byte) {
	tb.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
		tb.Fatal(err)
	}
}

// checkMD5 compares the size and the MD5 value of a file with a FATE reference.
//
// Parameters:
//   - t: the test.
//   - dir, name: the directory and the name of the file.
//   - size, want: the correct values.
func checkMD5(t *testing.T, dir, name string, size int, want string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", md5.Sum(data)); got != want || len(data) != size {
		t.Errorf("%s: got %d bytes with MD5 %s, want %d bytes with MD5 %s", name, len(data), got, size, want)
	}
}

// TestFateCodecs runs the FATE tests for the PCM codecs in WAVE files. The references are in
// tests/ref/acodec of FFmpeg.
func TestFateCodecs(t *testing.T) {
	const flags = " -flags +bitexact -fflags +bitexact "
	for _, c := range []struct {
		codec   string
		size    int
		encoded string
		decoded string
	}{
		{"s16le", 1058444, "95e54b261530a1bcf6de6fe3b21dc5f6", "95e54b261530a1bcf6de6fe3b21dc5f6"},
		{"s24le", 1587668, "18ea73985dbdf59e23f5aba66145e6fe", "95e54b261530a1bcf6de6fe3b21dc5f6"},
		{"s32le", 2116868, "8d8849fa5c5d91b9cb74f5c74e937faf", "95e54b261530a1bcf6de6fe3b21dc5f6"},
		{"f32le", 2116858, "03ae40a19deacaca6e0c4ec08dd35956", "95e54b261530a1bcf6de6fe3b21dc5f6"},
		{"f64le", 4233658, "69ffdb079600c53a00c5b0119b586a98", "95e54b261530a1bcf6de6fe3b21dc5f6"},
		{"u8", 529244, "98cadb3502dbdc99e6e077c28b1a036c", "652edf30f35ad89bf27bcc9d2f9c7b53"},
		{"alaw", 529258, "a2dd6a934ec6d5ec901a211652e85227", "0568b0b9a72e31559e150e7e09d301cd"},
		{"mulaw", 529258, "fd10ee54bd298fc29fd6fc70baa71414", "1c3eeaa8814ebd4916780dff80ed6dc5"},
	} {
		t.Run(c.codec, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			write(t, dir, "in.wav", testmedia.WAVE(44100, 2, testmedia.Audio(44100, 2)))
			mustRun(t, dir, "-i in.wav -c pcm_"+c.codec+flags+"encoded.wav")
			checkMD5(t, dir, "encoded.wav", c.size, c.encoded)
			mustRun(t, dir, "-i encoded.wav -c pcm_s16le"+flags+"decoded.wav")
			checkMD5(t, dir, "decoded.wav", 1058444, c.decoded)
		})
	}
}

// TestFateFormats runs the FATE tests for the audio file formats. The references are in tests/ref/lavf.
func TestFateFormats(t *testing.T) {
	for _, c := range []struct {
		name, options string
		size          int
		want          string
	}{
		{"out.wav", "", 88274, "fc958a32b4fca7b1c40cbdaef2d1416e"},
		{"peak.wav", "-write_peak on", 89094, "105805963fb767d00da056f42f32d9f3"},
		{"peak_only.wav", "-write_peak only", 832, "f1a8aeeae8069f3992c4d780436c3d23"},
		{"out.al", "", 44100, "652d96e474869ddb01403743deb35117"},
		{"out.ul", "", 44100, "ad492935e361f830f2f8302aa102701d"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			write(t, dir, "in.sw", testmedia.Audio(44100, 2))
			mustRun(t, dir, "-ar 44100 -f s16le -i in.sw -bitexact -metadata title=lavftest -t 1 "+c.options+" "+c.name)
			checkMD5(t, dir, c.name, c.size, c.want)
		})
	}
}

// TestRun checks the exit code and the messages of the command.
func TestRun(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	write(t, dir, "in.wav", testmedia.WAVE(8000, 1, make([]byte, 800)))
	write(t, dir, "old.wav", nil)
	write(t, dir, "bad.wav", []byte("RIFF____WAVE, but there are no chunks here"))
	write(t, dir, "in.yuv", make([]byte, 384))
	for _, c := range []struct{ args, message string }{
		{"-i in.wav new.wav", ""},
		{"-version", ""},
		{"-pix_fmts", ""},
		{"", "at least one output file"},
		{"-i in.wav", "at least one output file"},
		{"-i missing.wav x.wav", "missing.wav"},
		{"-i bad.wav x.wav", "invalid data"},
		{"-i in.wav old.wav", "already exists"},
		{"-y -i in.wav in.wav", "same as the input"},
		{"-i in.wav -bogus 1 x.wav", "unrecognized option 'bogus'"},
		{"-i in.wav -c", "missing argument"},
		{"-i in.wav -c bogus x.wav", "unknown encoder"},
		{"-i in.wav x.bogus", "unable to choose an output format"},
		{"-i in.wav -c pcm_s16be x.wav", "not supported in WAVE format"},
		{"-i in.wav x.yuv", "does not contain any stream"},
		{"-i in.wav -an x.wav", "does not contain any stream"},
		{"-i in.wav -ar 9000 rate.wav", ""},
		{"-i in.wav -video_size 2x2 x.wav", "video_size not found"},
		{"-ar 8000 -i in.wav x.wav", "sample_rate not found"},
		{"-i in.yuv x.yuv", "-video_size"},
		{"-s 16x -i in.yuv x.yuv", "not an image size"},
		{"-i in.wav -t 1:2:3:4 x.wav", "not a time"},
		{"-i in.wav -i in.wav two.wav", ""},
		{"-filters", ""},
		{"-i in.wav -map 1 x.wav", "Invalid input file index: 1"},
		{"-i in.wav -map 0:v x.wav", "matches no streams"},
		{"-i in.wav -map [a] x.wav", "Output with label 'a' does not exist"},
		{"-i in.wav -af bogus x.wav", "no such filter: 'bogus'"},
		{"-i in.wav -c copy -af anull x.wav", "Filtering and streamcopy cannot be used together"},
		{"-i in.wav -af asplit x.wav", "must have exactly 1 input and 1 output"},
		{"-i in.wav -filter_complex anull -af anull x.wav", "Simple and complex filtering cannot be used together"},
		{"-i in.wav -filter_complex asplit[a][b] -map [a] split.wav", "unconnected"},
		{"-i in.wav -ss 2 -to 1 x.wav", "-to is smaller"},
		{"-f lavfi -i color=d=1 -r 5 -fpsmax 6 -f null -", "Only one of -fpsmax and -r"},
	} {
		var stdout, stderr bytes.Buffer
		code := run(strings.Fields(c.args), &stdout, &stderr)
		if (code == 0) != (c.message == "") || !strings.Contains(stderr.String(), c.message) {
			t.Errorf("ffmpeg %s: exit code %d, want the message %q in:\n%s", c.args, code, c.message, stderr.String())
		}
	}
}
