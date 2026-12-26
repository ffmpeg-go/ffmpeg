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

package flac_test

import (
	"bytes"
	"io"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/flac"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// write returns a FLAC file with a title, and its packets.
//
// Parameters:
//   - tb: the test.
//   - layout: the channels.
//   - samples: packed samples of 16 bits.
func write(tb testing.TB, layout avutil.ChannelLayout, samples []byte) ([]byte, []avcodec.Packet) {
	tb.Helper()
	parameters := avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleS16, SampleRate: 48000, Layout: layout}
	stream := parameters
	packets := codectest.Encode(tb, "flac", &stream, map[string]string{"frame_size": "256"}, samples)
	format, err := avformat.MuxerByName("flac")
	if err != nil {
		tb.Fatal(err)
	}
	file := &testmedia.Memory{}
	out := avformat.NewOutput(file, format)
	out.Metadata.Set("title", "A title")
	out.AddStream(stream, avutil.Rational{Num: 1, Den: 48000})
	if err := out.WriteHeader(nil); err != nil {
		tb.Fatal(err)
	}
	for i := range packets {
		if err := out.WritePacket(&packets[i]); err != nil {
			tb.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		tb.Fatal(err)
	}
	return file.Data, packets[:len(packets)-1]
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	for _, layout := range []avutil.ChannelLayout{avutil.Stereo, avutil.LayoutFromMask(0x30)} {
		file, packets := write(t, layout, testmedia.Noise(4*1000))
		in, err := avformat.NewInput(&testmedia.Memory{Data: file}, "", avformat.InputOptions{})
		if err != nil {
			t.Fatal(err)
		}
		stream := in.Streams[0]
		if title, _ := in.Metadata.Get("title"); title != "A title" || stream.Duration != 1000 || stream.Layout != layout {
			t.Errorf("got the title %q, %d samples and the layout %v", title, stream.Duration, stream.Layout)
		}
		var p avcodec.Packet
		for i, want := range packets {
			if err := in.ReadPacket(&p); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(p.Data, want.Data) || p.PTS != int64(256*i) || p.Duration != want.Duration {
				t.Errorf("packet %d: got %d bytes at %d (%d)", i, len(p.Data), p.PTS, p.Duration)
			}
		}
		if err := in.ReadPacket(&p); err != io.EOF {
			t.Errorf("after the last packet: got the error %v, want EOF", err)
		}
	}
}

// FuzzDemuxer reads damaged files. The packets must be smaller than the file, and the file must have an end.
func FuzzDemuxer(f *testing.F) {
	file, _ := write(f, avutil.LayoutFromMask(0x30), testmedia.Noise(4*300))
	f.Add(file)
	f.Add(file[len(file)-600:])
	f.Fuzz(func(t *testing.T, data []byte) {
		in, err := avformat.NewInput(&testmedia.Memory{Data: data, Pipe: true}, "flac", avformat.InputOptions{})
		if err != nil {
			return
		}
		size := 0
		var p avcodec.Packet
		for in.ReadPacket(&p) == nil {
			if size += len(p.Data); len(p.Data) == 0 || size > len(data) {
				t.Fatalf("the packets have %d bytes, and the last one has %d", size, len(p.Data))
			}
		}
	})
}

// TestPictures writes a file with a picture that arrives after the audio, and reads it again. It also seeks in the file.
func TestPictures(t *testing.T) {
	file, packets := write(t, avutil.Stereo, testmedia.Noise(4*2560))
	in, err := avformat.NewInput(&testmedia.Memory{Data: file}, "", avformat.InputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	format, err := avformat.MuxerByName("flac")
	if err != nil {
		t.Fatal(err)
	}
	copied := &testmedia.Memory{}
	out := avformat.NewOutput(copied, format)
	out.AddStream(in.Streams[0].Parameters, in.Streams[0].TimeBase)
	cover := out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.PNG, Width: 8, Height: 8}, avutil.Rational{Num: 1, Den: 90000})
	cover.Disposition = avformat.DispositionAttachedPicture
	cover.Metadata.Set("comment", "Artist/performer")
	if err := out.WriteHeader(nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range append(packets, avcodec.Packet{Data: []byte("picture"), Stream: 1}) {
		if err := out.WritePacket(&p); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}

	in, err = avformat.NewInput(&testmedia.Memory{Data: copied.Data}, "", avformat.InputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(in.Streams) != 2 {
		t.Fatalf("got %d streams", len(in.Streams))
	}
	for _, s := range in.Streams {
		if s.Type != avcodec.Video {
			if err := in.Seek(s, 1000, avformat.SeekBackward); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if kind, _ := s.Metadata.Get("comment"); string(s.Picture.Data) != "picture" || kind != "Artist/performer" || !s.Attached() {
			t.Errorf("got the picture %q of the type %q", s.Picture.Data, kind)
		}
	}
	var p avcodec.Packet
	for p.Stream = 1; err == nil && in.Streams[p.Stream].Type == avcodec.Video; {
		err = in.ReadPacket(&p)
	}
	if err != nil || p.PTS != 768 || !bytes.Equal(p.Data, packets[3].Data) {
		t.Errorf("after the seek: got the time %d and the error %v", p.PTS, err)
	}
}
