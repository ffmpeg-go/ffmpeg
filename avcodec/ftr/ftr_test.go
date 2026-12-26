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

package ftr

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

const rate = 32000

// aacFrames makes AAC frames with ADTS headers.
//
// Parameters:
//   - t: the test.
//   - channels: the number of channels.
//   - tone: selects the frequency.
//   - isChanged: the bytes of the frames change in the same way as in a file.
func aacFrames(t testing.TB, channels, tone int, isChanged bool) (frames [][]byte) {
	const samples = 12 * frameSamples
	format := &avcodec.Parameters{SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: avutil.DefaultLayout(channels)}
	planes := make([][]byte, channels)
	for c := range planes {
		for i := range samples {
			v := float32(math.Sin(float64(i*(tone+c))/20) / 3)
			planes[c] = binary.LittleEndian.AppendUint32(planes[c], math.Float32bits(v))
		}
	}
	for _, p := range codectest.Encode(t, "aac", format, nil, planes...) {
		w := bitio.NewWriter(nil)
		w.Bits(16, 0xFFF1)
		w.Bits(2, uint32(mpeg4audio.AACLC-1))
		w.Bits(4, uint32(slices.Index(mpeg4audio.SampleRates[:], rate)))
		w.Bits(4, uint32(channels))
		w.Flag(isChanged)
		w.Bits(3, 0)
		w.Bits(13, uint32(7+len(p.Data)))
		w.Bits(13, 0x7FF<<2)
		frame := append(w.Bytes(), p.Data...)
		frames = append(frames, restore(frame)) // The function is its own opposite.
	}
	return frames
}

// packets makes a stream with three channels: a pair of channels and one more channel.
//
// Parameters:
//   - t: the test.
func packets(t testing.TB) (list [][]byte) {
	pairs, singles := aacFrames(t, 2, 3, true), aacFrames(t, 1, 7, false)
	for i, frame := range pairs {
		list = append(list, slices.Concat(frame, singles[i]))
	}
	return list
}

// parameters returns the format of a stream.
//
// Parameters:
//   - channels: the number of channels.
func parameters(channels int) *avcodec.Parameters {
	return &avcodec.Parameters{Type: avcodec.Audio, ID: "ftr", SampleRate: rate, Layout: avutil.ChannelLayout{Channels: channels}}
}

// TestDecoder compares the samples with the samples of the C version.
func TestDecoder(t *testing.T) {
	list := packets(t)
	for _, test := range []struct {
		name     string
		channels int
		packets  [][]byte
		want     string
	}{
		{"three", 3, list, "fltp 13 13312 0 6384a3d8da6b6a86"},
		{"incorrect", 3, slices.Concat(list[:3], [][]byte{list[3][:len(list[3])-9], list[4][3:]}, list[5:8]), "fltp 6 6144 2 c54c9a1cdcf5c145"},
		{"two frames in a packet", 3, [][]byte{slices.Concat(list[0], list[1])}, "fltp 2 2048 0 aaf646c4db996702"},
		{"more channels", 5, list, "fltp 0 0 13 cbf29ce484222325"},
		{"fewer channels", 1, list, "fltp 0 0 13 cbf29ce484222325"},
		{"too many channels", 65, nil, "open error"},
	} {
		t.Run(test.name, func(t *testing.T) {
			codectest.CheckSummary(t, test.want, "ftr", parameters(test.channels), test.packets, map[string]string{})
		})
	}
}

// TestParser divides a stream into packets.
func TestParser(t *testing.T) {
	want := packets(t)
	data := bytes.Join(want, nil)
	for _, block := range []int{1, 100, len(data)} {
		parser := avcodec.NewParser("ftr")
		var got [][]byte
		for rest := data; ; {
			part := rest[:min(block, len(rest))]
			frame, used := parser.Parse(parameters(3), part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
			if rest = rest[used:]; len(frame) > 0 {
				got = append(got, bytes.Clone(frame))
			} else if len(part) == 0 {
				break
			}
		}
		if !slices.EqualFunc(got, want, bytes.Equal) {
			t.Errorf("blocks of %d bytes: got %d packets, want %d", block, len(got), len(want))
		}
	}
}

// FuzzDecoder examines that incorrect packets do not cause a panic.
func FuzzDecoder(f *testing.F) {
	for _, packet := range packets(f)[:3] {
		f.Add(packet)
	}
	f.Fuzz(func(t *testing.T, data []byte) { codectest.Summary(t, "ftr", parameters(3), [][]byte{data, data}, nil) })
}

// BenchmarkDecoder measures the speed of the decoder.
func BenchmarkDecoder(b *testing.B) {
	list := packets(b)
	d, err := newDecoder(parameters(3), nil)
	if err != nil {
		b.Fatal(err)
	}
	samples := 0
	for b.Loop() {
		for _, data := range list {
			err := d.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
				samples += f.Samples * f.Layout.Channels
				return nil
			})
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(samples), "ns/sample")
}
