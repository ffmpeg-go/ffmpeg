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

// Package soxtest runs the C version of SoX, so that tests can compare the port with it.
package soxtest

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/avsuite-go/ffmpeg/sox/effect"
)

// EnvSoX is the environment variable that holds the path of the C sox_ng program.
const EnvSoX = "SOX_REFERENCE"

// Case is a comparison of some effects with the C version. The zero values select a stereo sound of one second at
// 44100 Hz.
type Case struct {
	// Effects are the effects as on the command line of SoX. A space separates the arguments, and an argument with
	// spaces is in quotation marks.
	Effects string

	Rate     int
	Channels int
	Frames   int

	// BufferSize is the size of the buffers of the port. Refer to [effect.Config].
	BufferSize int

	// Half decreases the level of the sound to one half. Some effects of the C version have undefined results for a
	// sample of -2^31, or if the output is too large.
	Half bool

	// Tolerance is the maximum difference of a sample. The samples have 32 bits.
	Tolerance int64

	report io.Writer // Gets the text of the effects.
}

// name returns the name of the subtest.
func (c Case) name() string {
	return fmt.Sprintf("%s/%d_%d_%d", c.Effects, c.Rate, c.Channels, c.Frames)
}

// defaults returns the case with values for the fields that are zero.
func (c Case) defaults() Case {
	if c.Rate == 0 {
		c.Rate = 44100
	}
	if c.Channels == 0 {
		c.Channels = 2
	}
	if c.Frames == 0 {
		c.Frames = c.Rate
	}
	return c
}

// words matches the arguments of an effect.
var words = regexp.MustCompile(`"[^"]*"|\S+`)

// Input makes the sound for the case.
func (c Case) Input() []int32 {
	c = c.defaults()
	samples := Mixture(c.Frames, c.Channels, c.Rate)
	if c.Half {
		for i := range samples {
			samples[i] /= 2
		}
	}
	return samples
}

// Split divides the text of the effects into arguments. The first argument of each list is the name.
//
// Parameters:
//   - text: the effects. A comma between spaces separates them.
func Split(text string) [][]string {
	var list [][]string
	for part := range strings.SplitSeq(text, " , ") {
		args := words.FindAllString(part, -1)
		for i := range args {
			args[i] = strings.Trim(args[i], `"`)
		}
		list = append(list, args)
	}
	return list
}

// Compare tests that the port and the C version give the same samples, the same number of clipped samples, and that the
// length after the effects is correct.
//
// Parameters:
//   - t: the current test.
//   - cases: the comparisons. Each one is a subtest.
func Compare(t *testing.T, cases []Case) {
	program := os.Getenv(EnvSoX)
	if program == "" {
		t.Skipf("%s is not set. Run \"make sox-reference\" to build the C version.", EnvSoX)
	}
	for _, c := range cases {
		c := c.defaults()
		t.Run(c.name(), func(t *testing.T) {
			t.Parallel()
			in := c.Input()
			got, chain := Run(t, c, in)
			want, wantClips := runC(t, program, c, in, chain.Signal())
			compareSamples(t, got, want, c.Tolerance)
			if clips := chain.Clips(); clips != wantClips {
				t.Errorf("%d samples clipped, want %d", clips, wantClips)
			}
			if length := chain.Signal().Length; length != effect.UnknownLength && length != int64(len(got)) {
				t.Errorf("the effects announced %d samples but wrote %d", length, len(got))
			}
		})
	}
}

// CheckBufferSizes checks that the output of the port does not depend on the size of the buffers.
//
// Parameters:
//   - t: the test.
//   - c: the effects and the sound.
func CheckBufferSizes(t *testing.T, c Case) {
	t.Helper()
	in := c.Input()
	want, _ := Run(t, c, in)
	for _, size := range []int{3, 7, 100} {
		c.BufferSize = size
		if got, _ := Run(t, c, in); !slices.Equal(got, want) {
			t.Errorf("%d frames: the output changes with a buffer of %d samples", c.Frames, size)
		}
	}
}

