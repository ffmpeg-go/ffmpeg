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

package h264

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"
)

// randomPlane returns samples that are random, or that are mostly the smallest and the largest value.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the number of samples.
func randomPlane(random *rand.Rand, size int) []uint8 {
	pix, kind := make([]uint8, size), random.IntN(3)
	base := random.IntN(240)
	for i := range pix {
		switch kind {
		case 0:
			pix[i] = uint8(random.Uint32())
		case 1:
			pix[i] = uint8(-(random.Uint32() & 1))
		default:
			pix[i] = uint8(base + random.IntN(16)) // The deblocking filter changes only small differences.
		}
	}
	return pix
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) {
	const stride, size, largest = 48, 48 * 40, 1 << 15
	plain := plainKernels[uint8]()
	for name, k := range byteKernels.All() {
		random := rand.New(rand.NewPCG(1, 2))
		// check calls a function of the two versions with the same data.
		check := func(what string, call func(k *kernels[uint8], pix []uint8)) {
			got := randomPlane(random, size)
			want := bytes.Clone(got)
			call(&k, got)
			if call(&plain, want); !bytes.Equal(got, want) {
				t.Fatalf("%s, %s: the samples are different", name, what)
			}
		}
		for range 3000 {
			// The end of the input is sometimes the end of the block.
			width, height, spare := 2<<random.IntN(4), 2<<random.IntN(4), random.IntN(2)*20
			full := randomPlane(random, stride*(height+4)+width+5+spare)
			src := block[uint8]{full, stride}
			at := random.IntN(12)*stride + random.IntN(16)
			for i, filter := range []func(k *kernels[uint8]) blockFilter[uint8]{
				func(k *kernels[uint8]) blockFilter[uint8] { return k.halfHorizontal },
				func(k *kernels[uint8]) blockFilter[uint8] { return k.halfVertical },
				func(k *kernels[uint8]) blockFilter[uint8] { return k.halfBoth },
			} {
				check(fmt.Sprint("filter ", i), func(k *kernels[uint8], pix []uint8) {
					filter(k)(block[uint8]{pix[at:], stride}, src, width, height, 255)
				})
			}
			check("mean", func(k *kernels[uint8], pix []uint8) { k.mean(block[uint8]{pix[at:], stride}, src, width, height) })
			check("copy", func(k *kernels[uint8], pix []uint8) { k.copy(block[uint8]{pix[at:], stride}, src, width, height) })
			// The sum of two scales is not more than 128, but the smallest scales are possible for the two blocks.
			first := int32(random.IntN(257) - 128)
			second := int32(random.IntN(int(min(128, 128-first))+129) - 128)
			offset, shift := int32(random.IntN(511)-255), uint(random.IntN(8))
			for _, w := range []weighting{scaleOne(shift, first, offset/2), scaleTwo(shift, [2]int32{first, second}, offset)} {
				check("weights", func(k *kernels[uint8], pix []uint8) {
					k.weigh(block[uint8]{pix[at:], stride}, src, width, height, w, 255)
				})
			}
			// check calls the function two times, thus each call gets a copy of the coefficients.
			var coefficients [64]int32
			for i := range coefficients {
				coefficients[i] = int32(random.IntN(2*largest)-largest) >> random.IntN(8)
			}
			check("transform 8x8", func(k *kernels[uint8], pix []uint8) {
				list := coefficients
				if k.addTransform8(pix[at:], stride, &list, 255); list != [64]int32{} {
					t.Fatal(name, ": the transform does not change the coefficients to zero")
				}
			})
			check("transform 4x4", func(k *kernels[uint8], pix []uint8) {
				list := [16]int32(coefficients[:])
				if k.addTransform4(pix[at:], stride, &list, 255); list != [16]int32{} {
					t.Fatal(name, ": the transform does not change the coefficients to zero")
				}
			})
			check("mean of a block", func(k *kernels[uint8], pix []uint8) {
				first := coefficients[0]
				k.addMean(pix[at:], stride, 4, &first, 255)
				first = coefficients[1]
				k.addMean(pix[at:], stride, 8, &first, 255)
			})
			x, y := random.IntN(8), random.IntN(8)
			check("chroma", func(k *kernels[uint8], pix []uint8) {
				k.moveChroma(block[uint8]{pix[at:], stride}, src, min(width, 8), height, x, y)
			})
			l := limits{alpha: int32(random.IntN(256)), beta: int32(random.IntN(19))}
			for i := range l.strengths {
				l.strengths[i] = int32(random.IntN(27) - 1)
			}
			for _, e := range []edge{{8*stride + 5, stride, 1, 4}, {2*stride + 9, 1, stride, 4}, {2*stride + 9, 1, stride, 2}} {
				check("deblocking", func(k *kernels[uint8], pix []uint8) { k.deblockLuma(pix, e, &l, 255) })
				check("deblocking of chroma", func(k *kernels[uint8], pix []uint8) { k.deblockChroma(pix, e, &l, 255) })
			}
		}
	}
}

