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

package dav1d

import (
	_ "embed"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// decoded has the name of each file in testdata, and the frames that dav1d 1.6.0 decodes from it.
//
//go:embed testdata/decoded.txt
var decoded string

// TestDecode compares the frames of small streams with those of dav1d.
func TestDecode(t *testing.T) {
	checkList(t, decoded, func(name string) []byte { return load(t, name) })
}

// checkList decodes streams and compares the results with a list.
//
// Parameters:
//   - t: the test.
//   - list: the lines. A line has the name of a stream and the result of [codectest.VideoSummary].
//   - open: the function that returns the stream with a name.
func checkList(t *testing.T, list string, open func(name string) []byte) {
	for line := range strings.Lines(list) {
		name, want, _ := strings.Cut(strings.TrimSpace(line), " ")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := codectest.VideoSummary(t, avcodec.AV1, open(name)); got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}

// randomFrames has the seeds of random streams, and the frames. The program dav1d 1.6.0 gives the same samples.
//
//go:embed testdata/random.txt
var randomFrames string

// TestRandom compares the frames of random streams with those of dav1d. These streams use almost all tools of the format.
func TestRandom(t *testing.T) {
	checkList(t, randomFrames, func(name string) []byte {
		seed, err := strconv.Atoi(name)
		if err != nil {
			t.Fatal(err)
		}
		return randomStream(uint64(seed), 10, 24+seed*37%180)
	})
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) { codectest.CheckDiscard(t, avcodec.AV1, load(t, "hdr.ivf")) }

// load reads a file from testdata.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the file.
func load(tb testing.TB, name string) []byte {
	tb.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		tb.Fatal(err)
	}
	return data
}

// ignore releases a frame.
//
// Parameters:
//   - f: the frame.
func ignore(f *avutil.Frame) error {
	f.Release()
	return nil
}

// FuzzDecode decodes damaged streams. The decoder must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for seed := range uint64(8) {
		f.Add(randomStream(seed, 3, 60))
	}
	f.Add(load(f, "hdr.ivf"))
	f.Fuzz(func(t *testing.T, data []byte) { codectest.DecodeVideo(t, avcodec.AV1, data, ignore) })
}

// BenchmarkDecode measures the speed of the decoder.
func BenchmarkDecode(b *testing.B) {
	for _, name := range []string{"hdr", "high422", "rgb"} {
		data := load(b, name+".ivf")
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, avcodec.AV1, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
