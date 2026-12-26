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

package vorbis

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/codectest"
	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// encoderTests contains the tests for the encoder. FFmpeg 9.1 makes the same streams.
var encoderTests = []struct {
	rate     int
	quality  string // The option q, or nothing for the default quality.
	checksum uint32
}{{44100, "", 0x506d8b54}, {8000, "0.5", 0xc40d28ec}, {48000, "3.7", 0xa52e6041}, {22050, "20", 0x18a79dea}}

// encoderInput returns the parameters and the samples for the encoder.
//
// Parameters:
//   - rate: the sample rate.
func encoderInput(rate int) (*avcodec.Parameters, [][]byte) {
	layout := avutil.DefaultLayout(encoderChannels)
	planes := make([][]byte, encoderChannels)
	for i, v := range avutil.View[int16](testmedia.Audio(rate, encoderChannels)) {
		plane := &planes[i%encoderChannels]
		*plane = binary.LittleEndian.AppendUint32(*plane, math.Float32bits(float32(v)/(1<<15)))
	}
	return &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: rate, Layout: layout}, planes
}

// encoderOptions returns the options for the encoder.
//
// Parameters:
//   - quality: the option q, or nothing.
func encoderOptions(quality string) map[string]string {
	options := map[string]string{"strict": "experimental"}
	if quality != "" {
		options["q"] = quality
	}
	return options
}

// TestEncode compares the packets with those of FFmpeg, and decodes them.
func TestEncode(t *testing.T) {
	for _, test := range encoderTests {
		format, planes := encoderInput(test.rate)
		packets := codectest.Encode(t, "vorbis", format, encoderOptions(test.quality), planes...)
		checksum := crc32.ChecksumIEEE(format.Extradata)
		for i, p := range packets {
			checksum = crc32.Update(checksum, crc32.IEEETable, p.Data)
			if p.PTS != int64(i-1)*frameSize {
				t.Errorf("%+v: packet %d has the time %d", test, i, p.PTS)
			}
		}
		if checksum != test.checksum {
			t.Errorf("%+v: the checksum is %#x", test, checksum)
		}
		// The energy of the decoded samples must be similar. A low quality removes much of it.
		var want, got float64
		for i, plane := range codectest.Decode(t, format, packets) {
			for _, v := range avutil.View[float32](plane) {
				got += float64(v) * float64(v)
			}
			for _, v := range avutil.View[float32](planes[i]) {
				want += float64(v) * float64(v)
			}
		}
		if ratio := got / want; ratio < 0.5 || ratio > 1.5 {
			t.Errorf("%+v: the decoded samples have %.2f times the energy", test, ratio)
		}
	}
}

// TestEncoderErrors opens the encoder with parameters that it must reject.
func TestEncoderErrors(t *testing.T) {
	kind, err := avcodec.FindEncoder("vorbis")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		channels int
		options  map[string]string
	}{{2, nil}, {1, encoderOptions("")}, {6, encoderOptions("")}, {2, encoderOptions("x")}} {
		format := &avcodec.Parameters{Type: avcodec.Audio, SampleFormat: avutil.SampleFloatPlanar, SampleRate: 48000, Layout: avutil.DefaultLayout(test.channels)}
		if _, err := avcodec.OpenEncoder(kind, format, avutil.Rational{Num: 1, Den: 48000}, avutil.NewOptions(test.options)); err == nil {
			t.Errorf("%+v: no error", test)
		}
	}
}

// TestNearest compares all versions of the function nearest with the plain one, for each codebook with vectors.
func TestNearest(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for number := range codebookTables {
		b, err := newEncoderCodebook(&codebookTables[number])
		if err != nil {
			t.Fatal(err)
		}
		if b.numbers == nil {
			continue
		}
		v := make([]float32, b.dimensions)
		for i := range 200 {
			for j := range v {
				// Many of the values are in the middle between two vectors. Thus the order of the search is important.
				v[j] = float32(random.IntN(33)-16) / 2 * b.step
			}
			if i == 0 {
				v[0] = float32(math.NaN())
			}
			want := nearestPlain(b.columns, b.halves, v)
			for name, search := range nearest.All() {
				if got := search(b.columns, b.halves, v); got != want {
					t.Fatalf("codebook %d, %s: %v gives %d, not %d", number, name, v, got, want)
				}
			}
		}
	}
}

// BenchmarkEncode measures the encoder.
func BenchmarkEncode(b *testing.B) {
	format, planes := encoderInput(48000)
	b.SetBytes(int64(len(planes[0]) * len(planes)))
	for b.Loop() {
		codectest.Encode(b, "vorbis", format, encoderOptions(""), planes...)
	}
}

// BenchmarkNearest compares the versions of the function nearest for the largest codebook.
func BenchmarkNearest(b *testing.B) {
	var largest *encoderCodebook
	for i := range codebookTables {
		if book, err := newEncoderCodebook(&codebookTables[i]); err == nil && (largest == nil || len(book.numbers) > len(largest.numbers)) {
			largest = book
		}
	}
	v := make([]float32, largest.dimensions)
	for name, search := range nearest.All() {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				search(largest.columns, largest.halves, v)
			}
		})
	}
}
