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
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// comparison is a conversion that the port and the C version of FFmpeg do with the same input.
type comparison struct {
	args    string // The arguments. Spaces separate them. The program changes the character U+2420 to a space.
	out     string // The name of the output file, or empty to compare the standard output. A period selects all files.
	stdin   string // The name of the input file for the standard input, or empty.
	failure bool   // True if the C version must fail.
	damaged bool   // The two versions can refuse the file.
	plain   bool   // True to use only the C code of the C version, because its vector code gives different results.
	ignore  string // The start of the text lines that can be different, or empty.
}

// allFiles returns the names and the contents of the files in a directory and its subdirectories.
//
// Parameters:
//   - t: the test.
//   - directory: the directory.
func allFiles(t *testing.T, directory string) (all []byte) {
	t.Helper()
	err := filepath.WalkDir(directory, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		name, _ := filepath.Rel(directory, path)
		all = append(fmt.Appendf(all, "\n== %s: %d bytes\n", filepath.ToSlash(name), len(data)), data...)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return all
}

// withoutLines removes lines from a text.
//
// Parameters:
//   - text: the text.
//   - start: the start of the lines. If it is empty, the text stays the same.
func withoutLines(text []byte, start string) []byte {
	if start == "" {
		return text
	}
	var out []byte
	for line := range bytes.Lines(text) {
		if !bytes.HasPrefix(line, []byte(start)) {
			out = append(out, line...)
		}
	}
	return out
}

// compare does a conversion with the two programs and compares the results.
//
// Parameters:
//   - t: the test.
//   - input: the directory with the input files. It becomes the current directory.
//   - c: the conversion. The text OUT in its arguments becomes the directory for output files.
func compare(t *testing.T, input string, c comparison) {
	t.Helper()
	// convert returns the output of one program.
	convert := func(command func(testing.TB, ...string) *exec.Cmd) (data []byte, failed bool, message string) {
		out := t.TempDir()
		args := strings.Fields(strings.ReplaceAll(c.args, "OUT", out))
		for i := range args {
			args[i] = strings.ReplaceAll(args[i], "␠", " ")
		}
		cmd := command(t, args...)
		cmd.Dir = input
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if c.stdin != "" {
			f, err := os.Open(filepath.Join(input, c.stdin))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			cmd.Stdin = f
		}
		data, err := cmd.Output()
		if exit := (*exec.ExitError)(nil); err != nil && !errors.As(err, &exit) {
			t.Fatal(err)
		}
		failed = err != nil
		if c.out != "" && !failed {
			if c.out == "." {
				data = allFiles(t, out)
			} else if data, err = os.ReadFile(filepath.Join(out, c.out)); err != nil {
				t.Fatal(err)
			}
		}
		return withoutLines(data, c.ignore), failed, stderr.String()
	}
	want, wantFailed, wantMessage := convert(func(tb testing.TB, args ...string) *exec.Cmd {
		if c.plain {
			args = append([]string{"-cpuflags", "0"}, args...)
		}
		return reftest.Command(tb, args...)
	})
	if wantFailed != c.failure && !c.damaged {
		t.Fatalf("the C version of FFmpeg: failure is %v, want %v\n%s", wantFailed, c.failure, wantMessage)
	}
	got, failed, message := convert(port)
	if failed != wantFailed {
		t.Fatalf("failure is %v, want %v\n%s", failed, wantFailed, message)
	}
	if failed || bytes.Equal(got, want) {
		return
	}
	// Show the first difference.
	at := 0
	for at < min(len(got), len(want)) && got[at] == want[at] {
		at++
	}
	// near returns some bytes at the difference.
	near := func(b []byte) []byte { return b[min(at, len(b)):min(at+16, len(b))] }
	t.Errorf("got %d bytes, want %d bytes; at byte %d: got % x, want % x\n%s", len(got), len(want), at, near(got), near(want), message)
}

// compareAll runs the comparisons at the same time.
//
// Parameters:
//   - t: the test.
//   - input: refer to [compare].
//   - comparisons: the conversions.
func compareAll(t *testing.T, input string, comparisons []comparison) {
	for _, c := range comparisons {
		// The name of the test becomes the name of a directory. A percent sign in it is a pattern for the muxer image2.
		name := strings.NewReplacer("/", "_", "%", "#").Replace(c.stdin + " " + c.args)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			compare(t, input, c)
		})
	}
}

