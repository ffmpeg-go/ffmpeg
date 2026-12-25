// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/crc.c in FFmpeg 9.1.

// Package crc calculates the cyclic redundancy checks that codecs and file formats use.
package crc

import (
	"encoding/binary"
	"math/bits"
)

// Table is the definition of a check. Its register starts with the first bit of the data, which is the most significant
// bit of the first byte. For a check of n bits, the register is in the n most significant bits of a 32-bit number.
type Table struct {
	bits  uint
	steps [8][256]uint32 // steps[i][b] is the effect of the byte b that comes before i other bytes.
}

// These are the checks with their usual names. The numbers are the polynomials.
var (
	ATM8    = New(8, 0x07)
	EBU8    = New(8, 0x1D)
	ANSI16  = New(16, 0x8005)
	CCITT16 = New(16, 0x1021)
	IEEE24  = New(24, 0x864CFB)
	IEEE32  = New(32, 0x04C11DB7)

	ANSI16Reflected = NewReflected(16, 0x8005)
)

// New makes a table.
//
// Parameters:
//   - bits: the size of the result, from 8 to 32.
//   - polynomial: the polynomial without its highest bit.
func New(bits uint, polynomial uint32) *Table {
	t := &Table{bits: bits}
	polynomial <<= 32 - bits
	for b := range t.steps[0] {
		c := uint32(b) << 24
		for range 8 {
			c = c<<1 ^ polynomial&-(c>>31)
		}
		t.steps[0][b] = c
	}
	for i := 1; i < len(t.steps); i++ {
		for b, c := range t.steps[i-1] {
			t.steps[i][b] = c<<8 ^ t.steps[0][c>>24]
		}
	}
	return t
}

// Update adds data to a check. The first call uses the initial value of the check, which is usually zero.
//
// Parameters:
//   - value: the result of the last call.
//   - data: the bytes.
func (t *Table) Update(value uint32, data []byte) uint32 {
	c := value << (32 - t.bits)
	s := &t.steps
	for ; len(data) >= 8; data = data[8:] {
		v := binary.BigEndian.Uint64(data) ^ uint64(c)<<32
		c = s[7][v>>56] ^ s[6][v>>48&0xFF] ^ s[5][v>>40&0xFF] ^ s[4][v>>32&0xFF] ^
			s[3][v>>24&0xFF] ^ s[2][v>>16&0xFF] ^ s[1][v>>8&0xFF] ^ s[0][v&0xFF]
	}
	for _, b := range data {
		c = c<<8 ^ s[0][byte(c>>24)^b]
	}
	return c >> (32 - t.bits)
}

// Reflected is the definition of a check that starts with the least significant bit of each byte.
type Reflected struct{ steps [8][256]uint32 }

// NewReflected makes a table for a check that starts with the least significant bit.
//
// Parameters: refer to [New]. The order of the bits in the polynomial is the usual one.
func NewReflected(size uint, polynomial uint32) *Reflected {
	t := &Reflected{}
	polynomial = bits.Reverse32(polynomial << (32 - size))
	for b := range t.steps[0] {
		c := uint32(b)
		for range 8 {
			c = c>>1 ^ polynomial&-(c&1)
		}
		t.steps[0][b] = c
	}
	for i := 1; i < len(t.steps); i++ {
		for b, c := range t.steps[i-1] {
			t.steps[i][b] = c>>8 ^ t.steps[0][c&0xFF]
		}
	}
	return t
}

// Update adds data to a check. Refer to [Table.Update].
//
// Parameters:
//   - value: the result of the last call.
//   - data: the bytes.
func (t *Reflected) Update(value uint32, data []byte) uint32 {
	c, s := value, &t.steps
	for ; len(data) >= 8; data = data[8:] {
		v := binary.LittleEndian.Uint64(data) ^ uint64(c)
		c = s[7][v&0xFF] ^ s[6][v>>8&0xFF] ^ s[5][v>>16&0xFF] ^ s[4][v>>24&0xFF] ^
			s[3][v>>32&0xFF] ^ s[2][v>>40&0xFF] ^ s[1][v>>48&0xFF] ^ s[0][v>>56]
	}
	for _, b := range data {
		c = c>>8 ^ s[0][byte(c)^b]
	}
	return c
}
