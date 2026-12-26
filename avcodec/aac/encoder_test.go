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
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// encoderInput returns the parameters and the samples for the encoder.
//
// Parameters:
//   - tb: the test.
//   - layout: the name of the layout.
//   - rate: the sample rate.
func encoderInput(tb testing.TB, layout string, rate int) (*avcodec.Parameters, [][]byte) {
	tb.Helper()
	l, err := avutil.ParseLayout(layout)
	if err != nil {
		tb.Fatal(err)
	}
	packed := testmedia.Audio(rate, l.Channels)
	planes := make([][]byte, l.Channels)
	for i := 0; i+1 < len(packed); i += 2 {
		v, plane := int16(binary.LittleEndian.Uint16(packed[i:])), &planes[i/2%l.Channels]
		*plane = binary.LittleEndian.AppendUint32(*plane, math.Float32bits(float32(v)/(1<<15)))
	}
	return &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: l}, planes
}

// addAttacks makes the samples quiet between short loud parts. Then, the encoder uses short windows.
//
// Parameters:
//   - planes: the samples.
func addAttacks(planes [][]byte) {
	for _, plane := range planes {
		samples := avutil.View[float32](plane)
		for i := range samples {
			samples[i] *= float32(math.Exp(-float64(i%7000) / 300))
		}
	}
}

// TestEncode compares the packets with those of FFmpeg and decodes them.
func TestEncode(t *testing.T) {
	for _, test := range []struct {
		layout     string
		rate       int
		hasAttacks bool
		options    string
		checksum   uint32
	}{
		{"stereo", 48000, false, "", 0x18762ef7},
		{"stereo", 44100, true, "", 0x9086dcec},
		{"5.1", 48000, false, "aac_rc=abr b=256000", 0xe10bd606},
		{"mono", 22050, true, "b=20000", 0xc9036039},
		{"stereo", 44100, true, "q=1.5", 0x5a0c8bd9},
		{"stereo", 44100, false, "bt=0 b=96000 aac_nmr_speed=3", 0x2c5e8691},
		{"stereo", 48000, true, "aac_coder=twoloop", 0xc4ce529d},
		{"4.0", 32000, false, "aac_coder=twoloop q=0.8", 0x741f5b54},
		{"stereo", 44100, false, "aac_coder=twoloop b=48000", 0x2dd18be},
		{"stereo", 48000, true, "aac_coder=fast", 0x9df102cb},
		{"7.1", 48000, true, "aac_coder=fast aac_pce=1", 0xd356d68c},
		{"stereo", 96000, false, "aac_coder=fast aac_ms=1 aac_is=0 aac_pns=0 aac_tns=0 cutoff=15000", 0x219d02ec},
	} {
		format, planes := encoderInput(t, test.layout, test.rate)
		if test.hasAttacks {
			addAttacks(planes)
		}
		options := map[string]string{"bitexact": "1"}
		for _, option := range strings.Fields(test.options) {
			name, value, _ := strings.Cut(option, "=")
			options[name] = value
		}
		packets := codectest.Encode(t, "aac", format, options, planes...)
		var stream []byte
		for i, p := range packets {
			stream = append(stream, p.Data...)
			if p.PTS != int64(i-1)*1024 {
				t.Errorf("%+v: the time of packet %d is %d", test, i, p.PTS)
			}
		}
		if got := crc32.ChecksumIEEE(stream); got != test.checksum {
			t.Errorf("%+v: the checksum is %#x", test, got)
		}
		decoded := codectest.Decode(t, format, packets)
		if len(decoded) != len(planes) {
			t.Fatalf("%+v: got %d channels", test, len(decoded))
		}
		for i, plane := range decoded {
			// The LFE channel keeps only the lowest frequencies.
			if format.Layout.List()[i].String() == "LFE" {
				continue
			}
			if v := similarity(avutil.View[float32](plane), avutil.View[float32](planes[i])); !(v > 0.7) {
				t.Errorf("%+v: channel %d is not similar to the input: %g", test, i, v)
			}
		}
	}
}

