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

package aac

import (
	"bytes"
	"hash/crc32"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// openDecoder makes a decoder.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the decoder.
//   - extradata: the configuration of the stream, or nil.
//   - options: the options. The map can be nil.
func openDecoder(tb testing.TB, name string, extradata []byte, options map[string]string) avcodec.Decoder {
	tb.Helper()
	descriptor, err := avcodec.DecoderByName(name)
	if err != nil {
		tb.Fatal(err)
	}
	stream := &avcodec.Parameters{ID: descriptor.ID, Type: avcodec.Audio, SampleRate: 48000, Extradata: extradata}
	d, err := avcodec.OpenDecoder(descriptor, stream, avutil.Rational{Num: 1, Den: 48000}, avutil.NewOptions(options))
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

// decodeAll decodes packets. The output has the format of a raw audio file.
//
// Parameters:
//   - tb: the current test.
//   - d: the decoder.
//   - packets: the packets.
//   - isDamaged: true to ignore errors.
func decodeAll(tb testing.TB, d avcodec.Decoder, packets [][]byte, isDamaged bool) []byte {
	tb.Helper()
	var out []byte
	for i, data := range packets {
		err := d.Decode(&avcodec.Packet{Data: data}, func(f *avutil.Frame) error {
			for i := range f.Samples {
				for _, channel := range f.Data {
					out = append(out, channel[4*i:][:4]...)
				}
			}
			return nil
		})
		if err != nil && !isDamaged {
			tb.Fatalf("packet %d: %v", i, err)
		}
	}
	return out
}

// TestCodes checks that each code of the codebooks has a symbol. Then the decoder cannot find an unknown code.
func TestCodes(t *testing.T) {
	complete := func(lengths []uint8) bool {
		sum := 0
		for _, n := range lengths {
			sum += 1 << (20 - n)
		}
		return sum == 1<<20
	}
	if !complete(scaleLengths[:]) {
		t.Error("the codes for the scale factors are not complete")
	}
	for i, lengths := range spectralLengths {
		if !complete(lengths) {
			t.Errorf("the codebook %d is not complete", i+1)
		}
	}
}

// TestDecode decodes all formats. The checksums are for the decoder with floating-point numbers and the fixed-point decoder.
// TestSynthetic shows that the output is equal to that of FFmpeg.
func TestDecode(t *testing.T) {
	want := [][2]uint32{
		{0x66d6e427, 0x907aa9ae},
		{0xe7808772, 0x0afb2ad4},
		{0x4b8e0fa7, 0xac820701},
		{0xf940489c, 0xbb8af4f2},
		{0x898476ff, 0xdddf4928},
		{0xeaea140e, 0x378a06e1},
		{0x98b98d70, 0xf8104066},
		{0x90adf6e7, 0x9f2eb813},
		{0xc475c104, 0x15d73a67},
		{0x69cda661, 0x231f8dfb},
		{0xa2d0743c, 0x08209f57},
		{0x3315b1f4, 0x32fae588},
		{0x7abec25d, 0x591fb32b},
		{0x99e32647, 0x84e29f39},
		{0xb7d11d98, 0x4d15cb37},
		{0xa14a844d, 0x75182362},
		{0x91f5ba08, 0x39ffbaa5},
		{0x4efc3a54, 0x61a62d7a},
		{0x40be9af9, 0x2d437873},
	}
	for i, tt := range syntheticCases {
		s := tt.open(1, 1)
		frames, packed := s.frames(30)
		float := decodeAll(t, openDecoder(t, "aac", s.config(), nil), frames, false)
		fixed := decodeAll(t, openDecoder(t, "aac_fixed", s.config(), nil), frames, false)
		if len(float) == 0 || len(fixed) != len(float) {
			t.Errorf("%s: got %d and %d bytes", tt.name, len(float), len(fixed))
		}
		if got := [2]uint32{crc32.ChecksumIEEE(float), crc32.ChecksumIEEE(fixed)}; got != want[i] {
			t.Errorf("%s: got the checksums %#08x", tt.name, got)
		}
		name := "aac"
		if s.isMultiplexed {
			name = "aac_latm"
		}
		if got := decodeAll(t, openDecoder(t, name, nil, nil), packed, false); !bytes.Equal(got, float) {
			t.Errorf("%s: the output changes if the frames have headers", tt.name)
		}
	}
}

// TestDualMono selects one of two languages.
func TestDualMono(t *testing.T) {
	s := (&syntheticCase{object: mpeg4audio.AACLC, rateIndex: 3, channelConfig: 2}).open(1, 2)
	var packets [][]byte
	for range 3 {
		packets = append(packets, s.addHeader(s.frame(twoSingles())))
	}
	all := decodeAll(t, openDecoder(t, "aac", nil, nil), packets, false)
	for channel, option := range []string{"main", "sub"} {
		got := decodeAll(t, openDecoder(t, "aac", nil, map[string]string{"dual_mono_mode": option}), packets, false)
		if len(got) != len(all) || len(got) == 0 {
			t.Fatalf("got %d bytes, want %d", len(got), len(all))
		}
		for i := 0; i < len(got); i += 8 {
			want := all[i+4*channel:][:4]
			if !bytes.Equal(got[i:][:4], want) || !bytes.Equal(got[i+4:][:4], want) {
				t.Fatalf("%s: the sample %d is not from the correct channel", option, i/8)
			}
		}
	}
}

// TestLayout checks the order of the channels for each configuration.
func TestLayout(t *testing.T) {
	for _, tt := range []struct {
		configuration int
		isStrict      bool
		want          string
	}{
		{1, false, "mono"}, {2, false, "stereo"}, {3, false, "3.0"}, {4, false, "4.0"}, {5, false, "5.0"}, {6, false, "5.1"},
		{7, false, "7.1"}, {7, true, "7.1(wide)"}, {11, false, "6.1(back)"}, {12, false, "7.1"}, {13, false, "22.2"}, {14, false, "5.1.2(back)"},
	} {
		list, err := defaultPlacement(tt.configuration, tt.isStrict)
		if err != nil {
			t.Fatal(err)
		}
		channels, layout := countChannels(list), avutil.LayoutFromMask(findLayout(list))
		if layout.String() != tt.want || layout.Channels != channels {
			t.Errorf("configuration %d: got the layout %v for %d channels, want %s", tt.configuration, layout, channels, tt.want)
		}
	}
}

// TestDelay removes the delay of an encoder that writes its name into the stream.
func TestDelay(t *testing.T) {
	s := &syntheticStream{}
	s.w.Bits(13, 0)
	for _, c := range []byte("libfaac 1.28 ") {
		s.w.Bits(8, uint32(c))
	}
	s.w.Align()
	d := &decoder[float32]{bits: bitio.NewReader(s.w.Bytes())}
	d.readText(13 + 13*8)
	if got := [2]int{d.TakeDelay(), d.TakeDelay()}; got != [2]int{1024, 0} {
		t.Errorf("got the delays %v", got)
	}
}

// TestParser divides streams into their packets again.
func TestParser(t *testing.T) {
	for _, tt := range syntheticCases {
		s := tt.open(1, 3)
		id := avcodec.AAC
		if s.isMultiplexed {
			id = avcodec.AACLATM
		}
		_, packets := s.frames(5)
		for _, block := range []int{1, 1000, 1 << 20} {
			if got := codectest.Parse(t, id, bytes.Join(packets, nil), block); !slices.EqualFunc(got, packets, bytes.Equal) {
				t.Errorf("%s: got %d packets, not the same %d packets", tt.name, len(got), len(packets))
			}
		}
	}
}

// TestConfigFilter removes the headers. The output of the decoder must not change.
func TestConfigFilter(t *testing.T) {
	descriptor, err := avcodec.BitstreamFilterByName("aac_adtstoasc")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range syntheticCases[:7] {
		filter, err := descriptor.New(&avcodec.BitstreamFormat{}, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		_, packets := tt.open(1, 4).frames(5)
		want := decodeAll(t, openDecoder(t, "aac", nil, nil), packets, false)
		var extradata []byte
		var filtered [][]byte
		for _, data := range packets {
			err := filter.Filter(&avcodec.Packet{Data: slices.Clone(data)}, func(p *avcodec.Packet) error {
				if data := p.SideData.Get(avcodec.SideNewExtradata); data != nil {
					extradata = slices.Clone(data)
				}
				filtered = append(filtered, slices.Clone(p.Data))
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		if got := decodeAll(t, openDecoder(t, "aac", extradata, nil), filtered, false); !bytes.Equal(got, want) || len(got) == 0 {
			t.Errorf("%s: the output changed", tt.name)
		}
	}
}

// FuzzParser gives damaged streams to the parsers.
func FuzzParser(f *testing.F) {
	for _, i := range []int{0, 7} {
		_, packets := syntheticCases[i].open(1, 5).frames(2)
		f.Add(slices.Concat(packets[0], make([]byte, 50), packets[1]), 100)
	}
	f.Add(append(make([]byte, 20), 0xFF, 0xFF, 0x47, 0xFC, 0, 0x4A, 0x31), 4) // The size of the frame is too small.
	f.Fuzz(func(t *testing.T, data []byte, block int) {
		if block <= 0 {
			return
		}
		for _, id := range []avcodec.ID{avcodec.AAC, avcodec.AACLATM} {
			size := 0
			for _, packet := range codectest.Parse(t, id, data, block) {
				size += len(packet)
			}
			if size > len(data) {
				t.Errorf("the packets have %d bytes, but the stream has %d", size, len(data))
			}
		}
	})
}

// FuzzDecode gives damaged packets and damaged configurations to all decoders.
func FuzzDecode(f *testing.F) {
	for _, tt := range syntheticCases {
		s := tt.open(1, 6)
		frames, packed := s.frames(1)
		f.Add([]byte(nil), packed[0])
		f.Add(s.config(), frames[0])
	}
	for _, tt := range usacCases {
		s := tt.open(8, 6)
		config := s.config()
		f.Add(config, s.frames(1)[0])
	}
	f.Fuzz(func(t *testing.T, extradata, data []byte) {
		for _, name := range []string{"aac", "aac_fixed", "aac_latm"} {
			descriptor, err := avcodec.DecoderByName(name)
			if err != nil {
				t.Fatal(err)
			}
			stream := &avcodec.Parameters{ID: descriptor.ID, Type: avcodec.Audio, SampleRate: 48000, Extradata: extradata}
			d, err := descriptor.New(stream, avutil.NewOptions(nil))
			if err != nil {
				continue
			}
			for range 2 {
				_ = d.Decode(&avcodec.Packet{Data: data}, func(frame *avutil.Frame) error {
					if frame.Samples == 0 || frame.Samples > 2048 || len(frame.Data) < frame.Layout.Channels {
						t.Errorf("%d samples in %d channels", frame.Samples, frame.Layout.Channels)
					}
					return nil
				})
			}
		}
	})
}

// BenchmarkDecode measures the decoders with stereo audio.
func BenchmarkDecode(b *testing.B) {
	for _, i := range []int{0, 3, 4, 7, 14, 15} {
		_, packets := syntheticCases[i].open(1, 7).frames(8)
		names := []string{"aac", "aac_fixed"}
		if syntheticCases[i].isShort {
			names = []string{"aac_latm"}
		}
		for _, name := range names {
			b.Run(syntheticCases[i].name+" "+name, func(b *testing.B) { benchmarkDecoder(b, name, nil, packets) })
		}
	}
	for _, i := range []int{1, 6} {
		s := usacCases[i].open(8, 7)
		config := s.config()
		b.Run("USAC "+usacCases[i].name, func(b *testing.B) { benchmarkDecoder(b, "aac", config, s.frames(8)) })
	}
}

// benchmarkDecoder measures a decoder.
//
// Parameters:
//   - b: the benchmark.
//   - name: the name of the decoder.
//   - extradata: the configuration of the stream, or nil.
//   - packets: the packets.
func benchmarkDecoder(b *testing.B, name string, extradata []byte, packets [][]byte) {
	d := openDecoder(b, name, extradata, nil)
	b.ReportAllocs()
	for b.Loop() {
		for _, data := range packets {
			if err := d.Decode(&avcodec.Packet{Data: data}, func(*avutil.Frame) error { return nil }); err != nil {
				b.Fatal(err)
			}
		}
	}
}
