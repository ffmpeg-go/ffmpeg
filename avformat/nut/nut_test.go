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

package nut_test

import (
	"bytes"
	"errors"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/nut"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// file returns a file with video and audio. Each group of 10 pictures starts with a key frame.
//
// Parameters:
//   - pictures: the number of pictures. There are two packets of audio for each picture.
//   - options: the options of the muxer, as names and values.
func file(pictures int, options ...string) formattest.File {
	noise := testmedia.Noise(9000)
	f := formattest.File{
		Setup: func(out *avformat.Output) {
			out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: "mpeg4", Width: 64, Height: 48, Extradata: noise[:20]}, avutil.Rational{Num: 1, Den: 48000})
			audio := out.AddStream(avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.AC3, SampleRate: 48000, Layout: avutil.Stereo}, avutil.Rational{Num: 1, Den: 48000})
			audio.Metadata.Set("language", "fre")
			audio.Disposition = avformat.DispositionDub
			out.Metadata.Set("title", "A title")
			chapter := &avformat.Chapter{Code: 1, TimeBase: avutil.Rational{Num: 1, Den: 1000}, Start: 10, End: 20}
			chapter.Metadata.Set("title", "One")
			out.Chapters = append(out.Chapters, chapter)
		},
		Options: map[string]string{"strict": "experimental"},
	}
	for i := 0; i+1 < len(options); i += 2 {
		f.Options[options[i]] = options[i+1]
	}
	const duration = 1920
	for i := range pictures {
		time := int64(i) * duration
		f.Packets = append(f.Packets, avcodec.Packet{Data: noise[i%100:][:1+i*7919%8000], PTS: time, DTS: time, Key: i%10 == 0})
		for j := range int64(2) {
			f.Packets = append(f.Packets, avcodec.Packet{
				Data: noise[i%50:][:200], PTS: time + j*duration/2, DTS: time + j*duration/2, Stream: 1, Key: true,
			})
		}
	}
	return f
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	for _, f := range []formattest.File{file(100), file(30, "write_index", "0"), file(30, "syncpoints", "none"), file(30, "syncpoints", "timestamped")} {
		in, packets := formattest.Read(t, "", formattest.Write(t, "nut", f), nil)
		if title, _ := in.Metadata.Get("title"); title != "A title" {
			t.Errorf("the title is %q", title)
		}
		if len(in.Chapters) != 1 || in.Chapters[0].Start != 10 || in.Chapters[0].End != 20 {
			t.Errorf("got the chapters %+v", in.Chapters)
		}
		audio := in.Streams[1]
		if language, _ := audio.Metadata.Get("language"); language != "fre" || audio.Disposition != avformat.DispositionDub {
			t.Errorf("got the language %q and the dispositions %v", language, audio.Disposition)
		}
		out := &avformat.Output{}
		f.Setup(out)
		if video, want := in.Streams[0], out.Streams[0]; video.ID != want.ID || video.Width != want.Width || !bytes.Equal(video.Extradata, want.Extradata) {
			t.Errorf("got the stream %+v, want %+v", video.Parameters, want.Parameters)
		}
		if len(packets) != len(f.Packets) {
			t.Fatalf("got %d packets, want %d", len(packets), len(f.Packets))
		}
		for i, want := range f.Packets {
			if got := packets[i]; got.PTS != want.PTS || got.Key != want.Key || got.Stream != want.Stream || !bytes.Equal(got.Data, want.Data) {
				t.Errorf("packet %d: got %d bytes of stream %d at %d", i, len(got.Data), got.Stream, got.PTS)
			}
		}
	}
}

// TestSeek goes to a time and reads until the first picture. Files with and without an index must give the same result.
func TestSeek(t *testing.T) {
	const duration = 1920
	for _, option := range []string{"1", "0"} {
		data := formattest.Write(t, "nut", file(100, "write_index", option))
		for _, c := range []struct{ picture, want int64 }{{0, 0}, {25, 20}, {90, 90}, {99, 90}} {
			in, _ := formattest.Read(t, "nut", data, nil)
			if err := in.Seek(in.Streams[0], c.picture*duration, avformat.SeekBackward); err != nil {
				t.Fatal(err)
			}
			p := avcodec.Packet{Stream: -1}
			for p.Stream != 0 {
				if err := in.ReadPacket(&p); err != nil {
					t.Fatal(err)
				}
			}
			if p.PTS > c.want*duration {
				t.Errorf("write_index %s: a seek to picture %d gives picture %d, want %d or an earlier one", option, c.picture, p.PTS/duration, c.want)
			}
		}
	}
}

// TestSideData writes and reads the side data of packets. This is possible only in the version that is not final.
func TestSideData(t *testing.T) {
	f := file(2, "syncpoints", "timestamped")
	p := &f.Packets[1]
	p.SkipStart, p.SkipEnd = 5, 1000
	_, packets := formattest.Read(t, "nut", formattest.Write(t, "nut", f), nil)
	if got := packets[1]; got.SkipStart != 5 || got.SkipEnd != 1000 || !bytes.Equal(got.Data, p.Data) {
		t.Errorf("got %d bytes, and %d and %d samples to skip", len(got.Data), got.SkipStart, got.SkipEnd)
	}
}

// TestErrors gives the muxer options and packets that it cannot accept.
func TestErrors(t *testing.T) {
	format, err := avformat.MuxerByName("nut")
	if err != nil {
		t.Fatal(err)
	}
	out := avformat.NewOutput(&testmedia.Memory{}, format)
	file(0).Setup(out)
	if out.WriteHeader(map[string]string{"syncpoints": "none"}) == nil {
		t.Error("the muxer accepts the experimental version without the option -strict")
	}
	out = avformat.NewOutput(&testmedia.Memory{}, format)
	f := file(1)
	f.Setup(out)
	if err := out.WriteHeader(map[string]string{"avoid_negative_ts": "disabled"}); err != nil {
		t.Fatal(err)
	}
	p := f.Packets[1]
	p.PTS, p.DTS = -100, -100
	if errors.Join(out.WritePacket(&p), out.Close()) == nil {
		t.Error("the muxer accepts a negative time")
	}
}

// TestDamagedFiles reads files with errors.
func TestDamagedFiles(t *testing.T) {
	for _, f := range []formattest.File{file(20), file(20, "syncpoints", "timestamped", "write_index", "0")} {
		formattest.Damage(t, "nut", formattest.Write(t, "nut", f), nil)
	}
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "nut", nil, formattest.Write(f, "nut", file(3)), formattest.Write(f, "nut", file(3, "syncpoints", "timestamped")))
}

func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "nut", formattest.Write(b, "nut", file(2000)))
}

func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "nut", file(2000)) }
