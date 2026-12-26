// Tests for the files with only one stream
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

package elementary_test

import (
	"bytes"
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/formattest"

	_ "github.com/ffmpeg-go/ffmpeg/internal/components"
)

// samples gives the demuxer and the muxer for each file in testdata. The program ffprobe of FFmpeg made the text files with
// the expected results. The pictures in the files for H.264 and HEVC contain only their headers.
var samples = []struct{ file, demuxer, muxer string }{
	{"h261.h261", "h261", "h261"},
	{"h263.h263", "h263", "h263"},
	{"mjpeg.mjpeg", "mjpeg", "mjpeg"},
	{"mpeg1.m1v", "mpegvideo", "mpeg1video"},
	{"mpeg2.m2v", "mpegvideo", "mpeg2video"},
	{"mpeg4.m4v", "m4v", "m4v"},
	{"fields.h264", "h264", "h264"},
	{"timing.h264", "h264", "h264"},
	{"timing.hevc", "hevc", "hevc"},
	{"types.hevc", "hevc", "hevc"},
}

// load returns the contents of a file in testdata.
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

// describe returns the packets and the properties of the stream in the form of ffprobe.
//
// Parameters:
//   - in: the input.
//   - packets: the packets of the stream.
func describe(in *avformat.Input, packets []*avcodec.Packet) string {
	var out strings.Builder
	number := func(v int64) string {
		if v == avutil.NoTimestamp {
			return "N/A"
		}
		return fmt.Sprint(v)
	}
	for _, p := range packets {
		flags := "___"
		if p.Key {
			flags = "K__"
		}
		fmt.Fprintf(&out, "%s,%s,%d,%d,%d,%s\n", number(p.PTS), number(p.DTS), p.Duration, len(p.Data), p.Position, flags)
	}
	s := in.Streams[0]
	aspect := "N/A"
	if s.SampleAspect.Num != 0 {
		aspect = strings.ReplaceAll(s.SampleAspect.String(), "/", ":")
	}
	fmt.Fprintf(&out, "%s,%s,%d,%d,%d,%d,%s,%s,%s,%s,%s,%s,%s,%s\n", s.ID, cmp.Or(s.ID.ProfileName(s.Profile), "unknown"),
		s.Level.Or(-99), s.Width, s.Height, s.VideoDelay, aspect, s.PixelFormat, s.Color.Range, s.Color.Location, s.FieldOrder,
		s.BaseRate, s.AverageRate, s.TimeBase)
	return out.String()
}

// TestRead compares the packets and the properties with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, c := range samples {
		t.Run(c.file, func(t *testing.T) {
			got := describe(formattest.Read(t, c.demuxer, load(t, c.file), nil))
			if want := string(load(t, c.file+".txt")); got != want {
				t.Errorf("got\n%swant\n%s", got, want)
			}
		})
	}
}

// TestProbe finds the format of each file.
func TestProbe(t *testing.T) {
	for _, c := range samples {
		if c.demuxer == "mjpeg" {
			continue // FFmpeg selects the demuxer for images.
		}
		if in, _ := formattest.Read(t, "", load(t, c.file), nil); in.Format.Name != c.demuxer {
			t.Errorf("%s: got %s, want %s", c.file, in.Format.Name, c.demuxer)
		}
	}
}

// TestWrite writes the packets again. The result must be the same file.
func TestWrite(t *testing.T) {
	for _, c := range samples {
		t.Run(c.file, func(t *testing.T) {
			data := load(t, c.file)
			in, packets := formattest.Read(t, c.demuxer, data, nil)
			file := formattest.File{Setup: func(out *avformat.Output) {
				out.AddStream(in.Streams[0].Parameters, in.Streams[0].TimeBase)
			}}
			for i, p := range packets {
				p.PTS, p.DTS = int64(i), int64(i)
				file.Packets = append(file.Packets, *p)
			}
			if got := formattest.Write(t, c.muxer, file); !bytes.Equal(got, data) {
				t.Errorf("got %d bytes, want %d", len(got), len(data))
			}
		})
	}
}

// split returns the frames that a parser finds.
//
// Parameters:
//   - codec: the codec.
//   - data: the stream.
//   - size: the number of bytes for each call.
func split(codec avcodec.ID, data []byte, size int) (frames [][]byte) {
	p := avcodec.NewParser(codec)
	stream := &avcodec.Parameters{ID: codec, Type: avcodec.Video}
	for {
		part := data[:min(size, len(data))]
		frame, used := p.Parse(stream, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		if data = data[used:]; len(frame) > 0 {
			frames = append(frames, bytes.Clone(frame))
		} else if len(part) == 0 {
			return frames
		}
	}
}

// TestSplit gives the data to the parsers in parts. The size of the parts must not change the frames.
func TestSplit(t *testing.T) {
	for _, c := range samples {
		data := load(t, c.file)
		in, _ := formattest.Read(t, c.demuxer, data, nil)
		want := split(in.Streams[0].ID, data, len(data))
		if !bytes.Equal(bytes.Join(want, nil), data) || len(want) < 2 {
			t.Errorf("%s: the frames do not contain the full stream", c.file)
		}
		for _, size := range []int{1, 2, 3, 5, 64, 1000} {
			got := split(in.Streams[0].ID, data, size)
			if len(got) != len(want) || !bytes.Equal(bytes.Join(got, nil), data) {
				t.Errorf("%s in parts of %d bytes: got %d frames, want %d", c.file, size, len(got), len(want))
			}
		}
	}
}

// FuzzDemuxers reads files that the fuzzer makes with each demuxer.
func FuzzDemuxers(f *testing.F) {
	for i, c := range samples {
		f.Add(load(f, c.file), uint8(i), false)
	}
	f.Fuzz(func(t *testing.T, data []byte, sample uint8, pipe bool) {
		formattest.CheckDamaged(t, samples[int(sample)%len(samples)].demuxer, data, pipe)
	})
}

// BenchmarkParse measures the speed of the parsers with pictures of 20,000 bytes.
func BenchmarkParse(b *testing.B) {
	for _, c := range samples {
		in, packets := formattest.Read(b, c.demuxer, load(b, c.file), nil)
		var stream []byte
		for _, p := range packets {
			stream = append(stream, p.Data...)
			if in.Streams[0].ID != avcodec.MJPEG {
				stream = append(stream, bytes.Repeat([]byte{0x5A, 0xC3, 0x99, 0}, 5000)...)
			}
		}
		b.Run(c.file, func(b *testing.B) {
			b.SetBytes(int64(len(stream)))
			b.ReportAllocs()
			for b.Loop() {
				split(in.Streams[0].ID, stream, 1024)
			}
		})
	}
}
