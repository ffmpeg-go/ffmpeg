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

package flac

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// music returns packed samples of some sine waves with noise. The other channels have small differences.
//
// Parameters:
//   - samples: the number of samples in each channel.
//   - channels: the number of channels.
//   - bits: the number of bits in each sample.
//   - wide: true for samples of 32 bits. The unused bits are zero. False for samples of 16 bits.
func music(samples, channels, bits int, wide bool) (data []byte) {
	random := rand.New(rand.NewPCG(1, 2))
	largest := float64(int64(1)<<(bits-1)) - 1
	for i := range samples {
		angle := float64(i) / 48000 * 2 * math.Pi
		common := 0.5*math.Sin(440*angle) + 0.3*math.Sin(1234*angle)
		for c := range channels {
			v := int32(largest * (common + 0.1*math.Sin(float64(100*(c+1))*angle) + 0.01*random.Float64()))
			if wide {
				data = binary.NativeEndian.AppendUint32(data, uint32(v<<(32-bits)))
			} else {
				data = binary.NativeEndian.AppendUint16(data, uint16(v))
			}
		}
	}
	return data
}

// parameters returns the format of a test signal.
//
// Parameters:
//   - format: the sample format.
//   - rate: the sample rate.
//   - channels: the number of channels.
//   - bits: the number of bits in a sample.
func parameters(format avutil.SampleFormat, rate, channels, bits int) avcodec.Parameters {
	return avcodec.Parameters{
		Type: avcodec.Audio, SampleFormat: format, SampleRate: rate, Layout: avutil.DefaultLayout(channels), BitsPerRawSample: bits,
	}
}

// TestRoundTrip encodes signals with many settings. The decoder must return the same samples.
func TestRoundTrip(t *testing.T) {
	const count = 10_000
	constant := bytes.Repeat([]byte{0x34, 0x12, 0, 0}, 2*count)
	extremes := make([]byte, 8*count)
	for i := range 2 * count {
		binary.NativeEndian.PutUint32(extremes[4*i:], [...]uint32{1 << 31, 1<<31 - 1, 0, 1 << 31, 1 << 31}[i%5])
	}
	signals := []struct {
		name             string
		format           avutil.SampleFormat
		channels, bits   int
		data             []byte
		onlyExperimental bool
	}{
		{"music 16 bits", avutil.SampleS16, 2, 16, music(count, 2, 16, false), false},
		{"music mono", avutil.SampleS16, 1, 16, music(count, 1, 16, false), false},
		{"music 8 channels", avutil.SampleS16, 8, 16, music(count, 8, 16, false), false},
		{"music 24 bits", avutil.SampleS32, 2, 24, music(count, 2, 24, true), false},
		{"music 12 of 24 bits", avutil.SampleS32, 2, 24, music(count, 2, 12, true), false},
		{"music 32 bits", avutil.SampleS32, 2, 32, music(count, 2, 32, true), true},
		{"noise 16 bits", avutil.SampleS16, 2, 16, testmedia.Noise(4 * count), false},
		{"noise 32 bits", avutil.SampleS32, 2, 32, testmedia.Noise(8 * count), true},
		{"silence", avutil.SampleS16, 2, 16, make([]byte, 4*count), false},
		{"constant", avutil.SampleS16, 2, 16, constant[:4*count], false},
		{"extremes", avutil.SampleS32, 2, 32, extremes, true},
		{"one sample", avutil.SampleS16, 2, 16, []byte{1, 2, 3, 4}, false},
	}
	settings := []map[string]string{
		{}, {"compression_level": "0"}, {"compression_level": "12"}, {"lpc_type": "none"}, {"lpc_type": "fixed", "ch_mode": "indep"},
		{"lpc_type": "cholesky", "ch_mode": "left_side"}, {"exact_rice_parameters": "1", "ch_mode": "right_side"},
		{"multi_dim_quant": "1", "max_prediction_order": "4", "ch_mode": "mid_side"}, {"prediction_order_method": "8level", "frame_size": "1000"},
	}
	for _, s := range signals {
		for _, options := range settings {
			options := maps.Clone(options)
			if s.onlyExperimental {
				options["strict"] = "experimental"
			}
			t.Run(fmt.Sprint(s.name, options), func(t *testing.T) {
				t.Parallel()
				format := parameters(s.format, 48000, s.channels, s.bits)
				packets := codectest.Encode(t, "flac", &format, options, s.data)
				got := codectest.Decode(t, &format, packets)
				if len(got) != 1 || !bytes.Equal(got[0], s.data) {
					t.Errorf("the decoded samples are not the same: %d bytes, want %d", len(got[0]), len(s.data))
				}
			})
		}
	}
}