// pcmCodecs lists all PCM codecs that have an encoder and a decoder.
var pcmCodecs = strings.Fields("alaw f32be f32le f64be f64le mulaw s8 s8_planar s16be s16be_planar s16le s16le_planar " +
	"s24be s24daud s24le s24le_planar s32be s32le s32le_planar s64be s64le u8 u16be u16le u24be u24le u32be u32le vidc")

// TestCodecsAgainstFFmpeg decodes random bytes with each PCM decoder, and encodes the noise with each encoder.
// The output goes through 64-bit or 16-bit samples, so that the comparison finds each difference.
func TestCodecsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "noise", testmedia.Noise(100_001))
	floats := make([]byte, 0, 40_000)
	for i := range 10_000 {
		// Each step goes a small distance past a limit of an integer format, or past a point of rounding.
		floats = binary.LittleEndian.AppendUint32(floats, math.Float32bits(float32(i-5000)/4096*1.1))
	}
	write(t, input, "floats", floats)

	var all []comparison
	for _, codec := range pcmCodecs {
		// Random bytes are not good floating-point numbers. Other tests examine those.
		if !strings.HasPrefix(codec, "f") {
			for _, middle := range []string{"-c pcm_s64le -f wav", "-f s16le"} {
				all = append(all, comparison{args: "-c:a pcm_" + codec + " -f s16le -ar 8000 -ac 3 -i noise " + middle + " -"})
			}
		}
		if !strings.HasSuffix(codec, "planar") && codec != "s24daud" && !strings.HasPrefix(codec, "s64") {
			all = append(all,
				comparison{args: "-f s16le -ac 2 -i noise -f " + codec + " -"},
				comparison{args: "-f s32le -ac 2 -i noise -f " + codec + " -"},
				comparison{args: "-f f32le -i floats -f " + codec + " -"},
				comparison{args: "-f " + codec + " -i noise -c copy -f " + codec + " -"},
			)
		}
	}
	all = append(all, comparison{args: "-c:a pcm_sga -f u8 -i noise -f s16le -"})
	for _, codec := range []string{"f32be", "f64le", "f64be"} {
		// Make correct floating-point numbers from integers, and convert them again.
		name := "samples_" + codec
		cmd := port(t, "-f", "s24le", "-i", filepath.Join(input, "noise"), "-f", codec, filepath.Join(input, name))
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		for _, target := range []string{"u8", "s16le", "s32le", "s64le", "f32le", "f64le"} {
			all = append(all, comparison{args: fmt.Sprintf("-f %s -ac 2 -i %s -c pcm_%s -f wav -", codec, name, target)})
		}
	}
	compareAll(t, input, all)
}

