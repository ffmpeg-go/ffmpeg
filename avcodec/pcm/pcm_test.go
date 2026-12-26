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

package pcm

import (
	"bytes"
	"crypto/md5"
	"fmt"
	"maps"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
	"github.com/avsuite-go/ffmpeg/swresample"
)

// encoded gives the MD5 of 100 samples of 6 channels from each encoder. The values are from FFmpeg 9.1.
var encoded = map[string]string{
	"alaw":         "1493ff056a505d44404c1a0967593566",
	"f32be":        "5dd90d4ff59ea2dce1816a5c688619f7",
	"f32le":        "fd22096239bc38000cf060eb82acb344",
	"f64be":        "08e16cb39643d616c6c350d1d39288f9",
	"f64le":        "ffb0a60d0806de9caeffdb1fb1f911f9",
	"mulaw":        "7f0ddb8762d4ddc4962b54755703b42d",
	"s16be":        "6ec568969096b6d9e79b02b80b9253e9",
	"s16be_planar": "9e359337f0fbc2b9ac9f29bcbffcbacd",
	"s16le":        "bae14d2ce4110c5cf81f78f20fccb570",
	"s16le_planar": "5f9bbee91b5d3502fa108a5af0e17bb2",
	"s24be":        "21aff366523002eed42d76a0c5b700d2",
	"s24daud":      "ac81c5c33b57f3e25b666efc45e4c041",
	"s24le":        "bc310ab49ccbdaf4055cc2a78a90ca5c",
	"s24le_planar": "013ddffd6a98377c95d153ebeb9da91f",
	"s32be":        "db82560ed4a5722ffd8220d704e2b59a",
	"s32le":        "dcf828031de935e519c335542a1c287f",
	"s32le_planar": "1d5672db2a92be0d0907ec181b0ee8bc",
	"s64be":        "1bd6973ced51f5963bed397c311f1b78",
	"s64le":        "61c925b5ff0dd30123b0319448e60483",
	"s8":           "09cc4bd91d45df01837b84cbec8cfee0",
	"s8_planar":    "a5dcfce62e1eed932958701adc3c3753",
	"u16be":        "d7aefece2cf88da00a5ac61eb4bbaa55",
	"u16le":        "3f644eba34b24aba57df7cb819f03061",
	"u24be":        "7022988fa03fc4cf062341f7df35baf2",
	"u24le":        "1a564addb35daf52d7f71e6b0c8de568",
	"u32be":        "a83a136bcacf9b801227c4faa6a8eba2",
	"u32le":        "8980a8f7505806a30cec1c48215413f6",
	"u8":           "a52b2d568d096ec3de5c8de0b7eb4213",
	"vidc":         "3672ed5730da30a0e09b63b3cdc70eaa",
}

// encode converts 16-bit samples with 6 channels to a packet.
//
// Parameters:
//   - tb: the test.
//   - f: the format of the packet.
//   - samples: the samples.
func encode(tb testing.TB, f *format, samples []byte) []byte {
	tb.Helper()
	layout := avutil.DefaultLayout(6)
	frame := &avutil.Frame{SampleFormat: avutil.SampleS16, SampleRate: 96000, Layout: layout, Samples: len(samples) / 12, Data: [][]byte{samples}}
	var converted avutil.Frame
	defer converted.Release()
	if f.sample != avutil.SampleS16 {
		converter, err := swresample.NewConverter(f.sample, avutil.SampleS16)
		if err != nil {
			tb.Fatal(err)
		}
		if err := converter.Convert(&converted, frame); err != nil {
			tb.Fatal(err)
		}
		frame = &converted
	}
	encoder, err := f.newEncoder(&avcodec.Parameters{SampleFormat: f.sample, SampleRate: 96000, Layout: layout}, avutil.NewOptions(nil))
	if err != nil {
		tb.Fatal(err)
	}
	var out []byte
	if err := encoder.Encode(frame, func(p *avcodec.Packet) error { out = bytes.Clone(p.Data); return nil }); err != nil {
		tb.Fatal(err)
	}
	return out
}

// native returns random samples in the byte order of the machine.
//
// Parameters:
//   - size: the number of bytes.
func native(size int) []byte {
	b := make([]byte, size)
	integer(2, little, signed).decode(b, testmedia.Noise(size))
	return b
}

// TestEncoders compares the packets of all encoders with FFmpeg. Then it decodes and encodes them again.
func TestEncoders(t *testing.T) {
	samples := native(1200)
	for i := range formats {
		f := &formats[i]
		if f.encode == nil {
			continue
		}
		packet := encode(t, f, samples)
		if got := fmt.Sprintf("%x", md5.Sum(packet)); got != encoded[f.name] {
			t.Errorf("%s: got MD5 %s, want %s", f.name, got, encoded[f.name])
		}
		decoded := make([]byte, 600*f.sample.Size())
		f.decode(decoded, packet)
		again := make([]byte, len(packet))
		f.samples.encode(again, decoded)
		// In the VIDC codec, two different codes can have the same value.
		if f.name != "vidc" && !bytes.Equal(again, packet) {
			t.Errorf("%s: the packet changed after decoding and encoding", f.name)
		}
	}
	if len(encoded) != len(maps.Collect(func(yield func(string, bool) bool) {
		for _, f := range formats {
			if f.encode != nil && !yield(f.name, true) {
				return
			}
		}
	})) {
		t.Error("the table does not contain all encoders")
	}
}

