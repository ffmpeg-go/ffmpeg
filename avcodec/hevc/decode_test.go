// Tests for the HEVC decoder
//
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

package hevc_test

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/hevc"
	"github.com/avsuite-go/ffmpeg/avformat/isom"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// decoded has the name of each file in testdata, and the frames that FFmpeg 9.1 decodes from it.
//
//go:embed testdata/decoded.txt
var decoded string

// TestDecode compares the frames of small streams with those of FFmpeg.
func TestDecode(t *testing.T) { codectest.CheckVideoList(t, avcodec.HEVC, "testdata", decoded) }

// randomFrames has the result for the first random streams.
var randomFrames = []string{
	"gray 88x88 9 2a517e78", "yuv420p10le 112x64 9 f14cbbf8", "yuv422p12le 88x80 9 5ec1301c", "yuv444p 72x112 9 ad61acab",
	"gray 64x64 9 6f5640a6", "yuv420p10le 96x64 9 b08e1c7d", "yuv422p 120x80 9 b9962ebe", "yuv444p 72x72 9 c3e1aded",
}

// TestRandom compares the frames of random streams with those of FFmpeg.
func TestRandom(t *testing.T) {
	const pictures = 9
	for seed, want := range randomFrames {
		if got := codectest.VideoSummary(t, avcodec.HEVC, hevc.RandomStream(uint64(seed), pictures)); got != want {
			t.Errorf("stream %d: got %q, want %q", seed, got, want)
		}
	}
	for seed := range uint64(64) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			// The assembly code of FFmpeg is different for coefficients that are too large.
			codectest.CompareVideo(t, avcodec.HEVC, hevc.RandomStream(seed, pictures), "-cpuflags", "0")
		})
	}
}

// TestDecodeRecord decodes packets in the form of MP4 files.
func TestDecodeRecord(t *testing.T) {
	stream := load(t, "main10.hevc")
	record, err := isom.AppendHEVC(nil, stream, true)
	if err != nil {
		t.Fatal(err)
	}
	codectest.CheckRecord(t, avcodec.HEVC, stream, record)
}

// TestThreads makes sure that the number of threads does not have an effect on the frames.
func TestThreads(t *testing.T) {
	stream := load(t, "main.hevc")
	var want []byte
	codectest.DecodeVideo(t, avcodec.HEVC, stream, func(f *avutil.Frame) error {
		want = codectest.AppendImage(want, f)
		return ignore(f)
	})
	descriptor, err := avcodec.FindDecoder(avcodec.HEVC)
	if err != nil {
		t.Fatal(err)
	}
	for _, threads := range []string{"1", "2", "7"} {
		options := avutil.NewOptions(map[string]string{"threads": threads})
		decoder, err := descriptor.New(&avcodec.Parameters{ID: avcodec.HEVC}, options)
		if err != nil {
			t.Fatal(err)
		}
		var got []byte
		add := func(f *avutil.Frame) error {
			got = codectest.AppendImage(got, f)
			return ignore(f)
		}
		for _, p := range append(codectest.Parse(t, avcodec.HEVC, stream, len(stream)), nil) {
			if err := decoder.Decode(&avcodec.Packet{Data: p}, add); err != nil {
				t.Fatal(err)
			}
		}
		if avcodec.Close(decoder); !bytes.Equal(got, want) {
			t.Errorf("%s threads: the frames are different", threads)
		}
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) { codectest.CheckDiscard(t, avcodec.HEVC, load(t, "main.hevc")) }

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
		f.Add(hevc.RandomStream(seed, 3))
	}
	f.Add(load(f, "main.hevc"))
	f.Fuzz(func(t *testing.T, data []byte) { codectest.DecodeVideo(t, avcodec.HEVC, data, ignore) })
}

// BenchmarkDecode measures the speed of the decoder.
func BenchmarkDecode(b *testing.B) {
	for _, name := range []string{"main", "main422ten", "main444"} {
		data := load(b, name+".hevc")
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, avcodec.HEVC, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