// TestWAVEAgainstFFmpeg compares WAVE files with different options and headers.
func TestWAVEAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	sound := testmedia.Audio(8000, 2)
	info := testmedia.Chunk("LIST", bytes.Join([][]byte{
		[]byte("INFO"),
		testmedia.Chunk("INAM", []byte("A title\x00")),
		testmedia.Chunk("IART", []byte("An artist\x00")),
		testmedia.Chunk("IPRT", []byte("3\x00")),
		testmedia.Chunk("ITRK", []byte("4\x00")),
		testmedia.Chunk("IENG", []byte("An engineer\x00")),
	}, nil))
	broadcast := make([]byte, 602)
	copy(broadcast, "A description")
	copy(broadcast[256:], "An originator")
	copy(broadcast[288:], "A reference")
	copy(broadcast[320:], "2026-01-0212:34:56")
	broadcast[338], broadcast[346] = 77, 1
	copy(broadcast[348:], "0123456789abcdef0123456789abcdef")
	broadcast = append(broadcast, "A=PCM,F=8000\r\n\x00"...)

	plain := testmedia.WAVE(8000, 2, sound)
	files := map[string][]byte{
		"plain.wav":    plain,
		"six.wav":      testmedia.WAVE(48000, 6, sound),
		"nine.wav":     testmedia.WAVE(8000, 9, sound),
		"info.wav":     testmedia.WAVE(8000, 2, sound, info),
		"bext.wav":     testmedia.WAVE(8000, 2, sound, testmedia.Chunk("bext", broadcast), info),
		"short.wav":    plain[:20_001],
		"header.wav":   plain[:44],
		"noise.wav":    append(bytes.Clone(plain), testmedia.Noise(1001)...),
		"infoend.wav":  append(bytes.Clone(plain), info...),
		"twodata.wav":  append(bytes.Clone(plain), testmedia.Chunk("data", sound[:1000])...),
		"badrate.wav":  bytes.Clone(plain),
		"badalign.wav": bytes.Clone(plain),
		"nosize.wav":   bytes.Clone(plain),
		"zerosize.wav": bytes.Clone(plain),
		"nofmt.wav":    append(bytes.Clone(plain[:12]), plain[36:]...),
		"odd.wav":      testmedia.WAVE(8000, 2, sound[:10_001], testmedia.Chunk("odd ", []byte("123"))),
		"notwave.wav":  testmedia.Noise(5000),
	}
	files["badrate.wav"][28] ^= 0x55
	files["badalign.wav"][32] = 6
	copy(files["nosize.wav"][40:], "\xff\xff\xff\xff")
	copy(files["zerosize.wav"][40:], "\x00\x00\x00\x00")

	// A big-endian file.
	rifx := bytes.Clone(plain)
	copy(rifx, "RIFX")
	for _, at := range []int{4, 16, 24, 28, 40} {
		binary.BigEndian.PutUint32(rifx[at:], binary.LittleEndian.Uint32(plain[at:]))
	}
	for _, at := range []int{20, 22, 32, 34} {
		binary.BigEndian.PutUint16(rifx[at:], binary.LittleEndian.Uint16(plain[at:]))
	}
	files["rifx.wav"] = rifx
	for name, data := range files {
		write(t, input, name, data)
	}

	var all []comparison
	add := func(args string) {
		all = append(all, comparison{args: args + " OUT/out.wav", out: "out.wav"})
	}
	bad := map[string]bool{"nofmt.wav": true, "notwave.wav": true}
	for name := range files {
		if bad[name] {
			all = append(all, comparison{args: "-i " + name + " OUT/out.wav", failure: true})
			continue
		}
		add("-i " + name)
		add("-i " + name + " -bitexact -c copy")
		all = append(all, comparison{args: "-f wav -i - -f wav -", stdin: name})
	}
	// Files that other options of the C version make.
	for _, options := range []string{
		"-write_bext 1", "-write_peak on", "-rf64 always", "-rf64 auto", "-rf64 always -write_bext 1", "-map_metadata -1",
		"-metadata title=New -metadata IART=x -metadata comment=", "-keep_metadata encoded_by", "-metadata encoded_by=me",
		"-c pcm_u8 -write_peak on -peak_format 1",
		"-write_peak 1 -peak_block_size 100 -peak_ppv 1", "-write_peak 2 -peak_format 1", "-t 0.5", "-t 0", "-ss 0.25",
		"-ss 0.25 -t 0.5", "-ss 1 -to 1.25", "-to 0:01.5", "-frames:a 2", "-t 500ms", "-t 1000us", "-ss 100",
		"-c copy -t 0.5", "-c copy -ss 0.33", "-c copy -ss 0.3 -t 0.3", "-c copy -frames:a 1",
	} {
		add("-i bext.wav -bitexact " + options)
	}
	for _, options := range []string{
		"-ss 1", "-ss 0.12345 -t 0.4321", "-t 0.3", "-ss 0.5 -to 0.75", "-ignore_length 1", "-max_size 1000",
		"-max_size 999 -ignore_length 1", "-f wav", "-ac 1", "-c pcm_u16le",
	} {
		add(options + " -i noise.wav -bitexact")
		if options != "-c pcm_u16le" {
			add(options + " -i noise.wav -bitexact -c copy")
		}
	}
	for _, codec := range []string{"u8", "s16le", "s24le", "s32le", "s64le", "f32le", "f64le", "alaw", "mulaw"} {
		for _, name := range []string{"plain.wav", "six.wav", "nine.wav"} {
			add("-i " + name + " -bitexact -c pcm_" + codec)
			all = append(all, comparison{args: "-i " + name + " -c pcm_" + codec + " -f wav pipe:"})
		}
		if codec != "s64le" {
			add("-f " + codec + " -ar 96000 -ac 2 -i plain.wav -bitexact -c copy")
		}
	}
	for _, layout := range []string{"mono", "stereo", "5.1", "3.0", "7.1", "4c", "11C", "FL+LFE", "0x3f"} {
		add("-f s16le -ch_layout " + layout + " -i plain.wav -bitexact")
		add("-f s16le -ch_layout " + layout + " -i plain.wav -bitexact -c copy")
	}
	for _, args := range []string{"-ar 8000 -i plain.wav", "-i plain.wav -c pcm_s16be", "-i missing.wav", "-c pcm_s16be -i plain.wav -c copy", "-s 4x4 -i plain.wav", "-i plain.wav -c bogus"} {
		all = append(all, comparison{args: args + " OUT/out.wav", failure: true})
	}
	compareAll(t, input, all)
}

