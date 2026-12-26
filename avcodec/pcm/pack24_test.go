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

package pcm

import (
	"fmt"
	"testing"

	"github.com/avsuite-go/ffmpeg/internal/testmedia"
)

// BenchmarkResize24 measures each version of the functions for 24-bit samples, with 1024 stereo samples.
func BenchmarkResize24(b *testing.B) {
	const count = 2048
	// measure runs one function.
	measure := func(name string, convert resize24, dstSize, srcSize int) {
		dst, src := make([]byte, count*dstSize), testmedia.Noise(count*srcSize)
		b.Run(name, func(b *testing.B) {
			b.SetBytes(3 * count)
			for b.Loop() {
				convert(dst, src, 0)
			}
		})
	}
	for order, tables := range pack24 {
		name := map[byteOrder]string{little: "little", big: "big"}[order]
		for version, convert := range tables.unpack.All() {
			measure(fmt.Sprintf("%s/decode/%s", name, version), convert, 4, 3)
		}
		for version, convert := range tables.pack.All() {
			measure(fmt.Sprintf("%s/encode/%s", name, version), convert, 3, 4)
		}
	}
}
