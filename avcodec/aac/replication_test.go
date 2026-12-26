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
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// replicationHeaders contains the frequencies and the scales of the synthetic headers: 4 bits for the start, 4 bits for the
// end, 3 bits for the crossover, 2 bits for the scale, 1 bit for wide bands and 2 bits for the noise bands.
var replicationHeaders = [][6]uint32{{5, 9, 0, 2, 1, 2}, {8, 5, 1, 0, 0, 1}, {0, 14, 0, 3, 1, 3}, {10, 10, 2, 1, 0, 0}}

// replicate writes a fill element with random data for spectral band replication. It tries random numbers until the data is
// correct, because most values of the parameters have limits.
//
// Parameters:
//   - p: the element before the fill element.
func (s *syntheticStream) replicate(p placement) {
	if s.replicators == nil {
		s.replicators = map[placement]*replicationStream{}
	}
	present := s.replicators[p]
	if present == nil {
		present = &replicationStream{math: floatReplication{}}
		present.turnOff()
	}
	slots, rate := 16, 2*mpeg4audio.SampleRates[s.rateIndex]
	if s.isShort {
		slots = 15
	}
	host := s.w
	for {
		s.w = bitio.NewWriter(nil)
		used := 1
		if !present.isStarted || s.IntN(4) == 0 {
			used = s.replicationHeader()
		} else {
			s.w.Bits(1, 0)
		}
		size := 40 + s.IntN(200) // The 4 bits before the data are a part of the size.
		s.noise(8*size - 4 - used)
		s.w.Align()
		data := s.w.Bytes()

		next := *present
		hasStereo := next.readExtension(bitio.NewReader(data), size, p.kind, slots, false, rate, p.kind == singleElement)
		needsStereo := p.kind == singleElement && s.channelConfig == 1 && s.IntN(500) > 0
		if !next.isStarted || needsStereo && !(hasStereo && next.stereo.isStarted) {
			continue
		}
		s.replicators[p], s.w = &next, host
		s.w.Bits(3, uint32(fillElement))
		s.w.Bits(4, 15)
		s.w.Bits(8, uint32(size-14))
		s.w.Bits(4, extensionSBR)
		r := bitio.NewReader(data)
		for left := 8*size - 4; left > 0; left -= 16 {
			s.w.Bits(min(left, 16), r.Bits(min(left, 16)))
		}
		return
	}
}

// replicationHeader writes a header for the spectral band replication, and returns its size in bits.
func (s *syntheticStream) replicationHeader() int {
	s.w.Bits(1, 1)
	s.noise(1)
	h := replicationHeaders[s.IntN(len(replicationHeaders))]
	s.w.Bits(4, h[0])
	s.w.Bits(4, h[1])
	s.w.Bits(3, h[2])
	s.w.Bits(2, 0)
	s.w.Bits(1, 1)
	hasLimits := s.flag(0.5)
	s.w.Bits(2, h[3])
	s.w.Bits(1, h[4])
	s.w.Bits(2, h[5])
	if hasLimits {
		s.noise(6)
		return 28
	}
	return 22
}

// TestStereoBooks checks that each code of the codebooks for parametric stereo has a symbol.
func TestStereoBooks(t *testing.T) {
	for i, lengths := range stereoLengths {
		sum := 0
		for _, n := range lengths {
			sum += 1 << (20 - n)
		}
		if sum != 1<<20 || len(lengths) != len(stereoSymbols[i]) {
			t.Errorf("the codebook %d is not complete", i)
		}
	}
}

// compareVersions compares each version of a hot function with the plain version.
//
// Parameters:
//   - t: the test.
//   - name: the name of the function.
//   - table: the versions.
//   - run: calls a version with the same random input each time. Its result is a text with the output.
func compareVersions[F any](t *testing.T, name string, table *kernel.Table[F], run func(fn F, r *rand.Rand) string) {
	t.Helper()
	for seed := range uint64(20) {
		want := ""
		for version, fn := range table.All() {
			got := run(fn, rand.New(rand.NewPCG(seed, 1)))
			if want == "" {
				want = got
			} else if got != want {
				t.Errorf("%s %s: got a different output", name, version)
			}
		}
	}
}

// randomize writes random samples to a slice.
//
// Parameters:
//   - r: the random numbers.
//   - v: the slice.
func randomize[T number](r *rand.Rand, v []T) {
	for i := range v {
		if isFixed[T]() {
			v[i] = T(int32(r.Uint32()) >> 3)
		} else {
			v[i] = T(r.Float32()*2 - 1)
		}
	}
}

// fillPairs writes random complex numbers to a slice.
//
// Parameters: refer to randomize.
func fillPairs[T number](r *rand.Rand, v [][2]T) {
	for i := range v {
		randomize(r, v[i][:])
	}
}

