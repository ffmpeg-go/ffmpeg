// Random EVC streams for tests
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

// Package evctest makes EVC streams with random headers for tests.
package evctest

import (
	"encoding/binary"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avcodec/cbs"
	"github.com/avsuite-go/ffmpeg/avcodec/evc"
)

// generator writes random elements.
type generator struct {
	random *rand.Rand
	*cbs.Coder

	// These elements of the parameter sets change the header of a slice.
	profile, chroma, orderBits, groupBits, tileBits         int
	mergeOffsets, loopFilter, order, tiles, arbitrarySlices bool
}

// number returns a random number.
//
// Parameters:
//   - low, high: the limits. The two numbers are possible results.
func (g *generator) number(low, high int) int { return low + g.random.IntN(high-low+1) }

// ue writes a random number with an Exp-Golomb code, and returns it.
//
// Parameters:
//   - low, high: the limits.
func (g *generator) ue(low, high int) int {
	v := g.number(low, high)
	g.UE("", &v, low, high)
	return v
}

// flag writes a random flag, and returns it.
func (g *generator) flag() bool {
	v := g.random.IntN(2)
	g.WriteBits(1, uint32(v))
	return v != 0
}

// bits writes random bits.
//
// Parameters:
//   - count: the number of bits.
func (g *generator) bits(count int) {
	for ; count > 0; count-- {
		g.WriteBits(1, g.random.Uint32()&1)
	}
}

// repeat calls a function several times.
//
// Parameters:
//   - count: the number of calls.
//   - f: the function.
func repeat(count int, f func()) {
	for range count {
		f()
	}
}

// Stream makes a file with parameter sets and slices. The slices have random data after their headers.
//
// Parameters:
//   - seed: a number that selects the stream.
//   - count: the number of slices.
func Stream(seed uint64, count int) (file []byte) {
	g := &generator{random: rand.New(rand.NewPCG(seed, 0)), Coder: cbs.NewWriter()}
	unit := func(kind, layer int, write func()) {
		g.WriteBits(16, uint32(kind+1)<<9|uint32(layer)<<6)
		write()
		g.WriteBits(1, 1)
		repeat(-g.Position()&7, func() { g.WriteBits(1, 0) })
		data := g.Take()
		file = append(binary.BigEndian.AppendUint32(file, uint32(len(data))), data...)
	}
	for i := range count {
		isKey := i%16 == 0 || i == count-1 // The end of the file must be the end of a picture.
		if isKey {
			unit(evc.UnitSPS, 0, g.sps)
			unit(evc.UnitPPS, 0, g.pps)
		}
		if g.number(0, 3) == 0 {
			unit([]int{evc.UnitAPS, evc.UnitAPS + 1, evc.UnitMessages}[g.random.IntN(3)], 0, func() { g.bits(100) })
		}
		kind, layer := evc.UnitSlice, 0
		if isKey {
			kind = evc.UnitKeySlice
		} else if g.groupBits > 0 {
			layer = g.number(0, g.groupBits)
		}
		unit(kind, layer, func() { g.slice(isKey, i) })
	}
	return file
}

// sps writes a sequence parameter set.
func (g *generator) sps() {
	g.profile = g.number(0, 1)
	g.ue(0, 0) // The program that opens the stream must find the same size in all sets.
	g.WriteBits(8, uint32(g.profile))
	g.bits(8 + 64)
	if g.chroma == 0 {
		g.chroma = g.number(1, 3)
	}
	g.ue(g.chroma, g.chroma)
	repeat(2, func() { g.ue(256, 256) })
	g.ue(2, 2)
	g.ue(2, 2)
	if g.flag() {
		repeat(5, func() { g.ue(0, 6) })
	}
	if g.flag() {
		repeat(2, func() { g.ue(0, 6) })
	}
	g.mergeOffsets = false
	if g.flag() {
		g.bits(3)
		g.mergeOffsets = g.flag()
		g.bits(1)
	}
	if g.flag() && g.flag() {
		g.ue(0, 6)
	}
	repeat(2, func() {
		if g.flag() {
			g.bits(1)
		}
	})
	g.bits(1)
	g.loopFilter = g.flag()
	g.bits(1)
	hasLists := g.flag()
	g.order = g.flag()
	g.bits(2)
	g.orderBits, g.groupBits = 0, 0
	if g.order {
		g.orderBits = g.ue(0, 12) + 4
	}
	if !g.order || !hasLists {
		if g.groupBits = g.ue(0, 5); g.groupBits == 0 {
			g.ue(0, 5)
		}
	}
	if hasLists {
		g.lists()
	} else {
		g.ue(0, 20)
	}
	if g.flag() {
		repeat(4, func() { g.ue(8, 8) })
	}
	if g.flag() {
		g.tables()
	}
	if g.flag() {
		g.usability()
	}
}

