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

package blocks

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kerneltest"
)

// kernelCases returns all kernels of the package.
func kernelCases() (cases []kerneltest.Case) {
	for _, height := range []int{16, 8, 4} {
		for size, width := range []int{16, 8} {
			for position := range 4 {
				for mode := range Modes {
					cases = append(cases, kerneltest.NewCase(fmt.Sprintf("move %dx%d position %d mode %d", width, height, position, mode),
						HalfPels[mode][size][position], func(f HalfPel) kerneltest.Call {
							return func(dst, a, _ []byte, _ *[64]int16) int { f(dst, a, kerneltest.Stride, height); return 0 }
						}))
				}
			}
		}
	}
	transform := func(f func(b *[64]int16)) kerneltest.Call {
		return func(_, _, _ []byte, words *[64]int16) int { f(words); return 0 }
	}
	filterEdge := func(f func(pix []byte, stride int, limit int32)) kerneltest.Call {
		return func(dst, a, _ []byte, words *[64]int16) int {
			// Random pixels have large steps. Make the steps smaller to use all parts of the filter.
			for i := range dst {
				dst[i] = 100 + a[i%len(a)]>>(words[1]&7)
			}
			f(dst, kerneltest.Stride, int32(words[0]&127))
			return 0
		}
	}
	cases = append(cases,
		kerneltest.NewCase("forward transform", Forward, transform), kerneltest.NewCase("inverse transform", Inverse, transform),
		kerneltest.NewCase("inverse transform of WMV 8", InverseWMV, transform),
		kerneltest.NewCase("inverse transform of On2", InverseOn2, func(f func(b *Block, offset int32)) kerneltest.Call {
			return func(_, _, _ []byte, words *[64]int16) int {
				for i := range words {
					words[i] >>= 5 // Larger numbers do not occur, and the sums then do not have 16 bits in the fast version.
				}
				f(words, 128)
				return 0
			}
		}),
		kerneltest.NewCase("filter the left edge", FilterLeftOn2, filterEdge), kerneltest.NewCase("filter the upper edge", FilterAboveOn2, filterEdge),
		kerneltest.NewCase("add a value", AddValue, func(f func(dst []byte, stride int, v int32)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { f(dst, kerneltest.Stride, int32(words[0])); return 0 }
		}),
		kerneltest.NewCase("deep forward transform", ForwardDeep, transform),
		kerneltest.NewCase("deep inverse transform", InverseDeep, transform),
		kerneltest.NewCase("read", Read, func(f func(b *Block, src []byte, stride int)) kerneltest.Call {
			return func(_, a, _ []byte, words *[64]int16) int { f(words, a, kerneltest.Stride); return 0 }
		}),
		kerneltest.NewCase("subtract", Subtract, func(f func(d *Block, a, b []byte, stride int)) kerneltest.Call {
			return func(_, a, b []byte, words *[64]int16) int { f(words, a, b, kerneltest.Stride); return 0 }
		}),
		kerneltest.NewCase("add", Add, func(f func(dst []byte, stride int, b *[64]int16)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { f(dst, kerneltest.Stride, words); return 0 }
		}),
		kerneltest.NewCase("write", Write, func(f func(dst []byte, stride int, b *[64]int16)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { f(dst, kerneltest.Stride, words); return 0 }
		}),
		kerneltest.NewCase("add mean", AddMean, func(f func(dst []byte, stride int, mean int16)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { f(dst, kerneltest.Stride, words[0]); return 0 }
		}),
	)
	cases = append(cases, kerneltest.NewCase("inverse transform of ProRes RAW", InverseWide, func(
		f func(t *DeepTransform, b *[64]int32)) kerneltest.Call {
		return func(dst, _, _ []byte, words *[64]int16) int {
			var b [64]int32
			for i, v := range words {
				b[i] = int32(v)
			}
			f(&SensorTransform, &b)
			copy(avutil.View[int32](dst), b[:])
			return 0
		}
	}))
	for name, t := range map[string]*DeepTransform{"10 bits": &Deep10, "12 bits": &Deep12, "ProRes": &ProRes10, "ProRes 12 bits": &ProRes12} {
		cases = append(cases, kerneltest.NewCase("inverse transform "+name, WriteDeep, func(
			f func(t *DeepTransform, dst []uint16, stride int, b *Block)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int {
				b := *words
				clear(b[9:16]) // This row has only its mean.
				f(t, avutil.View[uint16](dst), kerneltest.Stride/2, &b)
				return 0
			}
		}))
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
				kerneltest.NewCase(fmt.Sprintf("average %d round %d", width, round), averageBlock, func(
					f func(dst []byte, dstStride int, a []byte, aStride int, b []byte, bStride, width, height int, round uint32),
				) kerneltest.Call {
					return func(dst, a, b []byte, _ *[64]int16) int {
						f(dst, kerneltest.Stride, a, kerneltest.Stride, b, 16, width, width+1, round)
						return 0
					}
				}),
				kerneltest.NewCase(name+" rows", filterRows, func(f func(dst, src []byte, stride, width, height int, round uint32)) kerneltest.Call {
					return func(dst, a, _ []byte, _ *[64]int16) int {
						f(dst, a, kerneltest.Stride, width, width+1, round)
						return clean(dst, width+1)
					}
				}),
				kerneltest.NewCase(name+" columns", filterColumns, func(f func(dst, src []byte, stride, width int, round uint32)) kerneltest.Call {
					return func(dst, a, _ []byte, _ *[64]int16) int {
						f(dst, a, kerneltest.Stride, width, round)
						return clean(dst, width)
					}
				}))
		}
	}
	for average, modes := range EighthPels {
		for i, table := range modes {
			name := fmt.Sprintf("eighths, size %d, average %d", 8>>i, average)
			cases = append(cases, kerneltest.NewCase(name, table, func(f EighthPel) kerneltest.Call {
				return func(dst, a, _ []byte, words *[64]int16) int {
					f(dst, a, kerneltest.Stride, int(words[0]&7), int(words[1]&7), 28+int(words[2]&4))
					return 0
				}
			}))
		}
	}
	filters := []Taps{{0, -6, 123, 12, -1, 0}, {2, -11, 108, 36, -8, 1}, {3, -16, 77, 77, -16, 3}, {0, 0, 96, 32, 0, 0}, {4, -20, 80, 80, -20, 4}}
	for i := range filters {
		for _, width := range []int{16, 8, 4} {
			for name, step := range map[string]int{"rows": 1, "columns": kerneltest.Stride} {
				cases = append(cases, kerneltest.NewCase(fmt.Sprintf("interpolate %s, width %d, filter %d", name, width, i), Interpolator,
					func(f Interpolate) kerneltest.Call {
						return func(dst, a, _ []byte, _ *[64]int16) int {
							f(dst, a, kerneltest.Stride, kerneltest.Stride, step, width, width-1, &filters[i])
							return 0
						}
					}))
			}
		}
	}
	return cases
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) { kerneltest.Compare(t, kernelCases()) }

