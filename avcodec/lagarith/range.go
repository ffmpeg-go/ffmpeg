// Lagarith range decoder
// Copyright (c) 2009 Nathan Caldwell <saintdev (at) gmail.com>
// Copyright (c) 2009 David Conrad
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

// Ported to Go from libavcodec/lagarith.c, libavcodec/lagarithrac.c and libavcodec/lagarithrac.h in FFmpeg 9.1.

package lagarith

import (
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	symbols   = 256
	hashBits  = 10
	mostScale = 23         // The largest number of bits for the sum of the frequencies.
	lowRange  = 0x80 << 16 // If the range is not larger, the decoder must read a byte.
)

// rangeDecoder decodes symbols of 8 bits. The frequencies of the symbols are the same for a full plane.
type rangeDecoder struct {
	low, size uint32 // The position of the code in the current range, and the size of the range.
	scale     uint8  // The number of bits of the sum of the frequencies.
	shift     uint8  // The number of bits that the index of guesses does not use.
	data      []byte
	at        int // The position of the next byte.
	missing   int // The number of bytes that the decoder needed after the end of the data.

	limits  [symbols + 2]uint32 // The sums of the frequencies of all symbols before a symbol. The last value is a sentinel.
	guesses [1 << hashBits]byte // The first symbol that is possible for a position.
}

// frequencyBits has the codes for the number of bits in a frequency. The number is a Fibonacci code. The values are those
// of FFmpeg, thus the longest codes are not correct. No encoder uses these.
var frequencyBits = func() *bitio.VLC {
	const indexBits = 7
	const lengths = "772734567777767457777" + "5677777767777767777777" + "7777777777"
	values := "\x01\x02\x03\x03\x03\x03\x03\x03\x04\x05\x08\x09\x0A\x0B\x0B\x0B\x0B\x10\x11\x12\x13" +
		"\x13\x13\x14\x15\x20\x21\x22\x23\x23\x24\x25\x28\x29\x2A\x2B\x2B\x40\x41\x42\x43\x44\x45" +
		"\x48\x49\x4A\x4B\x50\x51\x52\x53\x54\x55"
	codes := make([]bitio.Code, len(values))
	for i, symbol := range []int32{
		20, 12, 0, 12, 1, 2, 4, 7, 7, 28, 4, 25, 17, 10, 17, 3, 6, 2, 23, 15, 15, 5, 9, 10, 31, 1, 22, 14, 14, 8, 9, 30, 6, 27, 19, 11,
		19, 0, 21, 13, 13, 8, 29, 5, 26, 18, 18, 3, 24, 16, 16, 11, 32,
	} {
		codes[i] = bitio.Code{Bits: uint32(values[i]), Length: int(lengths[i] - '0'), Symbol: symbol}
	}
	return bitio.MustVLC(indexBits, codes)
}()

// readNumber reads a frequency or the length of a run.
//
// Parameters:
//   - r: the position in the data.
func readNumber(r *bitio.Reader) (number uint32, ok bool) {
	const mostBits = 31
	count := r.VLC(frequencyBits)
	if count < 0 || count > mostBits {
		return 0, false
	}
	return 1<<uint(count) + uint32(r.Bits64(int(count))) - 1, true
}

// readFrequencies reads the frequencies of all symbols.
//
// Parameters:
//   - r: the position in the data.
func (d *rangeDecoder) readFrequencies(r *bitio.Reader) bool {
	frequencies := d.limits[1 : 1+symbols]
	var (
		sum  uint32
		used int // The number of symbols with a frequency.
	)
	for i := 0; i < symbols; i++ {
		frequency, ok := readNumber(r)
		if !ok || frequency > math.MaxUint32-sum {
			return false
		}
		if sum += frequency; frequency != 0 {
			frequencies[i] = frequency
			used++
			continue
		}
		run, ok := readNumber(r)
		if !ok {
			return false
		}
		i += int(min(run, uint32(symbols-1-i)))
	}
	const next = 0xFFFFFF
	if sum == 0 || used == 1 && r.Peek(32)&next != 0 {
		return false
	}
	d.scale = uint8(bits.Len32(sum) - 1)
	if sum&(sum-1) != 0 {
		if d.scale++; d.scale >= 32 || !d.enlarge(frequencies, sum) {
			return false
		}
	}
	if d.scale > mostScale {
		return false
	}
	for i := range frequencies {
		frequencies[i] += d.limits[i]
	}
	d.limits[symbols+1] = math.MaxUint32
	return true
}