// TestRoundTripAgainstFFmpeg reads the files that the C version made, and the other way round.
func TestRoundTripAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "in.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	var all []comparison
	for i, options := range []string{"-rf64 always", "-write_bext 1 -metadata description=x -metadata umid=0x" + strings.Repeat("0123456789ABCDEF", 8) +
		" -metadata coding_history=abc -metadata time_reference=12345", "-c pcm_s24le", "-c pcm_f64le -write_bext 1"} {
		name := fmt.Sprintf("%d.wav", i)
		reftest.FFmpeg(t, append(append([]string{"-i", filepath.Join(input, "in.wav")}, strings.Fields(options)...), filepath.Join(input, name))...)
		all = append(all,
			comparison{args: "-i " + name + " -bitexact OUT/out.wav", out: "out.wav"},
			comparison{args: "-i " + name + " -c copy -write_bext 1 OUT/out.wav", out: "out.wav"},
			comparison{args: "-i " + name + " -bitexact -f wav -", stdin: name})
	}
	compareAll(t, input, all)
}

// TestVideoAgainstFFmpeg compares raw video in all pixel formats, with even and odd sizes.
func TestVideoAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "noise.yuv", testmedia.Noise(300_000))
	var all []comparison
	for _, format := range avutil.PixelFormats() {
		if format.Descriptor().Flags&avutil.PixelHardware != 0 {
			continue
		}
		for _, size := range []string{"32x18", "33x17"} {
			all = append(all, comparison{args: fmt.Sprintf("-f rawvideo -pix_fmt %s -s %s -i noise.yuv -f rawvideo -", format, size)})
		}
	}
	for _, options := range []string{
		"-s qcif", "-s qcif -r 30000/1001", "-video_size 64x64 -pixel_format rgb24 -framerate ntsc", "-s 64x64 -stride 70,40,40",
		"-s 64x64 -pix_fmt gray -stride 100", "-s 64x64 -stride 64,32,32", "-s 64x64 -ss 0.2", "-s 64x64 -t 0.2", "-s 64x64 -ss 0.1 -t 0.25",
		"-s 64x64 -ss 0.03", "-s 64x64 -r 10 -ss 0.17 -to 1",
	} {
		all = append(all,
			comparison{args: options + " -i noise.yuv OUT/out.yuv", out: "out.yuv"},
			comparison{args: options + " -i noise.yuv -c copy OUT/out.yuv", out: "out.yuv"})
	}
	for _, options := range []string{"-t 0.2", "-ss 0.1", "-ss 0.05 -t 0.1", "-frames:v 3", "-frames:v 0", "-pix_fmt yuv420p", "-s 64x64", "-c:v copy -t 0.15", "-c:v copy -ss 0.15"} {
		all = append(all, comparison{args: "-s 64x64 -i noise.yuv " + options + " OUT/out.yuv", out: "out.yuv"})
	}
	for _, args := range []string{"-i noise.yuv", "-s 64x64 -stride 10,10,10 -i noise.yuv", "-s 64x64 -stride 70 -i noise.yuv", "-s 0x4 -i noise.yuv", "-s 64x64 -pix_fmt bogus -i noise.yuv"} {
		all = append(all, comparison{args: args + " OUT/out.yuv", failure: true})
	}
	compareAll(t, input, all)
}

