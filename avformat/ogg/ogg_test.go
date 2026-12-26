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

package ogg_test

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/ogg"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// opusHead is the header of an Opus stream with two channels and an initial padding of 312 samples.
var opusHead = []byte("OpusHead\x01\x02\x38\x01\x80\xbb\x00\x00\x00\x00\x00")

// opus returns a file with one Opus stream, a title and a chapter.
//
// Parameters:
//   - packets: the number of packets. Each packet has 20 ms.
//   - size: the number of bytes in the largest packet.
func opus(packets, size int) formattest.File {
	noise := testmedia.Noise(size)
	return formattest.File{
		Setup: func(out *avformat.Output) {
			s := out.AddStream(avcodec.Parameters{
				Type: avcodec.Audio, ID: "opus", Extradata: opusHead, SampleRate: 48000, Layout: avutil.Stereo, InitialPadding: 312,
			}, avutil.Rational{Num: 1, Den: 48000})
			s.Metadata.Set("title", "A title")
			out.AddChapter(0, avutil.Rational{Num: 1, Den: 1000}, 100, 200, "A chapter")
		},
		Packets: formattest.Packets(0, packets, 960, func(i int) ([]byte, bool) {
			// The first byte shows one frame of 20 ms.
			return append([]byte{0x78}, noise[:i*size/packets]...), true
		}),
	}
}

// vp8 returns a file with one VP8 stream and one Opus stream.
//
// Parameters:
//   - pictures: the number of pictures.
func vp8(pictures int) formattest.File {
	f := opus(pictures*2, 300)
	setup, noise := f.Setup, testmedia.Noise(3000)
	f.Setup = func(out *avformat.Output) {
		setup(out)
		out.AddStream(avcodec.Parameters{
			Type: avcodec.Video, ID: "vp8", Width: 64, Height: 48, FrameRate: avutil.Rational{Num: 25, Den: 1},
		}, avutil.Rational{Num: 1, Den: 25})
	}
	f.Packets = append(f.Packets, formattest.Packets(1, pictures, 1, func(i int) ([]byte, bool) {
		// The lowest bit of the first byte is zero for a key frame. The next bits show that the program can show the picture.
		if i%10 == 0 {
			return append([]byte{0x10, 0, 0, 0x9d, 0x01, 0x2a, 64, 0, 48, 0}, noise...), true
		}
		return append([]byte{0x11}, noise[:200+i]...), false
	})...)
	return f
}

// TestRoundTrip writes files and reads them again.
func TestRoundTrip(t *testing.T) {
	for _, c := range []struct {
		name string
		file formattest.File
	}{{"opus", opus(200, 900)}, {"vp8", vp8(40)}} {
		t.Run(c.name, func(t *testing.T) {
			in, packets := formattest.Read(t, "", formattest.Write(t, "ogg", c.file), nil)
			if title, _ := in.Streams[0].Metadata.Get("title"); title != "A title" {
				t.Errorf("the title is %q", title)
			}
			if len(in.Chapters) != 1 || in.Chapters[0].Start != 100 {
				t.Errorf("the chapters are %v", in.Chapters)
			}
			if len(packets) != len(c.file.Packets) {
				t.Fatalf("got %d packets, want %d", len(packets), len(c.file.Packets))
			}
			next := make([]int, len(in.Streams))
			for _, want := range c.file.Packets {
				var got *avcodec.Packet
				for got == nil {
					if p := packets[next[want.Stream]]; p.Stream == want.Stream {
						got = p
					}
					next[want.Stream]++
				}
				if got.PTS != want.PTS || got.Key != want.Key || !bytes.Equal(got.Data, want.Data) {
					t.Errorf("stream %d, time %d: got %d bytes at %d", want.Stream, want.PTS, len(got.Data), got.PTS)
				}
			}
		})
	}
}

// TestSeek goes to a time and reads the next packet.
func TestSeek(t *testing.T) {
	in, _ := formattest.Read(t, "ogg", formattest.Write(t, "ogg", vp8(100)), nil)
	video := in.Streams[1]
	for _, c := range []struct {
		time, want int64
		flags      avformat.SeekFlags
	}{{55, 50, avformat.SeekBackward}, {5, 0, avformat.SeekBackward}, {90, 90, avformat.SeekBackward}} {
		if err := in.Seek(video, c.time, c.flags); err != nil {
			t.Fatal(err)
		}
		var p avcodec.Packet
		for p.Stream != 1 || !p.Key {
			if err := in.ReadPacket(&p); err != nil {
				t.Fatal(err)
			}
		}
		if p.PTS > c.want {
			t.Errorf("a seek to %d gives the key frame at %d, want %d", c.time, p.PTS, c.want)
		}
	}
}

// TestChained reads two files that follow each other. The second one has a different title.
func TestChained(t *testing.T) {
	first, second := opus(20, 100), opus(20, 100)
	setup := second.Setup
	second.Setup = func(out *avformat.Output) {
		setup(out)
		out.Streams[0].Metadata.Set("title", "A new title")
	}
	second.Options = map[string]string{"serial_offset": "7"}
	file := append(formattest.Write(t, "ogg", first), formattest.Write(t, "ogg", second)...)
	in, packets := formattest.Read(t, "ogg", file, nil)
	if title, _ := in.Streams[0].Metadata.Get("title"); len(in.Streams) != 1 || len(packets) != 40 || title != "A new title" {
		t.Errorf("got %d streams, %d packets and the title %q", len(in.Streams), len(packets), title)
	}
}

// repair writes the correct checksum in each page.
//
// Parameters:
//   - data: the file.
func repair(data []byte) {
	for at := 0; ; {
		next := bytes.Index(data[at:], []byte("OggS"))
		if next < 0 || at+next+27 > len(data) {
			return
		}
		at += next
		page := data[at:]
		segments := int(page[26])
		size := 27 + segments
		if size > len(page) {
			return
		}
		for _, segment := range page[27:size] {
			size += int(segment)
		}
		if size > len(page) {
			return
		}
		clear(page[22:26])
		binary.BigEndian.PutUint32(page[22:], bits.ReverseBytes32(crc.IEEE32.Update(0, page[:size])))
		at += size
	}
}

// TestDamagedFiles reads files with errors.
func TestDamagedFiles(t *testing.T) {
	file := formattest.Write(t, "ogg", vp8(20))
	same := bytes.Clone(file)
	if repair(same); !bytes.Equal(same, file) {
		t.Fatal("the test calculates incorrect checksums")
	}
	formattest.Damage(t, "ogg", file, repair)
	formattest.Damage(t, "ogg", formattest.Write(t, "ogg", opus(20, 900)), repair)
}

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) {
	formattest.Fuzz(f, "ogg", repair, formattest.Write(f, "ogg", vp8(3)), formattest.Write(f, "ogg", opus(5, 300)))
}

func BenchmarkRead(b *testing.B) {
	formattest.BenchmarkRead(b, "ogg", formattest.Write(b, "ogg", opus(2000, 900)))
}

func BenchmarkWrite(b *testing.B) { formattest.BenchmarkWrite(b, "ogg", opus(2000, 900)) }
