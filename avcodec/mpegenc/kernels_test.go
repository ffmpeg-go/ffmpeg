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
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/ffmpeg-go/ffmpeg/internal/kernel"
)

// testStride is the distance between two rows in the tests of this file.
const testStride = 48

// kernelCall calls one version of a kernel. It returns the result, which is zero if the kernel only writes samples.
//
// Parameters:
//   - dst: the samples that the kernel can change.
//   - a, b: the inputs.
//   - words: a block that the kernel can change.
type kernelCall func(dst, a, b []byte, words *block) int

// kernelCase is one kernel with all its versions. The plain version is first.
type kernelCase struct {
	name     string
	versions []kernelVersion
}

// kernelVersion is one version of a kernel.
type kernelVersion struct {
	name string
	call kernelCall
}

// newCase converts the table of a kernel.
//
// Parameters:
//   - name: the name of the kernel.
//   - table: the versions.
//   - bind: makes the call for a version.
func newCase[F any](name string, table *kernel.Table[F], bind func(f F) kernelCall) kernelCase {
	c := kernelCase{name: name}
	for version, f := range table.All() {
		c.versions = append(c.versions, kernelVersion{version, bind(f)})
	}
	return c
}

// kernelCases returns all kernels of the package.
func kernelCases() (cases []kernelCase) {
	type compare = func(a, b []byte, stride, height int) int
	comparison := func(height int) func(f compare) kernelCall {
		return func(f compare) kernelCall {
			return func(_, a, b []byte, _ *block) int { return f(a, b, testStride, height) }
		}
	}
	sum := func(f func(src []byte, stride int) int) kernelCall {
		return func(_, a, _ []byte, _ *block) int { return f(a, testStride) }
	}
	for _, height := range []int{16, 8, 4} {
		add := func(name string, table *kernel.Table[compare]) {
			cases = append(cases, newCase(fmt.Sprint(name, "x", height), table, comparison(height)))
		}
		add("sad 16", sad16)
		add("sad 8", sad8)
		add("sse 16", sse16)
		add("sse 8", sse8)
		for size, width := range []int{16, 8} {
			for position := range 4 {
				cases = append(cases, newCase(fmt.Sprintf("half sad %dx%d position %d", width, height, position), halfSADs[size][position],
					func(f halfSAD) kernelCall { return comparison(height)(f) }))
				for mode := range moveModes {
					cases = append(cases, newCase(fmt.Sprintf("move %dx%d position %d mode %d", width, height, position, mode),
						halfPels[mode][size][position], func(f halfPel) kernelCall {
							return func(dst, a, _ []byte, _ *block) int { f(dst, a, testStride, height); return 0 }
						}))
				}
			}
		}
	}
	transform := func(f func(b *block)) kernelCall {
		return func(_, _, _ []byte, words *block) int { f(words); return 0 }
	}
	cases = append(cases,
		newCase("sum", addPixels16, sum), newCase("squares", square16, sum),
		newCase("forward transform", forwardTransform, transform), newCase("inverse transform", inverseTransform, transform),
		newCase("read", readBlock, func(f func(b *block, src []byte, stride int)) kernelCall {
			return func(_, a, _ []byte, words *block) int { f(words, a, testStride); return 0 }
		}),
		newCase("subtract", subtractBlocks, func(f func(d *block, a, b []byte, stride int)) kernelCall {
			return func(_, a, b []byte, words *block) int { f(words, a, b, testStride); return 0 }
		}),
		newCase("add", addBlock, func(f func(dst []byte, stride int, b *block)) kernelCall {
			return func(dst, _, _ []byte, words *block) int { f(dst, testStride, words); return 0 }
		}),
	)
	for _, bias := range []int64{96 << 13, 0, -64 << 13} {
		for _, scale := range []int32{1 << 17, 5000, 200} {
			var factors [64]int32
			for i := range factors {
				factors[i] = scale + scale*int32(i)/64
			}
			cases = append(cases, newCase(fmt.Sprintf("quantizer bias %d scale %d", bias>>13, scale), quantizeLevels,
				func(f func(b *block, factors *[64]int32, bias int64, ranks *[64]uint8) (int, int)) kernelCall {
					ranks := &newScan(zigzagOrder).rank
					return func(_, _, _ []byte, words *block) int {
						rank, all := f(words, &factors, bias, ranks)
						return rank<<32 | all
					}
				}))
		}
	}
	for _, width := range []int{16, 8} {
		for round := range uint32(2) {
			name := fmt.Sprintf("filter %d round %d", width, round)
			// Only the first samples of each row are the result.
			clean := func(dst []byte, rows int) int {
				for y := range rows {
					clear(dst[y*16:][width:16])
				}
				return 0
			}
			cases = append(cases,
				newCase(fmt.Sprintf("average %d round %d", width, round), averageBlock, func(
					f func(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32),
				) kernelCall {
					return func(dst, a, b []byte, _ *block) int {
						f(dst, testStride, a, testStride, b, 16, width, width+1, round)
						return 0
					}
				}),
				newCase(name+" rows", filterRows, func(f func(dst, src []byte, stride, width, height int, round uint32)) kernelCall {
					return func(dst, a, _ []byte, _ *block) int {
						f(dst, a, testStride, width, width+1, round)
						return clean(dst, width+1)
					}
				}),
				newCase(name+" columns", filterColumns, func(f func(dst, src []byte, stride, width int, round uint32)) kernelCall {
					return func(dst, a, _ []byte, _ *block) int { f(dst, a, testStride, width, round); return clean(dst, width) }
				}))
		}
	}
	return cases
}

