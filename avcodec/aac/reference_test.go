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
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avformat"
	_ "github.com/avsuite-go/ffmpeg/avformat/matroska"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/formattest"
	"github.com/avsuite-go/ffmpeg/internal/reftest"
)

// TestSynthetic compares the output for synthetic streams with that of the C version.
func TestSynthetic(t *testing.T) {
	for _, tt := range syntheticCases {
		for seed := range uint64(4) { // Two seeds have large gains, and two seeds have damaged frames.
			isWild, isDamaged := seed&1 != 0, seed&2 != 0
			t.Run(fmt.Sprint(tt.name, " ", seed), func(t *testing.T) {
				s := tt.open(3, seed)
				s.isWild, s.isDamaged = isWild, isDamaged
				frames, packed := s.frames(40)
				stream := &avcodec.Parameters{ID: avcodec.AAC, Type: avcodec.Audio}
				if !s.isMultiplexed {
					// FFmpeg finds the format in the first packets before it makes the decoder.
					stream.SampleRate, stream.Layout.Channels = mpeg4audio.SampleRates[s.rateIndex], countChannels(s.placements())
					compareDecoders(t, stream, packed, bytes.Join(packed, nil), isDamaged, "aac", "aac_fixed")
					return
				}
				if s.object < mpeg4audio.ERAACLC { // FFmpeg does not find the sample rate for the other formats.
					stream.ID = avcodec.AACLATM
					compareDecoders(t, stream, packed, bytes.Join(packed, nil), isDamaged, "aac_latm")
				}
				stream.ID, stream.SampleRate, stream.Layout, stream.Extradata = avcodec.AAC, 48000, avutil.Stereo, s.config()
				file := formattest.Write(t, "matroska", formattest.File{
					Setup:   func(out *avformat.Output) { out.AddStream(*stream, avutil.Rational{Num: 1, Den: 48000}) },
					Packets: formattest.Packets(0, len(frames), 1024, func(i int) ([]byte, bool) { return frames[i], true }),
				})
				compareDecoders(t, stream, frames, file, isDamaged, "aac", "aac_fixed")
			})
		}
	}
}

// compareDecoders decodes a stream with this program and with the C version, and compares the samples.
//
// Parameters:
//   - t: the current test.
//   - stream: the format of the stream.
//   - packets: the packets.
//   - file: a file that contains the packets.
//   - isDamaged: true to ignore errors.
//   - names: the names of the decoders.
func compareDecoders(t *testing.T, stream *avcodec.Parameters, packets [][]byte, file []byte, isDamaged bool, names ...string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "in")
	if err := os.WriteFile(path, file, 0o666); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		descriptor, err := avcodec.DecoderByName(name)
		if err != nil {
			t.Fatal(err)
		}
		d, err := descriptor.New(stream, avutil.NewOptions(nil))
		if err != nil {
			t.Fatal(err)
		}
		format := "f32le"
		if name == "aac_fixed" {
			format = "s32le"
		}
		want := reftest.FFmpeg(t, "-cpuflags", "0", "-c:a", name, "-i", path, "-f", format, "-")
		compareOutput(t, decodeAll(t, d, packets, isDamaged), want, format == "f32le")
	}
}

// compareOutput reports the first difference between two outputs.
//
// Parameters:
//   - t: the current test.
//   - got, want: the outputs. All samples have 4 bytes.
//   - isFloat: true for floating-point samples. The bits of a value that is not a number are not important.
func compareOutput(t *testing.T, got, want []byte, isFloat bool) {
	t.Helper()
	if len(got) != len(want) || len(want) == 0 {
		t.Errorf("got %d samples, want %d", len(got)/4, len(want)/4)
	}
	count := 0
	for i := 0; i < min(len(got), len(want)); i += 4 {
		a, b := binary.LittleEndian.Uint32(got[i:]), binary.LittleEndian.Uint32(want[i:])
		x, y := math.Float32frombits(a), math.Float32frombits(b)
		if a != b && !(isFloat && math.IsNaN(float64(x)) && math.IsNaN(float64(y))) {
			if count == 0 {
				t.Errorf("sample %d: got %#x (%g), want %#x (%g)", i/4, a, x, b, y)
			}
			count++
		}
	}
	if count > 0 {
		t.Errorf("%d differences", count)
	}
}
