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

package webp

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// randomWriter writes lossless pictures with random transforms, codes and symbols. All pictures are correct.
type randomWriter struct {
	bitio.LittleWriter
	*rand.Rand
}

// flag writes a random bit and returns it.
//
// Parameters:
//   - chance: the bit is one in 1 of this number of calls.
func (w *randomWriter) flag(chance int) bool {
	set := w.IntN(chance) == 0
	if set {
		w.Bits(1, 1)
	} else {
		w.Bits(1, 0)
	}
	return set
}

// randomCode is a prefix code.
type randomCode struct {
	symbols []int
	bits    map[int]string // The bits of a symbol, as text.
}

// write writes a random symbol and returns it.
//
// Parameters:
//   - w: gets the bits.
//   - allows: tells if a symbol is possible.
func (c *randomCode) write(w *randomWriter, allows func(symbol int) bool) int {
	for {
		if symbol := c.symbols[w.IntN(len(c.symbols))]; allows(symbol) {
			w.text(c.bits[symbol])
			return symbol
		}
	}
}

// text writes bits.
//
// Parameters:
//   - bits: the bits as text.
func (w *randomWriter) text(bits string) {
	for _, b := range bits {
		w.Bits(1, uint32(b-'0'))
	}
}

// split makes a complete prefix code.
//
// Parameters:
//   - symbols: the symbols.
//   - longest: the largest number of bits.
func (w *randomWriter) split(symbols []int, longest int) *randomCode {
	leaves := []int{0}
	for len(leaves) < len(symbols) {
		if i := w.IntN(len(leaves)); leaves[i] < longest {
			leaves[i]++
			leaves = append(leaves, leaves[i])
		}
	}
	return assign(symbols, leaves)
}

// assign makes the codes from their lengths.
//
// Parameters:
//   - symbols: the symbols. The function sorts them.
//   - lengths: the number of bits for each symbol.
func assign(symbols, lengths []int) *randomCode {
	type leaf struct{ length, symbol int }
	leaves := make([]leaf, len(symbols))
	for i := range symbols {
		leaves[i] = leaf{lengths[i], symbols[i]}
	}
	slices.SortFunc(leaves, func(a, b leaf) int { return (a.length-b.length)*1e6 + a.symbol - b.symbol })
	c, next := &randomCode{bits: map[int]string{}}, 0
	for _, l := range leaves {
		text := make([]byte, l.length)
		for i := range text {
			text[i] = '0' + byte(next>>(15-i-1)&1)
		}
		c.symbols, c.bits[l.symbol] = append(c.symbols, l.symbol), string(text)
		next += 1 << (15 - l.length)
	}
	return c
}

// code writes a code with random symbols.
//
// Parameters:
//   - limit: the symbols are less than this number. Symbol 0 is always in the code.
//   - size: the number of symbols of the alphabet.
func (w *randomWriter) code(limit, size int) *randomCode {
	if kind := w.IntN(6); kind < 2 {
		w.Bits(1, 1)
		w.Bits(1, uint32(kind))
		w.Bits(2, 0) // The first symbol is 0, with one bit.
		if kind == 0 {
			return &randomCode{[]int{0}, map[int]string{0: ""}}
		}
		second := 1 + w.IntN(min(limit, 256)-1)
		w.Bits(8, uint32(second))
		return &randomCode{[]int{0, second}, map[int]string{0: "0", second: "1"}}
	}
	symbols := append([]int{0}, w.Perm(limit)...)
	symbols = symbols[:1+w.IntN(min(limit, 60))]
	slices.Sort(symbols)
	symbols = slices.Compact(symbols)
	c := w.split(symbols, 15)

	// The code for the lengths has 13 symbols with 4 bits, and 6 symbols with 5 bits.
	w.Bits(1, 0)
	w.Bits(4, 15)
	lengths, all := make([]int, 19), make([]int, 19)
	for i, symbol := range sizeOrder {
		lengths[i], all[i] = 4+i/13, int(symbol)
		w.Bits(3, uint32(lengths[i]))
	}
	first := assign(all, lengths)
	w.Bits(1, 0) // There are lengths for all symbols.
	last := 8
	for i := 0; i < size; {
		length := len(c.bits[i])
		run := 1
		for i+run < size && len(c.bits[i+run]) == length {
			run++
		}
		_, isKnown := c.bits[i]
		switch {
		case !isKnown || length == 0:
			length = 0
			run = 1
			for next := i + 1; next < size && len(c.bits[next]) == 0; next++ {
				run++
			}
			if isKnown { // The code has only one symbol. Its length is not important.
				length, run, last = 1, 1, 1
				w.text(first.bits[1])
			} else if run >= 11 {
				run = min(run, 138)
				w.text(first.bits[18])
				w.Bits(7, uint32(run-11))
			} else if run >= 3 {
				w.text(first.bits[17])
				w.Bits(3, uint32(run-3))
			} else {
				run = 1
				w.text(first.bits[0])
			}
		case run >= 3 && length == last:
			run = min(run, 6)
			w.text(first.bits[16])
			w.Bits(2, uint32(run-3))
		default:
			run, last = 1, length
			w.text(first.bits[length])
		}
		i += run
	}
	return c
}

