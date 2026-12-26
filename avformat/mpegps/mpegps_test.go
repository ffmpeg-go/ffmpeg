// Tests of the demuxer for MPEG program streams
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

package mpegps_test

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// files lists the files in testdata. The text files contain the results of FFmpeg.
var files = []string{
	"video.mpg",  // MPEG-1 packets.
	"video.vob",  // MPEG-2 packets with the sound of DVDs.
	"camera.mpg", // A program map, and packets with different headers.
	"game.sfd",   // ADX sound.
}

const disc = "disc.vob" // It has the streams that only discs have, and damaged packets. Its data is not correct for the decoders.

// TestRead compares the packets and the streams with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, name := range files {
		formattest.CheckReference(t, "", name)
	}
}

// TestDisc examines the codecs and the packets of the streams on discs.
func TestDisc(t *testing.T) {
	in, packets := formattest.Read(t, "", formattest.Load(t, disc), nil)
	type result struct {
		id    avcodec.ID
		first int // The size of the first packet, or zero if it depends on the parser.
	}
	want := map[int]result{
		0x1BF: {"dvd_nav_packet", 980 + 1018}, 0xA0: {"pcm_dvd", 83}, 0xA1: {"mlp", 0}, 0x8A: {avcodec.DTS, 0}, 0xB1: {avcodec.TrueHD, 0},
		0x21: {avcodec.DVDSubtitle, 60}, 0x80: {avcodec.AC3, 0}, 0xFD55: {avcodec.VC1, 0}, 0xC1: {avcodec.AC3, 0}, 0x69: {"ivtv_vbi", 20},
	}
	if len(in.Streams) != len(want) {
		t.Errorf("got %d streams, want %d", len(in.Streams), len(want))
	}
	for _, s := range in.Streams {
		if s.ID != want[s.Code].id {
			t.Errorf("the stream 0x%x has the codec %s, want %s", s.Code, s.ID, want[s.Code].id)
		}
	}
	seen := map[int]bool{}
	for _, p := range packets {
		code := in.Streams[p.Stream].Code
		if size := want[code].first; !seen[code] && size > 0 && len(p.Data) != size {
			t.Errorf("the first packet of the stream 0x%x has %d bytes, want %d", code, len(p.Data), size)
		}
		seen[code] = true
	}
}

// TestSeek goes to a time. The file has no index, thus the demuxer searches for the times.
func TestSeek(t *testing.T) {
	in, _ := formattest.Read(t, "", formattest.Load(t, "video.mpg"), nil)
	const second = 90000
	start := in.Streams[0].Start
	if err := in.SeekTo(1_600_000 + start*100/9); err != nil {
		t.Fatal(err)
	}
	p := formattest.Next(t, in)
	if time := p.DTS - start; time < second || time > 1.7*second {
		t.Errorf("got the time %d", time)
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	for _, name := range append(files, disc) {
		formattest.Damage(t, "mpeg", formattest.Load(t, name), nil)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	var all [][]byte
	for _, name := range append(files, disc) {
		all = append(all, formattest.Load(f, name))
	}
	formattest.Fuzz(f, "mpeg", nil, all...)
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "mpeg", formattest.Load(b, "video.mpg"))
}
