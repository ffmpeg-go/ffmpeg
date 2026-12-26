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

package ico_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/avformat/ico"
)

// name is a file with two BMP pictures and one PNG picture. FFmpeg made it.
const name = "icon.ico"

// TestRead compares the packets and the streams with those of FFmpeg, and reads files with errors.
func TestRead(t *testing.T) { formattest.CheckFiles(t, "", name) }

// icon returns the pictures of the file with the properties that the decoders find.
//
// Parameters:
//   - tb: the test.
func icon(tb testing.TB) formattest.File {
	in, packets := formattest.Read(tb, "ico", formattest.Load(tb, name), nil)
	for i, format := range []avutil.PixelFormat{avutil.PixelFormatBGRA, avutil.PixelFormatRGBA, avutil.PixelFormatPAL8} {
		in.Streams[i].PixelFormat = format
	}
	in.Streams[1].Width, in.Streams[1].Height = 32, 32
	return formattest.Copy(in, packets, nil)
}

// TestWrite writes the pictures to a new file.
func TestWrite(t *testing.T) {
	_, want := formattest.Read(t, "ico", formattest.Load(t, name), nil)
	written := formattest.Write(t, "ico", icon(t))
	in, got := formattest.Read(t, "", written, nil)
	if len(got) != len(want) {
		t.Fatalf("got %d pictures, want %d", len(got), len(want))
	}
	for i, p := range got {
		// The demuxer includes the mask at the end of a BMP picture.
		if n := min(len(p.Data), len(want[i].Data)); n < 100 || string(p.Data[54:n]) != string(want[i].Data[54:n]) {
			t.Errorf("the picture %d is different", i)
		}
	}
	if s := in.Streams[2]; s.Width != 16 || s.Height != 16 {
		t.Errorf("got the size %dx%d", s.Width, s.Height)
	}
}

// TestIncorrect examines that the muxer refuses the streams that the format does not permit.
func TestIncorrect(t *testing.T) {
	format, err := avformat.MuxerByName("ico")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []avcodec.Parameters{
		{ID: "png", Width: 16, Height: 16, PixelFormat: avutil.PixelFormatRGB24},
		{ID: "png", Width: 257, Height: 16, PixelFormat: avutil.PixelFormatRGBA},
		{ID: "bmp", Width: 16, Height: 16, PixelFormat: avutil.PixelFormatGRAY8},
		{ID: "gif", Width: 16, Height: 16, PixelFormat: avutil.PixelFormatPAL8},
	} {
		p.Type = avcodec.Video
		out := avformat.NewOutput(&testmedia.Memory{}, format)
		out.AddStream(p, avutil.Rational{Num: 1, Den: 25})
		if out.WriteHeader(nil) == nil {
			t.Errorf("the muxer accepted %+v", p)
		}
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.Fuzz(f, "ico", nil, formattest.Load(f, name)) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "ico", formattest.Load(b, name)) }

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "ico", icon(b)) }
