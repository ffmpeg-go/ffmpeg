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

// Package adler32 computes the Adler-32 checksums that FFmpeg uses, for example in its framecrc output.
package adler32

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

const (
	// base is the largest prime number smaller than 65536.
	base = 65521

	// maxSteps is the largest number of steps for which the 16-bit sums cannot overflow.
	// The sum of prefixes is the limit: 255 * 23*22/2 < 65536.
	maxSteps = 23
)

// updates contains the versions of the checksum function.
var updates = kernel.New(updatePlain)

// Update adds data to a checksum and returns the new checksum.
//
// To get the checksum of data in several buffers, give the result of one call to the next call.
//
// Parameters:
//   - adler: the initial checksum. FFmpeg's framecrc output starts at 0, and zlib starts at 1.
//   - buf: the data to add.
func Update(adler uint32, buf []byte) uint32 {
	return updates.Best(adler, buf)
}

// updatePlain is the plain Go version of [Update]. It adds 8 bytes in each step.
//
// Parameters: refer to [Update].
func updatePlain(adler uint32, buf []byte) uint32 {
	const (
		evenBytes = 0x00FF00FF00FF00FF
		evenWords = 0x0000FFFF0000FFFF
	)
	s1, s2 := uint64(adler&0xffff), uint64(adler>>16)

	for len(buf) > 0 {
		if n := min((len(buf)-1)&^7, maxSteps*8); n > 0 {
			// a and b hold the sums of the even and odd bytes, in four 16-bit lanes each.
			// aPrefix and bPrefix hold the sum of all earlier values of a and b.
			var a, aPrefix, b, bPrefix uint64
			for p := buf[:n]; len(p) >= 8; p = p[8:] {
				v := binary.LittleEndian.Uint64(p)
				aPrefix += a
				bPrefix += b
				a += v & evenBytes
				b += v >> 8 & evenBytes
			}
			buf = buf[n:]

			// Add the lanes. Each multiplication puts a weighted sum of the lanes in the top bits.
			s2 += s1 * uint64(n)
			s1 += (a + b) * 0x1000100010001 >> 48
			prefix := aPrefix&evenWords + bPrefix&evenWords + aPrefix>>16&evenWords + bPrefix>>16&evenWords
			s2 += prefix * 0x800000008 >> 32
			s2 += 2*(a*0x4000300020001>>48) + b*0x1000100010001>>48 + 2*(b*0x3000200010000>>48)
		}
		s1 += uint64(buf[0])
		s2 += s1
		buf = buf[1:]
		s1 %= base
		s2 %= base
	}
	return uint32(s2<<16 | s1)
}
