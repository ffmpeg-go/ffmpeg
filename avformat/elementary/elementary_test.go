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
	"encoding/binary"
	"io"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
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

// TestRead compares the packets and the properties with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, c := range samples {
		t.Run(c.file, func(t *testing.T) {
			formattest.CheckReference(t, c.demuxer, c.file)
		})
	}
}

// TestProbe finds the format of each file.
func TestProbe(t *testing.T) {
	for _, c := range samples {
		if c.demuxer == "mjpeg" {
			continue // FFmpeg selects the demuxer for images.
		}
		if in, _ := formattest.Read(t, "", formattest.Load(t, c.file), nil); in.Format.Name != c.demuxer {
			t.Errorf("%s: got %s, want %s", c.file, in.Format.Name, c.demuxer)
		}
	}
}

// TestWrite writes the packets again. The result must be the same file.
func TestWrite(t *testing.T) {
	for _, c := range samples {
		t.Run(c.file, func(t *testing.T) { checkWrite(t, c.demuxer, c.muxer, formattest.Load(t, c.file)) })
	}
}

// checkWrite reads the packets of a file and writes them again. The result must be the same file.
//
// Parameters:
//   - t: the current test.
//   - demuxer, muxer: the names of the formats.
//   - data: the file.
func checkWrite(t *testing.T, demuxer, muxer string, data []byte) {
	t.Helper()
	in, packets := formattest.Read(t, demuxer, data, nil)
	file := formattest.File{Setup: func(out *avformat.Output) {
		out.AddStream(in.Streams[0].Parameters, in.Streams[0].TimeBase)
	}}
	for i, p := range packets {
		p.PTS, p.DTS = int64(i), int64(i)
		file.Packets = append(file.Packets, *p)
	}
	if got := formattest.Write(t, muxer, file); !bytes.Equal(got, data) {
		t.Errorf("got %d bytes, want %d", len(got), len(data))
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
		data := formattest.Load(t, c.file)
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
		f.Add(formattest.Load(f, c.file), uint8(i), false)
	}
	f.Fuzz(func(t *testing.T, data []byte, sample uint8, pipe bool) {
		formattest.CheckDamaged(t, samples[int(sample)%len(samples)].demuxer, data, pipe)
	})
}

