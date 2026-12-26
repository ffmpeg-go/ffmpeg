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
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avformat"
	_ "github.com/ffmpeg-go/ffmpeg/avformat/textsub"
	"github.com/ffmpeg-go/ffmpeg/internal/formattest"
	"github.com/ffmpeg-go/ffmpeg/internal/subtest"
	"github.com/ffmpeg-go/ffmpeg/internal/testmedia"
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
	for name, demuxer := range subtest.Samples {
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
	for name, format := range subtest.Samples {
		if _, err := avformat.MuxerByName(format); err != nil {
			continue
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
	for name, format := range subtest.Samples {
		formattest.Damage(t, format, subtest.Load(t, name), nil)
	}
}

// FuzzDemuxers reads files from the fuzzer with all demuxers.
func FuzzDemuxers(f *testing.F) {
	for name := range subtest.Samples {
		f.Add(subtest.Load(f, name), false)
	}
	f.Fuzz(func(t *testing.T, data []byte, pipe bool) {
		for _, format := range subtest.Samples {
			formattest.CheckDamaged(t, format, data, pipe)
		}
	})
}

// BenchmarkDemuxers measures the demuxers with a file of a usual size.
func BenchmarkDemuxers(b *testing.B) {
	for _, name := range []string{"example.ass", "example.srt", "example.vtt"} {
		data := subtest.Load(b, name)
		b.Run(name, func(b *testing.B) {
			formattest.BenchmarkRead(b, subtest.Samples[name], bytes.Repeat(data, 100<<10/len(data)))
		})
	}
}
