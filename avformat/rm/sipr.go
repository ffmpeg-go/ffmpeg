// The order of the data in RealAudio files with the codec Sipr
// Copyright (c) 2003-2008 The FFmpeg Project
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

// Ported to Go from libavformat/rmsipr.c in FFmpeg 9.1.

// Package rm contains the parts of the RealMedia format that other formats also use.
package rm

// SiprPacketSizes contains the size of a packet for each flavor of the codec Sipr.
var SiprPacketSizes = [4]int{29, 19, 37, 20}

// siprSwaps lists the pairs of blocks that change places.
var siprSwaps = [38][2]uint8{
	{0, 63}, {1, 22}, {2, 44}, {3, 90}, {5, 81}, {7, 31}, {8, 86}, {9, 58}, {10, 36}, {12, 68}, {13, 39}, {14, 73}, {15, 53},
	{16, 69}, {17, 57}, {19, 88}, {20, 34}, {21, 71}, {24, 46}, {25, 94}, {26, 54}, {28, 75}, {29, 50}, {32, 70}, {33, 92},
	{35, 74}, {38, 85}, {40, 56}, {42, 87}, {43, 65}, {45, 59}, {48, 79}, {49, 93}, {51, 89}, {55, 95}, {61, 76}, {67, 83},
	{77, 80},
}

// ReorderSipr puts the data of the codec Sipr in the correct order.
//
// Parameters:
//   - data: the data of a full group of frames. It changes.
//   - size: the total number of bytes.
func ReorderSipr(data []byte, size int) {
	const blocks = 96
	block := size * 2 / blocks // The number of half bytes in a block.
	// nibble returns a half byte and its number of shifts.
	nibble := func(i int) (value byte, shift int) {
		shift = 4 * (i & 1)
		return data[i>>1] >> shift & 0xF, shift
	}
	for _, swap := range siprSwaps {
		a, b := block*int(swap[0]), block*int(swap[1])
		for range block {
			x, shiftX := nibble(a)
			y, shiftY := nibble(b)
			data[a>>1] ^= (x ^ y) << shiftX
			data[b>>1] ^= (x ^ y) << shiftY
			a, b = a+1, b+1
		}
	}
}
