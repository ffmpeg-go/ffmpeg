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

package vp9_test

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/vp9"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// decoded has the name of each file in testdata, and the frames that FFmpeg 9.1 decodes from it.
//
//go:embed testdata/decoded.txt
var decoded string

// TestDecode compares the frames of small streams with those of FFmpeg.
func TestDecode(t *testing.T) { codectest.CheckVideoList(t, avcodec.VP9, "testdata", decoded) }

// randomFrames has the result for the first random streams.
var randomFrames = []string{}

// TestRandom compares the frames of random streams with those of FFmpeg.
func TestRandom(t *testing.T) {
	const frames, largest = 8, 300
	for seed, want := range randomFrames {
		if got := codectest.VideoSummary(t, avcodec.VP9, randomStream(uint64(seed), frames, largest)); got != want {
			t.Errorf("stream %d: got %q, want %q", seed, got, want)
		}
	}
	for seed := range uint64(64) {
		// Many coefficients are too large for the format, and the assembly code of FFmpeg limits them in a different way.
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			codectest.CompareVideo(t, avcodec.VP9, randomStream(seed, frames, largest), "-cpuflags", "0")
		})
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) { codectest.CheckDiscard(t, avcodec.VP9, load(t, "altref.ivf")) }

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
		f.Add(randomStream(seed, 3, 100))
	}
	f.Add(load(f, "altref.ivf"))
	f.Fuzz(func(t *testing.T, data []byte) { codectest.DecodeVideo(t, avcodec.VP9, data, ignore) })
}

// BenchmarkDecode measures the speed of the decoder.
func BenchmarkDecode(b *testing.B) {
	for _, name := range []string{"altref", "high422", "high444ten"} {
		data := load(b, name+".ivf")
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, avcodec.VP9, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
