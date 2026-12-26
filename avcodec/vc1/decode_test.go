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

package vc1

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// kinds has the codecs for the tests.
var kinds = []struct {
	id   avcodec.ID
	tag  string
	want []string // The summaries of the first streams.
}{
	{"wmv3", "WMV3", []string{
		"yuv420p 72x42 12 a24f75d5", "yuv420p 124x136 12 f3226439",
		"yuv420p 32x122 12 daf1cb75", "yuv420p 18x84 12 01a732c7",
	}},
	{avcodec.VC1, "WVC1", []string{
		"yuv420p 72x42 12 45a4e4b0", "yuv420p 124x136 8 2c3c7fd2",
		"yuv420p 32x122 12 210b9c43", "yuv420p 18x84 12 21c41fa4",
	}},
	{"wmv3image", "WMVP", []string{
		"yuv420p 72x42 5 bfa40ccf", "yuv420p 124x136 7 6ff0b85f",
		"yuv420p 32x122 7 34f71b5a", "yuv420p 18x84 9 440056f3",
	}},
	{"vc1image", "WVP2", []string{
		"yuv420p 72x42 3 58737c50", "yuv420p 124x136 7 16ce90c4",
		"yuv420p 32x122 5 56f9cc93", "yuv420p 18x84 6 4ffe74a9",
	}},
}

// randomPictures is the number of pictures in a random stream.
const randomPictures = 12

// TestRandom compares the frames of random streams with those of FFmpeg.
func TestRandom(t *testing.T) {
	for _, kind := range kinds {
		for seed, want := range kind.want {
			if got := newRandomStream(uint64(seed), kind.id, kind.tag, randomPictures).Summary(t); got != want {
				t.Errorf("%s, stream %d: got %q, want %q", kind.id, seed, got, want)
			}
		}
		for seed := range uint64(60) {
			t.Run(fmt.Sprint(kind.id, "/", seed), func(t *testing.T) {
				t.Parallel()
				clip := newRandomStream(seed, kind.id, kind.tag, randomPictures)
				if !hasOldMemory(t, clip) {
					clip.Compare(t, "-cpuflags", "0", "-max_error_rate", "1")
				}
			})
		}
	}
}

// hasOldMemory tells if the frames of FFmpeg contain memory that FFmpeg did not set. These frames are different each time.
//
// Parameters:
//   - t: the test.
//   - clip: the stream.
func hasOldMemory(t *testing.T, clip *codectest.Clip) bool {
	stream := clip.Parameters
	descriptor, err := avcodec.FindDecoder(clip.ID)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := descriptor.New(&stream, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	d := opened.(*decoder)
	defer d.Close()
	for _, data := range clip.Packets {
		d.status.Start(0, 0)
		_ = d.Decode(&avcodec.Packet{Data: data}, ignore)
		if d.sprites != nil && d.width%16 == 0 {
			return true // The output has pixels from the right of the pictures.
		}
		// FFmpeg does not repair these pictures, or it repairs them with old vectors.
		if d.status.Damaged() && (d.sprites != nil || d.isX8 || d.coding == twoFields || d.isBackward()) {
			return true
		}
	}
	return false
}

// TestDiscard makes sure that the decoders obey the property Discard.
func TestDiscard(t *testing.T) {
	for _, kind := range kinds {
		newRandomStream(4, kind.id, kind.tag, randomPictures).CheckDiscard(t)
	}
}

// FuzzDecode decodes damaged streams. The decoders must not fail with a panic.
func FuzzDecode(f *testing.F) {
	for i, kind := range kinds {
		for seed := range uint64(8) {
			clip := newRandomStream(seed, kind.id, kind.tag, 3)
			f.Add(uint8(i), uint8(clip.Width), uint8(clip.Height), clip.Extradata, clip.Packets[0], clip.Packets[1], clip.Packets[2])
		}
	}
	f.Fuzz(func(t *testing.T, index, width, height uint8, extradata, first, second, third []byte) {
		stream := avcodec.Parameters{Type: avcodec.Video, ID: kinds[int(index)%len(kinds)].id, Width: int(width), Height: int(height)}
		stream.Extradata = extradata
		descriptor, err := avcodec.FindDecoder(stream.ID)
		if err != nil {
			t.Fatal(err)
		}
		decoder, err := descriptor.New(&stream, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		defer avcodec.Close(decoder)
		for _, data := range [][]byte{first, second, third, first} {
			_ = decoder.Decode(&avcodec.Packet{Data: data}, ignore)
		}
		_ = decoder.Decode(nil, ignore)
	})
}

// BenchmarkDecode measures the speed of the decoders.
func BenchmarkDecode(b *testing.B) {
	for _, kind := range kinds {
		clip := newRandomStream(1, kind.id, kind.tag, randomPictures)
		b.Run(string(kind.id), func(b *testing.B) {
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
