// PCM codecs
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/pcm.c in FFmpeg 9.1.

package pcm

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// byteOrder is the order of the bytes in a sample.
type byteOrder bool

const (
	little byteOrder = false
	big    byteOrder = true
)

// signedness tells if a codec has a different sign bit from the frame.
type signedness bool

const (
	signed   signedness = false // The sign bit is the same in the packet and in the frame.
	unsigned signedness = true  // The sign bit is inverted.
)

// machine is the byte order of the samples in a frame.
var machine = byteOrder(binary.NativeEndian.Uint16([]byte{0, 1}) == 1)

// signMask returns 8 bytes, as a little-endian number, in which only the sign bit of each sample is set.
//
// Parameters:
//   - size: the number of bytes in a sample: 1, 2, 4 or 8.
//   - order: the byte order of the samples.
func signMask(size int, order byteOrder) uint64 {
	var mask uint64
	for first := 0; first < 8; first += size {
		sign := first // The byte that contains the sign.
		if order == little {
			sign += size - 1
		}
		mask |= 0x80 << (8 * sign)
	}
	return mask
}

// reorder copies samples and can change the order of the bytes in each sample. Then it applies an
// exclusive-or operation to each 8 bytes of the result as a little-endian number. The length of src must be
// a multiple of the sample size.
type reorder func(dst, src []byte, mask uint64)

// These tables contain the versions of the functions that keep the order of the bytes, or change it in
// samples of 16, 32 and 64 bits.
var (
	keep   = kernel.New[reorder](keepPlain)
	swap16 = kernel.New[reorder](swap16Plain)
	swap32 = kernel.New[reorder](func(dst, src []byte, mask uint64) { swapPlain(dst, src, mask, 32) })
	swap64 = kernel.New[reorder](func(dst, src []byte, mask uint64) { swapPlain(dst, src, mask, 0) })
)

// integer returns the functions for samples that have the same size in the packet and in the frame.
// It is also correct for floating-point samples.
//
// Parameters:
//   - size: the number of bytes in a sample: 1, 2, 4 or 8.
//   - order: the byte order in the packet.
//   - sign: the sign bit in the packet.
func integer(size int, order byteOrder, sign signedness) samples {
	table := keep
	if order != machine {
		table = map[int]*kernel.Table[reorder]{1: keep, 2: swap16, 4: swap32, 8: swap64}[size]
	}
	// converter returns a function that makes samples with the given byte order.
	converter := func(result byteOrder) func(dst, src []byte) {
		var mask uint64
		if sign == unsigned {
			mask = signMask(size, result)
		}
		return func(dst, src []byte) {
			if table == keep && mask == 0 {
				copy(dst, src)
				return
			}
			table.Best(dst, src, mask)
		}
	}
	return samples{decode: converter(machine), encode: converter(order)}
}

// lastBytes applies a function to the bytes after the last full group of 8 bytes.
//
// Parameters:
//   - dst, src: the remaining bytes. There are less than 8.
//   - mask: refer to [reorder].
//   - f: the function. It gets a full group of 8 bytes.
func lastBytes(dst, src []byte, mask uint64, f reorder) {
	if len(src) > 0 {
		var group [8]byte
		copy(group[:], src)
		f(group[:], group[:], mask)
		copy(dst, group[:len(src)])
	}
}

// keepPlain is the plain Go version for the same byte order.
//
// Parameters: refer to [reorder].
func keepPlain(dst, src []byte, mask uint64) {
	for len(src) >= 8 && len(dst) >= 8 {
		binary.LittleEndian.PutUint64(dst, binary.LittleEndian.Uint64(src)^mask)
		dst, src = dst[8:], src[8:]
	}
	lastBytes(dst, src, mask, keepPlain)
}

// swap16Plain is the plain Go version for 16-bit samples with the opposite byte order.
//
// Parameters: refer to [reorder].
func swap16Plain(dst, src []byte, mask uint64) {
	const lowBytes = 0x00FF00FF00FF00FF
	for len(src) >= 8 && len(dst) >= 8 {
		v := binary.LittleEndian.Uint64(src)
		binary.LittleEndian.PutUint64(dst, (v>>8&lowBytes|v&lowBytes<<8)^mask)
		dst, src = dst[8:], src[8:]
	}
	lastBytes(dst, src, mask, swap16Plain)
}

