// Tests for the YUV4MPEG demuxer and muxer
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

package yuv4mpeg_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/yuv4mpeg"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

const name = "yuv4mpegpipe"

var files = []string{"fields.y4m", "deep.y4m"}

// file returns a file with noise.
//
// Parameters:
//   - width, height: the size of the pictures.
//   - frames: the number of frames.
func file(width, height, frames int) formattest.File {
	size := width * height * 3 / 2
	noise := testmedia.Noise(size + 100)
	return formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{
				Type: avcodec.Video, ID: avcodec.RawVideo, Width: width, Height: height, PixelFormat: avutil.PixelFormatYUV420P,
				FieldOrder: avcodec.FieldBottomTop,
			}, avutil.Rational{Num: 1001, Den: 30000})
		},
		Packets: formattest.Packets(0, frames, 1, func(i int) ([]byte, bool) { return noise[i%100:][:size], true }),
	}
}

// TestRead compares the results with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, f := range files {
		formattest.CheckReference(t, "", f)
	}
}

// TestRoundTrip writes a file and reads it again.
func TestRoundTrip(t *testing.T) {
	f := file(16, 8, 5)
	data := formattest.Write(t, name, f)
	const header = "YUV4MPEG2 W16 H8 F30000:1001 Ib A0:0 C420jpeg XYSCSS=420JPEG\nFRAME\n"
	if !bytes.HasPrefix(data, []byte(header)) {
		t.Errorf("got the header %q", data[:len(header)])
	}
	in, packets := formattest.Read(t, "", data, nil)
	if s := in.Streams[0]; s.FieldOrder != avcodec.FieldBottomBottom || s.Duration != 5 {
		t.Errorf("got the field order %v and the duration %d", s.FieldOrder, s.Duration)
	}
	for i, p := range packets {
		if !bytes.Equal(p.Data, f.Packets[i].Data) || p.PTS != int64(i) {
			t.Errorf("frame %d is different", i)
		}
	}
}

// TestDamage reads files with errors.
func TestDamage(t *testing.T) {
	for _, f := range files {
		formattest.Damage(t, name, formattest.Load(t, f), nil)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, name, nil, formattest.Load(f, files[0]), formattest.Load(f, files[1]))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, name, formattest.Write(b, name, file(1280, 720, 10)))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, name, file(1280, 720, 10)) }
