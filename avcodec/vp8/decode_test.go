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

package vp8

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// formats has the formats of the package.
var formats = []struct {
	name  string
	id    avcodec.ID
	isOld bool
	want  []string // The results for the first random streams.
}{
	{"vp7", "vp7", true, []string{
		"yuv420p 66x26 8 e55be668", "yuv420p 105x155 8 b0f33fd0", "yuv420p 66x140 8 af395a9c",
	}},
	{"vp8", avcodec.VP8, false, []string{
		"yuv420p 66x26 7 9db383d5", "yuv420p 105x155 7 9147ddce", "yuv420p 66x140 8 ae9009eb", "yuv420p 51x104 7 1519c38d",
	}},
}

// These are the properties of the random streams.
const (
	randomFrames = 8
	largestSize  = 200
)

// TestRandom compares the frames of random streams with those of FFmpeg.
func TestRandom(t *testing.T) {
	for _, format := range formats {
		for seed, want := range format.want {
			if got := codectest.VideoSummary(t, format.id, randomStream(format.isOld, uint64(seed), randomFrames, largestSize, completeRate)); got != want {
				t.Errorf("%s, stream %d: got %q, want %q", format.name, seed, got, want)
			}
		}
		for seed := range uint64(48) {
			t.Run(fmt.Sprint(format.name, "/", seed), func(t *testing.T) {
				codectest.CompareVideo(t, format.id, randomStream(format.isOld, seed, randomFrames, largestSize, completeRate), "-cpuflags", "0")
			})
		}
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) {
	codectest.CheckDiscard(t, avcodec.VP8, randomStream(false, 1, randomFrames, largestSize, completeRate))
}

// FuzzDecode decodes damaged streams. The decoder must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for seed := range uint64(8) {
		f.Add(seed&1 != 0, randomStream(seed&1 != 0, seed, 3, 40, 30))
	}
	f.Fuzz(func(t *testing.T, isOld bool, data []byte) {
		if !bytes.HasPrefix(data, []byte("DKIF")) {
			return // VP7 has no parser for streams without a container.
		}
		id := avcodec.VP8
		if isOld {
			id = "vp7"
		}
		codectest.DecodeVideo(t, id, data, ignore)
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
	for _, format := range formats {
		data := randomStream(format.isOld, 1, 8, 600, completeRate)
		b.Run(format.name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, format.id, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
