// The decryption of ASF files
// Copyright (c) 2007 Reimar Doeffinger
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

// Ported to Go from libavformat/asfcrypt.c in FFmpeg 9.1.

package asf

import (
	"crypto/des"
	"crypto/rc4"
	"math/bits"
)

// keySize is the number of bytes in the key for a file. The first 12 bytes are for RC4, and the last 8 bytes are for DES.
const keySize = 20

// swapKeys contains the numbers for the two halves of the function MultiSwap. The last number of each half is a value to add,
// and the other numbers are odd factors.
type swapKeys [2][6]uint32

// inverse returns the number whose product with v is 1.
//
// Parameters:
//   - v: an odd number.
func inverse(v uint32) uint32 {
	x := v * v * v // The lowest 4 bits are correct.
	for range 3 {
		x *= 2 - v*x // This makes the number of correct bits two times larger.
	}
	return x
}

// mix calculates one half of the encryption.
//
// Parameters:
//   - k: the numbers for this half.
//   - v: the value.
func mix(k *[6]uint32, v uint32) uint32 {
	v *= k[0]
	for _, factor := range k[1:5] {
		v = bits.RotateLeft32(v, 16) * factor
	}
	return v + k[5]
}

// unmix is the opposite of the function mix.
//
// Parameters:
//   - k: the numbers for this half, with the inverse factors.
//   - v: the value.
func unmix(k *[6]uint32, v uint32) uint32 {
	v -= k[5]
	for i := 4; i > 0; i-- {
		v = bits.RotateLeft32(v*k[i], 16)
	}
	return v * k[0]
}

// encrypt encrypts 8 bytes.
//
// Parameters:
//   - state: the result for the 8 bytes before these.
//   - data: the bytes.
func (k *swapKeys) encrypt(state, data uint64) uint64 {
	first := mix(&k[0], uint32(data)+uint32(state))
	second := mix(&k[1], uint32(data>>32)+first)
	return uint64(uint32(state>>32)+first+second)<<32 | uint64(second)
}

// decrypt decrypts 8 bytes. The factors must be the inverse factors.
//
// Parameters:
//   - state: the result for the 8 bytes before these.
//   - data: the bytes.
func (k *swapKeys) decrypt(state, data uint64) uint64 {
	second := uint32(data)
	first := uint32(data>>32) - second - uint32(state>>32)
	high := unmix(&k[1], second) - first
	low := unmix(&k[0], first) - uint32(state)
	return uint64(high)<<32 | uint64(low)
}

// decrypt decrypts a part of a media object in its memory.
//
// Parameters:
//   - key: the key, with [keySize] bytes.
//   - data: the data.
func decrypt(key, data []byte) {
	if len(data) < 16 {
		for i := range data {
			data[i] ^= key[i]
		}
		return
	}
	// The error results are always nil, because the sizes of the keys are correct.
	stream, _ := rc4.NewCipher(key[:12])
	var pad [64]byte
	stream.XORKeyStream(pad[:], pad[:])
	var keys swapKeys
	for i := range 12 {
		keys[i/6][i%6] = little.Uint32(pad[4*i:]) | 1
	}

	// The last 8 bytes contain the key for the data.
	last := data[len(data)/8*8-8:][:8]
	var packetKey [8]byte
	for i := range packetKey {
		packetKey[i] = last[i] ^ pad[56+i]
	}
	block, _ := des.NewCipher(key[12:])
	block.Decrypt(packetKey[:], packetKey[:])
	for i := range packetKey {
		packetKey[i] ^= pad[48+i]
	}
	stream, _ = rc4.NewCipher(packetKey[:])
	stream.XORKeyStream(data, data)

	// The bytes before the last 8 bytes give the original value of the last 8 bytes.
	state := uint64(0)
	for i := 0; i < len(data)/8*8-8; i += 8 {
		state = keys.encrypt(state, little.Uint64(data[i:]))
	}
	for half := range keys {
		for i := range 5 {
			keys[half][i] = inverse(keys[half][i])
		}
	}
	value := bits.RotateLeft64(little.Uint64(packetKey[:]), 32)
	little.PutUint64(last, keys.decrypt(state, value))
}