// image writes a picture and returns the green values. These are correct only if all pixels are literals.
//
// Parameters:
//   - width, height: the size.
//   - limit: the green values are less than this number.
//   - isPrimary: the picture can have more than one group of codes.
//   - isPlain: the picture has only literals, and the red values are 0.
func (w *randomWriter) image(width, height, limit int, isPrimary, isPlain bool) (values []int) {
	size := 0
	if !isPlain && w.flag(2) {
		bits := 1 + w.IntN(11)
		size = 1 << bits
		w.Bits(4, uint32(bits))
	} else if isPlain {
		w.Bits(1, 0)
	}
	shift, count, blocks := 0, 1, []int(nil)
	if isPrimary && w.flag(2) {
		shift, count = 2+w.IntN(3), 1+w.IntN(6)
		w.Bits(3, uint32(shift-2))
		blocks = w.image((width+1<<shift-1)>>shift, (height+1<<shift-1)>>shift, count, false, true)
		count = slices.Max(blocks) + 1
	}
	any := func(int) bool { return true }
	groups := make([][5]*randomCode, count)
	for i := range groups {
		green := literals + lengths + size
		if limit < literals || isPlain {
			green = limit
		}
		red := literals
		if isPlain {
			red = 1
		}
		if red == 1 {
			groups[i] = [5]*randomCode{w.code(max(green, 2), literals+lengths+size), w.single(), w.code(literals, literals), w.code(literals, literals), w.code(distances, distances)}
			continue
		}
		groups[i] = [5]*randomCode{w.code(green, literals+lengths+size), w.code(red, literals), w.code(literals, literals), w.code(literals, literals), w.code(distances, distances)}
	}
	for at := 0; at < width*height; at++ {
		g := &groups[0]
		if blocks != nil {
			g = &groups[blocks[(at/width>>shift)*((width+1<<shift-1)>>shift)+at%width>>shift]]
		}
		green := g[0].write(w, func(v int) bool {
			return v < limit || v >= literals && limit >= literals && (v >= literals+lengths || at >= width && w.IntN(4) == 0)
		})
		values = append(values, green)
		switch {
		case green < literals:
			g[1].write(w, any)
			g[2].write(w, any)
			g[3].write(w, any)
		case green < literals+lengths:
			at += w.number(green-literals) - 1
			w.number(g[4].write(w, any))
		}
	}
	return values
}

// single writes a code with only the symbol 0.
func (w *randomWriter) single() *randomCode {
	w.Bits(4, 1)
	return &randomCode{[]int{0}, map[int]string{0: ""}}
}

