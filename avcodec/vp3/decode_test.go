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

package vp3

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// formats has the formats of the package.
var formats = []format{
	{"VP3.0", "vp3", "VP30", 0, 0, []string{
		"yuv420p 150x21 8 5efe000c", "yuv420p 147x182 8 60eb0523", "yuv420p 20x44 8 6c3f1ab5",
	}},
	{"VP3.1", "vp3", "VP31", 1, 0, []string{
		"yuv420p 150x21 8 5efe000c", "yuv420p 147x182 8 60eb0523", "yuv420p 20x44 8 6c3f1ab5",
	}},
	{"VP4", "vp4", "VP40", 3, 0, []string{
		"yuv420p 150x21 8 4cfeb8db", "yuv420p 147x182 8 067a6e76", "yuv420p 20x44 8 ea327c28",
	}},
	{"Theora", avcodec.Theora, "theo", 1, 0x030201, []string{
		"yuv420p 150x21 8 44061fe7", "yuv422p 147x182 8 e4a540d5", "yuv420p 20x44 8 b28d831d",
	}},
	{"old Theora", avcodec.Theora, "theo", 1, 0x030100, []string{
		"yuv420p 160x32 8 24af854b", "yuv420p 160x192 8 0e33b9f8", "yuv420p 32x48 8 56ee7ce9",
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
			if got := randomStream(f, uint64(seed), randomFrames, largestSize, completeRate).Summary(t); got != want {
				t.Errorf("%s, stream %d: got %q, want %q", f.name, seed, got, want)
			}
		}
		for seed := range uint64(32) {
			t.Run(fmt.Sprint(f.name, "/", seed), func(t *testing.T) {
				t.Parallel()
				randomStream(f, seed, randomFrames, largestSize, completeRate).Compare(t, "-cpuflags", "0")
			})
		}
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) {
	for _, f := range formats {
		randomStream(f, 1, randomFrames, largestSize, completeRate).CheckDiscard(t)
	}
}

// FuzzDecode decodes damaged streams. The decoder must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for i, format := range formats {
		for seed := range uint64(3) {
			clip := randomStream(format, seed, 2, 3, 20)
			f.Add(uint8(i), clip.Extradata, clip.Packets[0], clip.Packets[1])
		}
	}
	f.Fuzz(func(t *testing.T, index uint8, extradata, first, second []byte) {
		format := formats[int(index)%len(formats)]
		descriptor, err := avcodec.FindDecoder(format.id)
		if err != nil {
			t.Fatal(err)
		}
		clip := codectest.NewClip(format.id, format.tag, 40, 40)
		clip.Extradata, clip.Packets = extradata, [][]byte{first, second, first, second}
		for _, packet := range clip.Packets {
			if h, err := ReadTheoraHeader(packet); err == nil && h.CodedWidth*h.CodedHeight > 1<<20 {
				return // The large frames only make the test slow.
			}
		}
		decoder, err := descriptor.New(&clip.Parameters, avutil.NewOptions(nil))
		if err != nil || decoder.Parameters().Width*decoder.Parameters().Height > 1<<20 {
			return
		}
		avcodec.Close(decoder)
		clip.Decode(t, ignore)
	})
}

// BenchmarkDecode measures the speed of the decoders.
func BenchmarkDecode(b *testing.B) {
	for _, f := range formats[1:4] {
		clip := randomStream(f, 1, 8, 22, completeRate)
		b.Run(f.name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				clip.Decode(b, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}

// ignore releases a frame.
//
// Parameters:
//   - f: the frame.
func ignore(f *avutil.Frame) error {
	f.Release()
	return nil
}