// randomBlocks returns blocks with small differences.
//
// Parameters:
//   - random: the source of the numbers.
func randomBlocks(random *rand.Rand) (b blockData) {
	largest := 1 + random.IntN(6)
	for i := range b.counts {
		if random.IntN(4) == 0 {
			b.counts[i] = uint8(random.Uint32())
		}
		for list := range b.vectors {
			b.references[list][i] = int32(random.IntN(3) - 1)
			b.vectors[list][i] = vector{int16(random.IntN(2*largest) - largest), int16(random.IntN(2*largest) - largest)}
			if random.IntN(50) == 0 {
				b.vectors[list][i] = vector{int16(random.Uint32()), int16(random.IntN(2) - 1<<15)}
			}
		}
	}
	return b
}

// TestStrengths compares the versions of the function for the strengths.
func TestStrengths(t *testing.T) {
	random := rand.New(rand.NewPCG(1, 2))
	for range 5000 {
		b := randomBlocks(random)
		most, hasLists := 2+2*random.IntN(2), random.IntN(2) == 0
		var want strengthTable
		findStrengthsPlain(&b, most, hasLists, &want)
		for name, f := range findStrengths.All() {
			var got strengthTable
			if f(&b, most, hasLists, &got); got != want {
				t.Fatalf("%s: the strengths are %d, and not %d", name, got, want)
			}
		}
	}
}

// BenchmarkStrengths measures the speed of all versions.
func BenchmarkStrengths(b *testing.B) {
	blocks := randomBlocks(rand.New(rand.NewPCG(1, 2)))
	var to strengthTable
	for name, f := range findStrengths.All() {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				f(&blocks, 4, true, &to)
			}
		})
	}
}

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) {
	const stride = 64
	random := rand.New(rand.NewPCG(1, 2))
	src, pix := block[uint8]{randomPlane(random, stride*32), stride}, make([]uint8, stride*32)
	dst := block[uint8]{pix, stride}
	l := limits{alpha: 40, beta: 12, strengths: [4]int32{2, 2, 3, 3}}
	var coefficients [64]int32
	var small [16]int32
	for name, k := range byteKernels.All() {
		for _, c := range []struct {
			what string
			call func()
		}{
			{"horizontal", func() { k.halfHorizontal(dst, src, 16, 16, 255) }},
			{"vertical", func() { k.halfVertical(dst, src, 16, 16, 255) }},
			{"both", func() { k.halfBoth(dst, src, 16, 16, 255) }},
			{"copy", func() { k.copy(dst, src, 16, 16) }},
			{"transform 8x8", func() { coefficients[1] = 100; k.addTransform8(pix, stride, &coefficients, 255) }},
			{"transform 4x4", func() { small[1] = 100; k.addTransform4(pix, stride, &small, 255) }},
			{"horizontal 8x8", func() { k.halfHorizontal(dst, src, 8, 8, 255) }},
			{"vertical 8x8", func() { k.halfVertical(dst, src, 8, 8, 255) }},
			{"mean", func() { k.mean(dst, src, 16, 16) }},
			{"chroma", func() { k.moveChroma(dst, src, 8, 8, 3, 5) }},
			{"edge between rows", func() { k.deblockLuma(pix, edge{8 * stride, stride, 1, 4}, &l, 255) }},
			{"edge between columns", func() { k.deblockLuma(pix, edge{8, 1, stride, 4}, &l, 255) }},
			{"chroma between rows", func() { k.deblockChroma(pix, edge{8 * stride, stride, 1, 2}, &l, 255) }},
			{"chroma between columns", func() { k.deblockChroma(pix, edge{8, 1, stride, 2}, &l, 255) }},
		} {
			b.Run(c.what+"/"+name, func(b *testing.B) {
				for b.Loop() {
					c.call()
				}
			})
		}
	}
}
