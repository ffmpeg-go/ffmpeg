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

package vp9

import (
	"bytes"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
)

// kernelStride is the number of samples in a row of the test pictures.
const kernelStride = 128

// randomPlane returns samples that are random, or that are mostly the smallest and the largest value.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the number of samples.
func randomPlane(random *rand.Rand, size int) []uint8 {
	pix, kind := make([]uint8, size), random.IntN(4)
	base := random.IntN(240)
	for i := range pix {
		switch kind {
		case 0:
			pix[i] = uint8(random.Uint32())
		case 1:
			pix[i] = uint8(-(random.Uint32() & 1))
		default:
			pix[i] = uint8(base + random.IntN(2<<uint(kind))) // The loop filter changes only small differences.
		}
	}
	return pix
}

// randomCoefficients returns a block of coefficients and the part that contains them.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the size of the transform.
//   - largest: the largest coefficient.
func randomCoefficients(random *rand.Rand, size, largest int) (list []int32, e extent) {
	length := 4 << uint(size)
	list = make([]int32, length*length)
	e = extent{uint8(1 + random.IntN(length)), uint8(1 + random.IntN(length))}
	for y := range int(e.rows) {
		for x := range int(e.columns) {
			list[y*length+x] = int32(random.IntN(2*largest) - largest)
		}
	}
	return list, e
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) {
	const size = kernelStride * 72
	plain := plainKernels[uint8, int32]()
	for name, k := range byteKernels.All() {
		random := rand.New(rand.NewPCG(1, 2))
		// check calls a function of the two versions with the same samples.
		check := func(what string, call func(k *kernels[uint8], pix []uint8)) {
			got := randomPlane(random, size)
			want := bytes.Clone(got)
			call(&k, got)
			if call(&plain, want); !bytes.Equal(got, want) {
				t.Fatalf("%s, %s: the samples are different", name, what)
			}
		}
		for i := range 3000 {
			// The end of the input is sometimes the end of the block.
			width, height := 4<<random.IntN(5), 1+random.IntN(64)
			src := area[uint8]{randomPlane(random, kernelStride*(height+7)+width+random.IntN(2)*40), kernelStride}
			at := random.IntN(7)*kernelStride + random.IntN(64)
			f, mix := &interpolation[random.IntN(4)][1+random.IntN(15)], random.IntN(2) == 0
			for _, step := range []int{1, kernelStride} {
				check("filter", func(k *kernels[uint8], pix []uint8) {
					k.filter(area[uint8]{pix[at:], kernelStride}, src, step, width, height, f, mix, 255)
				})
			}
			check("copy", func(k *kernels[uint8], pix []uint8) {
				k.copy(area[uint8]{pix[at:], kernelStride}, src, width, height, mix)
			})

			transform, kind := random.IntN(4), random.IntN(4)
			if transform == transform32 {
				kind = cosineCosine
			}
			list, e := randomCoefficients(random, transform, []int{40, 1000, 1 << 15}[i%3])
			check("transform", func(k *kernels[uint8], pix []uint8) {
				in := slices.Clone(list)
				k.addTransform(area[uint8]{pix[at:], kernelStride}, in, transform, kind, e, 255)
				if slices.ContainsFunc(in, func(v int32) bool { return v != 0 }) {
					t.Fatal(name, ": the transform does not change the coefficients to zero")
				}
			})
			value := int32(random.IntN(600) - 300)
			check("value", func(k *kernels[uint8], pix []uint8) {
				k.addValue(area[uint8]{pix[at:], kernelStride}, 4<<uint(transform), value, 255)
			})
			around := edge[uint8]{length: 4 << uint(transform)}
			copy(around.line[:], randomPlane(random, len(around.line)))
			check("gradient", func(k *kernels[uint8], pix []uint8) {
				k.gradient(area[uint8]{pix[at:], kernelStride}, &around, 255)
			})

			var widths [2]uint8
			var limits [2]thresholds
			for i := range widths {
				widths[i] = []uint8{0, 4, 8, 16}[random.IntN(4)]
				limits[i] = thresholdsOf(random.IntN(8))[1+random.IntN(63)]
			}
			check("edge between rows", func(k *kernels[uint8], pix []uint8) {
				k.filterEdge(pix, 8*kernelStride+at, kernelStride, 1, &widths, &limits, 0)
			})
			// The start and the end of the plane do not have space for the vectors.
			column := []int{4, 8 + at, len(randomPlane(random, 1))*size - 15*kernelStride - 8}[random.IntN(3)]
			check("edge between columns", func(k *kernels[uint8], pix []uint8) {
				k.filterEdge(pix, column, 1, kernelStride, &[2]uint8{min(widths[0], 8), widths[1]}, &limits, 0)
			})
		}
	}
}

