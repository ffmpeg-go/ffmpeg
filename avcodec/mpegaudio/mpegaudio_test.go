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

package mpegaudio_test

import (
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"slices"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avcodec/mpegaudio"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/mpegtest"
)

// checksums has the checksum of the samples of 20 frames for each stream and decoder. FFmpeg 9.1 gives the same samples.
var checksums = map[string]map[string]uint32{
	"layer 1":             {"mp1": 0xf9e78a39, "mp1float": 0x7768da0d},
	"layer 1 joint":       {"mp1": 0x90cf0f74, "mp1float": 0x5b1bbdf3},
	"layer 2":             {"mp2": 0x70ea1a22, "mp2float": 0x11bc60fc},
	"layer 2 joint":       {"mp2": 0x2d7cca4, "mp2float": 0x20c1a45f},
	"layer 2 low rate":    {"mp2": 0x33ba87d1, "mp2float": 0x9a804fb2},
	"layer 3":             {"mp3": 0x6037653f, "mp3float": 0x8dc7af19},
	"layer 3 joint":       {"mp3": 0x6cc2c7fc, "mp3float": 0x13edf0a4},
	"layer 3 low rate":    {"mp3": 0xac52fba3, "mp3float": 0xf1f6292c},
	"layer 3 lowest rate": {"mp3": 0xc6560f43, "mp3float": 0xb62ec97c},
}

// decode returns the checksum and the number of the decoded samples.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the decoder.
//   - frames: the frames.
func decode(tb testing.TB, name string, frames [][]byte) (sum uint32, samples int) {
	tb.Helper()
	k, err := avcodec.DecoderByName(name)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := k.New(&avcodec.Parameters{Type: avcodec.Audio, ID: k.ID}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	for i, data := range frames {
		packet := avcodec.Packet{Data: data}
		err := d.Decode(&packet, func(f *avutil.Frame) error {
			samples += f.Samples
			for c := range f.Layout.Channels {
				sum = crc32.Update(sum, crc32.IEEETable, f.Data[c][:f.Samples*f.SampleFormat.Size()])
			}
			return nil
		})
		if err != nil {
			tb.Fatalf("packet %d: %v", i, err)
		}
	}
	return sum, samples
}

// TestDecode compares the samples with those of FFmpeg.
func TestDecode(t *testing.T) {
	for _, s := range mpegtest.Streams {
		packets := s.Frames(20)
		for name, want := range checksums[s.Name] {
			if got, samples := decode(t, name, packets); got != want || samples == 0 {
				t.Errorf("%s, %s: the checksum of %d samples is %#x, not %#x", s.Name, name, samples, got, want)
			}
		}
	}
}

// TestHeader compares the values in headers with the values that made them.
func TestHeader(t *testing.T) {
	for _, s := range mpegtest.Streams {
		for _, p := range s.Frames(3) {
			code := binary.BigEndian.Uint32(p)
			h, err := mpegaudio.ParseHeader(code)
			if err != nil || h.Encode() != code || h.Layer != s.Layer || h.RateIndex != s.Rate || h.Mode != s.Mode {
				t.Errorf("%s: %+v, %v", s.Name, h, err)
			}
		}
	}
	for _, code := range []uint32{0, 0xFFFFFFFF, 0xFFE00000, 0xFFFBFC00, 0xFFFB9C00} {
		if h, err := mpegaudio.ParseHeader(code); err == nil {
			t.Errorf("%#x: got %+v, not an error", code, h)
		}
	}
	h, err := mpegaudio.NewHeader(22050, 1, 63000)
	if err != nil || h.BitRate != 64000 || h.SampleRate != 22050 || h.Channels != 1 || h.Layer != 3 {
		t.Errorf("NewHeader: %+v, %v", h, err)
	}
	if _, err := mpegaudio.NewHeader(12345, 1, 64000); err == nil {
		t.Error("NewHeader accepted an incorrect sample rate")
	}
}

// parse returns the frames that the parser finds.
//
// Parameters:
//   - tb: the test.
//   - data: the stream.
//   - block: the number of bytes for each call.
func parse(tb testing.TB, data []byte, block int) (frames [][]byte) {
	parser, format := avcodec.NewParser(mpegaudio.MP3), avcodec.Parameters{Type: avcodec.Audio, ID: mpegaudio.MP3}
	for idle := 0; ; {
		part := data[:min(block, len(data))]
		frame, used := parser.Parse(&format, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		data = data[used:]
		if len(frame) > 0 {
			frames = append(frames, slices.Clone(frame))
		} else if len(part) == 0 {
			return frames
		}
		if idle++; used > 0 {
			idle = 0
		}
		if idle > 10 {
			tb.Fatal("the parser does not use the data")
		}
	}
}

// TestParser divides a stream into its frames again.
func TestParser(t *testing.T) {
	for _, s := range mpegtest.Streams {
		var data []byte
		packets := s.Frames(12)
		for _, p := range packets {
			data = append(data, p...)
		}
		for _, block := range []int{1, 100, 1 << 20} {
			frames := parse(t, data, block)
			if len(frames) != len(packets) {
				t.Errorf("%s: got %d frames, not %d", s.Name, len(frames), len(packets))
				continue
			}
			for i, p := range packets {
				if !slices.Equal(frames[i], p) {
					t.Errorf("%s: frame %d is different", s.Name, i)
				}
			}
		}
	}
}

// FuzzParser gives damaged streams to the parser.
func FuzzParser(f *testing.F) {
	f.Add(slices.Concat(mpegtest.Streams[8].Frames(2)[0], make([]byte, 50), mpegtest.Streams[8].Frames(2)[1]), 100)
	f.Fuzz(func(t *testing.T, data []byte, block int) {
		if block <= 0 {
			return
		}
		size := 0
		for _, frame := range parse(t, data, block) {
			size += len(frame)
		}
		if size > len(data) {
			t.Errorf("the frames have %d bytes, but the stream has %d", size, len(data))
		}
	})
}

// FuzzDecode gives damaged packets to all decoders.
func FuzzDecode(f *testing.F) {
	for _, s := range mpegtest.Streams {
		f.Add(s.Frames(1)[0])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for k := range avcodec.Decoders() {
			if !slices.Contains([]avcodec.ID{mpegaudio.MP1, mpegaudio.MP2, mpegaudio.MP3, mpegaudio.MP3ADU}, k.ID) {
				continue
			}
			d, err := k.New(&avcodec.Parameters{Type: avcodec.Audio, ID: k.ID}, avutil.NewOptions(nil))
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				packet := avcodec.Packet{Data: data}
				_ = d.Decode(&packet, func(frame *avutil.Frame) error {
					if frame.Samples == 0 || frame.Samples > 1152 || len(frame.Data) < frame.Layout.Channels {
						t.Errorf("%s: %d samples in %d channels", k.Name, frame.Samples, frame.Layout.Channels)
					}
					return nil
				})
			}
		}
	})
}

// BenchmarkDecode measures the decoders. The speed is for the decoded samples of 16 bits.
func BenchmarkDecode(b *testing.B) {
	for _, s := range []mpegtest.Stream{mpegtest.Streams[0], mpegtest.Streams[2], mpegtest.Streams[5]} {
		packets := s.Frames(20)
		for name := range checksums[s.Name] {
			b.Run(fmt.Sprintf("layer%d/%s", s.Layer, name), func(b *testing.B) {
				_, samples := decode(b, name, packets)
				b.SetBytes(int64(samples) * 4)
				for b.Loop() {
					decode(b, name, packets)
				}
			})
		}
	}
}