// enlarge changes the frequencies such that their sum is a power of two. The original encoder does this with floating-point
// numbers. The result here is always the same.
//
// Parameters:
//   - frequencies: the frequencies.
//   - sum: their sum.
func (d *rangeDecoder) enlarge(frequencies []uint32, sum uint32) bool {
	const half = symbols / 2
	factor := reciprocal(sum)
	total := uint32(0)
	for i, frequency := range frequencies {
		if i == half && total == 0 {
			return false
		}
		frequencies[i] = multiply(frequency, factor)
		total += frequencies[i]
	}
	if total > 1<<d.scale {
		return false
	}
	// Only the first half of the symbols gets the remaining part. This is an error of the original codec.
	for i, rest := 0, 1<<d.scale-total; rest != 0; i = (i + 1) % half {
		if frequencies[i] != 0 {
			frequencies[i]++
			rest--
		}
	}
	return true
}

// reciprocal returns the 52 bits of the mantissa of 1/v as a floating-point number.
//
// Parameters:
//   - v: the number. It is not a power of two.
func reciprocal(v uint32) uint64 {
	const one = 1 << 52
	shift, wide := bits.Len32(v-1), uint64(v)
	result := one / wide
	rest := one - result*wide
	return result<<shift + (rest<<shift+wide/2)/wide
}

// multiply returns the integer part of the product of a number and a result of [reciprocal].
//
// Parameters:
//   - v: the number.
//   - factor: the mantissa.
func multiply(v uint32, factor uint64) uint32 {
	low := uint64(v) * (factor & math.MaxUint32)
	high := uint64(v)*(factor>>32) + low>>32
	rounding := uint64(1) << (max(bits.Len64(high>>21), 1) - 1)
	high += (low&math.MaxUint32 + rounding) >> 32
	return uint32(high >> 20)
}

// start prepares the decoder for the first symbol.
//
// Parameters:
//   - data: the data after the frequencies.
func (d *rangeDecoder) start(data []byte) {
	d.data = data
	d.size = 0x80
	if len(data) > 0 {
		d.low = uint32(data[0] >> 1)
	}
	d.shift = max(d.scale, hashBits) - hashBits
	symbol := 0
	for i := range d.guesses {
		for d.limits[symbol+1] <= uint32(i)<<d.shift {
			symbol++
		}
		d.guesses[i] = byte(symbol)
	}
}

// fill reads bytes until the range is sufficiently large.
func (d *rangeDecoder) fill() {
	for d.size <= lowRange {
		var next uint32 // The first bit is the last bit of the byte before.
		if d.at+1 < len(d.data) {
			next = uint32(d.data[d.at])<<8 | uint32(d.data[d.at+1])
		} else if d.at < len(d.data) {
			next = uint32(d.data[d.at]) << 8
		}
		d.low = d.low<<8 | next>>1&0xFF
		d.size <<= 8
		if d.at < len(d.data) {
			d.at++
		} else {
			d.missing++
		}
	}
}

// next returns the next symbol.
func (d *rangeDecoder) next() byte {
	if d.size <= lowRange {
		d.fill()
	}
	step, low := d.size>>d.scale, d.low
	limits := &d.limits
	if first := step * limits[1]; low < first {
		d.size = first // This is the usual case.
		return 0
	}
	last := step * limits[symbols-1]
	if low >= last {
		if d.size -= last; d.size == 0 {
			d.size = 0x80
		}
		d.low = low - last
		return symbols - 1
	}
	symbol := d.guesses[low/(step<<d.shift)%(1<<hashBits)]
	start, end := step*limits[symbol], step*limits[int(symbol)+1]
	for low >= end {
		symbol++
		start, end = end, step*limits[int(symbol)+1]
	}
	d.size, d.low = end-start, low-start
	return symbol
}
