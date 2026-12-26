// Lagarith lossless encoder
// Copyright (c) 2011 Ben Greenwood
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from compact.cpp, fibonacci.cpp, range.cpp and zerorle.cpp in Lagarith 1.3.27.

package lagarith

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const symbols = 256

// These are the usual values of the first byte of a plane. The other values are the number of zeros before a code for a run.
const (
	planeWithoutRuns = 0
	planeSolid       = 0xFF // All pixels have the same value.
)

// planeCoder compresses the differences of one plane.
type planeCoder struct {
	frequencies [symbols]uint32
	scale       int // The number of bits of the sum of the frequencies.

	runs1, runs3 []byte // The values with codes for runs after one zero, and after three zeros.
	header       []byte
}

// append adds the compressed data of a plane to a slice.
//
// Parameters:
//   - dst: the slice.
//   - values: the differences. There is a minimum of one value.
func (c *planeCoder) append(dst, values []byte) []byte {
	escape, coded := c.selectRuns(values)
	dst = append(dst, byte(escape))
	switch escape {
	case planeSolid:
		return append(dst, values[0])
	case planeWithoutRuns:
	default:
		dst = binary.LittleEndian.AppendUint32(dst, uint32(len(coded)))
	}
	c.count(coded)
	dst = c.appendFrequencies(dst)
	c.enlarge()
	return c.appendSymbols(dst, coded)
}

// selectRuns selects the best number of zeros before a code for a run. It returns this number and the values with the codes.
// The result is [planeSolid] if all values after the first one are zero.
//
// Parameters:
//   - values: the values.
func (c *planeCoder) selectRuns(values []byte) (escape int, coded []byte) {
	c.runs3 = appendRuns(c.runs3[:0], values, 3)
	size, size3 := len(values), len(c.runs3)
	isSimple := size3*100/size <= 32
	if isSimple {
		c.runs1 = appendRuns(c.runs1[:0], values, 1)
		// The first value of a solid plane is before the only run.
		if rest := values[1:]; bytes.Count(rest, []byte{0}) == len(rest) {
			return planeSolid, nil
		}
	}
	// The original encoder uses these limits for a good relation between speed and size.
	switch size1 := len(c.runs1); {
	case size*197/200 <= size3:
		return planeWithoutRuns, values
	case isSimple && size1 < size3*98/100:
		return 1, c.runs1
	}
	return 3, c.runs3
}

// appendRuns adds values to a slice, and replaces the runs of zeros with codes.
//
// Parameters:
//   - dst: the slice.
//   - values: the values.
//   - escape: the number of zeros before a code. It is a maximum of 3.
func appendRuns(dst, values []byte, escape int) []byte {
	const (
		longestCode = 255 // The code for the longest run is the last one in the table of the original encoder.
		escapes     = "\x00\x00\x00"
	)
	dst = slices.Grow(dst, len(values)*3/2+4) // The worst case is one zero after each value, or a code after each third zero.
	for len(values) > 0 {
		if values[0] != 0 {
			end := bytes.IndexByte(values, 0)
			if end < 0 {
				end = len(values)
			}
			dst = append(dst, values[:end]...)
			values = values[end:]
			continue
		}
		zeros := 1
		for zeros < len(values) && values[zeros] == 0 {
			zeros++
		}
		values = values[zeros:]
		for zeros >= escape {
			more := min(zeros-escape, longestCode)
			dst = append(append(dst, escapes[:escape]...), runCode(more))
			zeros -= escape + more
		}
		dst = append(dst, escapes[:zeros]...)
	}
	return dst
}

// runCode returns the code for a number of zeros. The codes for 0, 1, 2 and 3 are 0, 255, 1 and 254, thus the codes have
// almost the same frequencies as the values.
//
// Parameters:
//   - zeros: the number, from 0 to 255.
func runCode(zeros int) byte { return byte(zeros>>1) ^ byte(-(zeros & 1)) }

// count finds the frequency of each symbol. The sum is a maximum of 1<<19, because the range coder has only 23 bits.
//
// Parameters:
//   - data: the symbols.
func (c *planeCoder) count(data []byte) {
	const largest = 1 << 19
	var odd [symbols]uint32 // Two tables make the loop faster, because consecutive symbols are frequently the same.
	clear(c.frequencies[:])
	for ; len(data) >= 2; data = data[2:] {
		c.frequencies[data[0]]++
		odd[data[1]]++
	}
	for _, v := range data {
		odd[v]++
	}
	total := 0
	for i := range odd {
		c.frequencies[i] += odd[i]
		total += int(c.frequencies[i])
	}
	if total > largest {
		c.reduce(total, largest)
	} else if total&(total-1) != 0 && !slices.ContainsFunc(c.frequencies[:symbols/2], func(v uint32) bool { return v != 0 }) {
		// The original encoder does not stop in this case. Refer to [planeCoder.enlarge].
		c.frequencies[symbols-1] += uint32(1<<bits.Len(uint(total)) - total)
	}
}