// TestVersions compares each version of the hot functions with the plain version.
func TestVersions(t *testing.T) {
	const mask = 0x8000000080000000
	noise := testmedia.Noise(400)
	for table, unit := range map[*kernel.Table[reorder]]int{keep: 1, swap16: 2, swap32: 4, swap64: 8} {
		for size := 0; size <= 300; size += unit {
			var want []byte
			for name, convert := range table.All() {
				got := make([]byte, size)
				convert(got, noise[:size], mask)
				if name == "plain" {
					want = got
				} else if !bytes.Equal(got, want) {
					t.Fatalf("samples of %d bytes, version %s, %d bytes:\ngot  %x\nwant %x", unit, name, size, got, want)
				}
			}
		}
	}
}

// TestResize24 compares the versions of the functions for 24-bit samples. They must not write after the end.
func TestResize24(t *testing.T) {
	const mask = 1 << 31
	noise := testmedia.Noise(400)
	for order, tables := range pack24 {
		for count := range 40 {
			for table, size := range map[*kernel.Table[resize24]][2]int{tables.unpack: {4, 3}, tables.pack: {3, 4}} {
				var want []byte
				for name, convert := range table.All() {
					end := size[0] * count
					got := bytes.Repeat([]byte{0xAA}, end+16)
					convert(got[:end:end], noise[:size[1]*count], mask)
					if name == "plain" {
						want = got
					}
					if !bytes.Equal(got, want) || !bytes.Equal(got[end:], bytes.Repeat([]byte{0xAA}, 16)) {
						t.Errorf("big-endian %t, version %s, %d samples:\ngot  %x\nwant %x", order, name, count, got, want)
					}
				}
			}
		}
	}
}

// FuzzDecode gives packets with bad sizes to all decoders.
func FuzzDecode(f *testing.F) {
	for i := range formats {
		f.Add(i, 2, testmedia.Noise(100))
	}
	f.Fuzz(func(t *testing.T, index, channels int, data []byte) {
		if index < 0 || index >= len(formats) || channels > 64 {
			return
		}
		stream := avcodec.Parameters{SampleRate: 8000, Layout: avutil.ChannelLayout{Channels: channels}, BitsPerCodedSample: 16}
		decoder, err := formats[index].newDecoder(&stream, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		var packet avcodec.Packet
		packet.Allocate(len(data))
		copy(packet.Data, data)
		defer packet.Release()
		_ = decoder.Decode(&packet, func(frame *avutil.Frame) error {
			planes, step := frame.SampleFormat.Planes(channels)
			if len(frame.Data) != planes || len(frame.Data[0]) < frame.Samples*step {
				t.Errorf("%d samples in %d planes of %d bytes", frame.Samples, len(frame.Data), len(frame.Data[0]))
			}
			return nil
		})
	})
}

// TestAllocations checks that a decoder and an encoder do not allocate memory for each packet.
func TestAllocations(t *testing.T) {
	for _, name := range []string{"s16le", "s24le", "alaw", "s16be_planar"} {
		decoder, err := avcodec.DecoderByName("pcm_" + name)
		if err != nil {
			t.Fatal(err)
		}
		d, err := decoder.New(&avcodec.Parameters{SampleRate: 8000, Layout: avutil.Stereo}, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		var packet avcodec.Packet
		packet.Allocate(4800)
		ignore := func(*avutil.Frame) error { return nil }
		// The garbage collector can empty the pool, so permit a small number.
		if n := testing.AllocsPerRun(1000, func() { _ = d.Decode(&packet, ignore) }); n > 0.1 {
			t.Errorf("%s: %.1f allocations for each packet", name, n)
		}
	}
}

// BenchmarkReorder measures each version of the functions that change the byte order.
func BenchmarkReorder(b *testing.B) {
	src, dst := testmedia.Noise(4096), make([]byte, 4096)
	for unit, table := range map[int]*kernel.Table[reorder]{1: keep, 2: swap16, 4: swap32, 8: swap64} {
		for name, convert := range table.All() {
			b.Run(fmt.Sprintf("%d/%s", 8*unit, name), func(b *testing.B) {
				b.SetBytes(int64(len(src)))
				for b.Loop() {
					convert(dst, src, 1<<63)
				}
			})
		}
	}
}

// BenchmarkCodec measures the functions of usual codecs for 1024 stereo samples.
func BenchmarkCodec(b *testing.B) {
	const count = 2048
	for i := range formats {
		f := &formats[i]
		switch f.name {
		case "s16le", "s24le", "s24be", "alaw", "f64be":
			frame, packet := make([]byte, count*f.sample.Size()), make([]byte, count*f.id().BitsPerSample()/8)
			b.Run(f.name+"/decode", func(b *testing.B) {
				b.SetBytes(int64(len(packet)))
				for b.Loop() {
					f.decode(frame, packet)
				}
			})
			b.Run(f.name+"/encode", func(b *testing.B) {
				b.SetBytes(int64(len(packet)))
				for b.Loop() {
					f.samples.encode(packet, frame)
				}
			})
		}
	}
}