// TestGraphsAgainstFFmpeg compares the times and the contents of all packets for conversions with filters, several files
// and changes of the format.
func TestGraphsAgainstFFmpeg(t *testing.T) {
	input := t.TempDir()
	write(t, input, "a.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2)))
	write(t, input, "b.wav", testmedia.WAVE(44100, 1, testmedia.Audio(44100, 1)[:60_001]))
	write(t, input, "noise.yuv", testmedia.Noise(300_000))
	write(t, input, "s.pcm", testmedia.Audio(8000, 1))
	write(t, input, "odd.pcm", testmedia.Audio(8000, 1)[:9001])
	write(t, input, "odd.wav", testmedia.WAVE(8000, 2, testmedia.Audio(8000, 2))[:9001])
	const (
		video = "-f lavfi -i testsrc=d=1:s=64x48:r=10 "
		sound = "-f lavfi -i sine=d=2:r=8000 "
	)
	var all []comparison
	for _, args := range []string{
		// Streams from the program's own sources.
		video, sound, video + sound, sound + video, video + "-an", sound + video + "-vn",
		"-f lavfi -i sine=d=1[out0];color=d=1:s=32x32[out1]", "-f lavfi -i testsrc=d=1:s=32x32,format=yuv420p -c copy",
		// Changes of the format.
		sound + "-ar 11025", sound + "-ac 2", sound + "-ch_layout 5.1 -c pcm_f32le", "-i a.wav -ac 1", "-i b.wav -ar 16000 -ac 6 -c pcm_s24le",
		"-i a.wav -sample_fmt s32 -c pcm_s32le -dither_method triangular", "-i b.wav -c pcm_s24le -ar 48000", "-i b.wav -c pcm_u8",
		video + "-s 32x32", video + "-pix_fmt yuv420p -sws_flags +accurate_rnd+bitexact", video + "-s 100x20 -pix_fmt gray10le -sws_flags bilinear", video + "-pix_fmt +",
		video + "-aspect 16:9", video + "-noautoscale -s 32x32", video + "-pix_fmt nv12 -sws_flags +accurate_rnd+bitexact",
		// Frame rates.
		video + "-r 25", video + "-r 3", video + "-r 30000/1001", video + "-fpsmax 5", video + "-fpsmax 50", video + "-fps_mode passthrough",
		video + "-fps_mode vfr", video + "-fps_mode cfr", "-r 7 " + video, "-r 7 " + video + "-r 10", video + "-vf setpts=PTS*1.37",
		video + "-vf setpts=PTS*0.41 -fps_mode cfr", video + "-vf trim=0.2:0.5 -fps_mode cfr", video + "-vf fps=4", video + "-r 5 -frame_drop_threshold 0.5",
		video + "-enc_time_base 1/1000", video + "-enc_time_base filter -vf settb=1/77", video + "-enc_time_base demux", video + "-time_base 1/90000",
		sound + "-enc_time_base 1/1000", sound + "-time_base 1/48000",
		// Times.
		"-ss 0.25 " + video, "-ss 0.25 -t 0.5 " + video, video + "-ss 0.25", video + "-ss 0.31 -t 0.33", "-ss 0.7 " + sound, sound + "-ss 0.7 -to 1.1",
		"-itsoffset 0.5 " + video, "-itsoffset 0.5 " + sound, "-itsoffset 0.5 " + video + sound, "-itsoffset -0.5 " + sound, "-itsscale 2 " + video, "-itsscale 0.5 " + video + "-c copy",
		"-copyts -ss 0.3 " + video, "-copyts -ss 0.3 " + sound, "-copyts -ss 0.3 -t 0.5 " + video + "-ss 0.5", "-copyts -start_at_zero -ss 0.3 " + video,
		"-sseof -0.5 -i a.wav", "-stream_loop 2 -i a.wav", "-stream_loop 1 -i a.wav -c copy", "-stream_loop -1 -i a.wav -t 3.5", "-stream_loop 2 -s 64x64 -i noise.yuv",
		"-stream_loop 1 -s 64x64 -i noise.yuv -c copy", "-stream_loop 1 -ss 0.1 -s 64x64 -i noise.yuv", "-noaccurate_seek -ss 0.33 -i a.wav", "-i a.wav -itsoffset 1 -isync 0 -i b.wav -map 0 -map 1",
		// The selection of streams.
		"-i a.wav -i b.wav", "-i a.wav -i b.wav -map 1", "-i a.wav -i b.wav -map 0 -map 1", video + sound + "-map 1 -map 0", video + sound + "-map 0 -map 1 -map -0:v",
		"-i a.wav -map 0:v? -map 0:a:0", "-i a.wav -map 0 -map 0 -c:a:1 pcm_u8 -ar:a:0 4000", video + "-i a.wav -map 0:v -map 1:a -c:a copy", "-i a.wav -c copy -map 0 -map 0 -frames:a:1 1",
		// Limits.
		video + "-frames:v 3", video + "-frames:v 0", sound + "-frames:a 2", video + sound + "-shortest", video + "-i a.wav -shortest -c:a copy", video + sound + "-frames:v 4",
		video + sound + "-shortest -frames:a 1", "-f lavfi -i testsrc=d=2:s=32x32 -i b.wav -shortest", video + sound + "-shortest -c copy", video + "-f lavfi -i sine=d=0.3 -shortest -apad pad_len=4000",
		video + "-f lavfi -i sine=d=0.3 -shortest -apad whole_dur=0.7", video + sound + "-shortest -shortest_buf_duration 5", "-i a.wav -t 0", "-i a.wav -ss 5", video + "-vf trim=start=9",
		// Filters.
		"-i a.wav -af volume=0.5,atrim=0.1:0.4", "-i a.wav -af aformat=sample_rates=16000:channel_layouts=mono", video + "-vf scale=20:10,hflip", video + "-vf crop=30:20:5:6,pad=64:64:3:4:red",
		"-i a.wav -i b.wav -filter_complex concat=v=0:a=1", "-i a.wav -i b.wav -filter_complex [1][0]concat=v=0:a=1,atrim=end=1.5[x] -map [x]", "-i a.wav -filter_complex asplit[x][y] -map [x] -map [y] -ar:1 16000",
		"-i a.wav -filter_complex [0:a]asplit[x][y];[x]volume=2[z] -map [y] -map [z]", video + video + "-filter_complex hstack", video + video + "-filter_complex [1][0]vstack=shortest=1[v] -map [v] -r 5",
		"-filter_complex testsrc=d=1:s=32x32", "-filter_complex testsrc2=d=0.5:s=32x32[a];testsrc2=d=1:s=16x32:r=10[b];[a][b]hstack",
		"-filter_complex sine=d=1[a];color=d=1:s=16x16[v] -map [v] -map [a]", video + "-filter_complex split[a][b];[a]vflip[c];[b][c]vstack",
		"-lavfi color=red:d=1:s=16x16:r=5,format=rgb24", video + sound + "-filter_complex [0:v]null[v];[1:a]anull[a] -map [a] -map [v] -shortest", "-i a.wav -filter_complex anull[a] -filter_complex [a]volume=0.3",
		"-i a.wav -filter_complex anull[a] -filter_complex [a]asetpts=PTS*2", video + "-filter_complex [0]null -filter_complex_threads 1", video + sound + video + sound + "-filter_complex [0:v][1:a][2:v][3:a]concat=2:1:1",
		// Copies.
		"-i a.wav -c copy", "-i a.wav -c copy -ss 0.2", "-i a.wav -c copy -ss 0.2 -copypriorss 0", "-i a.wav -c copy -t 0.4", "-ss 0.31 -i a.wav -c copy", "-copyts -ss 0.31 -i a.wav -c copy",
		"-s 64x64 -i noise.yuv -c copy -ss 0.1", "-s 64x64 -r 10 -i noise.yuv -c copy", "-s 64x64 -i noise.yuv -c copy -r 10", "-s 64x64 -i noise.yuv -i a.wav -c copy", "-s 64x64 -i noise.yuv -i a.wav -c copy -t 0.2",
		"-ar 8000 -f s16le -i s.pcm -c copy", "-ar 8000 -f s16le -i odd.pcm -c copy", "-i odd.wav -c copy",
	} {
		for _, format := range []string{"framecrc", "framemd5"} {
			if format == "framemd5" && len(all)%4 != 0 {
				continue
			}
			all = append(all, comparison{args: "-filter_threads 1 " + strings.TrimSpace(args) + " -bitexact -f " + format + " -"})
		}
	}
	for _, format := range []string{
		"crc", "md5", "hash", "streamhash", "framehash", "framecrc", "framemd5 -format_version 1", "streamhash -hash CRC32", "hash -hash sha160", "framehash -hash adler32",
		"streamhash -hash sha512/224",
	} {
		all = append(all, comparison{args: "-filter_threads 1 " + video + sound + "-bitexact -f " + format + " -"}, comparison{args: "-i a.wav -c copy -f " + format + " -"})
	}
	for _, args := range []string{
		"-i a.wav OUT/x.wav -ar 4000", "-i a.wav -c copy OUT/x.wav -map 0 -af volume=2", video + sound + "OUT/x.yuv -vn", "-i a.wav -t 0.2 -f null - -ss 0.2",
		"-i a.wav -filter_complex asplit[a][b] -map [a] -f null - -map [b]", "-i a.wav -fs 10000", "-i a.wav -c copy -fs 9000", "-i a.wav -metadata title=x -metadata:s:a title=y -map_metadata 0",
	} {
		all = append(all, comparison{args: args + " -bitexact OUT/out.wav", out: "out.wav"})
	}
	for _, args := range []string{
		"-i a.wav -map 0:v", "-i a.wav -map 2", "-i a.wav -map [x]", "-i a.wav -filter_complex asplit[a][b] -map [a]", "-i a.wav -af anull -c copy", "-i a.wav -af scale", "-i a.wav -vn -an",
		video + "-r 5 -fpsmax 5", video + "-r 5 -fps_mode vfr", video + "-pix_fmt bogus", video + "-s 5", "-i a.wav -ch_layout bogus", "-i a.wav -c rawvideo", "-an -i a.wav -map 0", "-isync 3 -i a.wav",
		"-f lavfi -i bogus", "-f lavfi -i anull", "-to 1 -ss 2 -i a.wav", "-i a.wav -filter_complex [3:a]anull", "-i a.wav -filter_complex [0:v]null", video + "-enc_time_base x",
	} {
		all = append(all, comparison{args: args + " -f framecrc -", failure: true})
	}
	compareAll(t, input, all)
}
