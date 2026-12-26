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

package swresample

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// randomSamples makes samples that test the limits of each format.
//
// Parameters:
//   - format: the packed sample format.
//   - count: the number of samples.
func randomSamples(format avutil.SampleFormat, count int) []byte {
	random := rand.New(rand.NewPCG(1, uint64(count)))
	special := []float64{0, 1, -1, 1.5, -1.5, 0.5 / 128, 1.5 / 32768, -0.5 / 32768, 1e30, -1e30,
		math.Inf(1), math.Inf(-1), math.NaN(), 32767.5 / 32768, 1 - 1e-12, math.MaxInt32 / float64(1<<31)}
	var b []byte
	for range count {
		value := random.Float64()*2.2 - 1.1
		if n := random.IntN(4 * len(special)); n < len(special) {
			value = special[n]
		}
		switch format {
		case avutil.SampleFloat:
			b = binary.NativeEndian.AppendUint32(b, math.Float32bits(float32(value)))
		case avutil.SampleDouble:
			b = binary.NativeEndian.AppendUint64(b, math.Float64bits(value))
		default:
			b = append(b, binary.NativeEndian.AppendUint64(nil, random.Uint64())[:format.Size()]...)
		}
	}
	return b
}

// TestVersions compares each version of each conversion with the plain version.
func TestVersions(t *testing.T) {
	for pair, table := range conversions {
		for count := range 70 {
			src := randomSamples(pair.in, count)
			want := make([]byte, count*pair.out.Size())
			for name, convert := range table.All() {
				got := make([]byte, len(want))
				convert(got, src, 1, 1)
				if name == "plain" {
					want = got
				} else if !bytes.Equal(got, want) {
					t.Errorf("%s to %s, %s, %d samples:\ngot  %x\nwant %x\nfrom %x", pair.in, pair.out, name, count, got, want, src)
				}
			}
		}
	}
}

// TestLimits checks the rounding and the limits of the most usual conversion.
func TestLimits(t *testing.T) {
	src := []float32{0, 0.5 / 32768, 1.5 / 32768, -0.5 / 32768, -1.5 / 32768, 1, -1, 2, -2, float32(math.NaN())}
	want := []int16{0, 0, 2, 0, -2, 32767, -32768, 32767, -32768, -32768}
	var raw []byte
	for _, v := range src {
		raw = binary.NativeEndian.AppendUint32(raw, math.Float32bits(v))
	}
	got := make([]int16, len(src))
	dst := make([]byte, 2*len(src))
	conversions[formatPair{avutil.SampleS16, avutil.SampleFloat}].Best(dst, raw, 1, 1)
	copy(got, avutil.View[int16](dst))
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// TestArrangement checks the conversion between packed and planar frames.
func TestArrangement(t *testing.T) {
	src := avutil.Frame{SampleFormat: avutil.SampleU8, Layout: avutil.Stereo, Samples: 3}
	src.Data = [][]byte{{128, 129, 130, 131, 132, 133}}
	toPlanar, err := NewConverter(avutil.SampleS16Planar, avutil.SampleU8)
	if err != nil {
		t.Fatal(err)
	}
	toPacked, err := NewConverter(avutil.SampleU8, avutil.SampleS16Planar)
	if err != nil {
		t.Fatal(err)
	}
	var planar, packed avutil.Frame
	defer planar.Release()
	defer packed.Release()
	if err := toPlanar.Convert(&planar, &src); err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprint(avutil.View[int16](planar.Data[1])); got != "[256 768 1280]" {
		t.Errorf("right channel: got %s", got)
	}
	if err := toPacked.Convert(&packed, &planar); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(packed.Data[0], src.Data[0]) {
		t.Errorf("got %v, want %v", packed.Data[0], src.Data[0])
	}
}

// BenchmarkConversion measures each version for 1024 stereo samples.
func BenchmarkConversion(b *testing.B) {
	const count = 2048
	for _, pair := range []formatPair{
		{avutil.SampleFloat, avutil.SampleS16}, {avutil.SampleS16, avutil.SampleFloat},
		{avutil.SampleFloat, avutil.SampleS32}, {avutil.SampleS32, avutil.SampleFloat},
		{avutil.SampleS32, avutil.SampleS16}, {avutil.SampleS16, avutil.SampleS32},
		{avutil.SampleDouble, avutil.SampleS16},
	} {
		src, dst := randomSamples(pair.in, count), make([]byte, count*pair.out.Size())
		for name, convert := range conversions[pair].All() {
			b.Run(fmt.Sprintf("%s-%s/%s", pair.in, pair.out, name), func(b *testing.B) {
				b.SetBytes(int64(len(src)))
				for b.Loop() {
					convert(dst, src, 1, 1)
				}
			})
		}
	}
}