// compareWindows compares the versions of the two window functions.
//
// Parameters:
//   - t: the test.
//   - fold, spread: the functions.
func compareWindows[T number](t *testing.T, fold *kernel.Table[func(*[64]T, *[320]T, *[320]T)], spread *kernel.Table[func(dst, v, window []T)]) {
	compareVersions(t, "fold", fold, func(fn func(*[64]T, *[320]T, *[320]T), r *rand.Rand) string {
		var dst [64]T
		var src, window [320]T
		randomize(r, src[:])
		randomize(r, window[:])
		fn(&dst, &src, &window)
		return fmt.Sprint(dst)
	})
	compareVersions(t, "spread", spread, func(fn func(dst, v, window []T), r *rand.Rand) string {
		n := 32 << r.IntN(2)
		dst, v, window := make([]T, n), make([]T, 20*n), make([]T, 10*n)
		randomize(r, v)
		randomize(r, window)
		fn(dst, v, window)
		return fmt.Sprint(dst)
	})
}

// TestKernels compares the versions of the hot functions.
func TestKernels(t *testing.T) {
	compareWindows(t, foldFloat, spreadFloat)
	compareWindows(t, foldFixed, spreadFixed)
	compareVersions(t, "generate", generateFloat, func(fn func(dst, src [][2]float32, factors [4]float32), r *rand.Rand) string {
		n := r.IntN(39)
		dst, src := make([][2]float32, n), make([][2]float32, n+2)
		var factors [4]float32
		fillPairs(r, src)
		randomize(r, factors[:])
		fn(dst, src, factors)
		return fmt.Sprint(dst)
	})
	compareVersions(t, "noise", noiseFloat, func(fn func(dst [][2]float32, sines, noise []float32, random [][2]float32, phase [2]float32),
		r *rand.Rand,
	) string {
		n := 1 + r.IntN(maxReplicated)
		dst, random, sines, noise := make([][2]float32, n), make([][2]float32, n), make([]float32, n), make([]float32, n)
		fillPairs(r, dst)
		fillPairs(r, random)
		randomize(r, noise)
		for i := range sines {
			sines[i] = float32(r.IntN(2)) * r.Float32()
		}
		fn(dst, sines, noise, random, [2]float32{0, 1})
		return fmt.Sprint(dst)
	})
	compareVersions(t, "squares", squaresFloat, func(fn func(*[stereoColumns]float32, *hybridRow[float32]), r *rand.Rand) string {
		var power [stereoColumns]float32
		var row hybridRow[float32]
		randomize(r, power[:])
		fillPairs(r, row[:])
		fn(&power, &row)
		return fmt.Sprint(power)
	})
	compareVersions(t, "all-pass", allPassFloat, func(fn func(*hybridRow[float32], [][2]float32, *delayLinks[float32],
		*allPassTurns[float32], *[stereoColumns]float32), r *rand.Rand,
	) string {
		var in, out hybridRow[float32]
		var links delayLinks[float32]
		var turns allPassTurns[float32]
		var gains [stereoColumns]float32
		fillPairs(r, in[:])
		for i := range links {
			fillPairs(r, links[i][:])
		}
		fillPairs(r, turns.fractional[:])
		randomize(r, turns.strengths[:])
		randomize(r, turns.phase[:])
		randomize(r, gains[:])
		fn(&out, in[:], &links, &turns, &gains)
		return fmt.Sprint(out, links)
	})
	compareVersions(t, "mix", mixFloat, func(fn func(left, right [][2]float32, gains, steps *[4]float32), r *rand.Rand) string {
		n := 1 + r.IntN(stereoColumns)
		left, right := make([][2]float32, n), make([][2]float32, n)
		var gains, steps [4]float32
		fillPairs(r, left)
		fillPairs(r, right)
		randomize(r, gains[:])
		randomize(r, steps[:])
		fn(left, right, &gains, &steps)
		return fmt.Sprint(left, right)
	})
}

// TestReplicationBorder checks that damaged data does not stop the output, and that the replication starts again.
func TestReplicationBorder(t *testing.T) {
	s := (&syntheticCase{object: mpeg4audio.AACLC, rateIndex: 6, channelConfig: 2, replication: replicated}).open(1, 9)
	_, packets := s.frames(20)
	want := decodeAll(t, openDecoder(t, "aac", nil, nil), packets, false)
	s.isDamaged = true
	_, damaged := s.frames(20)
	d := openDecoder(t, "aac", nil, nil)
	_ = decodeAll(t, d, damaged, true)
	if got := decodeAll(t, d, packets, false); len(got) != len(want) || bytes.Equal(got, make([]byte, len(got))) {
		t.Errorf("got %d bytes, want %d", len(got), len(want))
	}
}