// CompareReports tests that the port and the C version write the same text about a sound.
//
// Parameters:
//   - t: the current test.
//   - tolerance: the maximum relative difference of the numbers.
//   - cases: the comparisons. Each one is a subtest.
func CompareReports(t *testing.T, tolerance float64, cases []Case) {
	program := os.Getenv(EnvSoX)
	if program == "" {
		t.Skipf("%s is not set. Run \"make sox-reference\" to build the C version.", EnvSoX)
	}
	for _, c := range cases {
		c := c.defaults()
		t.Run(c.name(), func(t *testing.T) {
			t.Parallel()
			in := c.Input()
			want := reportC(t, program, c, in)
			compareText(t, Report(t, c, in), want, tolerance)
		})
	}
}

// ComparePictures tests that the port and the C version draw the same PNG picture. The last effect must have the option -o.
//
// Parameters:
//   - t: the current test.
//   - tolerance: the maximum number of pixels with a small difference. The levels of the colors can be different by 8 there,
//     because a level that is almost equal to the limit between two colors can have a different rounding.
//   - cases: the comparisons. Each one is a subtest.
func ComparePictures(t *testing.T, tolerance int, cases []Case) {
	program := os.Getenv(EnvSoX)
	if program == "" {
		t.Skipf("%s is not set. Run \"make sox-reference\" to build the C version.", EnvSoX)
	}
	for _, c := range cases {
		c := c.defaults()
		t.Run(c.name(), func(t *testing.T) {
			t.Parallel()
			in, effects, dir := c.Input(), c.Effects, t.TempDir()
			wantPath, gotPath := filepath.Join(dir, "want.png"), filepath.Join(dir, "got.png")
			c.Effects = effects + ` -o "` + wantPath + `"`
			reportC(t, program, c, in)
			c.Effects = effects + ` -o "` + gotPath + `"`
			Run(t, c, in)
			comparePixels(t, readPicture(t, gotPath), readPicture(t, wantPath), tolerance)
		})
	}
}

// readPicture reads a PNG picture.
//
// Parameters:
//   - t: the current test.
//   - path: the path.
func readPicture(t *testing.T, path string) image.Image {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	picture, err := png.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	return picture
}

// comparePixels compares two pictures.
//
// Parameters: refer to [ComparePictures].
func comparePixels(t *testing.T, got, want image.Image, tolerance int) {
	t.Helper()
	if got.Bounds() != want.Bounds() {
		t.Fatalf("got a picture of %v, want %v", got.Bounds().Size(), want.Bounds().Size())
	}
	const limit = 8 << 8 // The levels have 16 bits.
	near := func(a, b uint32) bool { return a <= b+limit && b <= a+limit }
	small, large := 0, 0
	for y := range want.Bounds().Dy() {
		for x := range want.Bounds().Dx() {
			r1, g1, b1, _ := got.At(x, y).RGBA()
			r2, g2, b2, _ := want.At(x, y).RGBA()
			switch {
			case r1 == r2 && g1 == g2 && b1 == b2:
			case near(r1, r2) && near(g1, g2) && near(b1, b2):
				small++
			default:
				if large++; large == 1 {
					t.Errorf("the pixel at %d, %d is %v, want %v", x, y, got.At(x, y), want.At(x, y))
				}
			}
		}
	}
	if large > 0 || small > tolerance {
		t.Errorf("%d pixels have a large difference and %d a small one", large, small)
	}
}

// reportC runs the C version without an output file and returns the text that the effects write.
//
// Parameters:
//   - t: the current test.
//   - program: the path of sox_ng.
//   - c: the comparison.
//   - in: the input.
func reportC(t *testing.T, program string, c Case, in []int32) string {
	t.Helper()
	args := append(append(c.inputArguments(writeInput(t, in)), "-n"), slices.Concat(Split(c.Effects)...)...)
	text, err := exec.CommandContext(t.Context(), program, args...).CombinedOutput()
	if err != nil {
		t.Fatalf("%v\n%s", err, text)
	}
	return string(warning.ReplaceAll(text, nil))
}

// warning matches the messages of the C version that are not a part of a report.
var warning = regexp.MustCompile(`(?m)^\S*sox_ng (WARN|FAIL|INFO).*\n`)

// undefined replaces the results of 0/0 on amd64, which the port gives on all processors. The C version gives other results
// on other processors.
var undefined = strings.NewReplacer("-nan", " nan", " -2147483648", "           0")

