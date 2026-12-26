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

package mpegenc

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/kerneltest"
)

// kernelCases returns all kernels of the package.
func kernelCases() (cases []kerneltest.Case) {
	type compare = func(a, b []byte, stride, height int) int
	comparison := func(height int) func(f compare) kerneltest.Call {
		return func(f compare) kerneltest.Call {
			return func(_, a, b []byte, _ *[64]int16) int { return f(a, b, kerneltest.Stride, height) }
		}
	}
	sum := func(f func(src []byte, stride int) int) kerneltest.Call {
		return func(_, a, _ []byte, _ *[64]int16) int { return f(a, kerneltest.Stride) }
	}
	for _, height := range []int{16, 8, 4} {
		add := func(name string, table *kernel.Table[compare]) {
			cases = append(cases, kerneltest.NewCase(fmt.Sprint(name, "x", height), table, comparison(height)))
		}
		add("sad 16", sad16)
		add("sad 8", sad8)
		add("sse 16", sse16)
		add("sse 8", sse8)
		for size, width := range []int{16, 8} {
			for position := range 4 {
				cases = append(cases, kerneltest.NewCase(fmt.Sprintf("half sad %dx%d position %d", width, height, position), halfSADs[size][position],
					func(f halfSAD) kerneltest.Call { return comparison(height)(f) }))
			}
		}
	}
	cases = append(cases, kerneltest.NewCase("sum", addPixels16, sum), kerneltest.NewCase("squares", square16, sum))
	for _, bias := range []int64{96 << 13, 0, -64 << 13} {
		for _, scale := range []int32{1 << 17, 5000, 200} {
			var factors [64]int32
			for i := range factors {
				factors[i] = scale + scale*int32(i)/64
			}
			cases = append(cases, kerneltest.NewCase(fmt.Sprintf("quantizer bias %d scale %d", bias>>13, scale), quantizeLevels,
				func(f func(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (int, int)) kerneltest.Call {
					ranks := &newScan(mpegtables.ZigzagOrder).rank
					return func(_, _, _ []byte, words *[64]int16) int {
						rank, all := f(words, &factors, bias, ranks)
						return rank<<32 | all
					}
				}))
		}
	}
	return cases
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) { kerneltest.Compare(t, kernelCases()) }

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) { kerneltest.Benchmark(b, kernelCases()) }
