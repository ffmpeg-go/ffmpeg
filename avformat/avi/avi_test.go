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

package avi_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files lists the files in testdata. The text files contain the results of FFmpeg.
var files = []string{
	"gab2.avi",  // An SRT file in a packet.
	"ni.avi",    // All packets of a stream are before those of the next stream.
	"pal.avi",   // A palette that changes, and the shape of the pixels.
	"nikon.avi", // The metadata of a camera, and an incorrect frame rate.
	"odml.avi",  // Several RIFF chunks with OpenDML indexes.
}

// TestRead compares the packets and the streams with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, name := range files {
		formattest.CheckReference(t, "", name)
	}
}

// TestWrite copies files and compares the checksums.
func TestWrite(t *testing.T) {
	for _, c := range []struct{ name, usual, small string }{
		{"pal.avi", "840022f347527d8770fc0d0e513c0aed", "3e081bef717194723b02803c2e029662"},
		{"nikon.avi", "a2d834df5e521b17cefdbfeff4a58c0b", "9d58dca2ff52b9c0b3e23571518c6b19"},
		{"odml.avi", "0ce10b93b51c96172e5f1c5fbb52c064", "7b045cd64c8e41af0448f63a8352f549"},
	} {
		formattest.CheckRemux(t, "avi", nil, c.name, c.usual)
		formattest.CheckRemux(t, "avi", map[string]string{"reserve_index_space": "1", "metadata_header_padding": "0"}, c.name, c.small)
	}
}

// TestSeek goes to a time in each file. The first packet of each stream after it must be the same as in the complete file.
func TestSeek(t *testing.T) {
	for _, name := range []string{"gab2.avi", "ni.avi", "odml.avi"} {
		data := formattest.Load(t, name)
		_, all := formattest.Read(t, "avi", data, nil)
		in, err := avformat.NewInput(&testmedia.Memory{Data: data}, "", avformat.InputOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		if err := in.SeekTo(1_500_000); err != nil {
			t.Fatal(err)
		}
		times := map[[2]int64]string{}
		for _, p := range all {
			times[[2]int64{int64(p.Stream), p.DTS}] = string(p.Data)
		}
		for range 10 {
			p := formattest.Next(t, in)
			if data, ok := times[[2]int64{int64(p.Stream), p.DTS}]; !ok || data != string(p.Data) {
				t.Errorf("%s: stream %d has different data at the time %d", name, p.Stream, p.DTS)
			}
			if s := in.Streams[p.Stream]; s.Index == 0 && float64(p.DTS)*s.TimeBase.Float() > 2.6 {
				t.Errorf("%s: the video starts too late, at %d", name, p.DTS)
			}
		}
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	for _, name := range files {
		formattest.Damage(t, "avi", formattest.Load(t, name), nil)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	var all [][]byte
	for _, name := range files {
		all = append(all, formattest.Load(f, name))
	}
	formattest.Fuzz(f, "avi", nil, all...)
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "avi", formattest.Load(b, "odml.avi")) }

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "avi", formattest.Load(b, "odml.avi"), nil)
	formattest.BenchmarkWrite(b, "avi", formattest.Copy(in, packets, nil))
}

// TestWriteAMV makes sure that the pictures and the audio packets are always in turn. The muxer adds the missing packets.
func TestWriteAMV(t *testing.T) {
	const samples, blockSize = 1470, 743
	rate := avutil.Rational{Num: 1, Den: 15}
	data := formattest.Write(t, "amv", formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.AMV, Width: 16, Height: 16}, rate)
			out.AddStream(avcodec.Parameters{
				Type: avcodec.Audio, ID: "adpcm_ima_amv", SampleRate: 22050, Layout: avutil.DefaultLayout(1), FrameSize: samples, BlockAlign: blockSize,
			}, avutil.Rational{Num: 1, Den: 22050})
		},
		Packets: append(formattest.Packets(0, 3, 1, func(i int) ([]byte, bool) { return []byte{byte(i)}, true }),
			avcodec.Packet{Stream: 1, PTS: 0, Duration: samples, Data: make([]byte, blockSize)}),
	})
	_, packets := formattest.Read(t, "", data, nil)
	if len(packets) != 6 {
		t.Errorf("got %d packets, want 6", len(packets))
	}
	for i, p := range packets {
		if p.Stream != i%2 {
			t.Errorf("packet %d is in stream %d", i, p.Stream)
		}
	}
}
