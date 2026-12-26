// tests of the blending of two pictures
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

package picture

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

// TestBlendBytes compares all versions of the function with the plain version.
func TestBlendBytes(t *testing.T) {
	random := rand.NewChaCha8([32]byte{})
	for _, size := range []int{0, 1, 31, 32, 33, 100, 1920} {
		dst, src, alphas := make([]byte, size), make([]byte, size), make([]byte, size)
		random.Read(dst)
		random.Read(src)
		random.Read(alphas)
		want := bytes.Clone(dst)
		blendBytesPlain(want, src, alphas)
		for name, f := range blendBytes.All() {
			if got := bytes.Clone(dst); size > 0 {
				if f(got, src, alphas); !bytes.Equal(got, want) {
					t.Errorf("%s: the result for %d bytes is different", name, size)
				}
			}
		}
	}
}

// BenchmarkBlendBytes measures all versions of the function.
func BenchmarkBlendBytes(b *testing.B) {
	dst, src, alphas := make([]byte, 1920), make([]byte, 1920), bytes.Repeat([]byte{100}, 1920)
	for name, f := range blendBytes.All() {
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(dst)))
			for b.Loop() {
				f(dst, src, alphas)
			}
		})
	}
}
