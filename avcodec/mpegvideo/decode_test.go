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

package mpegvideo

import (
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// decoded1 and decoded2 have the name of each file in testdata, and the frames that FFmpeg 9.1 decodes from it.
var (
	//go:embed testdata/mpeg1.txt
	decoded1 string
	//go:embed testdata/mpeg2.txt
	decoded2 string
)

// TestDecode compares the frames of small streams with those of FFmpeg.
func TestDecode(t *testing.T) {
	codectest.CheckVideoList(t, avcodec.MPEG1Video, "testdata", decoded1)
	codectest.CheckVideoList(t, avcodec.MPEG2Video, "testdata", decoded2)
}

// TestRandomMacroblocks compares the frames of streams with random macroblocks with those of FFmpeg.
func TestRandomMacroblocks(t *testing.T) {
	const frames = 8
	for _, c := range []struct {
		id   avcodec.ID
		want []string
	}{
		{avcodec.MPEG1Video, []string{"yuv420p 48x64 8 82f2ba67", "yuv420p 48x96 8 f14e049f", "yuv420p 80x96 8 bf492251"}},
		{avcodec.MPEG2Video, []string{
			"yuv420p 48x64 8 53c0b138", "yuv444p 48x96 8 e7e73a62", "yuv422p 80x96 8 fc750061", "yuv420p 48x96 8 5d3803c7",
			"yuv444p 96x96 8 e511b285", "yuv444p 96x64 8 c1d7319e", "yuv422p 64x64 8 3b78a6f0", "yuv420p 64x64 8 dbf0de71",
		}},
	} {
		stream := func(seed int) []byte { return randomStream(uint64(seed), c.id == avcodec.MPEG2Video, frames) }
		for seed, want := range c.want {
			if got := codectest.VideoSummary(t, c.id, stream(seed)); got != want {
				t.Errorf("%s, stream %d: got %q, want %q", c.id, seed, got, want)
			}
		}
		for seed := range 60 {
			t.Run(fmt.Sprint(c.id, seed), func(t *testing.T) { codectest.CompareVideo(t, c.id, stream(seed)) })
		}
	}
}

// TestDamaged compares the frames of damaged streams with those of FFmpeg. The program must replace the lost macroblocks in the
// same way.
func TestDamaged(t *testing.T) {
	for _, c := range []struct {
		name, want  string
		start, step int
	}{
		{"plain.m1v", "yuv420p 112x82 10 1d13c128", 900, 1700},
		{"plain.m2v", "yuv420p 112x82 10 26698367", 900, 1700},
		{"plain.m2v", "yuv420p 112x82 10 0fe11684", 1400, 9999},
		{"fields.m2v", "yuv420p 112x82 10 b72da61d", 900, 1700},
	} {
		id, data := avcodec.MPEG2Video, load(t, c.name)
		if strings.HasSuffix(c.name, ".m1v") {
			id = avcodec.MPEG1Video
		}
		for at := c.start; at < len(data); at += c.step {
			data[at] ^= 0x10
		}
		if got := codectest.VideoSummary(t, id, data); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
		t.Run(c.name, func(t *testing.T) { codectest.CompareVideo(t, id, data, "-cpuflags", "0") })
	}
}

// TestDiscard makes sure that the decoder obeys the property Discard.
func TestDiscard(t *testing.T) { codectest.CheckDiscard(t, avcodec.MPEG2Video, load(t, "fields.m2v")) }

// TestUserData reads captions and other information from user data.
func TestUserData(t *testing.T) {
	for _, c := range []struct{ name, data, want string }{
		{"ATSC A/53", "GA94\x03\x42\xFF\xFC\x94\x20\xFD\x80\x80\xFF", "\xFC\x94\x20\xFD\x80\x80"},
		{"ATSC A/53 without the captions", "GA94\x03\x42\xFF\xFC\x94\x20", ""},
		{"DVD", "CC\x01\xF8\x82\xFF\x94\x20\xFE\x80\x80\xFF\x94\x2C\xFE\x80\x80", "\xFC\x94\x20\xFD\x80\x80\xFC\x94\x2C\xFD\x80\x80"},
		{"Dish", "\x05\x02\x01\x01\x01\x01\x01\x02\x09\x48\x49\x02", "\xFC\x48\x49"},
		{"Dish with a control code", "\x05\x02\x01\x01\x01\x01\x01\x02\x09\x14\x2C\x04", "\xFC\x14\x2C\xFC\x14\x2C"},
	} {
		u := userData{active: -1}
		if u.read([]byte(c.data), true); string(u.captions) != c.want {
			t.Errorf("%s: got %x, want %x", c.name, u.captions, c.want)
		}
	}
	u := userData{active: -1}
	u.read([]byte("DTG1\x41\x4A"), true)
	u.read([]byte("JP3D\x03\x04"), true)
	if u.active != 10 || !u.isStereo || u.stereo != avcodec.StereoTopBottom {
		t.Errorf("got the active format %d and the stereo type %v", u.active, u.stereo)
	}
	if list := u.take(avcodec.FramePanScan{}); len(list) != 3 || u.isStereo || u.active >= 0 {
		t.Errorf("got %v", list)
	}
}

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
	for _, name := range []string{"plain.m1v", "plain.m2v", "fields.m2v", "chroma422.m2v"} {
		f.Add(load(f, name))
	}
	f.Add(randomStream(1, true, 3))
	f.Fuzz(func(t *testing.T, data []byte) {
		codectest.DecodeVideo(t, avcodec.MPEG2Video, data, ignore)
		codectest.DecodeVideo(t, avcodec.MPEG1Video, data, ignore)
	})
}

// BenchmarkDecode measures the speed of the decoder.
func BenchmarkDecode(b *testing.B) {
	for _, name := range []string{"plain.m2v", "fields.m2v", "chroma422.m2v"} {
		data := load(b, name)
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			pixels := 0
			for b.Loop() {
				codectest.DecodeVideo(b, avcodec.MPEG2Video, data, func(f *avutil.Frame) error {
					pixels += f.Width * f.Height
					return ignore(f)
				})
			}
			b.ReportMetric(float64(pixels)/1e6/b.Elapsed().Seconds(), "Mpixel/s")
		})
	}
}
