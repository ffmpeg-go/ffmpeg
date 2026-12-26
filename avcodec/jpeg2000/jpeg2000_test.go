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

package jpeg2000

import (
	_ "embed"
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/picturetest"
)

// archive has small files with the formats and the methods of the decoder.
const archive = "testdata/pictures.zip"

//go:embed testdata/pictures.txt
var list string

// TestPictures compares the decoder with the C version.
func TestPictures(t *testing.T) { picturetest.Check(t, archive, list) }

// FuzzPictures decodes damaged pictures.
func FuzzPictures(f *testing.F) { picturetest.Fuzz(f, archive) }

// BenchmarkPictures measures the speed of the decoder.
func BenchmarkPictures(b *testing.B) {
	picturetest.Benchmark(b, archive, "jpeg2000/density.jp2", "jpeg2000/fast_lossless.j2k")
}

// randomSummaries has the results of the C version for the first streams.
var randomSummaries = []string{
	"rgb24 3x1 6 674bb3ce",
	"rgb24 173x1 6 6d86b317",
	"rgb48le 1x3 6 8b226992",
	"rgb48le 7x48 6 cd768a3a",
	"rgb24 56x26 6 94e52b55",
	"rgb24 36x2 6 b172df62",
	"rgb48le 5x8 6 37404aaf",
	"rgb48le 16x41 6 d6187c93",
	"rgb24 1x30 6 d1b55eb5",
	"rgb24 13x7 6 b5d36171",
	"rgb48le 5x8 6 865bfa25",
	"rgb48le 200x6 6 96f168c1",
}

// TestRandom compares pictures with random data in the code blocks with those of the C version.
func TestRandom(t *testing.T) {
	for seed, want := range randomSummaries {
		if got := newRandomClip(uint64(seed)).Summary(t); got != want {
			t.Errorf("stream %d: got %q, want %q", seed, got, want)
		}
	}
	for seed := range uint64(120) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			clip := newRandomClip(seed)
			clip.Compare(t, "-c:v", "jpeg2000", "-cpuflags", "0")
			clip.Options = map[string]string{"flags": "+bitexact"}
			clip.Compare(t, "-c:v", "jpeg2000", "-cpuflags", "0", "-flags", "+bitexact")
		})
	}
}

// compareKernels compares all versions of a function with the plain one. The inputs are three slices of random numbers.
//
// Parameters:
//   - t: the test.
//   - table: the versions.
//   - makeInput: returns a random number.
//   - call: calls a version. It can change all slices.
func compareKernels[T comparable, F any](t *testing.T, table *kernel.Table[F], makeInput func(*rand.Rand) T, call func(f F, a, b, c []T)) {
	t.Helper()
	random := rand.New(rand.NewPCG(1, 2))
	for size := range 70 {
		var inputs, want [3][]T
		for i := range inputs {
			for range size {
				inputs[i] = append(inputs[i], makeInput(random))
			}
		}
		for name, f := range table.All() {
			got := [3][]T{slices.Clone(inputs[0]), slices.Clone(inputs[1]), slices.Clone(inputs[2])}
			call(f, got[0], got[1], got[2])
			if name == "plain" {
				want = got
			} else if fmt.Sprint(got) != fmt.Sprint(want) {
				t.Fatalf("%s, size %d: got %v, want %v", name, size, got, want)
			}
		}
	}
}

// TestKernels compares the versions with vectors with the plain ones.
func TestKernels(t *testing.T) {
	integer := func(r *rand.Rand) int32 { return int32(r.Uint32()) >> r.IntN(32) }
	float := func(r *rand.Rand) float32 { return (r.Float32() - 0.5) * float32(math.Exp2(float64(r.IntN(36)))) }
	limits := sampleRange{bits: 12, shift: 4}

	compareKernels(t, liftFloat, float, func(f func(dst, a, b []float32, factor float32), a, b, c []float32) { f(a, b, c, floatFactors[0]) })
	compareKernels(t, liftIntegerLow, integer, func(f func(dst, a, b []int32), a, b, c []int32) { f(a, b, c) })
	compareKernels(t, liftIntegerHigh, integer, func(f func(dst, a, b []int32), a, b, c []int32) { f(a, b, c) })
	compareKernels(t, mixFloat, float, func(f func(a, b, c []float32), a, b, c []float32) { f(a, b, c) })
	compareKernels(t, mixInteger, integer, func(f func(a, b, c []int32), a, b, c []int32) { f(a, b, c) })
	compareKernels(t, scaleFloat, float, func(f func(dst []float32, src []uint32, step float32), a, b, _ []float32) {
		src := make([]uint32, len(b))
		for i, v := range b {
			src[i] = math.Float32bits(v)
		}
		f(a, src, 0.3)
	})
	compareKernels(t, roundFloat, float, func(f func(dst []uint16, src []float32, r sampleRange), a, b, _ []float32) {
		dst := make([]uint16, len(b))
		f(dst, b, limits)
		for i, v := range dst {
			a[i] = float32(v)
		}
	})
	compareKernels(t, clipInteger, integer, func(f func(dst []uint16, src []int32, r sampleRange), a, b, _ []int32) {
		dst := make([]uint16, len(b))
		f(dst, b, limits)
		for i, v := range dst {
			a[i] = int32(v)
		}
	})
}
