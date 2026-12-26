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

package dca

import (
	"hash/crc32"
	"maps"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
)

// variants has the options for the tests of the decoder. The checksums have the same order.
var variants = []map[string]string{nil, {"bitexact": "1"}, {"downmix": "stereo"}}

// checksums has the checksum of the samples of 6 frames for each stream and variant. FFmpeg 9.1 gives the same samples.
var checksums = map[string][3]uint32{
	"stereo":            {0x5a062102, 0x211e118b, 0x5a062102},
	"5.1":               {0x34339234, 0x554efeb8, 0x34339234},
	"predictors":        {0x4da33e7, 0xa6cb08d, 0x4da33e7},
	"express stereo":    {0x14f32692, 0x14f32692, 0x14f32692},
	"express 5.1":       {0x6b15be6a, 0x6b15be6a, 0x6b15be6a},
	"express narrow":    {0xa63699e6, 0xa63699e6, 0xa63699e6},
	"express with mix":  {0x6b0b9c6b, 0x6b0b9c6b, 0x6b0b9c6b},
	"lossless stereo":   {0xc34958a, 0xc34958a, 0xc34958a},
	"lossless 192 kHz":  {0x1d08ddb, 0x1d08ddb, 0x1d08ddb},
	"lossless 7.1":      {0xdeaaeb56, 0xdeaaeb56, 0x9fb8bb1e},
	"core and lossless": {0xc6be5f7d, 0xc6be5f7d, 0xc6be5f7d},
}

// decode returns the checksum of the decoded samples and the format of the last frame.
//
// Parameters:
//   - tb: the test.
//   - options: the options of the decoder.
//   - packets: the packets.
func decode(tb testing.TB, options map[string]string, packets [][]byte) (sum uint32, last avutil.Frame) {
	tb.Helper()
	d, err := newDecoder(&avcodec.Parameters{}, avutil.NewOptions(maps.Clone(options)))
	if err != nil {
		tb.Fatal(err)
	}
	for i, packet := range packets {
		err := d.Decode(&avcodec.Packet{Data: packet}, func(f *avutil.Frame) error {
			for _, plane := range f.Data {
				sum = crc32.Update(sum, crc32.IEEETable, plane[:f.Samples*f.SampleFormat.Size()])
			}
			last = avutil.Frame{Samples: f.Samples, SampleRate: f.SampleRate, Layout: f.Layout}
			last.SampleFormat, last.SideData = f.SampleFormat, f.SideData
			return nil
		})
		if err != nil {
			tb.Fatalf("packet %d: %v", i, err)
		}
	}
	return sum, last
}

// TestDecode compares the samples of all types of streams with those of FFmpeg.
func TestDecode(t *testing.T) {
	for _, s := range testStreams {
		packets := s.frames(6)
		for i, options := range variants {
			got, last := decode(t, options, packets)
			if want := checksums[s.name][i]; got != want {
				t.Errorf("%s, %v: the checksum is %#x, not %#x (%d samples, %s, %d Hz)",
					s.name, options, got, want, last.Samples, last.Layout, last.SampleRate)
			}
		}
	}
}

// pack14 converts a core frame to words with 14 bits, as on a CD.
//
// Parameters:
//   - frame: the frame.
func pack14(frame []byte) (packed []byte) {
	value, count := uint32(0), 0
	for _, b := range append(slices.Clone(frame), 0, 0) {
		value, count = value<<8|uint32(b), count+8
		if count >= 14 {
			count -= 14
			word := uint16(int16(value>>count<<2) >> 2) // The highest bits repeat the sign.
			packed = append(packed, byte(word>>8), byte(word))
		}
	}
	return packed
}

// swap exchanges the bytes of each word.
//
// Parameters:
//   - data: the words.
func swap(data []byte) []byte {
	data = slices.Clone(data)
	for i := 0; i+1 < len(data); i += 2 {
		data[i], data[i+1] = data[i+1], data[i]
	}
	return data
}

