// Block Gilbert-Moore decoder
// Copyright (c) 2010 Thilo Borgmann <thilo.borgmann _at_ mail.de>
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

// Ported to Go from libavcodec/bgmc.c in FFmpeg 9.1.

package als

import (
	"sync"

	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	frequencyBits = 14 // The number of bits in a cumulative frequency.
	valueBits     = 18 // The number of bits in the state of the decoder.
	half          = 1 << (valueBits - 1)
	quarter       = half / 2

	lookupBits  = 6 // The number of bits that select an entry in the lookup table.
	resolutions = 6 // The number of possible resolutions of the frequencies.
)

// lookups returns the first symbol that is possible for each range of frequencies. The indexes are the resolution, the number of
// the frequency table, and the most significant bits of the frequency.
var lookups = sync.OnceValue(func() *[resolutions][16][1 << lookupBits]uint8 {
	list := new([resolutions][16][1 << lookupBits]uint8)
	for resolution := range list {
		for i := range list[resolution] {
			for j := range list[resolution][i] {
				symbol, limit := 1, uint16((j+1)<<(frequencyBits-lookupBits))
				for frequencies[i][symbol<<resolution] > limit {
					symbol++
				}
				list[resolution][i][j] = uint8(symbol)
			}
		}
	}
	return list
})

// gilbertMoore is a decoder for block Gilbert-Moore codes, which are a type of arithmetic code.
type gilbertMoore struct {
	r                *bitio.Reader
	high, low, value uint32
}

// newGilbertMoore reads the start of the codes.
//
// Parameters:
//   - r: the packet.
func newGilbertMoore(r *bitio.Reader) (gilbertMoore, error) {
	if r.Left() < valueBits {
		return gilbertMoore{}, audiodec.ErrPacket
	}
	return gilbertMoore{r: r, high: 1<<valueBits - 1, value: r.Bits(valueBits)}, nil
}

// end moves the position in the packet to the first bit after the codes.
func (g *gilbertMoore) end() { g.r.Skip(2 - valueBits) }

// read reads symbols.
//
// Parameters:
//   - dst: the function fills it.
//   - table: the number of the frequency table.
//   - resolution: the binary logarithm of the number of table entries for each symbol.
func (g *gilbertMoore) read(dst []int32, table, resolution int) {
	r, high, low, value := *g.r, g.high, g.low, g.value
	lookup, frequencies := &lookups()[resolution][table], frequencies[table]
	for i := range dst {
		size := high - low + 1
		target := ((value-low+1)<<frequencyBits - 1) / size
		symbol := int(lookup[target>>(frequencyBits-lookupBits)&(1<<lookupBits-1)])
		for uint32(frequencies[symbol<<resolution]) > target {
			symbol++
		}
		symbol--
		high = low + (size*uint32(frequencies[symbol<<resolution])-1<<frequencyBits)>>frequencyBits
		low += size * uint32(frequencies[(symbol+1)<<resolution]) >> frequencyBits
		for {
			switch {
			case high < half:
			case low >= half:
				value, low, high = value-half, low-half, high-half
			case low >= quarter && high < half+quarter:
				value, low, high = value-quarter, low-quarter, high-quarter
			default:
				goto next
			}
			low, high, value = low*2, high*2+1, value*2+r.Bit()
		}
	next:
		dst[i] = int32(symbol)
	}
	*g.r, g.high, g.low, g.value = r, high, low, value
}