// BenchmarkParse measures the speed of the parsers with pictures of 20,000 bytes.
func BenchmarkParse(b *testing.B) {
	for _, c := range samples {
		in, packets := formattest.Read(b, c.demuxer, formattest.Load(b, c.file), nil)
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

// headed lists the files that have a header before each picture.
var headed = []struct {
	file, demuxer string
	end           error // The error at the end of the file.
}{
	{"camera.iv8", "iv8", avutil.ErrInvalidData},
	{"times.rcv", "vc1test", io.EOF},
	{"recorder.cgi", "ingenient", avutil.ErrInvalidData},
}

// TestHeaders compares the packets of files that have a header before each picture with those of FFmpeg.
func TestHeaders(t *testing.T) {
	for _, c := range headed {
		formattest.CheckReferenceUntil(t, "", c.file, c.end)
		formattest.Damage(t, c.demuxer, formattest.Load(t, c.file), nil)
	}
}

// FuzzHeaders reads files that the fuzzer makes.
func FuzzHeaders(f *testing.F) {
	for _, c := range headed {
		f.Add(formattest.Load(f, c.file))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, c := range headed {
			formattest.CheckDamaged(t, c.demuxer, data, false)
		}
	})
}

// TestIPU reads the header of a file for the PlayStation 2.
func TestIPU(t *testing.T) {
	data := append([]byte("ipum\x01\x00\x00\x00\x20\x00\x10\x00\x02\x00\x00\x00"), bytes.Repeat([]byte{0, 0, 1, 0xB0}, 9)...)
	in, _ := formattest.Read(t, "", data, nil)
	if s := in.Streams[0]; in.Format.Name != "ipu" || s.Width != 32 || s.Height != 16 || s.Frames != 2 {
		t.Errorf("got the format %s, the size %dx%d and %d frames", in.Format.Name, s.Width, s.Height, s.Frames)
	}
}

// TestProbeOther finds the format of data for which the port has no decoder.
func TestProbeOther(t *testing.T) {
	unit := func(code byte, rest ...byte) []byte { return append([]byte{0, 0, 1, code}, rest...) }
	join := func(parts ...[]byte) []byte { return bytes.Join(parts, nil) }
	filler := bytes.Repeat([]byte{0x55}, 40)
	sized := func(size int, parts ...[]byte) []byte { return append(join(parts...), make([]byte, size)...) }
	vc1 := unit(0x0F, 0xCB, 1, 2, 3, 4, 5, 6)
	vc1Picture := join(unit(0x0D, filler...), unit(0x0D, filler...))
	picture := []byte{0xFF, 0x4F, 0xFF, 0x51, 0, 4, 9, 9, 0xFF, 1, 2}
	dnxhd := func(start byte, compression uint16) []byte {
		b := make([]byte, 0x280)
		copy(b, []byte{0, 0, 2, 0x80, start})
		b[0x18], b[0x1A], b[0x2A], b[0x2B] = 4, 7, byte(compression>>8), byte(compression)
		return b
	}
	for _, c := range []struct {
		name, want string
		file       string // The name of the file.
		data       []byte
	}{
		{"AVS", "cavsvideo", "", join(unit(0xB0, 0x48), filler, unit(0xB3), unit(0), unit(1), filler)},
		{"AVS with a different profile", "", "", join(unit(0xB0, 0x47), filler, unit(0xB3), unit(0), unit(1), filler)},
		{"AVS with slices that are not in order", "", "", join(unit(0xB0, 0x48), filler, unit(0xB3), unit(1), unit(0), filler)},
		{"AVS2", "avs2", "", join(unit(0xB0, 0x32), filler, unit(0xB3), unit(0), filler, unit(0xB1))},
		{"AVS3", "avs3", "a.avs3", join(unit(0xB0, 0x22), filler, unit(0xB3), unit(0), filler)},
		{"Dirac", "dirac", "", sized(20, []byte("BBCD\x00\x00\x00\x00\x0D\x00\x00\x00\x00BBCD"))},
		{"DNxHD", "dnxhd", "", dnxhd(1, 1237)},
		{"DNxHR", "dnxhd", "", dnxhd(3, 1271)},
		{"DNxHD with an unknown code", "", "", dnxhd(1, 1300)},
		{"VC-1", "vc1", "", join(vc1, unit(0x0E, 1, 2, 3), vc1Picture)},
		{"VC-1 without an entry point", "", "", join(vc1, vc1Picture)},
		// The demuxer for JPEG 2000 pictures has a higher score.
		{"JPEG 2000", "j2k_pipe", "", join(picture, picture, picture, picture)},
	} {
		in, err := avformat.NewInput(&testmedia.Memory{Data: append(c.data, make([]byte, 100)...)}, c.file, avformat.InputOptions{HeaderOnly: true})
		got := ""
		if err == nil {
			got = in.Format.Name
			in.Close()
		}
		if got != c.want {
			t.Errorf("%s: got the format %q, want %q (%v)", c.name, got, c.want, err)
		}
	}
}

// TestWriteVC1Test writes a VC-1 test file again.
func TestWriteVC1Test(t *testing.T) {
	data := formattest.Load(t, "times.rcv")
	in, packets := formattest.ReadUntil(t, "vc1test", data, nil, io.EOF)
	copied := formattest.Write(t, "vc1test", formattest.Copy(in, packets, nil))
	again, copies := formattest.ReadUntil(t, "vc1test", copied, nil, io.EOF)
	if got, want := formattest.Describe(again, copies), formattest.Describe(in, packets); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	if got := binary.LittleEndian.Uint32(copied); got != 0xC5000000|uint32(len(packets)) {
		t.Errorf("incorrect mark and number of pictures: %#x", got)
	}
}

// TestWriteCommodore writes video for the Commodore 64.
func TestWriteCommodore(t *testing.T) {
	got := formattest.Write(t, "a64", formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{
				Type: avcodec.Video, ID: "a64_multi", Width: 320, Height: 200, Extradata: make([]byte, 4),
			}, avutil.Rational{Num: 1, Den: 25})
		},
		Packets: formattest.Packets(0, 2, 1, func(i int) ([]byte, bool) { return []byte{1, byte(i)}, true }),
	})
	if want := "\x00\x40\x01\x00\x01\x01"; string(got) != want {
		t.Errorf("got % x, want % x", got, want)
	}
}