// swapPlain is the plain Go version for 32-bit and 64-bit samples with the opposite byte order.
//
// Parameters:
//   - dst, src, mask: refer to [reorder].
//   - rotation: 32 to put two 32-bit samples back in their order, or 0 for 64-bit samples.
func swapPlain(dst, src []byte, mask uint64, rotation int) {
	for len(src) >= 8 && len(dst) >= 8 {
		v := bits.RotateLeft64(bits.ReverseBytes64(binary.LittleEndian.Uint64(src)), rotation)
		binary.LittleEndian.PutUint64(dst, v^mask)
		dst, src = dst[8:], src[8:]
	}
	lastBytes(dst, src, mask, func(dst, src []byte, mask uint64) { swapPlain(dst, src, mask, rotation) })
}

// integer24 returns the functions for 24-bit samples. The frame has 32-bit samples, with the 24 bits at the top.
//
// Parameters:
//   - order: the byte order in the packet.
//   - sign: the sign bit in the packet.
func integer24(order byteOrder, sign signedness) samples {
	var mask uint32
	if sign == unsigned {
		mask = 1 << 31
	}
	table := pack24[order]
	return samples{
		decode: func(dst, src []byte) { table.unpack.Best(dst, src, mask) },
		encode: func(dst, src []byte) { table.pack.Best(dst, src, mask) },
	}
}

// resize24 converts between 24-bit samples in a packet and 32-bit samples in a frame. It applies an
// exclusive-or operation with the mask to the 32-bit samples.
type resize24 func(dst, src []byte, mask uint32)

// pack24 contains the versions of the functions for 24-bit samples, for each byte order.
var pack24 = map[byteOrder]struct{ unpack, pack *kernel.Table[resize24] }{
	little: {kernel.New[resize24](unpackLittlePlain), kernel.New[resize24](packLittlePlain)},
	big:    {kernel.New[resize24](unpackBigPlain), kernel.New[resize24](packBigPlain)},
}

// The next functions read or write 4 bytes for each 24-bit sample, because one access is faster than three.
// The extra byte has no effect: a read ignores it, and the next sample replaces it. The last sample has no
// bytes after it, so it uses a small array.

// unpackLittlePlain is the plain Go version for the decoding of little-endian samples.
//
// Parameters: refer to [resize24].
func unpackLittlePlain(dst, src []byte, mask uint32) {
	for len(src) >= 4 && len(dst) >= 4 {
		binary.NativeEndian.PutUint32(dst, binary.LittleEndian.Uint32(src)<<8^mask)
		dst, src = dst[4:], src[3:]
	}
	if len(src) == 3 && len(dst) >= 4 {
		unpackLittlePlain(dst, []byte{src[0], src[1], src[2], 0}, mask)
	}
}

// unpackBigPlain is the plain Go version for the decoding of big-endian samples.
//
// Parameters: refer to [resize24].
func unpackBigPlain(dst, src []byte, mask uint32) {
	for len(src) >= 4 && len(dst) >= 4 {
		binary.NativeEndian.PutUint32(dst, binary.BigEndian.Uint32(src)&^0xFF^mask)
		dst, src = dst[4:], src[3:]
	}
	if len(src) == 3 && len(dst) >= 4 {
		unpackBigPlain(dst, []byte{src[0], src[1], src[2], 0}, mask)
	}
}

// packLittlePlain is the plain Go version for the encoding of little-endian samples.
//
// Parameters: refer to [resize24].
func packLittlePlain(dst, src []byte, mask uint32) {
	for len(src) >= 4 && len(dst) >= 4 {
		binary.LittleEndian.PutUint32(dst, (binary.NativeEndian.Uint32(src)^mask)>>8)
		dst, src = dst[3:], src[4:]
	}
	if len(src) >= 4 && len(dst) == 3 {
		var last [4]byte
		packLittlePlain(last[:], src[:4], mask)
		copy(dst, last[:])
	}
}

// packBigPlain is the plain Go version for the encoding of big-endian samples.
//
// Parameters: refer to [resize24].
func packBigPlain(dst, src []byte, mask uint32) {
	for len(src) >= 4 && len(dst) >= 4 {
		binary.BigEndian.PutUint32(dst, binary.NativeEndian.Uint32(src)^mask)
		dst, src = dst[3:], src[4:]
	}
	if len(src) >= 4 && len(dst) == 3 {
		var last [4]byte
		packBigPlain(last[:], src[:4], mask)
		copy(dst, last[:])
	}
}
