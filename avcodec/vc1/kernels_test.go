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

package vc1

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/kerneltest"
)

// kernelCases has the functions with vector versions.
func kernelCases() (cases []kerneltest.Case) {
	for average, modes := range longMoves {
		for i, table := range modes {
			for position := 1; position < 16; position++ {
				for down := range 2 {
					name := fmt.Sprintf("long move %d, average %d, position %d, down %d", 16>>i, average, position, down)
					cases = append(cases, kerneltest.NewCase(name, table, func(f longMove) kerneltest.Call {
						return func(dst, a, _ []byte, _ *[64]int16) int {
							f(dst, a, kerneltest.Stride, position&3, position>>2, down)
							return 0
						}
					}))
				}
			}
		}
	}
	for average, modes := range chromaMoves {
		for i, table := range modes {
			name := fmt.Sprintf("chroma move %d, average %d", 8>>i, average)
			cases = append(cases, kerneltest.NewCase(name, table, func(f chromaMove) kerneltest.Call {
				return func(dst, a, _ []byte, words *[64]int16) int {
					f(dst, a, kerneltest.Stride, int(words[0]&7), int(words[1]&7), 28+int(words[2]&4))
					return 0
				}
			}))
		}
	}
	for _, length := range []int{4, 8, 16} {
		filter := func(f func(pix []byte, at, stride, length int, strength int32)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int {
				f(dst, 4*kerneltest.Stride+4, kerneltest.Stride, length, int32(words[0]&31))
				return 0
			}
		}
		cases = append(cases, kerneltest.NewCase(fmt.Sprint("filter rows ", length), smoothRows, filter),
			kerneltest.NewCase(fmt.Sprint("filter columns ", length), smoothColumns, filter))
	}
	add := func(f func(dst []byte, stride int, b []int16)) kerneltest.Call {
		return func(dst, _, _ []byte, words *[64]int16) int { f(dst, kerneltest.Stride, words[:]); return 0 }
	}
	return append(cases,
		kerneltest.NewCase("transform", inverseWhole, func(f func(b *blocks.Block)) kerneltest.Call {
			return func(_, _, _ []byte, words *[64]int16) int { f(words); return 0 }
		}),
		kerneltest.NewCase("transform 8x4", inverseWide, add), kerneltest.NewCase("transform 4x8", inverseTall, add),
		kerneltest.NewCase("transform 4x4", inverseSmall, add),
		kerneltest.NewCase("write", writeSigned, func(f func(dst []byte, stride int, b *blocks.Block)) kerneltest.Call {
			return func(dst, _, _ []byte, words *[64]int16) int { f(dst, kerneltest.Stride, words); return 0 }
		}),
	)
}

// TestKernels compares the vector code with the plain code.
func TestKernels(t *testing.T) { kerneltest.Compare(t, kernelCases()) }

// BenchmarkKernels measures the speed of the vector code and the plain code.
func BenchmarkKernels(b *testing.B) { kerneltest.Benchmark(b, kernelCases()) }