// compareText compares two texts word by word, and stops the test at the first difference.
//
// Parameters:
//   - t: the current test.
//   - got, want: the texts.
//   - tolerance: the maximum relative difference of the numbers.
func compareText(t *testing.T, got, want string, tolerance float64) {
	t.Helper()
	if runtime.GOARCH != "amd64" {
		got, want = undefined.Replace(got), undefined.Replace(want)
	}
	gotLines, wantLines := strings.Split(got, "\n"), strings.Split(want, "\n")
	if len(gotLines) != len(wantLines) {
		t.Fatalf("got %d lines, want %d\n%.2000s\nwant\n%.2000s", len(gotLines), len(wantLines), got, want)
	}
	for i, line := range gotLines {
		if line == wantLines[i] {
			continue
		}
		a, b := strings.Fields(line), strings.Fields(wantLines[i])
		if !slices.EqualFunc(a, b, func(a, b string) bool {
			x, err1 := strconv.ParseFloat(strings.Trim(a, ","), 64)
			y, err2 := strconv.ParseFloat(strings.Trim(b, ","), 64)
			return a == b || err1 == nil && err2 == nil && math.Abs(x-y) <= tolerance*max(math.Abs(y), 1)
		}) || tolerance == 0 {
			t.Fatalf("line %d:\ngot  %.300q\nwant %.300q", i+1, line, wantLines[i])
		}
	}
}

// Report sends samples through the effects of the port and returns the text that they write.
//
// Parameters: refer to [Run].
func Report(tb testing.TB, c Case, in []int32) string {
	tb.Helper()
	var text strings.Builder
	c.report = &text
	Run(tb, c, in)
	return text.String()
}

// Benchmark measures the effects with a stereo sound of ten seconds. It also measures the C version if it is available.
//
// Parameters:
//   - b: the current benchmark.
//   - effects: the effects. Refer to [Case].
func Benchmark(b *testing.B, effects []string) {
	program := os.Getenv(EnvSoX)
	for _, text := range effects {
		c := Case{Effects: text, Frames: 441000}.defaults()
		in := c.Input()
		b.Run(text+"/Go", func(b *testing.B) {
			b.SetBytes(int64(4 * len(in)))
			for b.Loop() {
				buffer := Buffer{In: in, Out: make([]int32, 0, len(in))}
				if err := NewChain(b, c, int64(len(in))).Run(&buffer, &buffer); err != nil {
					b.Fatal(err)
				}
			}
		})
		if program == "" {
			continue
		}
		b.Run(text+"/C", func(b *testing.B) {
			path := writeInput(b, in)
			b.SetBytes(int64(4 * len(in)))
			for b.Loop() {
				args := append(c.inputArguments(path), "-n")
				for _, e := range Split(text) {
					args = append(args, e...)
				}
				if out, err := exec.CommandContext(b.Context(), program, args...).CombinedOutput(); err != nil {
					b.Fatalf("%v\n%s", err, out)
				}
			}
		})
	}
}

// compareSamples stops the test at the first sample that is different.
//
// Parameters:
//   - t: the current test.
//   - got, want: the samples.
//   - tolerance: the maximum difference.
func compareSamples(t *testing.T, got, want []int32, tolerance int64) {
	t.Helper()
	var worst int64
	different, first := 0, -1
	for i := range min(len(got), len(want)) {
		d := int64(got[i]) - int64(want[i])
		if d = max(d, -d); d > tolerance {
			if first < 0 {
				first = i
			}
			different++
			worst = max(worst, d)
		}
	}
	if first >= 0 {
		t.Errorf("%d of %d samples are different by up to %d. The first is sample %d: got %d, want %d", different, len(want),
			worst, first, got[first], want[first])
	}
	if len(got) != len(want) {
		t.Errorf("got %d samples, want %d", len(got), len(want))
	}
}

// clipped matches the message of SoX about samples that were too large.
var clipped = regexp.MustCompile(`clipped (\d+) sample`)

