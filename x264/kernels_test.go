// The tests of the vector code
// Copyright (C) 2003-2025 x264 project
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

package x264

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
)

// testStride is the distance between two rows in the tests of this file.
const testStride = 128

// kernelCall calls one kernel. It returns the result, which is zero if the kernel only writes samples.
//
// Parameters:
//   - k: the kernels.
//   - out: the samples that the kernel can change.
//   - a, b: the inputs. There is sufficient space before and after them.
type kernelCall func(k *kernels[uint8], out *planes[uint8], a, b []uint8) int

// testOrigin is the position of the block in the pictures of the tests.
const testOrigin = 8*testStride + 16

// kernelCases returns the calls for all kernels that have a vector version.
func kernelCases() map[string]kernelCall {
	cases := map[string]kernelCall{}
	for size := range blockSizes {
		width, height := blockWidths[size], blockHeights[size]
		if width < 4 || height < 4 {
			continue
		}
		name := fmt.Sprintf("%dx%d", width, height)
		add := func(kind string, table func(k *kernels[uint8]) compareFunc[uint8]) {
			if table(&byteKernels.Best) != nil {
				cases[kind+" "+name] = func(k *kernels[uint8], _ *planes[uint8], a, b []uint8) int {
					return table(k)(a[testOrigin:], testStride, b[testOrigin:], testStride/2)
				}
			}
		}
		add("sad", func(k *kernels[uint8]) compareFunc[uint8] { return k.sad[size] })
		add("ssd", func(k *kernels[uint8]) compareFunc[uint8] { return k.ssd[size] })
		add("satd", func(k *kernels[uint8]) compareFunc[uint8] { return k.satd[size] })
		add("sa8d", func(k *kernels[uint8]) compareFunc[uint8] { return k.sa8d[size] })
	}
	for _, width := range []int{2, 4, 8, 12, 16, 20} {
		name := fmt.Sprint(" ", width)
		cases["mean"+name] = func(k *kernels[uint8], out *planes[uint8], a, b []uint8) int {
			k.mean(out[0], testStride, a[testOrigin:], testStride, b[testOrigin:], testStride, width, 9)
			return 0
		}
		cases["copy"+name] = func(k *kernels[uint8], out *planes[uint8], a, _ []uint8) int {
			k.copy(out[0], testStride, a[testOrigin:], testStride, width, 9)
			return 0
		}
		for _, weightA := range []int{-64, 20, 63, 128} {
			cases[fmt.Sprint("weighted mean", name, " ", weightA)] = func(k *kernels[uint8], out *planes[uint8], a, b []uint8) int {
				k.weightedMean(out[0], testStride, a[testOrigin:], testStride, b[testOrigin:], testStride, width, 9, weightA)
				return 0
			}
		}
		for _, w := range []weight{{true, 127, 0, -128}, {true, 90, 7, 100}, {true, 1, 0, 5}, {true, 33, 5, -20}} {
			cases[fmt.Sprint("weigh", name, w)] = func(k *kernels[uint8], out *planes[uint8], a, _ []uint8) int {
				k.weigh(out[0], testStride, a[testOrigin:], testStride, &w, width, 9)
				return 0
			}
		}
	}
	for _, width := range []int{2, 4, 8} {
		for _, v := range [][2]int{{0, 0}, {3, 0}, {0, 5}, {7, 7}, {-9, 13}} {
			cases[fmt.Sprint("chroma ", width, v)] = func(k *kernels[uint8], out *planes[uint8], a, _ []uint8) int {
				k.moveChroma(out[0], out[1], testStride, a, testOrigin, testStride, v[0], v[1], width, 8)
				return 0
			}
		}
	}
	for _, width := range []int{16, 32, 40, 72} {
		cases[fmt.Sprint("half planes ", width)] = func(k *kernels[uint8], out *planes[uint8], a, _ []uint8) int {
			p := planes[uint8]{a, out[1], out[2], out[3]}
			k.halfPlanes(&p, testOrigin, testStride, width, 11, make([]int32, width+16))
			// The first and the last samples of a row are not a part of the result.
			for y := range 11 {
				clear(out[2][testOrigin+y*testStride-2:][:2])
				clear(out[2][testOrigin+y*testStride+width:][:3])
			}
			return 0
		}
	}
	for _, width := range []int{8, 16, 24, 40} {
		cases[fmt.Sprint("shrink ", width)] = func(k *kernels[uint8], out *planes[uint8], a, _ []uint8) int {
			k.shrink(out, testOrigin, testStride, a[testOrigin:], testStride, width, 6)
			return 0
		}
	}
	return cases
}

// TestKernels compares the vector versions of the kernels with the plain versions.
func TestKernels(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	const size = 40 * testStride
	fills := map[string]func() uint8{
		"random":  func() uint8 { return uint8(random.Uint32()) },
		"extreme": func() uint8 { return uint8(random.Uint32()&1) * 255 },
	}
	run := func(k *kernels[uint8], call kernelCall, a, b []uint8) (int, planes[uint8]) {
		var out planes[uint8]
		for i := range out {
			out[i] = make([]uint8, size)
		}
		return call(k, &out, a, b), out
	}
	for kind, fill := range fills {
		a, b := make([]uint8, size), make([]uint8, size)
		for i := range a {
			a[i], b[i] = fill(), fill()
		}
		for name, call := range kernelCases() {
			plain := plainKernels[uint8]()
			want, wantOut := run(&plain, call, a, b)
			for version, k := range byteKernels.All() {
				got, out := run(&k, call, a, b)
				if got != want {
					t.Errorf("%s, %s, %s samples: got %d, want %d", name, version, kind, got, want)
				}
				for i := range out {
					if !slices.Equal(out[i], wantOut[i]) {
						t.Errorf("%s, %s, %s samples: plane %d is different", name, version, kind, i)
					}
				}
			}
		}
	}
}

// BenchmarkKernels measures all versions of the kernels.
func BenchmarkKernels(b *testing.B) {
	p, q := make([]uint8, 40*testStride), make([]uint8, 40*testStride)
	for i := range p {
		p[i], q[i] = uint8(i*7), uint8(i*13)
	}
	var out planes[uint8]
	for i := range out {
		out[i] = make([]uint8, len(p))
	}
	cases := kernelCases()
	for _, name := range []string{
		"sad 16x16", "sad 8x8", "sad 4x4", "ssd 8x8", "satd 16x16", "satd 8x8", "satd 8x4", "satd 4x4", "sa8d 16x16", "sa8d 8x8",
		"mean 16", "mean 8", "mean 4", "copy 16", "copy 8", "weigh 16{true 90 7 100}", "weighted mean 16 20", "chroma 8 [7 7]", "chroma 4 [7 7]", "half planes 72", "shrink 40",
	} {
		for version, k := range byteKernels.All() {
			b.Run(name+"/"+version, func(b *testing.B) {
				for b.Loop() {
					cases[name](&k, &out, p, q)
				}
			})
		}
	}
}
