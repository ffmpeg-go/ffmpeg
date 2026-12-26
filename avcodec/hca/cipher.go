// CRI HCA decoder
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

// Ported to Go from libavcodec/hcadec.c in FFmpeg 9.1.

package hca

// cipher replaces the bytes of a packet. A game can use it to protect its sound.
type cipher [256]byte

// newCipher creates the table of the cipher.
//
// Parameters:
//   - kind: 0 for no change, or 56 for a key of 56 bits. The table is zero for another kind.
//   - key: the key of the game.
//   - subkey: the number that changes the key for this file, or zero.
func newCipher(kind int, key uint64, subkey uint16) *cipher {
	c := new(cipher)
	switch {
	case kind == 0:
		for i := range c {
			c[i] = byte(i)
		}
	case kind == 56 && key != 0:
		if subkey != 0 {
			key *= uint64(subkey)<<16 | uint64(^subkey+2)
		}
		c.fill(key)
	}
	return c
}

// fill calculates the table for a key of 56 bits. The key gives a permutation for the high half of a byte. For each high half,
// it gives a permutation for the low half.
//
// Parameters:
//   - key: the key.
func (c *cipher) fill(key uint64) {
	if key != 0 {
		key--
	}
	var k [7]byte
	for i := range k {
		k[i] = byte(key >> (8 * i))
	}
	seeds := [16]byte{
		k[1], k[1] ^ k[6], k[2] ^ k[3], k[2], k[2] ^ k[1], k[3] ^ k[4], k[3], k[3] ^ k[2],
		k[4] ^ k[5], k[4], k[4] ^ k[3], k[5] ^ k[6], k[5], k[5] ^ k[4], k[6] ^ k[1], k[6],
	}
	var base [256]byte
	high := permutation(k[0])
	for i, seed := range seeds {
		for j, low := range permutation(seed) {
			base[i*16+j] = high[i]<<4 | low
		}
	}
	// The values 0 and 255 do not change.
	position := 1
	for i := 1; i <= len(base); i++ {
		if v := base[byte(i*17)]; v != 0 && v != 0xFF {
			c[position] = v
			position++
		}
	}
	c[0xFF] = 0xFF
}

// permutation returns the numbers from 0 to 15 in a sequence that depends on a key.
//
// Parameters:
//   - key: the key.
func permutation(key byte) (out [16]byte) {
	factor, term := key&1<<3|5, key&0xE|1
	key >>= 4
	for i := range out {
		key = (key*factor + term) & 0xF
		out[i] = key
	}
	return out
}

// apply returns the packet without the cipher.
//
// Parameters:
//   - dst: the memory for the result.
//   - packet: the packet.
func (c *cipher) apply(dst, packet []byte) []byte {
	dst = dst[:0]
	for _, v := range packet {
		dst = append(dst, c[v])
	}
	return dst
}
