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
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// encoderTests contains the formats and the options for the tests. FFmpeg 9.1 makes the same streams.
var encoderTests = []struct {
	name, layout string
	rate         int
	options      map[string]string
	checksum     uint32
}{
	{"ac3", "stereo", 48000, nil, 0x74afd003},
	{"ac3", "5.1", 44100, map[string]string{"dmix_mode": "ltrt", "dsurex_mode": "on", "cpl_start_band": "3"}, 0x5a83ee0a},
	{"ac3", "mono", 32000, map[string]string{"cutoff": "9000", "copyright": "1"}, 0x60fbd31f},
	{"ac3_fixed", "stereo", 44100, map[string]string{"b": "128000"}, 0xf3c81c5a},
	{"ac3_fixed", "5.1", 48000, nil, 0x150000b2},
	{"ac3_fixed", "4.0", 48000, map[string]string{"channel_coupling": "0", "mixing_level": "90"}, 0xea4b6f7c},
	{"eac3", "stereo", 48000, map[string]string{"b": "96000", "dsur_mode": "on"}, 0x253b703a},
	{"eac3", "5.1", 48000, map[string]string{"loro_cmixlev": "0.5"}, 0x5e43ae49},
	{"eac3", "3.0", 44100, map[string]string{"b": "2000000"}, 0xe35ae98a},
}

// testFormat returns the parameters and the samples for an encoder.
//
// Parameters:
//   - tb: the test.
//   - encoder: the name of the encoder.
//   - layout: the name of the layout.
//   - rate: the sample rate.
func testFormat(tb testing.TB, encoder, layout string, rate int) (*avcodec.Parameters, [][]byte) {
	tb.Helper()
	l, err := avutil.ParseLayout(layout)
	if err != nil {
		tb.Fatal(err)
	}
	packed := testmedia.Audio(rate, l.Channels)
	packed = packed[:len(packed)/4]
	planes := make([][]byte, l.Channels)
	format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: l}
	if encoder == "ac3_fixed" {
		format.SampleFormat = avutil.SampleS32Planar
	}
	for i := 0; i+1 < len(packed); i += 2 {
		v, plane := int16(binary.LittleEndian.Uint16(packed[i:])), &planes[i/2%l.Channels]
		if encoder == "ac3_fixed" {
			*plane = binary.LittleEndian.AppendUint32(*plane, uint32(v)<<16)
		} else {
			*plane = binary.LittleEndian.AppendUint32(*plane, math.Float32bits(float32(v)/(1<<15)))
		}
	}
	return format, planes
}

// TestEncode compares the packets with those of FFmpeg, examines the headers, and decodes the packets.
func TestEncode(t *testing.T) {
	for _, test := range encoderTests {
		format, planes := testFormat(t, test.name, test.layout, test.rate)
		packets := codectest.Encode(t, test.name, format, test.options, planes...)
		var stream []byte
		for i, p := range packets {
			stream = append(stream, p.Data...)
			h, err := ParseHeader(p.Data)
			if err != nil || h.FrameSize != len(p.Data) || h.SampleRate != test.rate || h.Channels != len(planes) || !CheckFrame(p.Data) {
				t.Fatalf("%s %s: packet %d with %d bytes: %+v, %v", test.name, test.layout, i, len(p.Data), h, err)
			}
			if got := h.Blocks * blockSize; got != format.FrameSize || p.PTS != int64(i*got-blockSize) {
				t.Errorf("%s %s: packet %d has %d samples at %d", test.name, test.layout, i, got, p.PTS)
			}
		}
		if got := crc32.ChecksumIEEE(stream); got != test.checksum {
			t.Errorf("%s %s: the checksum is %#x, not %#x", test.name, test.layout, got, test.checksum)
		}
		// The energy of the decoded samples must be almost the same.
		var want, got float64
		for i, plane := range codectest.Decode(t, format, packets) {
			for _, v := range avutil.View[float32](plane) {
				got += float64(v) * float64(v)
			}
			if test.name == "ac3_fixed" {
				for _, v := range avutil.View[int32](planes[i]) {
					want += math.Pow(float64(v)/(1<<31), 2)
				}
				continue
			}
			for _, v := range avutil.View[float32](planes[i]) {
				want += float64(v) * float64(v)
			}
		}
		if ratio := got / want; ratio < 0.8 || ratio > 1.1 {
			t.Errorf("%s %s: the ratio of the energies is %g", test.name, test.layout, ratio)
		}
	}
}