// BenchmarkKernels measures the speed of all versions.
func BenchmarkKernels(b *testing.B) { kerneltest.Benchmark(b, kernelCases()) }

// TestFirstOn2 compares the special code for a block that has only the first coefficient with the complete transform.
func TestFirstOn2(t *testing.T) {
	for first := -9000; first < 9000; first++ {
		for name, functions := range map[string][2]func(dst []byte, stride int, b *Block){
			"write": {WriteFirstOn2, WriteOn2}, "add": {AddFirstOn2, AddOn2},
		} {
			var results [2][64]byte
			for i, f := range functions {
				for j := range results[i] {
					results[i][j] = byte(4 * j)
				}
				f(results[i][:], 8, &Block{int16(first)})
			}
			if results[0] != results[1] {
				t.Fatalf("%s, the coefficient %d: got %v, want %v", name, first, results[0], results[1])
			}
		}
	}
}

// TestMean compares the special code for a block that has only the first coefficient with the complete transform.
func TestMean(t *testing.T) {
	for mean := -2048; mean < 2048; mean++ {
		b, got, want := Block{int16(mean)}, [64]byte{}, [64]byte{}
		for i := range got {
			got[i], want[i] = byte(4*i), byte(4*i)
		}
		AddMean.Best(got[:], 8, b[0])
		Inverse.Best(&b)
		Add.Best(want[:], 8, &b)
		if got != want {
			t.Fatalf("the coefficient %d: got %v, want %v", mean, got, want)
		}
	}
}
