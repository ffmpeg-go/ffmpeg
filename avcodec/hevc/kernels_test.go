// Tests for the vector code of the HEVC decoder
//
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

package hevc

import (
	"math/rand/v2"
	"slices"
	"testing"
)

// kernelStride is the number of samples in a row of the test pictures.
const kernelStride = 128

// randomSamples returns samples that are random, or that are mostly the smallest and the largest value, or that are similar.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the number of samples.
//   - most: the largest value.
func randomSamples[P sample](random *rand.Rand, size, most int) []P {
	pix, kind := make([]P, size), random.IntN(4)
	base := random.IntN(most - 15)
	for i := range pix {
		switch kind {
		case 0:
			pix[i] = P(random.IntN(most + 1))
		case 1:
			pix[i] = P(random.IntN(2) * most)
		default:
			pix[i] = P(base + random.IntN(2<<kind))
		}
	}
	return pix
}

// randomPredicted returns a block with values that a filter can make.
//
// Parameters:
//   - random: the source of the numbers.
func randomPredicted(random *rand.Rand) *predicted {
	block, most := new(predicted), []int{100, 1 << 13, 1 << 15}[random.IntN(3)]
	for i := range block {
		block[i] = int16(random.IntN(2*most) - most)
	}
	return block
}

// randomFilter returns a filter, or nil.
//
// Parameters:
//   - random: the source of the numbers.
func randomFilter(random *rand.Rand) *[8]int8 {
	switch random.IntN(3) {
	case 0:
		return nil
	case 1:
		return &lumaFilters[1+random.IntN(3)]
	default:
		return &chromaFilters[1+random.IntN(7)]
	}
}

// testKernels compares the vector code for a type of samples with the plain code.
//
// Parameters:
//   - t: the test.
//   - all: the versions.
//   - depths: the numbers of bits in a sample.
func testKernels[P sample](t *testing.T, all func(func(string, kernels[P]) bool), depths []uint) {
	plain := plainKernels[P]()
	for name, k := range all {
		random := rand.New(rand.NewPCG(1, 2))
		for i := range 4000 {
			depth := depths[i%len(depths)]
			most := 1<<depth - 1
			// check calls a function of the two versions with the same samples.
			check := func(what string, call func(k *kernels[P], pix []P)) {
				t.Helper()
				got := randomSamples[P](random, kernelStride*72, most)
				want := slices.Clone(got)
				call(&k, got)
				if call(&plain, want); !slices.Equal(got, want) {
					t.Fatalf("%s, %s, %d bits: the samples are different", name, what, depth)
				}
			}
			at := random.IntN(7)*kernelStride + random.IntN(64)
			width, height := 2+2*random.IntN(32), 1+random.IntN(64)

			// The end of the input is sometimes the end of the block.
			src := area[P]{randomSamples[P](random, kernelStride*(height+7)+width+8+random.IntN(2)*64, most), kernelStride}
			filterX, filterY := randomFilter(random), randomFilter(random)
			var got, want predicted
			var rows filteredRows
			k.interpolate(&got, src, width, height, filterX, filterY, depth, &rows)
			plain.interpolate(&want, src, width, height, filterX, filterY, depth, &rows)
			for y := range height {
				if start := y * partStride; !slices.Equal(got[start:start+width], want[start:start+width]) {
					t.Fatalf("%s, %dx%d, %d bits: row %d of the prediction is different", name, width, height, depth, y)
				}
			}

			a, b := randomPredicted(random), randomPredicted(random)
			check("round", func(k *kernels[P], pix []P) {
				k.round(area[P]{pix[at:], kernelStride}, a, width, height, 14-depth, int32(most))
			})
			check("average", func(k *kernels[P], pix []P) {
				k.average(area[P]{pix[at:], kernelStride}, a, b, width, height, 15-depth, int32(most))
			})
			w := pairWeights{first: int32(random.IntN(384) - 128), second: int32(random.IntN(384) - 128), shift: uint(1 + random.IntN(14))}
			w.offset = int32(random.IntN(256<<w.shift) - 128<<w.shift)
			check("weights", func(k *kernels[P], pix []P) {
				k.mixWeighted(area[P]{pix[at:], kernelStride}, a, b, width, height, w, int32(most))
			})
			adjacent := (*border[P])(randomSamples[P](random, 2*corner+1, most))
			bits := uint(2 + random.IntN(4))
			check("plane", func(k *kernels[P], pix []P) {
				k.fillPlane(area[P]{pix[at:], kernelStride}, adjacent, bits)
			})
			size := 4 << random.IntN(4)
			residual := (*[32 * 32]int16)(a[:])
			check("residual", func(k *kernels[P], pix []P) {
				k.addResidual(area[P]{pix[at:], kernelStride}, residual, size, int32(most))
			})

			var bands [32]int16
			first := random.IntN(32)
			for i := range 4 {
				bands[(first+i)&31] = int16(random.IntN(63)-31) << (min(depth, 10) - 8)
			}
			values := [5]int16{bands[first], bands[(first+1)&31], 0, bands[(first+2)&31], bands[(first+3)&31]}
			check("offset of bands", func(k *kernels[P], pix []P) {
				k.offsetBands(area[P]{pix[at:], kernelStride}, src, width, height, &bands, depth)
			})
			step := []int{-1, -kernelStride, -kernelStride - 1, -kernelStride + 1}[random.IntN(4)]
			check("offset of edges", func(k *kernels[P], pix []P) {
				k.offsetEdges(area[P]{pix[at:], kernelStride}, src, width, height, step, &values, int32(most))
			})
		}
	}
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) {
	testKernels(t, byteKernels.All(), []uint{8})
	testKernels(t, wordKernels.All(), []uint{9, 10, 12})
}

