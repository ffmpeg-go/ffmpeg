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

package caf_test

import (
	"bytes"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/caf"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// file returns a file with one stream.
//
// Parameters:
//   - p: the format of the stream.
//   - packets: the number of packets.
//   - duration: the number of samples in each packet.
//   - size: returns the number of bytes in a packet.
func file(p avcodec.Parameters, packets int, duration int64, size func(i int) int) formattest.File {
	noise := testmedia.Noise(9000)
	p.Type, p.SampleRate = avcodec.Audio, 44100
	return formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(p, avutil.Rational{Num: 1, Den: 44100})
			out.Metadata.Set("title", "A title")
		},
		Packets: formattest.Packets(0, packets, duration, func(i int) ([]byte, bool) { return noise[i%100:][:size(i)], true }),
	}
}

// pcm returns a file with uncompressed audio.
//
// Parameters:
//   - packets: the number of packets. Each packet has 4096 bytes, as in the packets of the demuxer.
func pcm(packets int) formattest.File {
	return file(avcodec.Parameters{ID: "pcm_s16le", Layout: avutil.Stereo, BlockAlign: 4, BitsPerCodedSample: 16}, packets, 1024,
		func(int) int { return 4096 })
}

// alac returns a file with packets that have different sizes.
//
// Parameters:
//   - packets: the number of packets.
func alac(packets int) formattest.File {
	extradata := append([]byte("\x00\x00\x00\x24alac\x00\x00\x00\x00"), testmedia.Noise(24)...)
	return file(avcodec.Parameters{ID: "alac", Layout: avutil.Stereo, Extradata: extradata}, packets, 4096,
		func(i int) int { return 1 + i*8000/packets })
}

// flac returns a file with packets that have different sizes and durations. The first samples are not a part of the audio.
//
// Parameters:
//   - packets: the number of packets.
func flac(packets int) formattest.File {
	f := file(avcodec.Parameters{ID: "flac", Layout: avutil.Mono, InitialPadding: 100}, packets, 0, func(i int) int { return 1 + i%300 })
	time := int64(0)
	for i := range f.Packets {
		p := &f.Packets[i]
		p.Duration = int64(i%5+1) * 100
		p.PTS, p.DTS = time, time
		time += p.Duration
	}
	return f
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name    string
		file    formattest.File
		priming int
	}{{"pcm", pcm(50), 0}, {"alac", alac(200), 0}, {"flac", flac(200), 100}} {
		t.Run(c.name, func(t *testing.T) {
			in, packets := formattest.Read(t, "", formattest.Write(t, "caf", c.file), nil)
			if title, _ := in.Metadata.Get("title"); title != "A title" {
				t.Errorf("the title is %q", title)
			}
			out := &avformat.Output{}
			c.file.Setup(out)
			if got, want := in.Streams[0], out.Streams[0]; got.ID != want.ID || got.Layout.Mask != want.Layout.Mask || !bytes.Equal(got.Extradata, want.Extradata) {
				t.Errorf("got the stream %+v, want %+v", got.Parameters, want.Parameters)
			}
			if len(packets) != len(c.file.Packets) {
				t.Fatalf("got %d packets, want %d", len(packets), len(c.file.Packets))
			}
			if packets[0].SkipStart != c.priming {
				t.Errorf("the priming is %d samples, want %d", packets[0].SkipStart, c.priming)
			}
			for i, want := range c.file.Packets {
				got := packets[i]
				if got.PTS != want.PTS-int64(c.priming) || got.Duration != want.Duration || !bytes.Equal(got.Data, want.Data) {
					t.Errorf("packet %d: got %d bytes at %d with the duration %d", i, len(got.Data), got.PTS, got.Duration)
				}
			}
		})
	}
}

// TestSeek goes to a time and reads the next packet.
func TestSeek(t *testing.T) {
	for _, c := range []struct {
		name       string
		file       formattest.File
		time, want int64
	}{{"pcm", pcm(50), 5000, 5000}, {"alac", alac(50), 5000, 4096}, {"alac", alac(50), 0, 0}} {
		in, _ := formattest.Read(t, "caf", formattest.Write(t, "caf", c.file), nil)
		if err := in.Seek(in.Streams[0], c.time, avformat.SeekBackward); err != nil {
			t.Fatal(err)
		}
		var p avcodec.Packet
		if err := in.ReadPacket(&p); err != nil {
			t.Fatal(err)
		}
		if p.PTS != c.want {
			t.Errorf("%s: a seek to %d gives the time %d, want %d", c.name, c.time, p.PTS, c.want)
		}
	}
}

// TestALACCookie reads the two forms of the ALAC header.
func TestALACCookie(t *testing.T) {
	oldForm := formattest.Write(t, "caf", alac(3))
	start := bytes.Index(oldForm, []byte("kuki")) + 4
	configuration := oldForm[start+8+24:][:24]
	newForm := append(bytes.Clone(oldForm[:start]), 0, 0, 0, 0, 0, 0, 0, 24)
	newForm = append(append(newForm, configuration...), oldForm[start+8+48:]...)
	for _, data := range [][]byte{oldForm, newForm} {
		in, _ := formattest.Read(t, "caf", data, nil)
		if x := in.Streams[0].Extradata; len(x) != 36 || string(x[4:8]) != "alac" || !bytes.Equal(x[12:], configuration) {
			t.Errorf("got the header % x", x)
		}
	}
}

// TestUnsupported gives streams to the muxer that a file cannot have.
func TestUnsupported(t *testing.T) {
	format, err := avformat.MuxerByName("caf")
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []avcodec.ID{"aac", "opus", "vorbis"} {
		out := avformat.NewOutput(&testmedia.Memory{}, format)
		file(avcodec.Parameters{ID: id, Layout: avutil.Stereo}, 0, 0, nil).Setup(out)
		if out.WriteHeader(nil) == nil {
			t.Errorf("the muxer accepts %s", id)
		}
	}
}

// TestDamagedFiles reads files with errors.
func TestDamagedFiles(t *testing.T) {
	for _, f := range []formattest.File{pcm(2), alac(10), flac(20)} {
		formattest.Damage(t, "caf", formattest.Write(t, "caf", f), nil)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "caf", nil, formattest.Write(f, "caf", pcm(1)), formattest.Write(f, "caf", alac(5)), formattest.Write(f, "caf", flac(5)))
}

func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "caf", formattest.Write(b, "caf", alac(2000)))
}

func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "caf", alac(2000)) }