// TestParser divides a stream that has damaged data between the frames, in blocks of different sizes.
func TestParser(t *testing.T) {
	format := parameters(avutil.SampleS16, 44100, 2, 16)
	packets := codectest.Encode(t, "flac", &format, map[string]string{"frame_size": "576"}, music(20_000, 2, 16, false))
	packets = packets[:len(packets)-1] // The last packet has only the checksum.
	var stream []byte
	for _, p := range packets {
		stream = append(stream, p.Data...)
	}
	for _, block := range []int{1, 100, 1024, len(stream)} {
		parser := avcodec.NewParser(ID)
		found := parse(t, parser, stream, block)
		if len(found) != len(packets) {
			t.Fatalf("blocks of %d bytes: got %d frames, want %d", block, len(found), len(packets))
		}
		for i, frame := range found {
			if !bytes.Equal(frame, packets[i].Data) {
				t.Errorf("blocks of %d bytes: frame %d is different", block, i)
			}
		}
	}
	// The frames after some damaged data must be complete.
	damaged := slices.Concat(packets[0].Data, testmedia.Noise(3000), stream)
	found := parse(t, avcodec.NewParser(ID), damaged, 1024)
	if len(found) < len(packets) || !bytes.Equal(found[len(found)-2], packets[len(packets)-2].Data) {
		t.Errorf("got %d frames after damaged data, want at least %d", len(found), len(packets))
	}
}

// parse gives a stream to a parser and returns copies of the frames.
//
// Parameters:
//   - t: the test.
//   - parser: the parser.
//   - stream: the data.
//   - block: the number of bytes for each call.
func parse(t *testing.T, parser *avcodec.Parser, stream []byte, block int) (frames [][]byte) {
	t.Helper()
	format := avcodec.Parameters{Type: avcodec.Audio, ID: ID}
	idle := 0
	for ended := false; ; {
		data := stream[:min(block, len(stream))]
		ended = len(data) == 0
		frame, used := parser.Parse(&format, data, avutil.NoTimestamp, avutil.NoTimestamp, -1)
		if stream = stream[used:]; len(frame) > 0 {
			frames = append(frames, bytes.Clone(frame))
		} else if ended {
			return frames
		}
		if idle++; used > 0 || len(frame) > 0 {
			idle = 0
		} else if idle > 10 {
			t.Fatal("the parser does not continue")
		}
	}
}

// TestVersions compares each version of the hot functions with the plain version.
func TestVersions(t *testing.T) {
	random := rand.New(rand.NewPCG(3, 4))
	// signal returns random numbers with a maximum number of bits.
	signal := func(count, bits int) []int32 {
		s := make([]int32, count)
		for i := range s {
			s[i] = int32(random.Uint32()) >> (32 - bits)
		}
		return s
	}
	compareFilters := func(table *kernel.Table[subtract], sampleBits int) {
		for _, count := range []int{33, 40, 47, 1001} {
			for order := range 33 {
				src, filter := signal(count, sampleBits), signal(order, 15)
				want, got := make([]int32, count), make([]int32, count)
				for name, f := range table.All() {
					f(got, src, filter, 11)
					if name == "plain" {
						copy(want, got)
					} else if !slices.Equal(got, want) {
						t.Errorf("%s: a filter of order %d for %d samples gives a different result", name, order, count)
					}
				}
			}
		}
	}
	compareFilters(subtract16, 16)
	compareFilters(subtract32, 32)
	for _, count := range []int{0, 1, 2, 3, 9, 10, 17, 4096} {
		left, right := signal(count, 29), signal(count, 29)
		for name, f := range sumDifferences.All() {
			if got, want := f(left, right), sumDifferencesPlain(left, right); got != want {
				t.Errorf("%s: the sums for %d samples are %d, want %d", name, count, got, want)
			}
		}
		left = signal(count, 32)
		for name, f := range sumZigzag.All() {
			if got, want := f(left), sumZigzagPlain(left); got != want {
				t.Errorf("%s: the sum for %d samples is %d, want %d", name, count, got, want)
			}
		}
	}
}

// FuzzDecode gives damaged packets to the decoder.
func FuzzDecode(f *testing.F) {
	for _, bits := range []int{16, 24, 32} {
		format := parameters(avutil.SampleS32, 48000, 2, bits)
		packets := codectest.Encode(f, "flac", &format, map[string]string{"strict": "-2", "frame_size": "64"}, music(64, 2, bits, true))
		f.Add(format.Extradata, packets[0].Data)
		f.Add([]byte{}, packets[0].Data)
	}
	f.Fuzz(func(t *testing.T, extradata, data []byte) {
		d, err := newDecoder(&avcodec.Parameters{Type: avcodec.Audio, ID: ID, Extradata: extradata}, avutil.NewOptions(nil))
		if err != nil {
			return
		}
		for range 2 {
			packet := avcodec.Packet{Data: data}
			_ = d.Decode(&packet, func(frame *avutil.Frame) error {
				_, step := frame.SampleFormat.Planes(frame.Layout.Channels)
				step *= frame.SampleFormat.Size()
				if len(frame.Data[0]) < frame.Samples*step {
					t.Errorf("%d samples of %d bytes in %d bytes", frame.Samples, step, len(frame.Data[0]))
				}
				return nil
			})
		}
	})
}