// TestTransforms compares the vector code of the transforms with the plain code.
func TestTransforms(t *testing.T) {
	for name, invert := range transformKernels.All() {
		random := rand.New(rand.NewPCG(1, 2))
		memory := new(transformMemory)
		for i := range 20000 {
			bits, shift := uint(2+random.IntN(4)), uint(20-[]int{8, 9, 10, 12}[random.IntN(4)])
			size, largest := 1<<bits, []int{40, 1000, 1 << 15}[i%3]
			lastX, lastY := random.IntN(size)/4, random.IntN(size)/4
			var got [32 * 32]int16
			for y := range size {
				for x := range size {
					if x/4+y/4 <= lastX+lastY {
						got[y*size+x] = int16(random.IntN(2*largest) - largest)
					}
				}
			}
			want := got
			invert(&got, bits, 4*(lastX+lastY+1), shift, memory)
			if invertTransform(&want, bits, 4*(lastX+lastY+1), shift, nil); got != want {
				t.Fatalf("%s: the transform of size %d is different", name, size)
			}
		}
	}
}

// benchmarkKernels measures the speed of all versions for a type of samples.
//
// Parameters:
//   - b: the benchmark.
//   - all: the versions.
//   - depth: the number of bits in a sample.
func benchmarkKernels[P sample](b *testing.B, all func(func(string, kernels[P]) bool), depth uint) {
	random := rand.New(rand.NewPCG(1, 2))
	most := 1<<depth - 1
	src := area[P]{randomSamples[P](random, kernelStride*80, most), kernelStride}
	dst := area[P]{make([]P, kernelStride*80), kernelStride}
	parts, rows := randomPredicted(random), new(filteredRows)
	luma, chroma := &lumaFilters[2], &chromaFilters[3]
	bands, values := [32]int16{4: 1, 5: 2, 6: 3, 7: 4}, [5]int16{2, 1, 0, -1, -2}
	for name, k := range all {
		for _, c := range []struct {
			what string
			call func()
		}{
			{"copy 64x64", func() { k.interpolate(parts, src, 64, 64, nil, nil, depth, rows) }},
			{"filter rows 64x64", func() { k.interpolate(parts, src, 64, 64, luma, nil, depth, rows) }},
			{"filter columns 64x64", func() { k.interpolate(parts, src, 64, 64, nil, luma, depth, rows) }},
			{"filter both 64x64", func() { k.interpolate(parts, src, 64, 64, luma, luma, depth, rows) }},
			{"filter both 8x8", func() { k.interpolate(parts, src, 8, 8, luma, luma, depth, rows) }},
			{"filter chroma 8x8", func() { k.interpolate(parts, src, 8, 8, chroma, chroma, depth, rows) }},
			{"round 16x16", func() { k.round(dst, parts, 16, 16, 14-depth, int32(most)) }},
			{"average 16x16", func() { k.average(dst, parts, parts, 16, 16, 15-depth, int32(most)) }},
			{"weights 16x16", func() { k.mixWeighted(dst, parts, parts, 16, 16, pairWeights{60, 70, 1 << 13, 13}, int32(most)) }},
			{"plane 8x8", func() { k.fillPlane(dst, (*border[P])(src.pix), 3) }},
			{"residual 8x8", func() { k.addResidual(dst, (*[32 * 32]int16)(parts[:]), 8, int32(most)) }},
			{"offset of bands 64x64", func() { k.offsetBands(dst, src, 64, 64, &bands, depth) }},
			{"offset of edges 64x64", func() { k.offsetEdges(dst, src, 64, 64, -1, &values, int32(most)) }},
		} {
			b.Run(c.what+"/"+name, func(b *testing.B) {
				for b.Loop() {
					c.call()
				}
			})
		}
	}
}

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) {
	b.Run("8 bits", func(b *testing.B) { benchmarkKernels(b, byteKernels.All(), 8) })
	b.Run("10 bits", func(b *testing.B) { benchmarkKernels(b, wordKernels.All(), 10) })
}

// BenchmarkTransforms measures the speed of all versions of the transforms.
func BenchmarkTransforms(b *testing.B) {
	memory := new(transformMemory)
	for name, invert := range transformKernels.All() {
		for bits, what := range []string{2: "4x4", 3: "8x8", 4: "16x16", 5: "32x32"} {
			if what == "" {
				continue
			}
			for _, reach := range slices.Compact([]int{4, 1 << bits}) {
				kind := "/part/"
				if reach == 1<<bits {
					kind = "/full/"
				}
				b.Run(what+kind+name, func(b *testing.B) {
					var block [32 * 32]int16
					for b.Loop() {
						block[0], block[1] = 100, 20
						invert(&block, uint(bits), reach, 12, memory)
					}
				})
			}
		}
	}
}
