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

package bitio

import (
	"cmp"
	"errors"
	"math/bits"
	"slices"
)

// Code is one code of a table for variable-length codes.
type Code struct {
	Bits   uint32 // The code. The last bit is the lowest one. In a little-endian table, the first bit is the lowest one.
	Length int    // The number of bits, from 1 to 32. Zero if the code does not exist.
	Symbol int32  // The meaning of the code.
}

// VLC is a table for variable-length codes, such as Huffman codes. The first level shows the meaning of short codes
// directly. For a long code, it gives the position of a table for the remaining bits.
type VLC struct {
	entries []vlcEntry
	bits    int // The size of an index into the first level.
}

// vlcEntry is the result for one index.
type vlcEntry struct {
	symbol int32 // The symbol, or the position of the next table.
	length int8  // The number of bits to read. If it is negative, it is the size of an index into the next table.
}

// NewVLC makes a table for a [Reader].
//
// Parameters:
//   - size: the number of bits in an index of the first level. For most codecs, 9 is good.
//   - codes: the codes. The function changes their order.
func NewVLC(size int, codes []Code) (*VLC, error) { return newVLC(size, codes, false) }

// NewLittleVLC makes a table for a [LittleReader]. Refer to [NewVLC].
func NewLittleVLC(size int, codes []Code) (*VLC, error) {
	for i := range codes {
		codes[i].Bits = bits.Reverse32(codes[i].Bits) >> (32 - uint(codes[i].Length))
	}
	return newVLC(size, codes, true)
}

// NewSwappedVLC makes a table for a [LittleReader] from codes in which the last bit is the lowest one, as for [NewVLC]. The
// functions that calculate codes from their lengths give such codes.
func NewSwappedVLC(size int, codes []Code) (*VLC, error) { return newVLC(size, codes, true) }

// MustVLC makes a table from constant data, and panics if the data is not correct.
//
// Parameters:
//   - size: refer to [NewVLC].
//   - codes: the codes.
func MustVLC(size int, codes []Code) *VLC {
	v, err := NewVLC(size, codes)
	if err != nil {
		panic(err)
	}
	return v
}

// Codes makes the list for [NewVLC] from tables with lengths and codes. The symbol is the index in the tables.
//
// Parameters:
//   - lengths: the lengths. Zero means that there is no code.
//   - values: the codes.
func Codes[L, V ~uint8 | ~uint16 | ~uint32](lengths []L, values []V) []Code {
	codes := make([]Code, len(lengths))
	for i := range codes {
		codes[i] = Code{uint32(values[i]), int(lengths[i]), int32(i)}
	}
	return codes
}

// CodesFromLengths makes the list for [NewVLC] if the codes are in ascending order. Each code is the first one that is free.
//
// Parameters:
//   - lengths: the lengths. A negative length reserves codes that have no meaning.
//   - symbols: the symbols, or nil if the symbol is the index.
func CodesFromLengths[S ~int8 | ~uint8 | ~int16 | ~uint16 | ~int32](lengths []int8, symbols []S) []Code {
	var codes []Code
	next := uint64(0) // The next code, with its first bit at bit 31.
	for i, length := range lengths {
		n := int(max(length, -length))
		if length > 0 {
			symbol := int32(i)
			if symbols != nil {
				symbol = int32(symbols[i])
			}
			codes = append(codes, Code{uint32(next >> (32 - uint(n))), n, symbol})
		}
		if n > 0 {
			next += 1 << (32 - uint(n))
		}
	}
	return codes
}

// CodesFromCounts is [CodesFromLengths] for a list that starts with the shortest codes.
//
// Parameters:
//   - counts: the number of codes with one bit, with two bits, and so on.
//   - symbols: refer to CodesFromLengths.
func CodesFromCounts[S ~int8 | ~uint8 | ~int16 | ~uint16](counts []int, symbols []S) []Code {
	var lengths []int8
	for i, count := range counts {
		for range count {
			lengths = append(lengths, int8(i+1))
		}
	}
	return CodesFromLengths(lengths, symbols)
}

// errVLC shows that a code is the start of another code, or that it does not fit its length.
var errVLC = errors.New("bitio: the variable-length codes are not correct")

// newVLC makes a table.
//
// Parameters:
//   - size: the number of bits in an index of the first level.
//   - codes: the codes, with the last bit as the lowest one.
//   - little: true if the index has its first bit as the lowest one.
func newVLC(size int, codes []Code, little bool) (*VLC, error) {
	codes = slices.DeleteFunc(codes, func(c Code) bool { return c.Length == 0 })
	for i := range codes {
		c := &codes[i]
		if c.Length < 0 || c.Length > 32 || uint64(c.Bits)>>uint(c.Length) != 0 {
			return nil, errVLC
		}
		c.Bits <<= 32 - uint(c.Length) // The first bit is now the highest one.
	}
	slices.SortStableFunc(codes, func(a, b Code) int { return cmp.Compare(a.Bits, b.Bits) })
	v := &VLC{bits: size}
	_, err := v.add(size, codes, little)
	return v, err
}

