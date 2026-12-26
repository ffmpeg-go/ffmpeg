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

package flv_test

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

// The files in testdata. FFmpeg made the first file, which has a list of the key frames. The second file has tags that the
// muxer of FFmpeg does not write: text, captions, HDR colors, native channels, nanoseconds and several tracks in one tag.
const (
	keyframes = "keyframes.flv"
	enhanced  = "enhanced.flv"
)

// TestRead compares the packets and the streams with those of FFmpeg.
func TestRead(t *testing.T) {
	for _, name := range []string{keyframes, enhanced} {
		formattest.CheckReference(t, "", name)
	}
}

// TestFormats checks that the three formats read the same packets.
func TestFormats(t *testing.T) {
	file := formattest.Load(t, keyframes)
	_, want := formattest.Read(t, "flv", file, nil)
	for _, format := range []string{"live_flv", "kux"} {
		if _, got := formattest.Read(t, format, file, nil); len(got) != len(want) {
			t.Errorf("%s: got %d packets, want %d", format, len(got), len(want))
		}
	}
}

// TestKeyframes checks that the list of the key frames becomes the index of the video.
func TestKeyframes(t *testing.T) {
	in, packets := formattest.Read(t, "flv", formattest.Load(t, keyframes), nil)
	positions := map[int64]int64{}
	for _, p := range packets {
		if s := in.Streams[p.Stream]; s.Type == avcodec.Video && p.Key {
			positions[p.DTS] = p.Position
		}
	}
	found := 0
	for _, s := range in.Streams {
		if s.Type != avcodec.Video {
			continue
		}
		for _, e := range s.Entries {
			if at, ok := positions[e.Time]; ok && at == e.Position {
				found++
			}
		}
	}
	if found == 0 || found != len(positions) {
		t.Errorf("the index has %d of the %d key frames", found, len(positions))
	}
}

// TestWrite checks that the demuxer finds the same packets in a file that the muxer writes.
func TestWrite(t *testing.T) {
	source := formattest.Load(t, keyframes)
	// describe lists the packets of each type. Packets with the same time can have a different order in the two files.
	describe := func(in *avformat.Input, packets []*avcodec.Packet) map[avcodec.MediaType][]string {
		lists := map[avcodec.MediaType][]string{}
		for _, p := range packets {
			kind := in.Streams[p.Stream].Type
			lists[kind] = append(lists[kind], fmt.Sprint(p.PTS, p.DTS, p.Key, p.Data))
		}
		return lists
	}
	want := describe(formattest.Read(t, "flv", source, nil))
	for _, flags := range []string{"0", "add_keyframe_index", "no_metadata"} {
		in, packets := formattest.Read(t, "flv", source, nil)
		file := formattest.Write(t, "flv", formattest.Copy(in, packets, map[string]string{"flvflags": flags}))
		if got := describe(formattest.Read(t, "flv", file, nil)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the packets are different", flags)
		}
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) {
	for _, name := range []string{keyframes, enhanced} {
		formattest.Damage(t, "flv", formattest.Load(t, name), nil)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "flv", nil, formattest.Load(f, keyframes), formattest.Load(f, enhanced))
}

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "flv", formattest.Load(b, keyframes))
}

// BenchmarkWrite measures the speed of the muxer.
func BenchmarkWrite(b *testing.B) {
	in, packets := formattest.Read(b, "flv", formattest.Load(b, keyframes), nil)
	formattest.BenchmarkWrite(b, "flv", formattest.Copy(in, packets, nil))
}
