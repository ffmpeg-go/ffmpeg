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

package wav_test

import (
	"bytes"
	"encoding/binary"
	"io"
	"math"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	_ "github.com/avsuite-go/ffmpeg/avcodec/ac3"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/wav"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// newOutput starts a WAVE file with 16-bit stereo samples.
//
// Parameters:
//   - tb: the test.
//   - resource: the file.
//   - private: the options of the muxer.
func newOutput(tb testing.TB, resource avformat.Resource, private map[string]string) *avformat.Output {
	tb.Helper()
	format, err := avformat.MuxerByName("wav")
	if err != nil {
		tb.Fatal(err)
	}
	out := avformat.NewOutput(resource, format)
	out.BitExact = true
	parameters := avcodec.Parameters{
		Type: avcodec.Audio, ID: "pcm_s16le", SampleRate: 48000, Layout: avutil.Stereo,
		BitsPerCodedSample: 16, BlockAlign: 4, BitRate: 1536000,
	}
	out.AddStream(parameters, avutil.Rational{Num: 1, Den: 48000})
	if err := out.WriteHeader(private); err != nil {
		tb.Fatal(err)
	}
	return out
}

// largeFile keeps only the first bytes of a file.
type largeFile struct {
	testmedia.Memory
	position, size int64
}

// Write keeps the bytes at the start of the file and counts the other bytes.
func (f *largeFile) Write(p []byte) (int, error) {
	if f.position < 100 {
		if _, err := f.Memory.Seek(f.position, io.SeekStart); err != nil {
			return 0, err
		}
		if _, err := f.Memory.Write(p[:min(len(p), 100)]); err != nil {
			return 0, err
		}
	}
	f.position += int64(len(p))
	f.size = max(f.size, f.position)
	return len(p), nil
}

// Seek changes the position.
func (f *largeFile) Seek(offset int64, whence int) (int64, error) {
	if whence != io.SeekStart {
		return 0, io.ErrUnexpectedEOF
	}
	f.position = offset
	return offset, nil
}

// TestLargeFile checks that a file of more than 4 GiB gets 64-bit sizes.
func TestLargeFile(t *testing.T) {
	file := &largeFile{}
	out := newOutput(t, file, map[string]string{"rf64": "auto"})
	var packet avcodec.Packet
	packet.Allocate(1 << 24)
	defer packet.Release()
	const count = 257
	for i := range count {
		packet.PTS = int64(i) << 22
		packet.Duration = 1 << 22
		if err := out.WritePacket(&packet); err != nil {
			t.Fatal(err)
		}
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	header := file.Data
	order := binary.LittleEndian
	if string(header[:4]) != "RF64" || order.Uint32(header[4:]) != 1<<32-1 || string(header[12:16]) != "ds64" {
		t.Fatalf("the header is not for a large file: %q", header)
	}
	if got := order.Uint64(header[20:]); int64(got) != file.size-8 {
		t.Errorf("the file has %d bytes, but the header has %d", file.size-8, got)
	}
	if got := order.Uint64(header[28:]); got != count<<24 {
		t.Errorf("the samples have %d bytes, but the header has %d", int64(count<<24), got)
	}
	if got := order.Uint64(header[36:]); got != count<<22 {
		t.Errorf("the file has %d samples, but the header has %d", count<<22, got)
	}
}

// markedFile returns a file with two marks, a title for the second one, and an ID3 tag.
func markedFile() []byte {
	order := binary.LittleEndian
	cues, labels := order.AppendUint32(nil, 2), []byte("adtl")
	for i, position := range []uint32{10, 20} {
		cues = order.AppendUint32(cues, uint32(i+1))
		cues = append(cues, make([]byte, 16)...)
		cues = order.AppendUint32(cues, position)
	}
	labels = append(labels, testmedia.Chunk("labl", append(order.AppendUint32(nil, 2), "Second\x00"...))...)
	tag := []byte("ID3\x03\x00\x00\x00\x00\x00\x11TIT2\x00\x00\x00\x07\x00\x00\x00A name")
	return testmedia.WAVE(8000, 2, testmedia.Noise(400), testmedia.Chunk("cue ", cues), testmedia.Chunk("LIST", labels), testmedia.Chunk("id3 ", tag))
}

// TestMetadata reads the marks and the tag of a file.
func TestMetadata(t *testing.T) {
	in, err := avformat.NewInput(&testmedia.Memory{Data: markedFile()}, "", avformat.InputOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if title, _ := in.Metadata.Get("title"); title != "A name" || len(in.Chapters) != 2 {
		t.Fatalf("got the title %q and %d chapters", title, len(in.Chapters))
	}
	first, second := in.Chapters[0], in.Chapters[1]
	if title, _ := second.Metadata.Get("title"); title != "Second" || first.Start != 10 || first.End != 20 || second.Start != 20 {
		t.Errorf("got the chapters %+v and %+v", first, second)
	}
}

// FuzzDemuxer reads damaged files. Each packet must be in the file, and a file must have an end.
func FuzzDemuxer(f *testing.F) {
	noise := testmedia.Noise(500)
	plain := testmedia.WAVE(8000, 2, noise)
	f.Add(markedFile(), int64(0))
	bext := testmedia.Chunk("bext", bytes.Repeat([]byte("abc"), 300))
	list := testmedia.Chunk("LIST", append([]byte("INFO"), testmedia.Chunk("INAM", []byte("title"))...))
	f.Add(plain, int64(0))
	f.Add(testmedia.WAVE(8000, 1, noise, bext, list), int64(20000))
	for private, value := range map[string]string{"rf64": "always", "write_peak": "on", "write_bext": "1"} {
		file := &testmedia.Memory{}
		out := newOutput(f, file, map[string]string{private: value})
		var packet avcodec.Packet
		packet.Allocate(2000)
		copy(packet.Data, noise)
		if err := out.WritePacket(&packet); err != nil {
			f.Fatal(err)
		}
		packet.Release()
		if err := out.Close(); err != nil {
			f.Fatal(err)
		}
		f.Add(file.Data, int64(5000))
	}
	f.Fuzz(func(t *testing.T, data []byte, start int64) {
		for _, pipe := range []bool{false, true} {
			in, err := avformat.NewInput(&testmedia.Memory{Data: data, Pipe: pipe}, "", avformat.InputOptions{})
			if err != nil {
				continue
			}
			if start != 0 {
				_ = in.SeekTo(start)
			}
			var packet avcodec.Packet
			total := 0
			for in.ReadPacket(&packet) == nil {
				if len(packet.Data) == 0 {
					t.Fatal("a packet is empty")
				}
				if total += len(packet.Data); total > len(data) {
					t.Fatalf("the packets have more bytes than the file, which has %d bytes", len(data))
				}
				packet.Release()
			}
		}
	})
}

// TestCompressed reads a file whose samples are the bursts of an AC-3 stream for an S/PDIF cable.
func TestCompressed(t *testing.T) {
	const rate = 48000
	samples := avutil.View[int16](testmedia.Audio(rate, 1))
	plane := make([]byte, 0, 4*rate)
	for _, v := range samples[:rate] {
		plane = binary.LittleEndian.AppendUint32(plane, math.Float32bits(float32(v)/(1<<15)))
	}
	format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: avutil.Mono}
	encoded := codectest.Encode(t, "ac3", format, nil, plane)
	bursts := formattest.Write(t, "spdif", formattest.File{
		Setup:   func(out *avformat.Output) { out.AddStream(*format, avutil.Rational{Num: 1, Den: rate}) },
		Packets: encoded,
	})
	in, packets := formattest.Read(t, "", testmedia.WAVE(rate, 2, bursts), nil)
	if in.Format.Name != "wav" || in.Streams[0].ID != avcodec.AC3 || len(packets) != len(encoded) {
		t.Fatalf("got %d packets of %s from the format %s", len(packets), in.Streams[0].ID, in.Format.Name)
	}
	for i, p := range packets {
		if !bytes.Equal(p.Data, encoded[i].Data) || p.PTS != int64(i)*1536 {
			t.Errorf("packet %d with the time %d is incorrect", i, p.PTS)
		}
	}
	// The program finds a time by means of the index, because the sample rate does not give the positions.
	if err := in.Seek(in.Streams[0], 10*1536, avformat.SeekBackward); err != nil {
		t.Fatal(err)
	}
	var p avcodec.Packet
	if err := in.ReadPacket(&p); err != nil || p.PTS != 10*1536 {
		t.Errorf("after the seek: got the time %d and the error %v", p.PTS, err)
	}
}
