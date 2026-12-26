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

package wavesynth

import (
	"encoding/binary"
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// sound describes an interval of a test stream.
type sound struct {
	start, end int64
	kind, mask uint32
	values     []int32 // Refer to readIntervals.
}

// header makes the header of a stream.
//
// Parameters:
//   - sounds: the intervals.
func header(sounds ...sound) []byte {
	data := binary.LittleEndian.AppendUint32(nil, uint32(len(sounds)))
	for _, s := range sounds {
		data = binary.LittleEndian.AppendUint64(data, uint64(s.start))
		data = binary.LittleEndian.AppendUint64(data, uint64(s.end))
		data = binary.LittleEndian.AppendUint32(data, s.kind)
		data = binary.LittleEndian.AppendUint32(data, s.mask)
		for _, v := range s.values {
			data = binary.LittleEndian.AppendUint32(data, uint32(v))
		}
	}
	return data
}

// packet makes a packet.
//
// Parameters:
//   - time: the number of the first sample.
//   - size: the number of samples.
func packet(time int64, size int32) []byte {
	return binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint64(nil, uint64(time)), uint32(size))
}

// mixed is a header with all types of sounds.
var mixed = header(
	sound{-5000, 3000, kindSine, 1, []int32{440 << 16, 880 << 16, 30000, 5000, 0}},
	sound{0, 9000, kindSine, 6, []int32{1000 << 16, 100 << 16, 0, 40000, 0x20000000}},
	sound{100, 1 << 40, kindNoise, 3, []int32{20000, 60000}},
	sound{100, 200, kindNoise, 5, []int32{-20000, 9000}},
	sound{2000, 8000, kindSine, 1 << 1, []int32{3000 << 16, -3000 << 16, 10000, -10000, -1 << 31}},
	sound{10000, 10001, kindSine, 0xFFFFFFFF, []int32{3000 << 16, 0, 10000, -10000, -1<<31 | 1}},
)

// TestSounds compares the samples with the samples of the C version.
func TestSounds(t *testing.T) {
	for i, c := range []struct {
		channels, rate int
		header         []byte
		packets        [][]byte
		want           string
	}{
		{3, 44100, mixed, [][]byte{packet(0, 1000), packet(1000, 1100), packet(2100, 9000), packet(1<<41, 300)}, "s16 4 11400 0 92220138de2cefda"},
		{4, 48000, mixed, [][]byte{packet(-6000, 2000), packet(150, 5000), packet(100, 128), packet(9999, 1000), packet(256, 40)}, "s16 5 8168 0 67de0908cf5c5fb3"},
		{1, 96000, mixed, [][]byte{packet(7, 0), packet(8, -1), {1, 2}, packet(9, 500)}, "s16 1 500 3 f0c4463894014567"},
		{2, 44100, header(), [][]byte{packet(0, 100)}, "s16 1 100 0 2c1b93daafb34265"},
		{2, 44100, header(sound{5, 5, kindNoise, 1, []int32{1, 2}}), nil, "open error"},
		{2, 44100, header(sound{5, 6, kindNoise, 1, []int32{1, 2, 3}}), nil, "open error"},
		{2, 44100, header(sound{5, 6, kindSine, 1, []int32{1, 2, 3}}), nil, "open error"},
		{2, 44100, header(sound{5, 6, kindSine, 1, []int32{1, 2, 3, 4, -1 << 31}}), nil, "open error"},
		{2, 44100, []byte{1, 0, 0, 0, 0}, nil, "open error"},
	} {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			stream := &avcodec.Parameters{
				Type: avcodec.Audio, SampleRate: c.rate, Layout: avutil.ChannelLayout{Channels: c.channels}, Extradata: c.header,
			}
			codectest.CheckSummary(t, c.want, "wavesynth", stream, c.packets, map[string]string{})
		})
	}
}

// FuzzHeader examines that incorrect headers do not cause a panic.
func FuzzHeader(f *testing.F) {
	f.Add(mixed, int64(100))
	f.Fuzz(func(_ *testing.T, header []byte, time int64) {
		stream := &avcodec.Parameters{SampleRate: 44100, Layout: avutil.ChannelLayout{Channels: 2}, Extradata: header}
		d, err := newDecoder(stream, nil)
		if err != nil {
			return
		}
		for _, time := range []int64{0, time} {
			_ = d.Decode(&avcodec.Packet{Data: packet(time, 500)}, func(*avutil.Frame) error { return nil })
		}
	})
}

// BenchmarkSounds measures the speed of the decoder.
func BenchmarkSounds(b *testing.B) {
	const size = 4096
	d, err := newDecoder(&avcodec.Parameters{SampleRate: 44100, Layout: avutil.Stereo, Extradata: mixed}, nil)
	if err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if err := d.Decode(&avcodec.Packet{Data: packet(0, size)}, func(*avutil.Frame) error { return nil }); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*size), "ns/sample")
}
