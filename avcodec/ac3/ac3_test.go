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

package ac3

import (
	"bytes"
	"hash/crc32"
	"maps"
	"slices"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// variants has the decoders and the options for the tests. The checksums have the same order.
var variants = []struct {
	name    string
	options map[string]string
}{
	{"", nil},
	{"_fixed", nil},
	{"", map[string]string{"downmix": "stereo", "target_level": "-20"}},
	{"_fixed", map[string]string{"downmix": "mono", "heavy_compr": "1"}},
}

// checksums has the checksum of the samples of 6 frames for each stream and variant. FFmpeg 9.1 gives the same samples.
var checksums = map[string][4]uint32{
	"AC-3 stereo":          {0x6c2eefd6, 0xcb6a1e57, 0x661579c7, 0xbf322b74},
	"AC-3 5.1":             {0xe85fccd8, 0x3f134e17, 0x2e5e35bf, 0xc8afa71a},
	"AC-3 dual mono":       {0x8b4b1ec7, 0x78e350fc, 0x3873ae89, 0x5ae36b40},
	"AC-3 low rate":        {0xf9f699e5, 0x1ece7299, 0x872007de, 0xe71fc60c},
	"AC-3 with mix levels": {0x4dbab030, 0x52dd584d, 0x7319f9ae, 0x3cc6a1b},
	"E-AC-3 stereo":        {0x7575c850, 0x4ca3e58f, 0xf37f85af, 0x3871e782},
	"E-AC-3 5.1":           {0x43bcaeb0, 0x55a1cc3f, 0x56f2b03c, 0xc1f68ddc},
	"E-AC-3 7.1":           {0x40af07ee, 0x4ff4b655, 0xdedd6d79, 0x93825930},
	"E-AC-3 short frames":  {0x5fce5627, 0x36bd7239, 0x6a4a3598, 0x759c1d2},
}

// openDecoder makes a decoder.
//
// Parameters:
//   - tb: the test.
//   - name: the name of the decoder.
//   - options: the options of the decoder.
func openDecoder(tb testing.TB, name string, options map[string]string) avcodec.Decoder {
	tb.Helper()
	k, err := avcodec.DecoderByName(name)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := k.New(&avcodec.Parameters{Type: avcodec.Audio, ID: k.ID}, avutil.NewOptions(maps.Clone(options)))
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

// decode returns the checksum and the number of the decoded samples, and the information about the last frame.
//
// Parameters:
//   - tb: the test.
//   - name, options: refer to openDecoder.
//   - packets: the packets.
func decode(tb testing.TB, name string, options map[string]string, packets [][]byte) (sum uint32, samples int, data avutil.FrameDataList) {
	tb.Helper()
	d := openDecoder(tb, name, options)
	for i, packet := range packets {
		err := d.Decode(&avcodec.Packet{Data: packet}, func(f *avutil.Frame) error {
			samples += f.Samples
			data = f.SideData
			for c := range f.Layout.Channels {
				sum = crc32.Update(sum, crc32.IEEETable, f.Data[c][:f.Samples*f.SampleFormat.Size()])
			}
			return nil
		})
		if err != nil {
			tb.Fatalf("packet %d: %v", i, err)
		}
	}
	return sum, samples, data
}

// TestDecode compares the samples with those of FFmpeg. The bytes of a pair can also be in the opposite order.
func TestDecode(t *testing.T) {
	for _, s := range testStreams {
		packets := s.frames(6)
		var swapped [][]byte
		for _, p := range packets {
			swapped = append(swapped, SwapBytes(nil, p))
		}
		for i, v := range variants {
			want := checksums[s.name][i]
			for _, p := range [][][]byte{packets, swapped} {
				if got, samples, _ := decode(t, "ac3"+v.name, v.options, p); got != want || samples == 0 {
					t.Errorf("%s, variant %d: the checksum of %d samples is %#x, not %#x", s.name, i, samples, got, want)
				}
			}
		}
	}
}

// TestDamage makes sure that a decoder repeats samples if a part of a frame is not correct.
func TestDamage(t *testing.T) {
	packets := testStreams[1].frames(3)
	_, want, _ := decode(t, "ac3", nil, packets)
	for i := 100; i < len(packets[1]); i++ {
		packets[1][i] = 0xFF
	}
	if _, samples, _ := decode(t, "ac3", nil, packets); samples != want {
		t.Errorf("got %d samples, not %d", samples, want)
	}
}

// TestFrameData examines the information about the mix, which comes from the header.
func TestFrameData(t *testing.T) {
	for i, want := range map[int]bool{0: false, 1: true, 6: true} {
		s := testStreams[i]
		_, _, data := decode(t, "ac3", nil, s.frames(1))
		info, found := avutil.FindFrameData[avutil.DownmixInfo](data)
		if found != want || want && (info.Center <= 0 || info.Surround > 1) {
			t.Errorf("%s: got %+v, %v", s.name, info, found)
		}
		if _, _, data = decode(t, "ac3", map[string]string{"downmix": "stereo"}, s.frames(1)); len(data.WithoutChannels()) != 0 {
			t.Errorf("%s: got %v", s.name, data)
		}
	}
	d := openDecoder(t, "ac3", nil)
	values := d.(avcodec.Exporter).Exported()
	if len(values) != 5 || values[0] != (avcodec.ExportedValue{Name: "dmix_mode", Value: "0"}) {
		t.Errorf("before the first packet: got %v", values)
	}
}

// TestHeader compares the values in headers with the values that made them.
func TestHeader(t *testing.T) {
	for _, s := range testStreams {
		rate := 48000
		if s.version == 9 {
			rate = 24000
		}
		for _, packet := range s.frames(2) {
			h, err := ParseHeader(packet)
			if err != nil || h.IsEnhanced() != s.isEnhanced || h.Mode != s.mode || h.SampleRate != rate {
				t.Errorf("%s: %+v, %v", s.name, h, err)
			}
			if h.FrameSize > len(packet) || !CheckFrame(packet[:h.FrameSize]) {
				t.Errorf("%s: the check of a frame with %d bytes is not correct", s.name, h.FrameSize)
			}
		}
	}
	for _, data := range [][]byte{nil, {0x0B, 0x77, 0, 0, 0xC0, 0x40}, {0x0B, 0x77, 0, 0, 0x3F, 0x40}, {0x0B, 0x77, 0, 0, 0, 0xF8}, {0x0B, 0x77, 0xC1, 0, 0, 0x80}} {
		if h, err := ParseHeader(data); err == nil {
			t.Errorf("% x: got %+v, not an error", data, h)
		}
	}
}

// parse returns the packets that the parser finds.
//
// Parameters:
//   - tb: the test.
//   - data: the stream.
//   - block: the number of bytes for each call.
func parse(tb testing.TB, data []byte, block int) (packets [][]byte) {
	parser, format := avcodec.NewParser(avcodec.AC3), avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.AC3}
	for idle := 0; ; {
		part := data[:min(block, len(data))]
		frame, used := parser.Parse(&format, part, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		data = data[used:]
		if len(frame) > 0 {
			packets = append(packets, slices.Clone(frame))
		} else if len(part) == 0 {
			return packets
		}
		if idle++; used > 0 {
			idle = 0
		}
		if idle > 10 {
			tb.Fatal("the parser does not use the data")
		}
	}
}

// TestParser divides streams into their packets again. A dependent frame stays with the frame before it.
func TestParser(t *testing.T) {
	for _, s := range testStreams {
		packets := s.frames(5)
		for _, block := range []int{1, 1000, 1 << 20} {
			if got := parse(t, bytes.Join(packets, nil), block); !slices.EqualFunc(got, packets, bytes.Equal) {
				t.Errorf("%s: got %d packets, not the same %d packets", s.name, len(got), len(packets))
			}
		}
	}
}

// TestCoreFilter removes the dependent frames.
func TestCoreFilter(t *testing.T) {
	packets := testStreams[7].frames(1)
	k, err := avcodec.BitstreamFilterByName("eac3_core")
	if err != nil {
		t.Fatal(err)
	}
	filter, err := k.New(&avcodec.BitstreamFormat{}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	p := avcodec.Packet{Data: packets[0]}
	err = filter.Filter(&p, func(out *avcodec.Packet) error {
		if h, err := ParseHeader(out.Data); err != nil || h.FrameType != Independent || len(out.Data) != h.FrameSize {
			t.Errorf("got %d bytes, %+v, %v", len(out.Data), h, err)
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// FuzzParser gives damaged streams to the parser.
func FuzzParser(f *testing.F) {
	f.Add(slices.Concat(testStreams[7].frames(1)[0], make([]byte, 50), testStreams[0].frames(1)[0]), 100)
	f.Fuzz(func(t *testing.T, data []byte, block int) {
		if block <= 0 {
			return
		}
		size := 0
		for _, packet := range parse(t, data, block) {
			size += len(packet)
		}
		if size > len(data) {
			t.Errorf("the packets have %d bytes, but the stream has %d", size, len(data))
		}
	})
}

// FuzzDecode gives damaged packets to all decoders.
func FuzzDecode(f *testing.F) {
	for _, s := range testStreams {
		f.Add(s.frames(1)[0])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, v := range variants {
			d := openDecoder(t, "ac3"+v.name, v.options)
			for range 2 {
				_ = d.Decode(&avcodec.Packet{Data: data}, func(frame *avutil.Frame) error {
					if frame.Samples == 0 || frame.Samples > maxBlocks*blockSize || len(frame.Data) < frame.Layout.Channels {
						t.Errorf("%d samples in %d channels", frame.Samples, frame.Layout.Channels)
					}
					return nil
				})
			}
		}
	})
}

// BenchmarkDecode measures the decoders with audio of 5.1 channels.
func BenchmarkDecode(b *testing.B) {
	for _, i := range []int{1, 6} {
		packets := testStreams[i].frames(4)
		for _, v := range variants {
			b.Run(testStreams[i].name+v.name+v.options["downmix"], func(b *testing.B) {
				d := openDecoder(b, "ac3"+v.name, v.options)
				b.SetBytes(int64(len(packets) * len(packets[0])))
				for b.Loop() {
					for _, p := range packets {
						if err := d.Decode(&avcodec.Packet{Data: p}, func(*avutil.Frame) error { return nil }); err != nil {
							b.Fatal(err)
						}
					}
				}
			})
		}
	}
}