// lists writes the lists of reference pictures.
func (g *generator) lists() {
	pictures := g.ue(0, 15)
	g.bits(1)
	kinds := 2
	if g.flag() {
		kinds = 1
	}
	repeat(kinds, func() {
		repeat(g.ue(0, 5), func() {
			repeat(g.ue(0, pictures), func() {
				if g.ue(0, 3) != 0 {
					g.bits(1)
				}
			})
		})
	})
}

// tables writes the tables for the quantizer of the colors.
func (g *generator) tables() {
	count := 2
	if g.flag() {
		count = 1
	}
	g.bits(1)
	repeat(count, func() {
		repeat(g.ue(0, 57)+1, func() {
			g.bits(6)
			g.ue(0, 80)
		})
	})
}

// usability writes the usability information.
func (g *generator) usability() {
	if g.flag() {
		custom := g.number(0, 1)
		g.WriteBits(8, uint32(254+custom))
		g.bits(32 * custom)
	}
	if g.flag() {
		g.bits(1)
	}
	if g.flag() {
		g.bits(4)
		if g.flag() {
			g.bits(24)
		}
	}
	if g.flag() {
		repeat(2, func() { g.ue(0, 5) })
	}
	g.bits(2)
	if g.flag() {
		g.WriteBits(32, uint32(g.number(0, 1001)))
		g.WriteBits(32, uint32(g.number(1, 60000)))
		g.bits(1)
	}
	models := 0
	repeat(2, func() {
		if !g.flag() {
			return
		}
		models++
		buffers := g.ue(0, 31) + 1
		g.bits(8)
		repeat(buffers, func() {
			repeat(2, func() { g.ue(0, 100000) })
			g.bits(1)
		})
		g.bits(20)
	})
	if models > 0 {
		g.bits(1)
	}
	g.bits(1)
	if g.flag() {
		g.bits(1)
		repeat(6, func() { g.ue(0, 16) })
	}
}

// pps writes a picture parameter set.
func (g *generator) pps() {
	g.ue(0, 0)
	g.ue(0, 0)
	repeat(3, func() { g.ue(0, 15) })
	g.bits(1)
	columns, rows := 1, 1
	if g.tiles = !g.flag(); g.tiles {
		columns, rows = g.ue(0, 19)+1, g.ue(0, 21)+1
		if !g.flag() {
			repeat(columns+rows-2, func() { g.ue(0, 10) })
		}
		g.bits(1)
		g.ue(0, 31)
	}
	g.tileBits = g.ue(0, 15) + 1
	if g.flag() {
		g.bits(columns * rows * g.tileBits)
	}
	if g.flag() {
		g.bits(5)
	}
	g.arbitrarySlices = g.flag()
	g.bits(1)
	if g.flag() {
		g.ue(0, 6)
	}
}

// slice writes a slice.
//
// Parameters:
//   - isKey: true for a key frame.
//   - position: the number of the picture.
func (g *generator) slice(isKey bool, position int) {
	g.ue(0, 0)
	if g.tiles {
		hasOneTile := g.flag()
		g.bits(g.tileBits)
		if !hasOneTile {
			if g.arbitrarySlices && g.flag() {
				repeat(g.ue(0, 20)+1, func() { g.ue(0, 10) })
			} else {
				g.bits(g.tileBits)
			}
		}
	}
	kind := 2
	if !isKey {
		kind = g.number(0, 2)
	}
	g.ue(kind, kind)
	if isKey {
		g.bits(1)
	}
	if g.mergeOffsets && kind != 2 {
		g.bits(1)
	}
	if g.loopFilter {
		components := 0
		isEnabled := g.flag()
		if isEnabled {
			g.bits(6)
			components = g.number(0, 3)
			g.WriteBits(2, uint32(components))
			if g.chroma < 3 && components > 0 {
				g.bits(5)
			}
		} else if g.chroma == 3 {
			g.WriteBits(2, 0)
		}
		if g.chroma == 3 {
			g.bits(6 * (components&1 + components>>1))
		}
	}
	if g.order && !isKey {
		position += g.number(0, 1) // Some pictures have the same position. Then they are one picture.
		g.WriteBits(g.orderBits, uint32(position)&(1<<g.orderBits-1))
	}
	g.bits(200)
}
