// Compute the Adler-32 checksum of a data stream.
// This is a modified version based on adler32.c from the zlib library.
//
// Copyright (C) 1995 Mark Adler
//
// This software is provided 'as-is', without any express or implied
// warranty.  In no event will the authors be held liable for any damages
// arising from the use of this software.
//
// Permission is granted to anyone to use this software for any purpose,
// including commercial applications, and to alter it and redistribute it
// freely, subject to the following restrictions:
//
// 1. The origin of this software must not be misrepresented; you must not
//    claim that you wrote the original software. If you use this software
//    in a product, an acknowledgment in the product documentation would be
//    appreciated but is not required.
// 2. Altered source versions must be plainly marked as such, and must not be
//    misrepresented as being the original software.
// 3. This notice may not be removed or altered from any source distribution.

// Ported to Go from libavutil/adler32.c in FFmpeg 9.1.
// The vector code is an extension of the 64-bit method in that file.

//go:build goexperiment.simd

package adler32

import (
	"simd"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

func init() {
	updates.Add("vector", updateVector, !simd.Emulated())
}

// maxLanes is the number of 16-bit lanes in the widest vector, which has 512 bits.
const maxLanes = 32

// updateVector is [updatePlain] with vectors. It adds one full vector in each step.
//
// Parameters: refer to [Update].
func updateVector(adler uint32, buf []byte) uint32 {
	evenBytes := simd.BroadcastUint16s(0xff)
	width := 2 * evenBytes.Len() // The number of bytes in one vector.
	s1, s2 := uint64(adler&0xffff), uint64(adler>>16)

	for len(buf) >= width {
		n := min(len(buf)/width, maxSteps) * width
		var a, aPrefix, b, bPrefix simd.Uint16s
		for p := buf[:n]; len(p) >= width; p = p[width:] {
			v := simd.LoadUint8s(p).ReshapeToUint16s()
			aPrefix = aPrefix.Add(a)
			bPrefix = bPrefix.Add(b)
			a = a.Add(v.And(evenBytes))
			b = b.Add(v.ShiftAllRight(8))
		}
		buf = buf[n:]

		var even, evenPrefix, odd, oddPrefix [maxLanes]uint16
		a.Store(even[:])
		aPrefix.Store(evenPrefix[:])
		b.Store(odd[:])
		bPrefix.Store(oddPrefix[:])

		// The first byte of a vector has the weight width, and the last byte has the weight 1.
		var sum, prefix, weighted uint64
		for i := range width / 2 {
			e, o := uint64(even[i]), uint64(odd[i])
			weight := uint64(width - 2*i)
			sum += e + o
			prefix += uint64(evenPrefix[i]) + uint64(oddPrefix[i])
			weighted += weight*e + (weight-1)*o
		}
		s2 = (s2 + s1*uint64(n) + uint64(width)*prefix + weighted) % base
		s1 = (s1 + sum) % base
	}
	kernel.FinishVectors()
	return updatePlain(uint32(s2<<16|s1), buf)
}
