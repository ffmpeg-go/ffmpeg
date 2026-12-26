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

package mp3_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/mp3"
	"github.com/avsuite-go/ffmpeg/avformat/replaygain"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// These are the properties of the test files.
const (
	frameCount = 50
	delay      = 576  // The samples that the encoder adds at the start.
	padding    = 1000 // The samples without audio at the end.
)

// frames returns frames that contain silence.
//
// Parameters:
//   - tb: the test.
func frames(tb testing.TB) (packets []avcodec.Packet) {
	tb.Helper()
	h, err := mpegaudio.NewHeader(44100, 2, 128000)
	if err != nil {
		tb.Fatal(err)
	}
	for i := range frameCount {
		data := make([]byte, h.FrameSize)
		binary.BigEndian.PutUint32(data, h.Encode())
		data[len(data)-1] = byte(i) // The packets are different.
		packets = append(packets, avcodec.Packet{Data: data, PTS: int64(1152 * i), DTS: int64(1152 * i), Duration: 1152})
	}
	packets[0].SkipStart = delay + 529
	packets[frameCount-1].SkipEnd = padding - 529
	return packets
}

// write returns an MP3 file with a title, a gain and two pictures.
//
// Parameters:
//   - tb: the test.
//   - packets: the audio.
//   - options: the options of the muxer.
func write(tb testing.TB, packets []avcodec.Packet, options map[string]string) []byte {
	tb.Helper()
	format, err := avformat.MuxerByName("mp3")
	if err != nil {
		tb.Fatal(err)
	}
	file := &testmedia.Memory{}
	out := avformat.NewOutput(file, format)
	out.Metadata.Set("title", "A title")
	audio := avcodec.Parameters{Type: avcodec.Audio, ID: mpegaudio.MP3, SampleRate: 44100, Layout: avutil.Stereo, BitRate: 128000}
	replaygain.Gain{Track: -650000, TrackPeak: 50000, Album: 120000, AlbumPeak: 0}.Export(&audio)
	out.AddStream(audio, avutil.Rational{Num: 1, Den: 44100})
	for range 2 {
		out.AddStream(avcodec.Parameters{Type: avcodec.Video, ID: avcodec.MJPEG, Width: 10, Height: 10}, avutil.Rational{Num: 1, Den: 90000})
	}
	if err := out.WriteHeader(options); err != nil {
		tb.Fatal(err)
	}
	put := func(p avcodec.Packet) {
		if err := out.WritePacket(&p); err != nil {
			tb.Fatal(err)
		}
	}
	// The audio must wait for the pictures.
	for _, p := range packets[:3] {
		put(p)
	}
	put(avcodec.Packet{Data: []byte("first"), Stream: 1})
	put(avcodec.Packet{Data: []byte("second"), Stream: 2})
	for _, p := range packets[3:] {
		put(p)
	}
	if err := out.Close(); err != nil {
		tb.Fatal(err)
	}
	return file.Data
}

// TestRoundTrip writes a file and reads it again.
func TestRoundTrip(t *testing.T) {
	packets := frames(t)
	for _, version := range []string{"3", "4"} {
		file := write(t, packets, map[string]string{"id3v2_version": version, "write_id3v1": "1"})
		in, err := avformat.NewInput(&testmedia.Memory{Data: file}, "", avformat.InputOptions{})
		if err != nil {
			t.Fatal(err)
		}
		s := in.Streams[0]
		if title, _ := in.Metadata.Get("title"); in.Format.Name != "mp3" || title != "A title" || len(in.Streams) != 3 {
			t.Fatalf("got the format %s, the title %q and %d streams", in.Format.Name, title, len(in.Streams))
		}
		if got := avutil.RescaleTime(s.Duration, s.TimeBase, avutil.Rational{Num: 1, Den: 44100}); got != frameCount*1152-delay-padding {
			t.Errorf("the duration is %d samples", got)
		}
		if gain, _ := replaygain.FromStream(&s.Parameters); gain.Track != -650000 || gain.TrackPeak != 50000 || gain.Album != 120000 {
			t.Errorf("the gain is %+v", gain)
		}
		var audio, pictures [][]byte
		var p avcodec.Packet
		for err = in.ReadPacket(&p); err == nil; err = in.ReadPacket(&p) {
			if data := bytes.Clone(p.Data); p.Stream == 0 {
				audio = append(audio, data)
			} else {
				pictures = append(pictures, data)
			}
			if p.Stream == 0 && len(audio) == 1 && p.SkipStart != delay+529 {
				t.Errorf("the first packet has %d samples to remove", p.SkipStart)
			}
		}
		if err != io.EOF || len(audio) != len(packets) || string(bytes.Join(pictures, []byte("|"))) != "first|second" {
			t.Fatalf("got %d packets, the pictures %q and the error %v", len(audio), pictures, err)
		}
		if p := packets[len(packets)-1]; !bytes.Equal(audio[len(audio)-1], p.Data) {
			t.Error("the last packet is different")
		}
	}
}

// TestSeek goes to some packets of a file.
func TestSeek(t *testing.T) {
	packets := frames(t)
	in, err := avformat.NewInput(&testmedia.Memory{Data: write(t, packets, nil)}, "", avformat.InputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	s := in.Streams[0]
	for _, number := range []int{30, 2, 49, 0} {
		time := avutil.RescaleTime(int64(number*1152), avutil.Rational{Num: 1, Den: 44100}, s.TimeBase)
		if err := in.Seek(s, time, avformat.SeekBackward); err != nil {
			t.Fatal(err)
		}
		var p avcodec.Packet
		for p.Stream = 1; p.Stream != 0 && err == nil; { // The pictures come first.
			err = in.ReadPacket(&p)
		}
		if err != nil || p.PTS != time || p.Data[len(p.Data)-1] != byte(number) {
			t.Errorf("packet %d: got the time %d and the number %d, not the time %d (%v)", number, p.PTS, p.Data[len(p.Data)-1], time, err)
		}
	}
}

// TestITunesGaps reads the information of iTunes about the samples without audio.
func TestITunesGaps(t *testing.T) {
	start, end, samples, ok := mp3.ParseITunesGaps(" 00000000 00000210 000009D8 00000000000F1E98 00000000")
	if !ok || start != 0x210 || end != 0x9D8 || samples != 0xF1E98 {
		t.Errorf("got %d, %d, %d, %v", start, end, samples, ok)
	}
	if _, _, _, ok := mp3.ParseITunesGaps(" 00000000 text"); ok {
		t.Error("the incorrect text gave no error")
	}
}

// FuzzDemuxer reads damaged files. The packets of audio must be smaller than the file, and the file must have an end.
func FuzzDemuxer(f *testing.F) {
	file := write(f, frames(f)[:12], nil)
	f.Add(file)
	f.Add(file[len(file)-2500:])
	f.Fuzz(func(t *testing.T, data []byte) {
		in, err := avformat.NewInput(&testmedia.Memory{Data: data}, "mp3", avformat.InputOptions{})
		if err != nil {
			return
		}
		size := 0
		var p avcodec.Packet
		for in.ReadPacket(&p) == nil {
			if in.Streams[p.Stream].Type != avcodec.Audio {
				continue
			}
			if size += len(p.Data); len(p.Data) == 0 || size > len(data) {
				t.Fatalf("the packets have %d bytes, and the last one has %d", size, len(p.Data))
			}
		}
	})
}