// FuzzRoundTrip encodes all types of samples. The decoder must return the same samples.
func FuzzRoundTrip(f *testing.F) {
	f.Add(music(500, 2, 16, false), 2, 5, false)
	f.Add(music(500, 1, 32, true), 1, 12, true)
	f.Add(testmedia.Noise(900), 3, 7, true)
	f.Fuzz(func(t *testing.T, data []byte, channels, level int, wide bool) {
		if channels < 1 || channels > maxChannels || level < 0 || level >= len(levels) {
			return
		}
		format := parameters(avutil.SampleS16, 44100, channels, 16)
		if wide {
			format = parameters(avutil.SampleS32, 44100, channels, 32)
		}
		_, step := format.SampleFormat.Planes(channels)
		step *= format.SampleFormat.Size()
		if data = data[:len(data)/step*step]; len(data) == 0 {
			return
		}
		options := map[string]string{"compression_level": fmt.Sprint(level), "frame_size": "192", "strict": "-2"}
		packets := codectest.Encode(t, "flac", &format, options, data)
		if got := codectest.Decode(t, &format, packets); !bytes.Equal(got[0], data) {
			t.Errorf("the decoded samples are not the same: %d bytes, want %d", len(got[0]), len(data))
		}
	})
}

// FuzzParser gives damaged streams to the parser.
func FuzzParser(f *testing.F) {
	format := parameters(avutil.SampleS16, 48000, 2, 16)
	var stream []byte
	for _, p := range codectest.Encode(f, "flac", &format, map[string]string{"frame_size": "16"}, music(200, 2, 16, false)) {
		stream = append(stream, p.Data...)
	}
	f.Add(stream, 100)
	f.Add(stream, 1024)
	f.Fuzz(func(t *testing.T, data []byte, block int) {
		if block > 0 && block < 1<<20 {
			size := 0
			for _, frame := range parse(t, avcodec.NewParser(ID), data, block) {
				size += len(frame)
			}
			if size > len(data) {
				t.Errorf("the frames have %d bytes, but the stream has %d", size, len(data))
			}
		}
	})
}

// BenchmarkVersions measures each version of the hot functions for 4096 samples.
func BenchmarkVersions(b *testing.B) {
	const count = 4096
	src := make([]int32, count)
	for i := range src {
		src[i] = int32(i * i % 30011)
	}
	dst, filter := make([]int32, count), slices.Repeat([]int32{1000, -900}, 4)
	for label, table := range map[string]*kernel.Table[subtract]{"subtract16": subtract16, "subtract32": subtract32} {
		for name, f := range table.All() {
			b.Run(label+"/"+name, func(b *testing.B) {
				b.SetBytes(4 * count)
				for b.Loop() {
					f(dst, src, filter, 11)
				}
			})
		}
	}
	for name, f := range sumZigzag.All() {
		b.Run("sumZigzag/"+name, func(b *testing.B) {
			b.SetBytes(4 * count)
			for b.Loop() {
				f(src)
			}
		})
	}
	for name, f := range sumDifferences.All() {
		b.Run("sumDifferences/"+name, func(b *testing.B) {
			b.SetBytes(4 * count)
			for b.Loop() {
				f(src, src)
			}
		})
	}
}

// BenchmarkCodec encodes and decodes one second of music.
func BenchmarkCodec(b *testing.B) {
	for _, bits := range []int{16, 24} {
		format := parameters(avutil.SampleS16, 48000, 2, bits)
		if bits > 16 {
			format.SampleFormat = avutil.SampleS32
		}
		data := music(48000, 2, bits, bits > 16)
		for _, options := range []map[string]string{{"compression_level": "0"}, {}, {"compression_level": "12"}, {"multi_dim_quant": "1"}} {
			b.Run(fmt.Sprintf("%d/encode%v", bits, options), func(b *testing.B) {
				b.SetBytes(int64(len(data)))
				for b.Loop() {
					format := format
					codectest.Encode(b, "flac", &format, options, data)
				}
			})
		}
		stream := format
		packets := codectest.Encode(b, "flac", &stream, nil, data)
		b.Run(fmt.Sprintf("%d/decode", bits), func(b *testing.B) {
			b.SetBytes(int64(len(data)))
			for b.Loop() {
				codectest.Decode(b, &stream, packets)
			}
		})
	}
}
