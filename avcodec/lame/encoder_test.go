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

package lame

import (
	"fmt"
	"hash/crc32"
	"math"
	"slices"
	"strings"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// encoderTests contains the tests for the encoder. FFmpeg 9.1 with LAME 3.100 makes the same streams.
var encoderTests = []struct {
	rate, channels int
	format         avutil.SampleFormat
	options        string
	checksum       uint32
}{
	{44100, 2, avutil.SampleS16Planar, "b 128000", 0x910f72e2},
	{44100, 1, avutil.SampleFloatPlanar, "b 320000 compression_level 0", 0x3a202ffa},
	{48000, 2, avutil.SampleS32Planar, "b 96000 joint_stereo 0 compression_level 2 reservoir 0", 0x62d5e0c8},
	{32000, 2, avutil.SampleS16Planar, "b 112000 abr 1 copyright 1 original 0", 0xeea868ee},
	{8000, 2, avutil.SampleS16Planar, "b 64000 abr 1 compression_level 5", 0xc9f460ab},
	{11025, 1, avutil.SampleS16Planar, "", 0x1f48c2ac},
	{12000, 2, avutil.SampleS16Planar, "q 0", 0xd4774ea7},
	{44100, 2, avutil.SampleFloatPlanar, "q 0.5 strict strict", 0x9b9d6e09},
	{48000, 2, avutil.SampleS16Planar, "q 2", 0xa94f8c07},
	{48000, 1, avutil.SampleS16Planar, "q 5.7 compression_level 7 cutoff 9000", 0x60ae5b87},
	{16000, 2, avutil.SampleS16Planar, "q 9.9 joint_stereo 0", 0x7869250e},
	{22050, 2, avutil.SampleS16Planar, "b 64000 compression_level 9", 0x103eb9de},
	{24000, 1, avutil.SampleS16Planar, "b 40000 compression_level 1", 0x4bb8f84a},
}

// encoderInput returns the parameters and the samples for the encoder.
//
// Parameters:
//   - rate: the sample rate.
//   - channels: the number of channels.
//   - format: the sample format.
func encoderInput(rate, channels int, format avutil.SampleFormat) (*avcodec.Parameters, [][]byte) {
	planes := make([][]byte, channels)
	samples := avutil.View[int16](testmedia.Audio(rate, channels))
	for i := range planes {
		planes[i] = make([]byte, len(samples)/channels*format.Size())
		for j := range len(samples) / channels {
			switch v := samples[j*channels+i]; format {
			case avutil.SampleS16Planar:
				avutil.View[int16](planes[i])[j] = v
			case avutil.SampleS32Planar:
				avutil.View[int32](planes[i])[j] = int32(v) << 16
			default:
				avutil.View[float32](planes[i])[j] = float32(v) / (1 << 15)
			}
		}
	}
	return &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: format, SampleRate: rate, Layout: avutil.DefaultLayout(channels)}, planes
}

// optionsOf converts a list of names and values to options.
//
// Parameters:
//   - list: the names and the values.
func optionsOf(list string) map[string]string {
	options := map[string]string{}
	for pair := range slices.Chunk(strings.Fields(list), 2) {
		options[pair[0]] = pair[1]
	}
	return options
}

// TestEncode compares the packets with those of FFmpeg, and decodes them.
func TestEncode(t *testing.T) {
	for _, test := range encoderTests {
		t.Run(fmt.Sprintf("%d/%d/%s", test.rate, test.channels, test.options), func(t *testing.T) {
			t.Parallel()
			format, planes := encoderInput(test.rate, test.channels, test.format)
			packets := codectest.Encode(t, "libmp3lame", format, optionsOf(test.options), planes...)
			checksum := uint32(0)
			for i, p := range packets {
				checksum = crc32.Update(checksum, crc32.IEEETable, p.Data)
				if want := int64(i*format.FrameSize - format.InitialPadding); p.PTS != want {
					t.Errorf("packet %d has the time %d, not %d", i, p.PTS, want)
				}
			}
			if checksum != test.checksum {
				t.Errorf("the checksum is %#x", checksum)
			}
		})
	}
}

// TestUnusualSamples encodes samples that are very large or not numbers.
func TestUnusualSamples(t *testing.T) {
	for _, options := range []string{"b 128000", "b 128000 abr 1", "q 0", "q 4 compression_level 7"} {
		format, planes := encoderInput(44100, 2, avutil.SampleFloatPlanar)
		for i := range planes {
			samples := avutil.View[float32](planes[i])
			for j := 1000; j < len(samples); j += 777 {
				samples[j] = []float32{float32(math.Inf(1)), float32(math.Inf(-1)), float32(math.NaN()), math.MaxFloat32, 1e-40, 1e6}[j%6]
			}
			for j := 20000; j < 25000; j++ {
				samples[j] *= 1e9
			}
		}
		if packets := codectest.Encode(t, "libmp3lame", format, optionsOf(options), planes...); len(packets) == 0 {
			t.Errorf("%s: there are no packets", options)
		}
	}
}

// BenchmarkEncode measures the encoder.
func BenchmarkEncode(b *testing.B) {
	for _, options := range []string{"b 128000", "b 128000 compression_level 0", "b 128000 abr 1", "q 2"} {
		b.Run(options, func(b *testing.B) {
			format, planes := encoderInput(44100, 2, avutil.SampleS16Planar)
			b.SetBytes(int64(len(planes[0]) * 2))
			for b.Loop() {
				p := *format
				codectest.Encode(b, "libmp3lame", &p, optionsOf(options), planes...)
			}
		})
	}
}
