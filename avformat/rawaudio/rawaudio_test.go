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

package rawaudio_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/rawaudio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// format is a format with the properties of its files.
type format struct {
	name       string
	parameters avcodec.Parameters
	packetSize int   // The size of a packet after the parser.
	duration   int64 // The duration of a packet after the parser.
	header     string
}

// headerADX is the start of an ADX file with two channels. The number of samples is not known.
const headerADX = "\x80\x00\x00\x20\x03\x12\x04\x02\x00\x00\xac\x44\x00\x00\x00\x00\x01\xf4\x03\x00\x00\x00\x00\x00" +
	"\x00\x00\x00\x00\x00\x00(c)CRI"

// formats contains all formats of the package.
var formats = []format{
	{"adx", avcodec.Parameters{ID: "adpcm_adx", SampleRate: 44100, Layout: avutil.Stereo}, 36, 1, headerADX},
	{"g722", avcodec.Parameters{ID: "adpcm_g722", SampleRate: 16000, Layout: avutil.Mono}, 1024, 2048, ""},
	{"g726", avcodec.Parameters{ID: "adpcm_g726", SampleRate: 8000, Layout: avutil.Mono}, 1020, 22950, ""},
	{"g726le", avcodec.Parameters{ID: "adpcm_g726le", SampleRate: 8000, Layout: avutil.Mono}, 1020, 22950, ""},
}

// file returns a file. The first packet also has the header of the format, as the packets of the encoder.
//
// Parameters:
//   - packets: the number of packets.
func (f *format) file(packets int) formattest.File {
	noise := testmedia.Noise(9000)
	return formattest.File{
		Setup: func(out *avformat.Output) {
			p := f.parameters
			p.Type = avcodec.Audio
			out.AddStream(p, avutil.Rational{Num: 1, Den: p.SampleRate})
		},
		Packets: formattest.Packets(0, packets, 1000, func(i int) ([]byte, bool) {
			data := noise[i%100:][:f.packetSize]
			if i == 0 {
				data = append([]byte(f.header), data...)
			}
			return data, true
		}),
	}
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	for _, f := range formats {
		t.Run(f.name, func(t *testing.T) {
			want := f.file(200)
			in, packets := formattest.Read(t, f.name, formattest.Write(t, f.name, want), nil)
			got := in.Streams[0]
			if got.ID != f.parameters.ID || got.SampleRate != f.parameters.SampleRate || got.Layout.Channels != f.parameters.Layout.Channels {
				t.Errorf("got the stream %+v", got.Parameters)
			}
			if len(packets) != len(want.Packets) {
				t.Fatalf("got %d packets, want %d", len(packets), len(want.Packets))
			}
			for i, p := range packets {
				data := want.Packets[i].Data
				if i == 0 {
					data = data[len(f.header):]
				}
				if p.PTS != int64(i)*f.duration || p.Duration != f.duration || !bytes.Equal(p.Data, data) {
					t.Errorf("packet %d has %d bytes at %d with the duration %d", i, len(p.Data), p.PTS, p.Duration)
				}
			}
		})
	}
}

// TestADXSampleCount makes sure that the muxer puts the number of samples in the header.
func TestADXSampleCount(t *testing.T) {
	const blocks, samples = 200, 32
	data := formattest.Write(t, "adx", formats[0].file(200))
	if got := int(data[12])<<24 | int(data[13])<<16 | int(data[14])<<8 | int(data[15]); got != blocks*samples {
		t.Errorf("got %d samples, want %d", got, blocks*samples)
	}
}

// TestIncompleteADX reads a file whose last block is not complete.
func TestIncompleteADX(t *testing.T) {
	data := formattest.Write(t, "adx", formats[0].file(200))
	_, packets := formattest.Read(t, "", data[:len(data)-10], nil)
	if len(packets) != 199 {
		t.Errorf("got %d packets, want 199", len(packets))
	}
}

// TestDamage reads files with errors.
func TestDamage(t *testing.T) {
	for _, f := range formats {
		formattest.Damage(t, f.name, formattest.Write(t, f.name, f.file(200)), nil)
	}
}

// FuzzADX reads files that the fuzzer makes. The other formats have no header.
func FuzzADX(f *testing.F) {
	formattest.Fuzz(f, "adx", nil, formattest.Write(f, "adx", formats[0].file(150)))
}

// BenchmarkRead measures the speed of the demuxers.
func BenchmarkRead(b *testing.B) {
	for _, f := range formats {
		b.Run(f.name, func(b *testing.B) { formattest.BenchmarkRead(b, f.name, formattest.Write(b, f.name, f.file(1000))) })
	}
}

// BenchmarkWrite measures the speed of the muxers.
func BenchmarkWrite(b *testing.B) {
	for _, f := range formats {
		b.Run(f.name, func(b *testing.B) { formattest.BenchmarkWrite(b, f.name, f.file(1000)) })
	}
}

// TestProbeLossless finds the format of MLP and TrueHD data from the positions of the headers.
func TestProbeLossless(t *testing.T) {
	const unitSize = 40
	for name, mark := range map[string]byte{"mlp": 0xBB, "truehd": 0xBA, "": 0xBC} {
		unit := make([]byte, unitSize)
		copy(unit, []byte{0, unitSize / 2, 0, 0, 0xF8, 0x72, 0x6F, mark, 0x11, 0x1F})
		in, err := avformat.NewInput(&testmedia.Memory{Data: bytes.Repeat(unit, 200)}, "", avformat.InputOptions{HeaderOnly: true})
		got := ""
		if err == nil {
			got = in.Format.Name
			if base := in.Streams[0].TimeBase; base != (avutil.Rational{Num: 1, Den: 96000}) {
				t.Errorf("%s: got the time base %v", name, base)
			}
			in.Close()
		}
		if got != name {
			t.Errorf("got the format %q, want %q (%v)", got, name, err)
		}
	}
}

const files = "files.zip"

func TestRead(t *testing.T) { formattest.CheckArchive(t, files) }

// TestWrite compares the files that the muxers make with the files of FFmpeg.
func TestWrite(t *testing.T) {
	formattest.CheckArchiveRemux(t, files, []formattest.Rewrite{
		{File: "aptx/a.aptx", Format: "aptx", Sum: "36d925d07b946c6ad9e25271c1de48e5"},
		{File: "aptx_hd/a.aptxhd", Format: "aptx_hd", Sum: "6b3654149745d916d2a65e241f92d8db"},
		{File: "g723_1/a.tco", Format: "g723_1", Sum: "7437429a52f192f8516d327945ef51a3"},
		{File: "gsm/a.gsm", Format: "gsm", Sum: "767d2a0971a96c63d52c11a2e57deaf4"},
		{File: "a.bit", Format: "bit", Sum: "9446f40d8aa01c50d43386ddf4e1379d"},
		{File: "ms20.lbc", Format: "ilbc", Sum: "85569eb3b91556e6810ada02d8792ef8"},
		{File: "m0.c2", Format: "codec2", Sum: "3c4ccc7e531a2731d97091f17f60a16d"},
		{File: "m8.c2", Format: "codec2raw", Sum: "45ab221989255b0c5d5889c94ef438cc"},
		{File: "a.lc3", Format: "lc3", Sum: "578ad0a7f62295e2fd92ba2a0d1050ee"},
		{File: "b.lc3", Format: "lc3", Sum: "5c089407eea96c13868cd92c9d435a9c"},
		{File: "c.lc3", Format: "lc3", Sum: "0a207a078594613cc58686a75ba1e966"},
	})
}

func FuzzDemuxer(f *testing.F) { formattest.FuzzArchive(f, files) }