// number writes the remaining bits of a length or a distance, and returns the number.
//
// Parameters:
//   - prefix: the symbol.
func (w *randomWriter) number(prefix int) int {
	if prefix < 4 {
		return prefix + 1
	}
	extra := (prefix - 2) >> 1
	v := w.IntN(1 << extra)
	w.Bits(extra, uint32(v))
	return (2+prefix&1)<<extra + v + 1
}

// lossless writes a picture without the header.
//
// Parameters:
//   - width, height: the size.
func (w *randomWriter) lossless(width, height int) {
	full := width
	for _, kind := range w.Perm(4)[:w.IntN(5)] {
		w.Bits(1, 1)
		w.Bits(2, uint32(kind))
		switch transformKind(kind) {
		case transformPredictor, transformColors:
			shift, limit := 2+w.IntN(4), literals
			if transformKind(kind) == transformPredictor {
				if limit = 14; width < full {
					limit = 3 // FFmpeg uses pixels without a value for the other types in this case.
				}
			}
			w.Bits(3, uint32(shift-2))
			w.image((width+1<<shift-1)>>shift, (height+1<<shift-1)>>shift, limit, false, false)
		case transformPalette:
			count := 1 + w.IntN([]int{2, 4, 16, 256}[w.IntN(4)])
			w.Bits(8, uint32(count-1))
			w.image(count, 1, literals, false, false)
			for _, most := range []int{2, 4, 16} {
				if count <= most {
					width = (width + 1) / 2
				}
			}
		}
	}
	w.Bits(1, 0)
	w.image(width, height, literals, true, false)
}

// newChunk returns a chunk.
//
// Parameters:
//   - tag: its type.
//   - parts: its contents.
func newChunk(tag string, parts ...[]byte) []byte {
	data := slices.Concat(parts...)
	out := binary.LittleEndian.AppendUint32([]byte(tag), uint32(len(data)))
	if out = append(out, data...); len(data)%2 != 0 {
		out = append(out, 0)
	}
	return out
}

// These are the types of the pictures in the tests.
const (
	kindLossless = iota
	kindLossy
	kindTransparent
	kinds
)

// newPicture returns the chunks of a random picture, and its size.
//
// Parameters:
//   - random: gives the random numbers.
//   - kind: the type.
func newPicture(random *rand.Rand, kind int) (chunks []byte, width, height int) {
	width, height = 1+random.IntN(50), 1+random.IntN(50)
	w := &randomWriter{Rand: random}
	if kind == kindLossless {
		w.Bits(8, 0x2F)
		w.Bits(14, uint32(width-1))
		w.Bits(14, uint32(height-1))
		w.Bits(4, 0)
		w.lossless(width, height)
		return newChunk("VP8L", w.Bytes()), width, height
	}
	noise := func(size int) []byte {
		data := make([]byte, size)
		for i := range data {
			data[i] = byte(random.Uint32())
		}
		return data
	}
	if kind == kindTransparent {
		header, data := byte(random.IntN(4)<<2), noise(width*height)
		if random.IntN(2) == 0 {
			header |= 1
			w.lossless(width, height)
			data = w.Bytes()
		} else {
			for i, v := range data { // Most of the pixels are completely transparent or not transparent.
				data[i] = [4]byte{0, 0, 255, v}[v&3]
			}
		}
		chunks = newChunk("ALPH", []byte{header}, data)
	}
	// Almost all random bits after the header are a correct frame.
	const first = 4000
	header := []byte{0x10 | first&7<<5, first >> 3 & 0xFF, first >> 11, 0x9D, 0x01, 0x2A, byte(width), 0, byte(height), 0, 0}
	const part = 0x148 // The size of a part with coefficients, if there is more than one.
	data := noise(3 * first)
	for i := range 7 {
		copy(data[first-1+3*i:], []byte{part & 0xFF, part >> 8, 0})
	}
	for _, count := range []int{1, 2, 4, 8} { // An encoder cannot start a part with the byte 0xFF.
		for i := range count {
			data[first-1+3*(count-1)+part*i] &= 0x7F
		}
	}
	return append(chunks, newChunk("VP8 ", header, data)...), width, height
}