// add makes one level of the table and returns its position.
//
// Parameters:
//   - size: the number of bits in an index.
//   - codes: the codes in ascending order, without the bits of the levels before this one.
//   - little: refer to newVLC.
func (v *VLC) add(size int, codes []Code, little bool) (int, error) {
	start := len(v.entries)
	for range 1 << size {
		v.entries = append(v.entries, vlcEntry{symbol: -1})
	}
	// at returns an entry for an index with the first bit as the highest one.
	at := func(index int) *vlcEntry {
		if little {
			index = int(bits.Reverse32(uint32(index)) >> (32 - uint(size)))
		}
		return &v.entries[start+index]
	}
	for i := 0; i < len(codes); {
		c := codes[i]
		index := int(c.Bits >> (32 - uint(size)))
		if c.Length <= size {
			for j := range 1 << (size - c.Length) {
				e := at(index + j)
				if e.length != 0 {
					return 0, errVLC
				}
				*e = vlcEntry{c.Symbol, int8(c.Length)}
			}
			i++
			continue
		}
		// All codes with the same first bits go to one more table.
		end, longest := i, 0
		for ; end < len(codes) && int(codes[end].Bits>>(32-uint(size))) == index; end++ {
			codes[end].Length -= size
			codes[end].Bits <<= uint(size)
			if codes[end].Length <= 0 {
				return 0, errVLC
			}
			longest = max(longest, codes[end].Length)
		}
		if at(index).length != 0 {
			return 0, errVLC
		}
		next := min(longest, size)
		position, err := v.add(next, codes[i:end], little)
		if err != nil {
			return 0, err
		}
		*at(index) = vlcEntry{int32(position), int8(-next)}
		i = end
	}
	return start, nil
}

// Find returns the symbol and the number of bits of the first code in a window. If the code does not exist, the symbol is -1.
//
// Parameters:
//   - window: the bits from [Reader.Window]. The first bit is the highest one.
func (v *VLC) Find(window uint64) (symbol int32, length int) {
	e := v.entries[window>>(64-uint(v.bits))]
	if e.length >= 0 {
		return e.symbol, int(e.length)
	}
	return v.findLong(e, window)
}

// findLong is [VLC.Find] for a code that needs more than one level.
//
// Parameters:
//   - e: the entry of the first level.
//   - window: the bits.
func (v *VLC) findLong(e vlcEntry, window uint64) (symbol int32, length int) {
	for used := uint(v.bits); e.length < 0; {
		window <<= used
		length += int(used)
		used = uint(-e.length)
		e = v.entries[uint64(e.symbol)+window>>(64-used)]
	}
	return e.symbol, length + int(e.length)
}

// VLC reads one code and returns its symbol. If the code does not exist, the result is -1.
//
// Parameters:
//   - v: the table.
func (r *Reader) VLC(v *VLC) int32 {
	symbol, length := v.Find(r.window())
	r.pos += length
	return symbol
}

// FindLittle is [VLC.Find] for a table from [NewLittleVLC] or [NewSwappedVLC].
//
// Parameters:
//   - window: the bits from [LittleReader.Window]. The first bit is the lowest one.
func (v *VLC) FindLittle(window uint64) (symbol int32, length int) {
	e := v.entries[window&(1<<uint(v.bits)-1)]
	if e.length >= 0 {
		return e.symbol, int(e.length)
	}
	return v.findLongLittle(e, window)
}

// findLongLittle is [VLC.FindLittle] for a code that needs more than one level.
//
// Parameters:
//   - e: the entry of the first level.
//   - window: the bits.
func (v *VLC) findLongLittle(e vlcEntry, window uint64) (symbol int32, length int) {
	for used := uint(v.bits); e.length < 0; {
		window >>= used
		length += int(used)
		used = uint(-e.length)
		e = v.entries[uint64(e.symbol)+window&(1<<used-1)]
	}
	return e.symbol, length + int(e.length)
}

// VLC reads one code and returns its symbol. If the code does not exist, the result is -1.
//
// Parameters:
//   - v: the table from [NewLittleVLC] or [NewSwappedVLC].
func (r *LittleReader) VLC(v *VLC) int32 {
	symbol, length := v.FindLittle(r.window())
	r.pos += length
	return symbol
}
