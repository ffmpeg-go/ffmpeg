// Tests of the demuxers and the muxers for text subtitles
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

package textsub_test

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/file"
	_ "github.com/avsuite-go/ffmpeg/avformat/textsub"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/subtest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// describe returns the packets of a file with their text.
//
// Parameters:
//   - in: the input.
//   - packets: the packets.
func describe(in *avformat.Input, packets []*avcodec.Packet) string {
	var out strings.Builder
	out.WriteString(formattest.Describe(in, packets))
	for _, p := range packets {
		out.Write(p.Data)
		for _, d := range p.SideData {
			out.WriteString("\n" + d.Type.String() + ": ")
			out.Write(d.Data)
		}
		out.WriteString("\n--\n")
	}
	return out.String()
}

// TestDemuxers reads all examples without the name of the format.
func TestDemuxers(t *testing.T) {
	for name, demuxer := range subtest.All() {
		in, packets := formattest.Read(t, "", subtest.Load(t, name), nil)
		if in.Format.Name != demuxer {
			t.Errorf("%s: got the format %s", name, in.Format.Name)
		}
		file := filepath.Join("testdata", demuxer+".txt")
		want, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		if got := describe(in, packets); got != string(want) {
			t.Errorf("%s:\ngot:\n%s\nwant:\n%s", file, got, want)
		}
	}
}

// TestUTF16 reads a file in UTF-16 with both orders of the bytes.
func TestUTF16(t *testing.T) {
	const text = "1\n00:00:01,000 --> 00:00:02,000\nПривет 👋\né\n"
	for _, order := range []binary.AppendByteOrder{binary.LittleEndian, binary.BigEndian} {
		data := order.AppendUint16(nil, 0xFEFF)
		for _, unit := range utf16.Encode([]rune(text)) {
			data = order.AppendUint16(data, unit)
		}
		_, packets := formattest.Read(t, "", data, nil)
		if len(packets) != 1 || string(packets[0].Data) != "Привет 👋\né" {
			t.Errorf("%v: got %d packets, and the first one is %q", order, len(packets), packets[0].Data)
		}
	}
}

// TestMuxers writes the packets of a file to a file of the same format, and reads it again.
func TestMuxers(t *testing.T) {
	for name, format := range subtest.All() {
		if _, err := avformat.MuxerByName(format); err != nil || format == "ttml" || format == "mcc" {
			continue // The muxer for TTML needs the full document, and the muxer for MCC needs options.
		}
		in, packets := formattest.Read(t, format, subtest.Load(t, name), nil)
		again, copies := formattest.Read(t, format, formattest.Write(t, format, formattest.Copy(in, packets, nil)), nil)
		if len(copies) != len(packets) || !bytes.Equal(again.Streams[0].Extradata, in.Streams[0].Extradata) {
			t.Fatalf("%s: got %d packets, want %d", name, len(copies), len(packets))
		}
		for i, p := range packets {
			c := copies[i]
			if p.PTS != c.PTS || p.Duration != c.Duration || !bytes.Equal(p.Data, c.Data) {
				t.Errorf("%s: packet %d is %q at %d, want %q at %d", name, i, c.Data, c.PTS, p.Data, p.PTS)
			}
		}
	}
}

