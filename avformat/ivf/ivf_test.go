// Tests for IVF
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

package ivf_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// video returns a file with the header of a VP8 key frame in each packet.
//
// Parameters:
//   - codec: the codec of the stream.
//   - count: the number of packets.
func video(codec avcodec.ID, count int) formattest.File {
	frame := []byte{0x10, 2, 0, 0x9D, 1, 0x2A, 64, 0, 48, 0, 1, 2, 3, 4}
	return formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: codec, Width: 64, Height: 48}, avutil.Rational{Num: 1, Den: 30})
		},
		Packets: formattest.Packets(0, count, 1, func(int) ([]byte, bool) { return frame, true }),
	}
}

// TestRoundTrip writes a file and reads it.
func TestRoundTrip(t *testing.T) {
	want := video(avcodec.VP8, 5)
	file := formattest.Write(t, "ivf", want)
	if size := 32 + 5*(12+14); len(file) != size || !bytes.HasPrefix(file, []byte("DKIF\x00\x00\x20\x00VP80\x40\x00\x30\x00\x1E\x00\x00\x00\x01")) {
		t.Errorf("got %d bytes, want %d, and the header % x", len(file), size, file[:32])
	}
	in, packets := formattest.Read(t, "", file, nil)
	s := in.Streams[0]
	if in.Format.Name != "ivf" || s.ID != avcodec.VP8 || s.Width != 64 || s.Height != 48 || s.Frames != 5 || s.Duration != 5 {
		t.Errorf("got the stream %+v", s)
	}
	if len(packets) != len(want.Packets) {
		t.Fatalf("got %d packets, want %d", len(packets), len(want.Packets))
	}
	for i, p := range packets {
		if w := want.Packets[i]; p.PTS != w.PTS || !bytes.Equal(p.Data, w.Data) || p.Position != int64(32+i*26) {
			t.Errorf("packet %d: got the time %d, the position %d and % x", i, p.PTS, p.Position, p.Data)
		}
	}
	formattest.Damage(t, "ivf", file, nil)
}

// TestCodecs opens a muxer with a codec that a file cannot have.
func TestCodecs(t *testing.T) {
	d, err := avformat.MuxerByName("ivf")
	if err != nil {
		t.Fatal(err)
	}
	out := avformat.NewOutput(nil, d)
	video(avcodec.H264, 0).Setup(out)
	if _, err := d.New(out, avutil.NewOptions(nil)); err == nil {
		t.Error("there is no error for the codec H.264")
	}
}

// FuzzRead reads files that the fuzzer makes.
func FuzzRead(f *testing.F) {
	formattest.Fuzz(f, "ivf", nil, formattest.Write(f, "ivf", video(avcodec.VP8, 5)))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "ivf", formattest.Write(b, "ivf", video(avcodec.VP8, 1000)))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "ivf", video(avcodec.VP8, 1000)) }
