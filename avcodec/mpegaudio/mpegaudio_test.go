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

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/mpegtest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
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
//   - extradata: the configuration of the stream, or nil.
//   - frames: the frames.
func decode(tb testing.TB, name string, extradata []byte, frames [][]byte) (sum uint32, samples int) {
	tb.Helper()
	k, err := avcodec.DecoderByName(name)
	if err != nil {
		tb.Fatal(err)
	}
	d, err := k.New(&avcodec.Parameters{Type: avcodec.Audio, ID: k.ID, Extradata: extradata}, avutil.NewOptions(nil))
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
			if got, samples := decode(t, name, nil, packets); got != want || samples == 0 {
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

// TestParserCodec gives complete frames of layer 2 to a parser for layer 3. The codec must not change after the first frame.
func TestParserCodec(t *testing.T) {
	planes := testmedia.Audio(48000, 2)[:48000]
	packets := codectest.Encode(t, "mp2", encodeFormat(48000, 2), nil, planes)
	parser, format := avcodec.NewParser(mpegaudio.MP3), avcodec.Parameters{Type: avcodec.Audio, ID: mpegaudio.MP3}
	parser.Complete = true
	for i, p := range packets {
		frame, used := parser.Parse(&format, p.Data, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		if !slices.Equal(frame, p.Data) || used != len(p.Data) || format.ID != mpegaudio.MP3 {
			t.Errorf("packet %d: got %d bytes of %d, and the codec %s", i, len(frame), len(p.Data), format.ID)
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
		_, packets := s.Multichannel(5, 1)
		f.Add(packets[0])
	}
	surround, _ := mpegtest.Streams[5].Multichannel(5, 0)
	f.Fuzz(func(t *testing.T, data []byte) {
		for k := range avcodec.Decoders() {
			ids := []avcodec.ID{mpegaudio.MP1, mpegaudio.MP2, mpegaudio.MP3, mpegaudio.MP3ADU, mpegaudio.MP3On4}
			if !slices.Contains(ids, k.ID) {
				continue
			}
			d, err := k.New(&avcodec.Parameters{Type: avcodec.Audio, ID: k.ID, Extradata: surround}, avutil.NewOptions(nil))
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
				_, samples := decode(b, name, nil, packets)
				b.SetBytes(int64(samples) * 4)
				for b.Loop() {
					decode(b, name, nil, packets)
				}
			})
		}
	}
}

// encodeTests are the settings for the tests of the encoders. Each has the checksum of the packets for "mp2" and "mp2fixed".
// FFmpeg 9.1 gives the same packets.
var encodeTests = []struct {
	rate, channels int
	bitRate        string
	sums           [2]uint32
}{
	{44100, 2, "", [2]uint32{0x4f3e036c, 0xa41d2a40}},
	{48000, 2, "128k", [2]uint32{0x6b1cd7dc, 0xc072f0f1}},
	{32000, 1, "96k", [2]uint32{0x71865041, 0x93025100}},
	{22050, 1, "64k", [2]uint32{0x52c14e18, 0x1b9551ea}},
	{16000, 2, "160k", [2]uint32{0x981785c3, 0x89a48a90}},
}

// encodeFormat returns the format of the samples for an encoder.
//
// Parameters:
//   - rate: the sample rate.
//   - channels: the number of channels, 1 or 2.
func encodeFormat(rate, channels int) *avcodec.Parameters {
	layout := avutil.Stereo
	if channels == 1 {
		layout = avutil.Mono
	}
	return &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleS16, SampleRate: rate, Layout: layout}
}

// TestEncode compares the packets of the encoders with those of FFmpeg, and decodes them.
func TestEncode(t *testing.T) {
	for _, test := range encodeTests {
		samples := testmedia.Audio(test.rate, test.channels)
		var options map[string]string
		if test.bitRate != "" {
			options = map[string]string{"b": test.bitRate}
		}
		for i, name := range []string{"mp2", "mp2fixed"} {
			format := encodeFormat(test.rate, test.channels)
			packets := codectest.Encode(t, name, format, options, samples)
			sum := crc32.NewIEEE()
			for _, p := range packets {
				sum.Write(p.Data)
			}
			if got := sum.Sum32(); got != test.sums[i] {
				t.Errorf("%s, %d Hz, %d channels: checksum %#x, not %#x", name, test.rate, test.channels, got, test.sums[i])
			}
			// The filter of the encoder adds 481 samples at the start. The encoder does not make one more frame for them.
			count := len(samples) / 2 / test.channels
			want := min(count+481, (count+1151)/1152*1152)
			if got := len(codectest.Decode(t, format, packets)[0]) / 2; got != want {
				t.Errorf("%s, %d Hz: %d samples from the decoder, not %d", name, test.rate, got, want)
			}
		}
	}
}

// TestEncodeErrors gives settings to the encoder that the format does not permit.
func TestEncodeErrors(t *testing.T) {
	for _, test := range []struct {
		rate, channels int
		bitRate        string
	}{{44100, 2, "129k"}, {11025, 1, "64k"}, {22050, 1, "384k"}} {
		d, err := avcodec.EncoderByName("mp2")
		if err != nil {
			t.Fatal(err)
		}
		options := avutil.NewOptions(map[string]string{"b": test.bitRate})
		format := encodeFormat(test.rate, test.channels)
		if _, err := avcodec.OpenEncoder(d, format, avutil.Rational{Num: 1, Den: test.rate}, options); err == nil {
			t.Errorf("no error for %d Hz and %s", test.rate, test.bitRate)
		}
	}
}

// BenchmarkEncode measures the encoders. The speed is for the samples of 16 bits.
func BenchmarkEncode(b *testing.B) {
	samples := testmedia.Audio(48000, 2)
	for _, name := range []string{"mp2", "mp2fixed"} {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(samples)))
			for b.Loop() {
				codectest.Encode(b, name, encodeFormat(48000, 2), nil, samples)
			}
		})
	}
}