// TestSeek goes to a time. The first packet must be the oldest subtitle that is on the screen.
func TestSeek(t *testing.T) {
	const file = "WEBVTT\n\n00:01.000 --> 00:09.000\nlong\n\n00:02.000 --> 00:03.000\nshort\n\n00:04.000 --> 00:05.000\nlast\n"
	for _, test := range []struct {
		time int64
		want string
	}{{2_000_000, "long"}, {4_500_000, "long"}} {
		in, err := avformat.NewInput(&testmedia.Memory{Data: []byte(file)}, "webvtt", avformat.InputOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if err := in.SeekTo(test.time); err != nil {
			t.Fatal(err)
		}
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil || string(p.Data) != test.want {
			t.Errorf("at %d: got %q and the error %v, want %q", test.time, p.Data, err, test.want)
		}
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	for name, format := range subtest.All() {
		formattest.Damage(t, format, subtest.Load(t, name), nil)
	}
}

// FuzzDemuxers reads files from the fuzzer with all demuxers.
func FuzzDemuxers(f *testing.F) {
	for name := range subtest.All() {
		f.Add(subtest.Load(f, name), false)
	}
	f.Fuzz(func(t *testing.T, data []byte, pipe bool) {
		for _, format := range subtest.All() {
			formattest.CheckDamaged(t, format, data, pipe)
		}
	})
}

// BenchmarkDemuxers measures the demuxers with a file of a usual size.
func BenchmarkDemuxers(b *testing.B) {
	for _, name := range []string{"example.ass", "example.srt", "example.vtt"} {
		data := subtest.Load(b, name)
		b.Run(name, func(b *testing.B) {
			formattest.BenchmarkRead(b, subtest.All()[name], bytes.Repeat(data, 100<<10/len(data)))
		})
	}
}

// TestWriteTTML writes a document with paragraphs. The expected file is from FFmpeg.
func TestWriteTTML(t *testing.T) {
	want := string(formattest.Load(t, "paragraphs.ttml"))
	attributes, rest, _ := strings.Cut(strings.SplitN(want, "<tt\n", 2)[1], "  xml:lang")
	head := rest[strings.Index(rest, "  <head>"):strings.Index(rest, "  <body>")]
	got := formattest.Write(t, "ttml", formattest.File{
		Setup: func(out *avformat.Output) {
			s := out.AddStream(avcodec.Parameters{
				Type: avcodec.Subtitle, ID: "ttml", Extradata: []byte("lavc-ttmlenc" + attributes + "\x00" + head + "\x00"),
			}, avutil.Rational{Num: 1, Den: 1000})
			s.Metadata.Set("language", `e<&>"'n`)
		},
		Packets: []avcodec.Packet{
			{Data: []byte(`<span region="Default">Hi a &amp; b &lt; c<br/>line two</span>`), PTS: 500, DTS: 500, Duration: 1200},
			{Data: []byte(`<span region="Default">"Second"</span>`), PTS: 3723004, DTS: 3723004, Duration: 2096},
		},
	})
	if string(got) != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// vobSub is the index of the example for [TestVobSub]. The file with the pictures has the same name.
const vobSub = "../../avcodec/bitmapsub/testdata/pictures.idx"

// TestVobSub reads the two files of VobSub subtitles.
func TestVobSub(t *testing.T) {
	want := string(formattest.Load(t, "vobsub.txt"))
	if got := formattest.DescribeAddress("", vobSub, nil); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// TestDamagedVobSub reads VobSub subtitles with errors in the two files.
func TestDamagedVobSub(t *testing.T) {
	index, err := os.ReadFile(vobSub)
	if err != nil {
		t.Fatal(err)
	}
	pictures, err := os.ReadFile(strings.TrimSuffix(vobSub, "idx") + "sub")
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(t.TempDir(), "a")
	random := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		for extension, file := range map[string][]byte{".idx": index, ".sub": pictures} {
			file = bytes.Clone(file)
			for range 4 {
				file[random.IntN(len(file))] = byte(random.Uint32())
			}
			if err := os.WriteFile(name+extension, file[:len(file)-random.IntN(20)], 0o600); err != nil {
				t.Fatal(err)
			}
		}
		formattest.DescribeAddress("vobsub", name+".idx", nil) // The result can be an error, but there must be no crash.
	}
}

// TestWriteMCC writes captions with their time code. The correct file is from the C version, without the comments.
func TestWriteMCC(t *testing.T) {
	source := subtest.Load(t, "example.mcc")
	in, packets := formattest.Read(t, "mcc", source, nil)
	got := formattest.Write(t, "mcc", formattest.Copy(in, packets, map[string]string{
		"override_time_code_rate": "30000/1001", "creation_time": "2020-02-03T10:20:30",
	}))
	if !bytes.Equal(got, source) {
		t.Errorf("got:\n%s\nwant:\n%s", got, source)
	}
}
