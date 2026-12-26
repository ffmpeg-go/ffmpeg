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

package h264_test

import (
	"bytes"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/nal"
	"github.com/ffmpeg-go/ffmpeg/avformat/isom"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/codectest"
)

// decoded has the name of each file in testdata, and the frames that FFmpeg 9.1 decodes from it.
//
//go:embed testdata/decoded.txt
var decoded string

// TestDecode compares the frames of small streams with those of FFmpeg.
func TestDecode(t *testing.T) { codectest.CheckVideoList(t, avcodec.H264, "testdata", decoded) }

// TestRandomMotion compares the frames of streams with random fields and vectors with those of FFmpeg.
func TestRandomMotion(t *testing.T) {
	for seed, want := range []string{
		"yuv420p 80x64 12 b6cb46e4", "yuv420p 80x64 12 74200eec", "yuv420p 80x64 12 b451b239", "yuv420p 80x64 12 cb7ec1ee",
		"yuv420p 80x64 12 3c04ad7b", "yuv420p 80x64 12 d6c34a87", "yuv420p 80x64 12 4c330b4b", "yuv420p 80x64 12 ac394a89",
	} {
		if got := codectest.VideoSummary(t, avcodec.H264, randomStream(uint64(seed), 12)); got != want {
			t.Errorf("stream %d: got %q, want %q", seed, got, want)
		}
	}
	for seed := range uint64(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { codectest.CompareVideo(t, avcodec.H264, randomStream(seed, 12)) })
	}
}

// TestDamaged compares the frames of damaged streams with those of FFmpeg. The program must replace the lost macroblocks in the
// same way.
func TestDamaged(t *testing.T) {
	for _, c := range []struct {
		name, want  string
		start, step int
	}{
		{"baseline", "yuv420p 112x82 12 f8b59ca1", 900, 1700},
		{"cabac", "yuv420p 112x80 12 72bcb52a", 700, 1700},
		{"cabac", "yuv420p 112x80 12 5d3c91b2", 1185, 9999},
		{"cavlc", "yuv420p 112x80 12 fd7d9a16", 900, 1700},
		{"cavlc", "yuv420p 112x80 12 a60764e8", 1282, 2100},
	} {
		data := load(t, c.name+".h264")
		for at := c.start; at < len(data); at += c.step {
			data[at] ^= 0x10
		}
		if got := codectest.VideoSummary(t, avcodec.H264, data); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		t.Run(c.name, func(t *testing.T) { codectest.CompareVideo(t, avcodec.H264, data) })
	}
}

// TestDecodeRecord decodes packets with the size before each unit and the parameter sets in a record. MP4 files have this form.
func TestDecodeRecord(t *testing.T) {
	stream := load(t, "fields.h264")
	record, err := isom.AppendAVC(nil, stream)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := avcodec.FindDecoder(avcodec.H264)
	if err != nil {
		t.Fatal(err)
	}
	decoder, err := descriptor.New(&avcodec.Parameters{ID: avcodec.H264, Extradata: record}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	var got, want []byte
	add := func(to *[]byte) func(f *avutil.Frame) error {
		return func(f *avutil.Frame) error {
			*to = codectest.AppendImage(*to, f)
			return nil
		}
	}
	for _, p := range codectest.Parse(t, avcodec.H264, stream, len(stream)) {
		if err := decoder.Decode(&avcodec.Packet{Data: nal.AppendWithSizes(nil, p)}, add(&got)); err != nil {
			t.Fatal(err)
		}
	}
	if err := decoder.Decode(nil, add(&got)); err != nil {
		t.Fatal(err)
	}
	if codectest.DecodeVideo(t, avcodec.H264, stream, add(&want)); !bytes.Equal(got, want) || len(got) == 0 {
		t.Error("the frames are different")
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) { codectest.CheckDiscard(t, avcodec.H264, load(t, "fields.h264")) }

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
	for _, name := range []string{"baseline", "cabac", "fields", "fieldscavlc", "high444ten"} {
		f.Add(load(f, name+".h264"))
	}
	f.Add(randomStream(1, 3))
	f.Fuzz(func(t *testing.T, data []byte) { codectest.DecodeVideo(t, avcodec.H264, data, ignore) })
}

// BenchmarkDecode measures the speed of the decoder.
func BenchmarkDecode(b *testing.B) {
	for _, name := range []string{"cavlc", "cabac", "fields", "high422", "high444"} {
		data := load(b, name+".h264")
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, avcodec.H264, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