// runC runs the C version. It returns the output and the number of clipped samples.
//
// Parameters:
//   - t: the current test.
//   - program: the path of sox_ng.
//   - c: the comparison.
//   - in: the input.
//   - out: the rate and the channels of the output.
func runC(t *testing.T, program string, c Case, in []int32, out effect.Signal) ([]int32, int64) {
	t.Helper()
	args := append(c.inputArguments(writeInput(t, in)),
		"-t", "raw", "-r", strconv.FormatFloat(out.Rate, 'g', -1, 64), "-c", strconv.Itoa(out.Channels),
		"-e", "signed", "-b", "32", "-L", "-")
	for _, e := range Split(c.Effects) {
		args = append(args, e...)
	}
	var stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute) // Some errors of the C version are loops without an end.
	defer cancel()
	cmd := exec.CommandContext(ctx, program, args...)
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, stderr.Bytes())
	}
	samples := make([]int32, len(data)/4)
	binary.Decode(data, binary.LittleEndian, samples)
	var clips int64
	for _, match := range clipped.FindAllSubmatch(stderr.Bytes(), -1) {
		n, _ := strconv.ParseInt(string(match[1]), 10, 64)
		clips += n
	}
	return samples, clips
}

// writeInput writes samples to a temporary file and returns its path.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - samples: the samples.
func writeInput(tb testing.TB, samples []int32) string {
	tb.Helper()
	path := filepath.Join(tb.TempDir(), "in.raw")
	data, _ := binary.Append(nil, binary.LittleEndian, samples)
	if err := os.WriteFile(path, data, 0o600); err != nil {
		tb.Fatal(err)
	}
	return path
}

// inputArguments returns the general options of SoX and the options for the input file.
//
// Parameters:
//   - path: the path of the input.
func (c Case) inputArguments(path string) []string {
	return []string{"-D", "-R", "-t", "raw", "-r", strconv.Itoa(c.Rate), "-c", strconv.Itoa(c.Channels),
		"-e", "signed", "-b", "32", "-L", path}
}

// Run sends samples through the effects of the port.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - c: the effects and the properties of the sound.
//   - in: the samples.
func Run(tb testing.TB, c Case, in []int32) ([]int32, *effect.Chain) {
	tb.Helper()
	chain := NewChain(tb, c, int64(len(in)))
	b := &Buffer{In: in}
	if err := chain.Run(b, b); err != nil {
		tb.Fatal(err)
	}
	return b.Out, chain
}

// NewChain makes a chain for a case.
//
// Parameters:
//   - tb: the current test or benchmark.
//   - c: the case.
//   - length: the number of samples in the input.
func NewChain(tb testing.TB, c Case, length int64) *effect.Chain {
	tb.Helper()
	c = c.defaults()
	signal := effect.Signal{Rate: float64(c.Rate), Channels: c.Channels, Precision: 32, Length: length}
	chain, err := effect.NewChain(signal, effect.Config{Wanted: signal, BufferSize: c.BufferSize, Report: c.report})
	if err != nil {
		tb.Fatal(err)
	}
	if c.Effects == "" {
		return chain
	}
	for _, e := range Split(c.Effects) {
		if err := chain.Add(e[0], e[1:]...); err != nil {
			tb.Fatal(err)
		}
	}
	return chain
}

// Buffer is a source and a destination of samples in memory.
type Buffer struct{ In, Out []int32 }

// ReadSamples implements [effect.Reader].
func (b *Buffer) ReadSamples(buffer []int32) (int, error) {
	n := copy(buffer, b.In)
	if b.In = b.In[n:]; n == 0 {
		return 0, io.EOF
	}
	return n, nil
}

// WriteSamples implements [effect.Writer].
func (b *Buffer) WriteSamples(samples []int32) error {
	b.Out = append(b.Out, samples...)
	return nil
}

// Mixture makes a sound with quiet and loud parts, tones, noise, silence and the largest samples. Each channel is
// different.
//
// Parameters:
//   - frames: the length.
//   - channels: the number of channels.
//   - rate: the sample rate.
func Mixture(frames, channels, rate int) []int32 {
	samples := make([]int32, frames*channels)
	noise := uint32(1)
	for i := range samples {
		noise = noise*1664525 + 1013904223
		frame, channel := i/channels, i%channels
		time := float64(frame) / float64(rate)
		tone := math.Sin(2 * math.Pi * float64(220*(channel+1)) * time)
		value := float64(.5*tone) + float64(.1*float64(int32(noise))/effect.Scale)
		switch frame * 8 / frames {
		case 1:
			value *= .01
		case 3:
			value *= 1.9
		case 5:
			value = 0
		case 6:
			value = float64(int32(noise)) / effect.Scale
		}
		samples[i] = int32(max(-1, min(effect.MaxSample*(1./effect.Scale), value)) * effect.Scale)
	}
	return samples
}