// TestEncoderOptions examines the errors and the warnings for options that do not agree with the audio.
func TestEncoderOptions(t *testing.T) {
	for _, test := range []struct {
		name, layout string
		options      map[string]string
		message      string // A part of the error.
		warnings     int
	}{
		{"ac3", "stereo", map[string]string{"room_type": "small"}, "mixing_level must be set", 0},
		{"ac3", "stereo", map[string]string{"mixing_level": "70"}, "invalid mixing level", 0},
		{"ac3", "stereo", map[string]string{"audio_service_type": "vo"}, "invalid audio service type", 0},
		{"ac3", "mono", map[string]string{"audio_service_type": "ka"}, "invalid audio service type", 0},
		{"ac3", "5.1", map[string]string{"center_mixlev": "0.9"}, "", 1},
		{"ac3", "5.1", map[string]string{"ltrt_surmixlev": "1.0", "surround_mixlev": "0.5"}, "", 1},
		{"eac3", "stereo", map[string]string{"b": "400"}, "invalid bit rate", 0},
		{"eac3", "stereo", map[string]string{"center_mixlev": "0.5"}, "center_mixlev not found", 0},
		{"eac3", "stereo", map[string]string{"room_type": "huge"}, "room_type", 0},
	} {
		format, _ := testFormat(t, test.name, test.layout, 48000)
		d, err := avcodec.EncoderByName(test.name)
		if err != nil {
			t.Fatal(err)
		}
		options := avutil.NewOptions(test.options)
		_, err = avcodec.OpenEncoder(d, format, avutil.Rational{Num: 1, Den: 48000}, options)
		if (err != nil) != (test.message != "") || err != nil && !strings.Contains(err.Error(), test.message) {
			t.Errorf("%s %v: %v", test.name, test.options, err)
		}
		if len(options.Warnings) != test.warnings {
			t.Errorf("%s %v: the warnings are %q", test.name, test.options, options.Warnings)
		}
	}
}

// TestSmallFrames makes sure that the encoder reports a frame that has no space for the audio.
func TestSmallFrames(t *testing.T) {
	format, planes := testFormat(t, "ac3", "5.1", 48000)
	encode, _ := codectest.OpenEncoder(t, "ac3", format, map[string]string{"b": "32000", "channel_coupling": "0", "cutoff": "20000"})
	frame := &avutil.Frame{SampleFormat: format.SampleFormat, SampleRate: 48000, Layout: format.Layout, Samples: len(planes[0]) / 4, Data: planes}
	if err := encode(frame); err == nil {
		t.Error("got no error")
	}
}

// TestKernels compares the vector versions with the plain versions. The numbers include some that are too large.
func TestKernels(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 100 {
		var floats [blockSize]float32
		var integers, wantFixed, gotFixed [blockSize]int32
		var a, b, want, got [blockSize]uint8
		for i := range floats {
			floats[i] = float32(math.Ldexp(r.Float64()*2-1, r.IntN(34)-24))
			integers[i] = int32(r.Uint32()) >> r.IntN(32)
			a[i], b[i] = uint8(r.IntN(25)), uint8(r.Uint32())
		}
		copy(integers[:], []int32{0, 1, -1, math.MinInt32, math.MaxInt32, 1<<24 - 1, 1 << 24, 1<<25 - 1})
		n := blockSize - r.IntN(40)
		toFixedPlain(wantFixed[:n], floats[:n])
		for name, f := range toFixed.All() {
			if f(gotFixed[:n], floats[:n]); gotFixed != wantFixed {
				t.Fatalf("toFixed, %s: %v, not %v", name, gotFixed, wantFixed)
			}
		}
		extractExponentsPlain(want[:n], integers[:n])
		for name, f := range extractExponents.All() {
			if f(got[:n], integers[:n]); got != want {
				t.Fatalf("extractExponents, %s: %v, not %v", name, got, want)
			}
		}
		for name, f := range difference.All() {
			if sum := f(&a, &b); sum != differencePlain(&a, &b) {
				t.Fatalf("difference, %s: %d", name, sum)
			}
		}
		want = a
		minimumPlain(&want, &b)
		for name, f := range minimum.All() {
			got = a
			if f(&got, &b); got != want {
				t.Fatalf("minimum, %s: %v, not %v", name, got, want)
			}
		}
	}
}

// BenchmarkEncode measures the encoders with audio of 5.1 channels.
func BenchmarkEncode(b *testing.B) {
	for _, name := range []string{"ac3", "ac3_fixed", "eac3"} {
		b.Run(name, func(b *testing.B) {
			format, planes := testFormat(b, name, "5.1", 48000)
			b.SetBytes(int64(len(planes) * len(planes[0])))
			for b.Loop() {
				codectest.Encode(b, name, new(*format), nil, planes...)
			}
		})
	}
}
