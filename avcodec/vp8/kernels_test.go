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

package vp8

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/kerneltest"
)

// kernelCases returns all kernels of the package.
func kernelCases() []kerneltest.Case {
	// filter calls an edge filter. The first words of the block select the limits.
	filter := func(across, along int, dst []byte, words *[64]int16, f edgeFilter) int {
		l := limits{
			edge: int32(uint16(words[0]) % 200), inside: int32(words[1]) & 63, high: int32(words[2]) & 3,
			isOld: words[3]&1 != 0, isSimple: words[4]&1 != 0, isOuter: words[5]&1 != 0,
		}
		f(dst, dst[8*along:], across, along, &l)
		return 0
	}
	return []kerneltest.Case{
		kerneltest.NewCase("add", addBlock8, func(f adder) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int {
				f(dst, kerneltest.Stride, (*[16]int16)(words[:]))
				return 0
			}
		}),
		kerneltest.NewCase("filter a horizontal edge", filterEdge, func(f edgeFilter) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { return filter(kerneltest.Stride, 1, dst, words, f) }
		}),
		kerneltest.NewCase("filter a vertical edge", filterEdge, func(f edgeFilter) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { return filter(1, kerneltest.Stride, dst, words, f) }
		}),
	}
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) { kerneltest.Compare(t, kernelCases()) }

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) { kerneltest.Benchmark(b, kernelCases()) }