// TestOrders decodes frames in all orders of the bits.
func TestOrders(t *testing.T) {
	packets := testStreams[0].frames(3)
	want, _ := decode(t, nil, packets)
	for name, convert := range map[string]func([]byte) []byte{
		"little-endian": swap, "14 bits": pack14, "14 bits, little-endian": func(b []byte) []byte { return swap(pack14(b)) },
	} {
		var other [][]byte
		for _, p := range packets {
			other = append(other, convert(p))
		}
		if got, _ := decode(t, nil, other); got != want {
			t.Errorf("%s: the checksum is %#x, not %#x", name, got, want)
		}
	}
}

// TestParser divides a stream into packets.
func TestParser(t *testing.T) {
	for _, s := range testStreams {
		frames := s.frames(5)
		stream := slices.Concat(frames...)
		for _, block := range []int{100, 7777, len(stream)} {
			packets := codectest.Parse(t, avcodec.DTS, stream, block)
			if len(packets) != len(frames) || !slices.Equal(slices.Concat(packets...), stream) {
				t.Errorf("%s: %d packets for %d frames", s.name, len(packets), len(frames))
			}
		}
	}
}

// TestCoreFilter removes the extension substream.
func TestCoreFilter(t *testing.T) {
	packets := testStreams[len(testStreams)-1].frames(1)
	core := coreFrames(1, avutil.Stereo, map[string]string{"b": "768000"})
	if want, _ := decode(t, nil, core); want == 0 {
		t.Error("no samples")
	} else if got, _ := decode(t, map[string]string{"core_only": "1"}, packets); got != want {
		t.Errorf("the checksum of the core is %#x, not %#x", got, want)
	}
	k, err := avcodec.BitstreamFilterByName("dca_core")
	if err != nil {
		t.Fatal(err)
	}
	f, err := k.New(&avcodec.BitstreamFormat{}, avutil.NewOptions(nil))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Filter(&avcodec.Packet{Data: packets[0]}, func(p *avcodec.Packet) error {
		if !slices.Equal(p.Data, core[0]) {
			t.Errorf("the core has %d bytes, not %d", len(p.Data), len(core[0]))
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

// FuzzParser gives damaged streams to the parser.
func FuzzParser(f *testing.F) {
	f.Add(slices.Concat(testStreams[len(testStreams)-1].frames(1)[0], make([]byte, 50), testStreams[0].frames(1)[0]), 100)
	f.Fuzz(func(t *testing.T, data []byte, block int) {
		if block <= 0 {
			return
		}
		size := 0
		for _, packet := range codectest.Parse(t, avcodec.DTS, data, block) {
			size += len(packet)
		}
		if size > len(data) {
			t.Errorf("the packets have %d bytes, but the stream has %d", size, len(data))
		}
	})
}

// FuzzDecode gives damaged packets to the decoder.
func FuzzDecode(f *testing.F) {
	for _, s := range testStreams {
		f.Add(s.frames(1)[0])
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, options := range variants {
			d, err := newDecoder(&avcodec.Parameters{}, avutil.NewOptions(maps.Clone(options)))
			if err != nil {
				t.Fatal(err)
			}
			for range 2 {
				_ = d.Decode(&avcodec.Packet{Data: data}, func(frame *avutil.Frame) error {
					if frame.Samples == 0 || len(frame.Data) < frame.Layout.Channels {
						t.Errorf("%d samples in %d channels", frame.Samples, frame.Layout.Channels)
					}
					return nil
				})
			}
		}
	})
}

// encoderTests has the formats and the options for the tests of the encoder. FFmpeg 9.1 makes the same packets.
var encoderTests = []struct {
	layout, rate int // The first one is an index in encoderLayouts.
	options      map[string]string
	checksum     uint32
}{
	{0, 8000, map[string]string{"b": "64000"}, 0x96adeaa6},
	{1, 44100, nil, 0x4a595337},
	{1, 24000, map[string]string{"b": "192000", "dca_adpcm": "1"}, 0xe8bb8004},
	{2, 48000, map[string]string{"b": "1024000"}, 0xe5e7e122},
	{3, 32000, map[string]string{"b": "640000", "dca_adpcm": "1"}, 0xe83c4878},
	{4, 48000, map[string]string{"b": "754500"}, 0x1272fd5c},
	{4, 48000, map[string]string{"b": "3840000"}, 0xef1a037},
}

// TestEncode compares the packets with those of FFmpeg, and compares the decoded samples with the input.
func TestEncode(t *testing.T) {
	const count = 10
	for i, test := range encoderTests {
		layout := encoderLayouts[test.layout]
		format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleS32, SampleRate: test.rate, Layout: layout}
		var samples []int32
		r := rand.New(rand.NewPCG(1, 2))
		for j := range count {
			samples = append(samples, testSignal(layout.Channels, j*encoderSamples, r)...)
		}
		packets := codectest.Encode(t, "dca", format, withStrict(test.options), avutil.Bytes(samples))
		var data [][]byte
		for _, p := range packets {
			data = append(data, p.Data)
			if h, err := ParseHeader(p.Data); err != nil || h.SampleRate != test.rate || h.FrameSize != len(p.Data) {
				t.Fatalf("test %d: %+v, %v", i, h, err)
			}
		}
		if got := crc32.ChecksumIEEE(slices.Concat(data...)); got != test.checksum || len(data) != count {
			t.Errorf("test %d: the checksum of %d packets is %#x, not %#x", i, len(data), got, test.checksum)
		}

		// The filters have a delay of 512 samples in total.
		const delay = encoderSamples
		var noise, energy float64
		for c, plane := range codectest.Decode(t, format, packets) {
			if c == arrangements[layout.Channels].low {
				continue // This channel has only the low frequencies.
			}
			for j, v := range avutil.View[float32](plane)[delay:] {
				want := float64(samples[j*layout.Channels+c]) / (1 << 31)
				noise += math.Pow(want-float64(v), 2)
				energy += want * want
			}
		}
		if ratio := 10 * math.Log10(energy/noise); ratio < 15 {
			t.Errorf("test %d: the ratio of the signal to the noise is %.1f dB", i, ratio)
		}
	}
}

// withStrict adds the option for experimental encoders.
//
// Parameters:
//   - options: the other options.
func withStrict(options map[string]string) map[string]string {
	all := map[string]string{"strict": "experimental"}
	maps.Copy(all, options)
	return all
}

// TestEncoderErrors examines formats and bit rates that are not possible.
func TestEncoderErrors(t *testing.T) {
	for _, test := range []struct {
		rate    int
		layout  avutil.ChannelLayout
		bitRate string
	}{
		{48000, avutil.LayoutFromMask(7), "768000"}, {96000, avutil.Stereo, "768000"}, {48000, avutil.Stereo, "20000"},
		{48000, encoderLayouts[4], "128000"}, {8000, avutil.Stereo, "3840000"},
	} {
		format := &avcodec.Parameters{SampleFormat: avutil.SampleS32, SampleRate: test.rate, Layout: test.layout}
		if _, err := newEncoder(format, avutil.NewOptions(map[string]string{"b": test.bitRate})); err == nil {
			t.Errorf("no error for %+v", test)
		}
	}
}

// BenchmarkDecode measures the decoder.
func BenchmarkDecode(b *testing.B) {
	for _, s := range testStreams {
		b.Run(s.name, func(b *testing.B) {
			packets := s.frames(4)
			d, err := newDecoder(&avcodec.Parameters{}, avutil.NewOptions(nil))
			if err != nil {
				b.Fatal(err)
			}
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

// BenchmarkEncode measures the encoder.
func BenchmarkEncode(b *testing.B) {
	for name, options := range map[string]map[string]string{"usual": nil, "predictors": {"dca_adpcm": "1"}} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				coreFrames(20, encoderLayouts[4], options)
			}
		})
	}
}

// TestKernels compares the vector code with the plain code.
//
// Parameters:
//   - t: the test.
func TestKernels(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	tables := encoderTable()
	// integer returns a random number with a random size.
	integer := func() int32 { return int32(r.Uint32()) >> r.IntN(32) }
	for range 200 {
		n := []int{32, 64}[r.IntN(2)]
		floatSums, floatWindow, floatBlock := make([]float32, 2*n), make([]float32, 2*n), make([]float32, n)
		sums, window, block := make([]int64, 2*n), make([]int32, 2*n), make([]int32, n)
		for i := range sums {
			floatSums[i], floatWindow[i], floatBlock[i%n] = r.Float32()-0.5, r.Float32()-0.5, r.Float32()-0.5
			sums[i], window[i], block[i%n] = int64(r.Uint64())>>2, integer(), integer()
		}
		wantFloats := slices.Clone(floatSums)
		accumulatePlain(wantFloats, floatWindow, floatBlock)
		for name, f := range accumulate.All() {
			got := slices.Clone(floatSums)
			if f(got, floatWindow, floatBlock); !slices.Equal(got, wantFloats) {
				t.Fatalf("accumulate, %s: %v, not %v", name, got, wantFloats)
			}
		}
		wantSums := slices.Clone(sums)
		accumulateFixedPlain(wantSums, window, block)
		for name, f := range accumulateFixed.All() {
			got := slices.Clone(sums)
			if f(got, window, block); !slices.Equal(got, wantSums) {
				t.Fatalf("accumulateFixed, %s: %v, not %v", name, got, wantSums)
			}
		}

		var start, wantFold [64]int32
		var samples, factors [512]int32
		for i := range samples {
			start[i%64], samples[i], factors[i] = integer(), integer(), integer()
		}
		samples[0], factors[0] = math.MinInt32, math.MinInt32
		wantFold = start
		foldWindowPlain(&wantFold, &samples, &factors)
		for name, f := range foldWindow.All() {
			got := start
			if f(&got, &samples, &factors); got != wantFold {
				t.Fatalf("foldWindow, %s: %v, not %v", name, got, wantFold)
			}
		}
		a, b := (*[coreSubbands]int32)(samples[:]), (*[coreSubbands]int32)(factors[:])
		for name, f := range sumProducts.All() {
			if got, want := f(a, b), sumProductsPlain(a, b); got != want {
				t.Fatalf("sumProducts, %s: %d, not %d", name, got, want)
			}
		}

		levels, added := make([]int16, r.IntN(257)), make([]int16, 256)
		for i := range added {
			added[i] = int16(-r.IntN(2048))
			if i < len(levels) {
				levels[i] = added[i] + int16(r.IntN(600)-300)
			}
		}
		gain := int16(-r.IntN(200))
		wantLevels := slices.Clone(levels)
		addLevelsPlain(wantLevels, added, gain, &tables.additions)
		for name, f := range addLevels.All() {
			got := slices.Clone(levels)
			if f(got, added, gain, &tables.additions); !slices.Equal(got, wantLevels) {
				t.Fatalf("addLevels, %s: %v, not %v", name, got, wantLevels)
			}
		}

		var signal [historySize + encoderBlocks]int32
		limit := int32(1) << r.IntN(12)
		for i := range signal {
			signal[i] = r.Int32N(2*limit) - limit
		}
		c := newCorrelations(&signal)
		want := nearestPredictorPlain(&c, searchTable())
		for name, f := range nearestPredictor.All() {
			if got := f(&c, searchTable()); got != want {
				t.Fatalf("nearestPredictor, %s: %d, not %d", name, got, want)
			}
		}
	}
}