// TestPartsOfFilters makes sure that the vector code can calculate the two parts of each filter with 16-bit values.
func TestPartsOfFilters(t *testing.T) {
	for kind := range interpolation {
		for position, f := range interpolation[kind] {
			for _, part := range [][]int{{0, 1, 4, 5}, {2, 3, 6, 7}} {
				low, high := 0, 0
				for _, i := range part {
					low, high = low+min(int(f[i]), 0)*255, high+max(int(f[i]), 0)*255
				}
				if low < math.MinInt16 || high > math.MaxInt16 {
					t.Errorf("filter %d, position %d: the results are from %d to %d", kind, position, low, high)
				}
			}
		}
	}
}

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) {
	random := rand.New(rand.NewPCG(1, 2))
	src := area[uint8]{randomPlane(random, kernelStride*72), kernelStride}
	pix := make([]uint8, kernelStride*72)
	dst := area[uint8]{pix, kernelStride}
	f := &interpolation[filterRegular][5]
	limits := [2]thresholds{thresholdsOf(0)[40], thresholdsOf(0)[40]}
	around := edge[uint8]{length: 16}
	in := make([]int32, 32*32)
	for name, k := range byteKernels.All() {
		transform := func(size, kind int) func() {
			e := extent{4 << uint(size), 4 << uint(size)}
			return func() {
				in[1] = 100
				k.addTransform(dst, in, size, kind, e, 255)
			}
		}
		for _, c := range []struct {
			what string
			call func()
		}{
			{"filter rows 64x64", func() { k.filter(dst, src, 1, 64, 64, f, false, 255) }},
			{"filter columns 64x64", func() { k.filter(dst, src, kernelStride, 64, 64, f, false, 255) }},
			{"filter rows 8x8", func() { k.filter(dst, src, 1, 8, 8, f, false, 255) }},
			{"filter columns 8x8", func() { k.filter(dst, src, kernelStride, 8, 8, f, false, 255) }},
			{"copy 64x64", func() { k.copy(dst, src, 64, 64, true) }},
			{"cosine 4x4", transform(transform4, cosineCosine)},
			{"cosine 8x8", transform(transform8, cosineCosine)},
			{"cosine 16x16", transform(transform16, cosineCosine)},
			{"cosine 32x32", transform(transform32, cosineCosine)},
			{"sine 16x16", transform(transform16, sineSine)},
			{"value 16x16", func() { k.addValue(dst, 16, 3, 255) }},
			{"gradient 16x16", func() { k.gradient(dst, &around, 255) }},
			{"edge between rows, 4", func() { k.filterEdge(src.pix, 8*kernelStride, kernelStride, 1, &[2]uint8{4, 4}, &limits, 0) }},
			{"edge between rows, 16", func() { k.filterEdge(pix, 8*kernelStride, kernelStride, 1, &[2]uint8{16, 16}, &limits, 0) }},
			{"edge between columns, 4", func() { k.filterEdge(src.pix, 8, 1, kernelStride, &[2]uint8{4, 4}, &limits, 0) }},
			{"edge between columns, 16", func() { k.filterEdge(pix, 8, 1, kernelStride, &[2]uint8{16, 16}, &limits, 0) }},
		} {
			b.Run(c.what+"/"+name, func(b *testing.B) {
				for b.Loop() {
					c.call()
				}
			})
		}
	}
}