// reduce changes the frequencies such that their sum has a given value. Each symbol keeps a frequency of 1 or more.
//
// Parameters:
//   - total: the sum.
//   - wanted: the new sum.
func (c *planeCoder) reduce(total, wanted int) {
	factor := float64(wanted) / float64(total)
	total = 0
	for i, v := range c.frequencies {
		if v != 0 {
			v = max(uint32(float64(v)*factor), 1)
			c.frequencies[i] = v
			total += int(v)
		}
	}
	step := 1
	if total > wanted {
		step = -1
	}
	for i := 0; total != wanted; i = (i + 1) % symbols {
		if c.frequencies[i] > 1 {
			c.frequencies[i] += uint32(step)
			total += step
		}
	}
}

// enlarge changes the frequencies such that their sum is a power of two. The decoder does the same. Only the first half of the
// symbols gets the remaining part, as in the original encoder.
func (c *planeCoder) enlarge() {
	total := uint32(0)
	for _, v := range c.frequencies {
		total += v
	}
	c.scale = bits.Len32(total - 1)
	wanted := uint32(1) << c.scale
	if wanted == total {
		return
	}
	factor := float64(wanted) / float64(total)
	total = 0
	for i, v := range c.frequencies {
		c.frequencies[i] = uint32(float64(v) * factor)
		total += c.frequencies[i]
	}
	for i := 0; total != wanted; i = (i + 1) % (symbols / 2) {
		if c.frequencies[i] != 0 {
			c.frequencies[i]++
			total++
		}
	}
}

// numberCodes has the Fibonacci codes for the numbers from 1 to 32. The index is the number. A code is a sum of the values 1, 2,
// 3, 5, 8, 13 and 21, and it has a bit for each value. The additional bit at the end is always 1.
var numberCodes = func() (codes [33]bitio.Code) {
	series := []int{1, 2, 3, 5, 8, 13, 21}
	for number := 1; number < len(codes); number++ {
		rest, code := number, &codes[number]
		for i, value := range slices.Backward(series) {
			if value > rest {
				continue
			}
			if code.Length == 0 { // This is the largest value, thus the last bit of the code.
				code.Length = i + 2
				code.Bits = 1
			}
			code.Bits |= 1 << (code.Length - 1 - i)
			rest -= value
		}
	}
	return codes
}()

// writeNumber writes the number of bits as a Fibonacci code, and then all bits after the first one.
//
// Parameters:
//   - w: the destination.
//   - number: the number. It is more than zero.
func writeNumber(w *bitio.Writer, number uint32) {
	size := bits.Len32(number)
	code := numberCodes[size]
	w.Bits(code.Length, code.Bits)
	w.Bits(size-1, number&(1<<(size-1)-1))
}

// appendFrequencies adds the frequencies of all symbols to a slice. The length of a run is after each zero.
//
// Parameters:
//   - dst: the slice.
func (c *planeCoder) appendFrequencies(dst []byte) []byte {
	w := bitio.NewWriter(c.header)
	for i := 0; i < symbols; i++ {
		writeNumber(&w, c.frequencies[i]+1)
		if c.frequencies[i] != 0 {
			continue
		}
		run := 1
		for i+run < symbols && c.frequencies[i+run] == 0 {
			run++
		}
		writeNumber(&w, uint32(run))
		i += run - 1
	}
	w.Align()
	c.header = w.Bytes()
	return append(dst, c.header...)
}

// appendSymbols adds the symbols with range coding to a slice.
//
// Parameters:
//   - dst: the slice.
//   - data: the symbols.
func (c *planeCoder) appendSymbols(dst, data []byte) []byte {
	const (
		fullRange = 1 << 31
		lowRange  = 1 << 23
		byteShift = 23
	)
	// The range of the last symbol is the remaining part of the current range. The other symbols do not use this part.
	var symbolRanges [symbols]struct{ start, size, rest uint32 }
	start := uint32(0)
	for i, v := range c.frequencies {
		symbolRanges[i].start, symbolRanges[i].size = start, v
		start += v
	}
	last := &symbolRanges[symbols-1]
	last.size, last.rest = -last.start, 0xFFFFFFFF

	low, size, scale := uint32(0), uint32(fullRange), uint(c.scale)
	for _, v := range data {
		symbol := &symbolRanges[v]
		step := size >> (scale & 31)
		low += step * symbol.start
		size = size&symbol.rest + step*symbol.size
		if size > lowRange {
			continue
		}
		if low >= fullRange {
			carry(dst)
		}
		for ok := true; ok; ok = size <= lowRange {
			size <<= 8
			dst = append(dst, byte(low>>byteShift))
			low = low << 8 & (fullRange - 1)
		}
	}
	if low >= fullRange {
		carry(dst)
	}
	return binary.BigEndian.AppendUint32(dst, low<<1)
}

// carry adds 1 to the bytes that the range coder wrote.
//
// Parameters:
//   - data: the bytes.
func carry(data []byte) {
	for i := len(data) - 1; ; i-- {
		data[i]++
		if data[i] != 0 {
			return
		}
	}
}
