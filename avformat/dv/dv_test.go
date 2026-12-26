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

package dv_test

import (
	"crypto/md5"
	"encoding/binary"
	"fmt"
	"github.com/avsuite-go/ffmpeg/avcodec/dv"
	"github.com/avsuite-go/ffmpeg/avformat"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/internal/formattest"

	_ "github.com/avsuite-go/ffmpeg/internal/components"
)

const (
	frameSize   = 120000 // 525 lines, 25 Mbit/s.
	segmentSize = 12000
	blockSize   = 80
)

// frames returns a file with 525 lines and 30 frames per second.
//
// Parameters:
//   - count: the number of frames.
//   - audio: the last byte of the pack with the format of the audio.
//   - sample: the 3 bytes that the audio blocks contain again and again.
func frames(count int, audio byte, sample string) []byte {
	file := make([]byte, count*frameSize)
	for start := 0; start < len(file); start += segmentSize {
		s := file[start:][:segmentSize]
		copy(s, "\x1F\x07\x00\x3F")
		copy(s[blockSize+6:], "\x13\x05\x04\x03\x02")                // The timecode 02:03:04:05.
		copy(s[5*blockSize+48:], "\x60\x00\x00\x00\x00\x61\x00\x02") // The type of the signal, and the shape 16:9.
		copy(s[3*blockSize+8:], "\x61\x00\x02")
		for sequence := range 9 {
			block := s[(6+16*sequence)*blockSize:][:blockSize]
			// The even segments have the pack in the block 3, and the odd segments have it in the block 0.
			block[3] = 0x50
			block[4], block[7] = 20, audio
			for i := 8; i < blockSize; i += 3 {
				copy(block[i:], sample)
			}
		}
	}
	return file
}

// TestRead examines the streams and the times of the packets.
func TestRead(t *testing.T) {
	in, packets := formattest.Read(t, "", frames(5, 0, "\x12\x12\x12"), nil)
	if in.Format.Name != "dv" || len(in.Streams) != 2 || len(packets) != 10 {
		t.Fatalf("got the format %s, %d streams and %d packets", in.Format.Name, len(in.Streams), len(packets))
	}
	if timecode, _ := in.Metadata.Get("timecode"); timecode != "02:03:04:05" {
		t.Errorf("got the timecode %q", timecode)
	}
	if aspect := in.Streams[0].Aspect.String(); aspect != "32/27" {
		t.Errorf("got the pixel shape %s", aspect)
	}
	number := map[int]int64{}
	for _, p := range packets {
		s, n := in.Streams[p.Stream], number[p.Stream]
		size, duration := frameSize, int64(2002)
		if s.Type == avcodec.Audio {
			size, duration = 1600*4, 1600*14112000/48000
			if binary.LittleEndian.Uint16(p.Data) != 0x1212 {
				t.Errorf("the first sample is %x", p.Data[:2])
			}
		}
		if len(p.Data) != size || p.PTS != n*duration || p.Duration != duration {
			t.Errorf("stream %d: got %d bytes at the time %d with the duration %d", p.Stream, len(p.Data), p.PTS, p.Duration)
		}
		number[p.Stream]++
	}
}

// TestCompressedAudio reads audio with 12 bits and 32 kHz, which has two stereo streams.
func TestCompressedAudio(t *testing.T) {
	// The left sample is 0x123, and the right sample is an error.
	in, packets := formattest.Read(t, "", frames(2, 0x11, "\x12\x80\x30"), nil)
	if len(in.Streams) != 3 || in.Streams[1].SampleRate != 32000 {
		t.Fatalf("got %d streams", len(in.Streams))
	}
	for _, p := range packets {
		if in.Streams[p.Stream].Type != avcodec.Audio {
			continue
		}
		if left, right := binary.LittleEndian.Uint16(p.Data), binary.LittleEndian.Uint16(p.Data[2:]); left != 0x123 || right != 0 {
			t.Errorf("stream %d: got the samples %x and %x", p.Stream, left, right)
		}
	}
}

// TestSeek goes to a frame.
func TestSeek(t *testing.T) {
	in, _ := formattest.Read(t, "dv", frames(30, 0, "abc"), nil)
	if err := in.SeekTo(500_000); err != nil {
		t.Fatal(err)
	}
	for {
		if p := formattest.Next(t, in); p.Stream == 0 {
			if want := int64(p.PTS / 2002 * frameSize); p.Position != want || p.PTS < 28000 || p.PTS > 30030 {
				t.Errorf("got the time %d at the position %d, want the position %d", p.PTS, p.Position, want)
			}
			return
		}
	}
}

// TestDamaged reads files with errors.
func TestDamaged(t *testing.T) { formattest.Damage(t, "dv", frames(2, 0x11, "abc"), nil) }

// FuzzDemuxer reads files that the fuzzer makes.
func FuzzDemuxer(f *testing.F) { formattest.Fuzz(f, "dv", nil, frames(1, 0, "abc")) }

// BenchmarkRead measures the speed of the demuxer.
func BenchmarkRead(b *testing.B) { formattest.BenchmarkRead(b, "dv", frames(10, 0, "abc")) }

// remux copies the first streams of a file to a new file.
//
// Parameters:
//   - t: the test.
//   - data: the file.
//   - streams: the largest number of streams.
//   - tags: the metadata of the new file.
func remux(t *testing.T, data []byte, streams int, tags map[string]string) []byte {
	in, packets := formattest.Read(t, "dv", data, nil)
	packets = slices.DeleteFunc(packets, func(p *avcodec.Packet) bool { return p.Stream >= streams })
	in.Streams = in.Streams[:min(streams, len(in.Streams))]
	f := formattest.Copy(in, packets, nil)
	addStreams := f.Setup
	f.Setup = func(out *avformat.Output) {
		addStreams(out)
		p := dv.FrameProfile(nil, data)
		video := out.Streams[0]
		video.Width, video.Height, video.PixelFormat = p.Width, p.Height, p.Format // The decoder usually gives these values.
		for key, value := range tags {
			out.Metadata.Set(key, value)
		}
	}
	return formattest.Write(t, "dv", f)
}

// TestWrite copies a file and compares the checksums with those of FFmpeg.
func TestWrite(t *testing.T) {
	data := frames(4, 0, "\x12\x34\x56")
	for _, c := range []struct {
		timecode, date  string
		alone, complete string // The checksums without and with audio.
	}{
		{"02:03:04:05", "", "ec869bbeae180c7c698206c26163ff93", "6fbedc44288ea2f6fd1efbdae0104649"},
		{"00:59:59:20", "2021-12-31T23:59:58", "c11f2c59afe5d5230c13dfe51a43b015", "b9f2011ef6b3832bff401214661a4184"},
		{"00:01:59;28", "", "2486e72ceaa6687e426d96eababc5783", "f5a8c4738cf25e9b1624ad93b1317fec"},
	} {
		tags := map[string]string{"timecode": c.timecode}
		if c.date != "" {
			tags["creation_time"] = c.date
		}
		for i, want := range []string{c.alone, c.complete} {
			if got := fmt.Sprintf("%x", md5.Sum(remux(t, data, i+1, tags))); got != want {
				t.Errorf("%s: %d streams: incorrect file with the checksum %s", c.timecode, i+1, got)
			}
		}
	}
}