// randomSamples returns samples that are random, that are mostly the smallest and the largest value, or that are similar.
//
// Parameters:
//   - random: the source of the numbers.
//   - size: the number of samples.
func randomSamples(random *rand.Rand, size int) []byte {
	samples, kind, base := make([]byte, size), random.IntN(3), random.IntN(240)
	for i := range samples {
		switch kind {
		case 0:
			samples[i] = byte(random.Uint32())
		case 1:
			samples[i] = byte(-(random.Uint32() & 1))
		default:
			samples[i] = byte(base + random.IntN(16))
		}
	}
	return samples
}

// randomBlock returns coefficients or differences. Many of the coefficients are zero in some of the blocks.
//
// Parameters:
//   - random: the source of the numbers.
func randomBlock(random *rand.Rand) (b block) {
	limit, share := 1<<random.IntN(12), 1+random.IntN(8)
	for i := range b {
		if random.IntN(share) == 0 {
			b[i] = int16(random.IntN(2*limit) - limit)
		}
	}
	return b
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) {
	const size = testStride * 20
	for _, c := range kernelCases() {
		for _, v := range c.versions[1:] {
			random := rand.New(rand.NewPCG(1, 2))
			for range 300 {
				a, b := randomSamples(random, size), randomSamples(random, size)
				got, gotWords := randomSamples(random, size), randomBlock(random)
				want, wantWords := bytes.Clone(got), gotWords
				result, expected := v.call(got, a, b, &gotWords), c.versions[0].call(want, a, b, &wantWords)
				if result != expected || !bytes.Equal(got, want) || gotWords != wantWords {
					t.Fatalf("%s, %s: the result is different from the plain version (%d and %d)", c.name, v.name, result, expected)
				}
			}
		}
	}
}

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) {
	random := rand.New(rand.NewPCG(1, 2))
	const size = testStride * 20
	first, second, dst, words := randomSamples(random, size), randomSamples(random, size), make([]byte, size), randomBlock(random)
	for _, c := range kernelCases() {
		for _, v := range c.versions {
			b.Run(c.name+"/"+v.name, func(b *testing.B) {
				changed := new(block)
				for b.Loop() {
					*changed = words
					v.call(dst, first, second, changed)
				}
			})
		}
	}
}
