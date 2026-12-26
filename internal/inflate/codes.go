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

package inflate

import "math/bits"

const (
	maxLiterals   = 288
	maxDistances  = 32
	usedLiterals  = 286
	usedDistances = 30
	endOfBlock    = 256
	longestCode   = 15

	// These are the numbers of bits that select an entry in the first part of a table.
	literalRoot  = 10
	distanceRoot = 9
	sizeRoot     = 7
)

// kind is the function of a code.
type kind uint32

// These are the values of [kind].
const (
	literal  kind = iota // The value is a byte, or a length of a code.
	match                // The value is the smallest length or distance. More bits follow the code.
	blockEnd             // There are no more codes in the block.
	link                 // The value is the start of a part of the table for longer codes.
	invalid
)

// entry is the information about one code. It contains the number of bits in the code, the number of bits after the code, the
// kind and the value.
type entry uint32

const (
	extraShift = 4
	kindShift  = 8
	valueShift = 16
)

// newEntry makes an entry.
//
// Parameters:
//   - k: the kind.
//   - value: the value.
//   - extra: the number of bits after the code.
func newEntry(k kind, value int, extra uint) entry {
	return entry(value)<<valueShift | entry(k)<<kindShift | entry(extra)<<extraShift
}

// size returns the number of bits in the code.
func (e entry) size() uint { return uint(e & 15) }

// extra returns the number of bits after the code.
func (e entry) extra() uint { return uint(e >> extraShift & 15) }

// kind returns the function of the code.
func (e entry) kind() kind { return kind(e >> kindShift & 255) }

// value returns the value.
func (e entry) value() int { return int(e >> valueShift) }

// sizeOrder is the order of the lengths of the codes for the lengths.
var sizeOrder = [19]uint8{16, 17, 18, 0, 8, 7, 9, 6, 10, 5, 11, 4, 12, 3, 13, 2, 14, 1, 15}

// repeats contains the codes that repeat a length.
var repeats = [3]struct {
	base int
	bits uint
}{{3, 2}, {3, 3}, {11, 7}}

// These are the entries for all symbols and the lengths of the codes in the format.
var (
	literalValues  [maxLiterals]entry
	distanceValues [maxLiterals]entry
	fixedLengths   [maxLiterals]uint8
	fixedDistances [maxDistances]uint8
)

func init() {
	for i := range fixedLengths {
		switch {
		case i < 144:
			fixedLengths[i] = 8
		case i < 256:
			fixedLengths[i] = 9
		case i < 280:
			fixedLengths[i] = 7
		default:
			fixedLengths[i] = 8
		}
	}
	for i := range fixedDistances {
		fixedDistances[i] = 5
	}
	for i := range literalValues {
		literalValues[i], distanceValues[i] = newEntry(literal, i, 0), newEntry(invalid, 0, 0)
		if i > endOfBlock {
			literalValues[i] = newEntry(invalid, 0, 0)
		}
	}
	literalValues[endOfBlock] = newEntry(blockEnd, 0, 0)
	for i, base := 0, 3; i < 28; i++ {
		extra := uint(max(i/4-1, 0))
		literalValues[endOfBlock+1+i] = newEntry(match, base, extra)
		base += 1 << extra
	}
	literalValues[endOfBlock+29] = newEntry(match, longestMatch, 0)
	for i, base := 0, 1; i < usedDistances; i++ {
		extra := uint(max(i/2-1, 0))
		distanceValues[i] = newEntry(match, base, extra)
		base += 1 << extra
	}
}

// codes is a table of prefix codes. The first bits of the data select an entry in the first part. If the code is longer, the
// entry is a link to a different part, in which the next bits select the entry.
type codes struct {
	table []entry
	root  uint // The number of bits that select an entry in the first part.
	empty bool // There are no codes.
}

// find returns the entry of the first code in some bits. The entry contains the size of the full code.
//
// Parameters:
//   - hold: the bits. The first one is in the low bit. Those that are not known are zero.
func (c *codes) find(hold uint64) entry {
	e := c.table[hold&(1<<c.root-1)]
	if e.kind() == link {
		e = c.table[uint64(e.value())+hold>>c.root&(1<<e.extra()-1)]
	}
	return e
}

// build makes the table. The result is false if the lengths are not correct.
//
// Parameters:
//   - lengths: the length of the code of each symbol, or zero for a symbol without a code.
//   - values: the entry of each symbol, or nil if the value is the symbol.
//   - root: the largest number of bits that select an entry in the first part.
func (c *codes) build(lengths []uint8, values *[maxLiterals]entry, root uint) bool {
	var counts [longestCode + 1]int
	for _, n := range lengths {
		counts[n]++
	}
	longest := uint(longestCode)
	for longest > 0 && counts[longest] == 0 {
		longest--
	}
	c.root, c.empty = root, longest == 0
	size := 1 << root
	if cap(c.table) < size {
		c.table = make([]entry, size, 4*size)
	}
	c.table = c.table[:size]
	// A code that does not exist has one bit, so that the decoder finds the error.
	for i := range c.table {
		c.table[i] = newEntry(invalid, 0, 0) | 1
	}
	if c.empty {
		return true
	}

	// Sort the symbols by the length of their codes.
	counts[0] = 0
	left := 1 // The number of codes of the current length that are not in use.
	var offsets [longestCode + 2]int
	for n := 1; n <= longestCode; n++ {
		left = 2*left - counts[n]
		if left < 0 {
			return false
		}
		offsets[n+1] = offsets[n] + counts[n]
	}
	if left > 0 && (values == nil || longest != 1) {
		return false // Only one code with one bit is correct if some codes are not in use.
	}
	var sorted [maxLiterals]uint16
	next := offsets
	for symbol, n := range lengths {
		if n != 0 {
			sorted[next[n]] = uint16(symbol)
			next[n]++
		}
	}

	code := uint32(0) // The bits of a code are in the inverse order in the data.
	index := 0
	part, partBits, prefix := 0, uint(0), ^uint32(0)
	for n := uint(1); n <= longest; n++ {
		for remaining := counts[n]; remaining > 0; remaining-- {
			symbol := int(sorted[index])
			index++
			e := newEntry(literal, symbol, 0)
			if values != nil {
				e = values[symbol]
			}
			e |= entry(n)
			reversed := bits.Reverse32(code) >> (32 - n)
			if n <= root {
				for i := reversed; i < 1<<root; i += 1 << n {
					c.table[i] = e
				}
			} else {
				if low := reversed & (1<<root - 1); low != prefix {
					// Find the number of bits that all codes with this start need.
					prefix, partBits = low, n-root
					for free := 1<<partBits - remaining; free > 0 && partBits+root < longest; {
						partBits++
						free = 2*free - counts[partBits+root]
					}
					part = len(c.table)
					for range 1 << partBits {
						c.table = append(c.table, newEntry(invalid, 0, 0)|1)
					}
					c.table[low] = newEntry(link, part, partBits) | entry(root)
				}
				for i := reversed >> root; i < 1<<partBits; i += 1 << (n - root) {
					c.table[part+int(i)] = e
				}
			}
			code++
		}
		code <<= 1
	}
	return true
}