// TestEncoderLayouts encodes a different frequency in each channel of all layouts and examines the channels of the decoder.
func TestEncoderLayouts(t *testing.T) {
	layouts := make(map[string]bool)
	for name := range usualPlans {
		layouts[name] = true
	}
	for name := range programPlans {
		layouts[name] = true
	}
	for name := range layouts {
		layout, err := avutil.ParseLayout(name)
		if err != nil {
			// A name such as "4 channels (FL+FR+LFE+BC)" is not a name for the parser. The part between the brackets is.
			_, name, _ = strings.Cut(strings.TrimSuffix(name, ")"), "(")
			if layout, err = avutil.ParseLayout(name); err != nil {
				t.Fatal(err)
			}
		}
		const rate, size = 48000, 8192
		planes := make([][]byte, layout.Channels)
		frequency := func(channel int) float64 { return float64(channel+1) * 1.5 * rate / size } // Also for the low frequencies.
		for c := range planes {
			for i := range size {
				v := float32(0.5 * math.Sin(2*math.Pi*frequency(c)*float64(i)/rate))
				planes[c] = binary.LittleEndian.AppendUint32(planes[c], math.Float32bits(v))
			}
		}
		format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: layout}
		packets := codectest.Encode(t, "aac", format, map[string]string{"b": "6000000"}, planes...)

		// As in FFmpeg, the decoder can put the channels of a program in a different sequence. Thus, find each channel of the input.
		found := make([]int, layout.Channels)
		for _, plane := range codectest.Decode(t, format, packets) {
			for c := range planes {
				if similarity(avutil.View[float32](plane)[:size-2048], avutil.View[float32](planes[c])) > 0.9 {
					found[c]++
				}
			}
		}
		if !slices.Equal(found, slices.Repeat([]int{1}, layout.Channels)) {
			t.Errorf("%s: the number of times that the decoder gave each channel: %v", name, found)
		}
	}
}

// similarity returns 1 if two signals have the same shape, and 0 if they have no relation.
//
// Parameters:
//   - a, b: the samples. b can be longer than a.
func similarity(a, b []float32) float64 {
	var product, first, second float64
	for i, v := range a {
		product += float64(v) * float64(b[i])
		first += float64(v) * float64(v)
		second += float64(b[i]) * float64(b[i])
	}
	return product / math.Sqrt(first*second)
}

// TestEncoderErrors examines formats and options that are not possible.
func TestEncoderErrors(t *testing.T) {
	for _, test := range []struct {
		layout, option, value string
		rate                  int
		message               string
	}{
		{"stereo", "b", "64000", 44000, "sample rate"},
		{"cube", "b", "64000", 48000, "channel layout"},
		{"stereo", "profile", "aac_he", 48000, "profile"},
		{"stereo", "aac_coder", "slow", 48000, "aac_coder"},
		{"stereo", "aac_nmr_speed", "5", 48000, "aac_nmr_speed"},
	} {
		layout, err := avutil.ParseLayout(test.layout)
		if err != nil {
			t.Fatal(err)
		}
		format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: test.rate, Layout: layout}
		_, err = newEncoder(format, avutil.NewOptions(map[string]string{test.option: test.value}))
		if err == nil || !strings.Contains(err.Error(), test.message) {
			t.Errorf("%+v: %v", test, err)
		}
	}
	// The encoder must also reject numbers that are too large.
	for _, v := range []float64{math.NaN(), math.Inf(1), 1e30} {
		format, planes := encoderInput(t, "mono", 48000)
		avutil.View[float32](planes[0])[3000] = float32(v)
		encode, _ := codectest.OpenEncoder(t, "aac", format, nil)
		frame := &avutil.Frame{
			SampleFormat: format.SampleFormat, SampleRate: 48000, Layout: format.Layout, Samples: len(planes[0]) / 4, Data: planes,
		}
		if err := encode(frame); err == nil {
			t.Errorf("got no error for a sample with the value %g", v)
		}
	}
}

