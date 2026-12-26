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
	"iter"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// kernelLengths contains lengths with and without a remainder after groups of eight.
var kernelLengths = []int{0, 1, 2, 4, 6, 8, 10, 12, 16, 18, 34, 102, 576}

// randomLines returns lines and their roots. The largest root is near a limit.
//
// Parameters:
//   - n: the number of lines.
//   - limit: the limit.
func randomLines(n int, limit float64) (lines, roots []float32) {
	r := rand.New(rand.NewPCG(1, uint64(n)))
	lines, roots = make([]float32, n), make([]float32, n)
	for i := range lines {
		root := limit * math.Pow(r.Float64(), 3)
		roots[i] = float32(root)
		lines[i] = float32(math.Copysign(math.Pow(root, 4./3), r.Float64()-0.5))
	}
	return lines, roots
}

// checkKernel compares the results of all versions of a function with those of its plain version.
//
// Parameters:
//   - t: the test.
//   - name: the name of the function.
//   - versions: the versions. One of them has the name "plain".
//   - run: calls a version, and returns its results as text.
func checkKernel[F any](t *testing.T, name string, versions iter.Seq2[string, F], run func(F) string) {
	t.Helper()
	results := map[string]string{}
	for version, f := range versions {
		results[version] = run(f)
	}
	for version, got := range results {
		if got != results["plain"] {
			t.Errorf("%s, version %s: %s, want %s", name, version, got, results["plain"])
		}
	}
}

func TestKernels(t *testing.T) {
	const factor, step = 0.7, 1.3
	for _, limit := range []float64{1, 6, 7.4, 100, 8000} {
		for _, n := range kernelLengths {
			lines, roots := randomLines(n, limit)
			name := fmt.Sprintf("%d lines, limit %g", n, limit)
			values := make([]int32, n)
			quantizeRootsPlain(values, roots, factor)

			quantize := func(f func([]int32, []float32, float32)) string {
				out := slices.Clone(values)
				f(out, roots, factor)
				return fmt.Sprint(out)
			}
			checkKernel(t, "quantizeRoots, "+name, quantizeRoots.All(), quantize)
			checkKernel(t, "quantizeSmallRoots, "+name, quantizeSmallRoots.All(), quantize)
			checkKernel(t, "clearSmall, "+name, clearSmall.All(), quantize)
			checkKernel(t, "largestOf, "+name, largestOf.All(), func(f func([]int32) int32) string {
				return fmt.Sprint(f(values))
			})
			checkKernel(t, "largestMagnitude, "+name, largestMagnitude.All(), func(f func([]float32) float32) string {
				return fmt.Sprint(f(lines))
			})
			checkKernel(t, "calculatePowers, "+name, calculatePowers.All(), func(f func(powers, values []float32) float32) string {
				powers := make([]float32, n)
				return fmt.Sprint(f(powers, lines), powers)
			})
			checkKernel(t, "amplifyRoots, "+name, amplifyRoots.All(), func(f func([]float32, float32) float32) string {
				out := slices.Clone(roots)
				return fmt.Sprint(f(out, factor), out)
			})
			checkKernel(t, "quantizationNoise, "+name, quantizationNoise.All(), func(f func(lines, roots []float32, factor, step float32) float32) string {
				return fmt.Sprint(f(lines, roots, factor, step))
			})
		}
	}
	samples, _ := randomLines(granuleSize+21, 1000)
	checkKernel(t, "highpass", highpass.All(), func(f func(*[granuleSize]float32, *[granuleSize + 21]float32)) string {
		var out [granuleSize]float32
		f(&out, (*[granuleSize + 21]float32)(samples))
		return fmt.Sprint(out)
	})
}

// BenchmarkNoise measures quantizationNoise, which needs the most time for a variable bit rate.
func BenchmarkNoise(b *testing.B) {
	for _, limit := range []float64{5, 100} {
		for _, n := range []int{4, 8, 12, 24, 50, 102} {
			lines, roots := randomLines(n, limit)
			for name, f := range quantizationNoise.All() {
				b.Run(fmt.Sprint(name, "/", limit, "/", n), func(b *testing.B) {
					for b.Loop() {
						f(lines, roots, 1, 1)
					}
				})
			}
		}
	}
}
