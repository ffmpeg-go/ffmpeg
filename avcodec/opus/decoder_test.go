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

package opus

import (
	"errors"
	"fmt"
	"hash/crc32"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// syntheticCases contains the streams of the test, and the checksums of their samples from FFmpeg.
var syntheticCases = []struct {
	channels, gain, first, last int
	checksum                    uint32
}{
	{1, 0, 16, 31, 0xbc82d7f8}, {2, 0, 16, 31, 0xa7f28760}, {2, -700, 28, 31, 0x56711415}, {8, 300, 16, 31, 0xc3ebe7e3}, // CELT
	{1, 0, 0, 11, 0x5eadeac5}, {2, 0, 0, 11, 0x57e5562f}, {6, 0, 0, 3, 0x66169b03}, // SILK
	{1, 0, 12, 15, 0x4369f1c7}, {2, 500, 12, 15, 0x5b05751c}, // Both methods in one frame.
	{1, 0, 0, 31, 0xcb21377d}, {2, 0, 0, 31, 0x79df2866}, {3, 0, 0, 31, 0x959faf65}, {8, 0, 0, 31, 0x31d1beb2},
}

// syntheticPackets returns the parameters and the packets of a stream.
//
// Parameters:
//   - number: the position in syntheticCases.
func syntheticPackets(number int) (*avcodec.Parameters, [][]byte) {
	test := syntheticCases[number]
	s, format := openSynthetic(uint64(number), test.channels, test.gain, test.first, test.last)
	var packets [][]byte
	for range 60 {
		packets = append(packets, s.packet())
	}
	return format, packets
}

// TestDecodeSynthetic compares the samples of random streams with those of FFmpeg.
func TestDecodeSynthetic(t *testing.T) {
	hasVectors := 0
	for range filterPitch.All() {
		hasVectors++
	}
	for i, test := range syntheticCases {
		if test.first < 16 && hasVectors > 1 {
			continue // The vector version of the resampler has different rounding errors.
		}
		format, packets := syntheticPackets(i)
		kind, err := avcodec.FindDecoder(avcodec.Opus)
		if err != nil {
			t.Fatal(err)
		}
		d, err := avcodec.OpenDecoder(kind, format, avutil.Rational{Num: 1, Den: SampleRate}, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		sum := crc32.NewIEEE()
		emit := func(f *avutil.Frame) error {
			for _, plane := range f.Data {
				sum.Write(plane[:4*f.Samples])
			}
			return nil
		}
		for j, p := range packets {
			if err := d.Decode(&avcodec.Packet{Data: p}, emit); err != nil {
				t.Fatalf("%+v: packet %d: %v", test, j, err)
			}
		}
		if err := d.Decode(nil, emit); err != nil {
			t.Fatal(err)
		}
		if sum.Sum32() != test.checksum {
			t.Errorf("%+v: the checksum is %#x", test, sum.Sum32())
		}
	}
}

// TestDecodeFlush makes sure that the decoder is the same as a new one after a flush.
func TestDecodeFlush(t *testing.T) {
	format, packets := syntheticPackets(11)
	var sums [2]uint32
	d, err := newDecoder(format, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	for i := range sums {
		for _, p := range packets {
			d.Decode(&avcodec.Packet{Data: p}, func(f *avutil.Frame) error {
				sums[i] = crc32.Update(sums[i], crc32.IEEETable, f.Data[0])
				return nil
			})
		}
		d.(avcodec.Flusher).Flush()
	}
	if sums[0] != sums[1] {
		t.Errorf("the checksums are %#x and %#x", sums[0], sums[1])
	}
}

// TestParsePacket examines the headers of packets.
func TestParsePacket(t *testing.T) {
	const short, long = 31 << 3, 3 << 3 // The configurations for frames of 20 ms and of 60 ms.
	large := make([]byte, 700)
	for _, test := range []struct {
		packet  []byte
		hasSize bool
		frames  string // It is empty for an error.
	}{
		{[]byte{short, 1, 2}, false, "[{1 2}] 3"},
		{[]byte{short, 1, 2, 3}, true, "[{2 1}] 3"},
		{[]byte{short | 1, 1, 2}, false, "[{1 1} {2 1}] 3"},
		{[]byte{short | 1, 1}, false, ""}, // The two frames must have the same size.
		{[]byte{short | 2, 1, 2, 3}, false, "[{2 1} {3 1}] 4"},
		{[]byte{short | 3, 0x80 | 3, 1, 0, 9, 8, 7}, false, "[{4 1} {5 0} {5 2}] 7"},
		{[]byte{short | 3, 0x40 | 1, 2, 9, 0, 0}, false, "[{3 1}] 6"},
		{[]byte{short | 3, 0x40 | 2, 3, 0}, false, "[{3 -1} {2 -1}] 4"},
		{append([]byte{short | 2, 252, 100}, large...), false, "[{3 652} {655 48}] 703"},
		{nil, false, ""},
		{[]byte{short | 2}, false, ""},
		{[]byte{short | 2, 5, 1}, false, ""},
		{[]byte{short | 3, 0}, false, ""},
		{[]byte{short | 3, 0x40 | 1, 255}, false, ""},
		{[]byte{short, 5, 1}, true, ""},
		{append([]byte{long}, make([]byte, 1300)...), false, ""},
		{[]byte{long | 3, 3, 0, 0, 0}, false, ""}, // The duration is too large.
	} {
		var info packetInfo
		got := ""
		if err := info.parse(test.packet, test.hasSize); err == nil {
			got = fmt.Sprint(info.frames, info.size)
		} else if !errors.Is(err, avutil.ErrInvalidData) {
			t.Error(err)
		}
		if got != test.frames {
			t.Errorf("% x: got %q, want %q", test.packet[:min(len(test.packet), 8)], got, test.frames)
		}
	}
}

// TestParseHeader examines headers for sound fields and headers that are damaged.
func TestParseHeader(t *testing.T) {
	base := append([]byte("OpusHead\x01"), make([]byte, 10)...)
	for _, test := range []struct {
		channels, family byte
		mapping          []byte
		layout           string // It is empty for an error.
	}{
		{1, 0, nil, "mono"},
		{2, 0, nil, "stereo"},
		{3, 0, nil, ""},
		{0, 0, nil, ""},
		{4, 2, []byte{4, 0, 0, 1, 2, 3}, "ambisonic 1"},
		{6, 2, []byte{5, 1, 2, 3, 4, 5, 0, 1}, "ambisonic 1+stereo"},
		{5, 2, []byte{5, 0, 0, 1, 2, 3, 4}, ""},
		{3, 255, []byte{1, 0, 0, 255, 0}, "3 channels"},
		{3, 255, []byte{1, 0, 0, 1, 0}, ""}, // The stream 1 does not exist.
		{3, 1, []byte{2, 1}, ""},
		{9, 1, []byte{9, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8}, ""},
		{1, 9, []byte{1, 0, 0}, ""},
	} {
		data := slices.Clone(base)
		data[9], data[18] = test.channels, test.family
		h, err := parseHeader(append(data, test.mapping...), 0)
		if err != nil {
			h = &header{}
		}
		if got := h.layout.String(); (err != nil) != (test.layout == "") || err == nil && got != test.layout {
			t.Errorf("%+v: got %s, %v", test, got, err)
		}
	}
	if h, err := parseHeader(nil, 1); err != nil || h.layout.Channels != 1 {
		t.Errorf("no extradata: got %+v, %v", h, err)
	}
	if _, err := parseHeader(nil, 3); err == nil {
		t.Error("no extradata: got no error for 3 channels")
	}
}

// TestDecodeSources makes sure that channels can be silent and can be the same.
func TestDecodeSources(t *testing.T) {
	_, format := openSynthetic(1, 1, 0, 31, 31)
	format.Extradata = append(format.Extradata[:18], 255, 1, 1, 0, 1, 255, 0)
	format.Extradata[9] = 4
	d, err := newDecoder(format, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	r := rand.New(rand.NewPCG(1, 1))
	packet := []byte{31<<3 | 4}
	for range 200 {
		packet = append(packet, byte(r.Uint32()))
	}
	err = d.Decode(&avcodec.Packet{Data: packet}, func(f *avutil.Frame) error {
		left, right, silent, same := f.Data[0], f.Data[1], f.Data[2], f.Data[3]
		if !slices.Equal(left, same) || slices.Equal(left, right) || slices.Max(silent) != 0 || slices.Max(left) == 0 {
			t.Error("the channels are not correct")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestFilterPitch compares all versions of the function.
func TestFilterPitch(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	gains := [3]float32{0.5, 0.3, 0.1}
	for _, history := range []int{17, 18, 24, 100} {
		for n := range 60 {
			x := make([]float32, history+n)
			for i := range x {
				x[i] = float32(r.NormFloat64())
			}
			want := slices.Clone(x)
			filterPitchPlain(want, history, &gains)
			for name, f := range filterPitch.All() {
				got := slices.Clone(x)
				if f(got, history, &gains); !slices.Equal(got, want) {
					t.Fatalf("%s: a history of %d and %d values: got %v, want %v", name, history, n, got, want)
				}
			}
		}
	}
}

// FuzzDecoder gives incorrect packets to the decoder.
func FuzzDecoder(f *testing.F) {
	for i := range syntheticCases {
		format, packets := syntheticPackets(i)
		f.Add(format.Extradata, packets[0], packets[1])
	}
	f.Fuzz(func(t *testing.T, extradata, first, second []byte) {
		d, err := newDecoder(&avcodec.Parameters{Extradata: extradata, Layout: avutil.DefaultLayout(2)}, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		for _, p := range [][]byte{first, second, first} {
			d.Decode(&avcodec.Packet{Data: p}, func(*avutil.Frame) error { return nil })
		}
		d.Decode(nil, func(*avutil.Frame) error { return nil })
	})
}

// BenchmarkDecode measures the decoder with random data for each method.
func BenchmarkDecode(b *testing.B) {
	for name, configs := range map[string][2]int{"silk": {9, 9}, "hybrid": {15, 15}, "celt": {31, 31}} {
		b.Run(name, func(b *testing.B) {
			s, format := openSynthetic(1, 2, 0, configs[0], configs[1])
			d, err := newDecoder(format, avutil.NewOptions(nil))
			if err != nil {
				b.Fatal(err)
			}
			var packets []avcodec.Packet
			for range 50 {
				packets = append(packets, avcodec.Packet{Data: append([]byte{byte(configs[0]<<3 | 4)}, s.frame(160)...)})
			}
			for b.Loop() {
				for i := range packets {
					if err := d.Decode(&packets[i], func(*avutil.Frame) error { return nil }); err != nil {
						b.Fatal(err)
					}
				}
			}
			b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*len(packets)), "ns/frame")
		})
	}
}