// TestSmallBitRate makes sure that the encoder ends if a frame cannot be as small as the user wants.
func TestSmallBitRate(t *testing.T) {
	for _, coder := range []string{"fast", "twoloop", "nmr"} {
		format, planes := encoderInput(t, "stereo", 48000)
		planes[0], planes[1] = planes[0][:4*4096], planes[1][:4*4096]
		options := map[string]string{"aac_coder": coder, "b": "300", "bt": "0"}
		if packets := codectest.Encode(t, "aac", format, options, planes...); len(packets) != 5 {
			t.Errorf("%s: got %d packets", coder, len(packets))
		}
	}
}

// TestEncoderKernels compares the vector versions with the plain versions.
func TestEncoderKernels(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for range 200 {
		var input, want, got [maxBandWidth]float32
		var wantInts, gotInts [maxBandWidth]int32
		for i := range input {
			input[i] = float32(math.Ldexp(r.Float64()*2-1, r.IntN(50)-30))
		}
		n := 4 * (1 + r.IntN(maxBandWidth/4))
		toPowersPlain(want[:n], input[:n])
		for name, f := range toPowers.All() {
			if f(got[:n], input[:n]); got != want {
				t.Fatalf("toPowers, %s: %v, not %v", name, got, want)
			}
		}
		gain, limit := float32(math.Ldexp(1, r.IntN(40)-20)), 1+r.IntN(16)
		quantizePlain(wantInts[:n], want[:n], gain, usualRounding, limit)
		for name, f := range quantize.All() {
			if f(gotInts[:n], want[:n], gain, usualRounding, limit); gotInts != wantInts {
				t.Fatalf("quantize, %s: %v, not %v", name, gotInts, wantInts)
			}
		}

		// Small integers give many paths with equal costs. The first one must win.
		random := func(n int) []float32 {
			v := make([]float32, n)
			for i := range v {
				v[i] = float32(r.IntN(5))
				if r.IntN(4) == 0 {
					v[i] = float32(math.Inf(1))
				}
			}
			return v
		}
		count, previous, edges := 8*(1+r.IntN(candidates/8)), random(1+r.IntN(candidates)), random(edgeCount)
		node := random(count)
		costs, origins := make([]float32, count), make([]uint8, count)
		followPathPlain(costs, origins, previous, node, edges)
		for name, f := range followPath.All() {
			gotCosts, gotOrigins := make([]float32, count), make([]uint8, count)
			f(gotCosts, gotOrigins, previous, node, edges)
			if !slices.Equal(gotCosts, costs) || !slices.Equal(gotOrigins, origins) {
				t.Fatalf("followPath, %s: %v %v, not %v %v", name, gotCosts, gotOrigins, costs, origins)
			}
		}
	}
}

// TestAverageControl makes sure that the control of the average bit rate gets near the correct size of the frames.
func TestAverageControl(t *testing.T) {
	r := &ratioCoder{e: &encoder{channels: 2, bitRate: 128000, sampleRate: 48000, isAverage: true}, frameBits: 2730}
	size := func(target float32) int { return int(3500 * math.Exp2(-0.2*float64(target))) }
	for r.e.frame = 1; r.e.frame < 6000; r.e.frame++ {
		r.startFrame(false)
		r.e.lastBits = size(r.average.target)
	}
	if ratio := float64(r.e.lastBits) / float64(r.frameBits); ratio < 0.97 || ratio > 1.03 {
		t.Errorf("the ratio of the size is %g", ratio)
	}
}

// BenchmarkEncode measures the encoder with each search method.
func BenchmarkEncode(b *testing.B) {
	for _, coder := range []string{"fast", "twoloop", "nmr"} {
		b.Run(coder, func(b *testing.B) {
			format, planes := encoderInput(b, "stereo", 48000)
			b.SetBytes(int64(len(planes[0]) * len(planes)))
			for b.Loop() {
				codectest.Encode(b, "aac", new(*format), map[string]string{"aac_coder": coder, "bitexact": "1"}, planes...)
			}
		})
	}
}
