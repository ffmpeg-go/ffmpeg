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

package vp6

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// format is one of the formats of the package.
type format struct {
	id       avcodec.ID
	tag      string // The mark of the format in an IVF file.
	hasAlpha bool
	frame    func(w *frameWriter, isKey bool) []byte
	want     []string // The results for the first random streams.
}

// formats has the formats of the package.
var formats = []format{
	{"vp5", "VP50", false, (*frameWriter).frame5, []string{
		"yuv420p 32x128 8 bf7dc367", "yuv420p 160x128 8 965ed126", "yuv420p 128x80 8 1c537a80",
	}},
	{"vp6", "VP62", false, (*frameWriter).frame6, []string{
		"yuv420p 64x48 8 1dd3724a", "yuv420p 160x128 8 50fedd0b", "yuv420p 128x80 8 7c1af61f",
	}},
	{"vp6f", "VP6F", false, (*frameWriter).frame6, []string{
		"yuv420p 64x48 8 b352ee76",
	}},
	{"vp6a", "VP6A", true, (*frameWriter).frame6, []string{
		"yuva420p 32x128 8 f394fd16", "yuva420p 160x128 8 5f499dd1",
	}},
}

// These are the properties of the random streams.
const (
	randomFrames = 8
	largestSize  = 12
)

// TestRandom compares the frames of random streams with those of FFmpeg.
func TestRandom(t *testing.T) {
	for _, f := range formats {
		for seed, want := range f.want {
			if got := codectest.VideoSummary(t, f.id, randomStream(f, uint64(seed), randomFrames, largestSize, completeRate)); got != want {
				t.Errorf("%s, stream %d: got %q, want %q", f.id, seed, got, want)
			}
		}
		for seed := range uint64(32) {
			t.Run(fmt.Sprint(f.id, "/", seed), func(t *testing.T) {
				codectest.CompareVideo(t, f.id, randomStream(f, seed, randomFrames, largestSize, completeRate), "-cpuflags", "0")
			})
		}
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) {
	for _, f := range formats[:2] {
		codectest.CheckDiscard(t, f.id, randomStream(f, 1, randomFrames, largestSize, completeRate))
	}
}

// FuzzDecode decodes damaged streams. The decoder must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for seed := range uint64(12) {
		f.Add(uint8(seed), randomStream(formats[seed%4], seed, 3, 3, 30))
	}
	f.Fuzz(func(t *testing.T, index uint8, data []byte) {
		if !bytes.HasPrefix(data, []byte("DKIF")) {
			return // There is no format for streams without a container.
		}
		codectest.DecodeVideo(t, formats[index%4].id, data, ignore)
	})
}

// ignore releases a frame.
//
// Parameters:
//   - f: the frame.
func ignore(f *avutil.Frame) error {
	f.Release()
	return nil
}

// BenchmarkDecode measures the speed of the decoders.
func BenchmarkDecode(b *testing.B) {
	for _, f := range formats {
		data := randomStream(f, 1, 8, 22, completeRate)
		b.Run(string(f.id), func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, f.id, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
