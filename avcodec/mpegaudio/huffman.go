// MPEG Audio decoder, Huffman codes of layer 3
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudiodec_template.c, libavcodec/mpegaudiodec_common.c, libavcodec/mpegaudiodec_common_tablegen.h and
// libavcodec/mpegaudio_tablegen.h in FFmpeg 9.1.

package mpegaudio

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// huffmanCounts contains the number of codes in each table of [huffmanLengths].
var huffmanCounts = [15]int{4, 9, 9, 16, 16, 36, 36, 36, 64, 64, 64, 256, 256, 256, 256}

// huffmanTable is a table that a granule can select.
type huffmanTable struct {
	index int // The index in huffmanCodes plus 1. Zero means that all values are zero.
	extra int // The number of bits to add to the value 15.
}

// huffmanTables contains the tables by the number in the stream.
var huffmanTables = [32]huffmanTable{
	{}, {1, 0}, {2, 0}, {3, 0}, {}, {4, 0}, {5, 0}, {6, 0}, {7, 0}, {8, 0}, {9, 0}, {10, 0}, {11, 0}, {12, 0}, {}, {13, 0},
	{14, 1}, {14, 2}, {14, 3}, {14, 4}, {14, 6}, {14, 8}, {14, 10}, {14, 13},
	{15, 4}, {15, 5}, {15, 6}, {15, 7}, {15, 8}, {15, 9}, {15, 11}, {15, 13},
}

// pairList returns the codes of a table for pairs of values. A symbol has the first value in the bits from 4, and the second
// value in the bits below them.
//
// Parameters:
//   - index: the index in huffmanCounts.
func pairList(index int) []bitio.Code {
	at := 0
	for _, count := range huffmanCounts[:index] {
		at += count
	}
	count := huffmanCounts[index]
	return bitio.CodesFromLengths(huffmanLengths[at:][:count], huffmanSymbols[at:][:count])
}

// PairCodes returns the codes of a table for pairs of values, and the number of bits that the table adds to the value 15. The
// symbol is the first value multiplied by 16, plus the second value.
//
// Parameters:
//   - table: the number of the table in the stream, from 0 to 31. The result is empty if there is no such table.
func PairCodes(table int) (codes []bitio.Code, extra int) {
	t := huffmanTables[table]
	if t.index == 0 {
		return nil, 0
	}
	return pairList(t.index - 1), t.extra
}

// QuadCodes returns the codes of a table for groups of four values that are 0, 1 or -1. The bits of the symbol tell which values
// are not zero. The first value has the highest bit.
//
// Parameters:
//   - table: the number of the table in the stream, which is 0 or 1.
func QuadCodes(table int) []bitio.Code {
	return bitio.Codes(quadLengths[table][:], quadCodes[table][:])
}

// huffmanCodes contains the codes for pairs of values. A symbol has the first value in the bits from 5, and the second value
// in the bits 0 to 3. Bit 4 is set if both values are not zero.
var huffmanCodes = func() (tables [15]*bitio.VLC) {
	for i := range tables {
		codes := pairList(i)
		for j := range codes {
			high, low := codes[j].Symbol>>4, codes[j].Symbol&15
			if codes[j].Symbol = high<<5 | low; high != 0 && low != 0 {
				codes[j].Symbol |= 1 << 4
			}
		}
		tables[i] = bitio.MustVLC(7, codes)
	}
	return tables
}()

// quadTables contains the codes for groups of four values that are 0, 1 or -1.
var quadTables = [2]*bitio.VLC{bitio.MustVLC(6, QuadCodes(0)), bitio.MustVLC(4, QuadCodes(1))}

// quarterPowers contains 2^(i/4).
var quarterPowers = [4]float64{1, 1.18920711500272106672, math.Sqrt2, 1.68179283050742908606}

// largestValue is the largest value in a stream: 15 and a number of 13 bits.
const largestValue = 15 + 8191

// root is a number with a separate exponent.
type root struct {
	value uint32
	shift int32
}

// roots43 contains v^(4/3) * 2^(i/4) for each value v and each i from 0 to 3.
var roots43 = func() []root {
	t := make([]root, 4*(largestValue+1))
	for v := 1; v <= largestValue; v++ {
		power := float64(v) / transformScale * math.Cbrt(float64(v))
		for i, q := range quarterPowers {
			fraction, exponent := math.Frexp(power * q)
			t[4*v+i] = root{uint32(int64(math.RoundToEven(fraction * (1 << 31)))), int32(-(exponent + fractionBits - 31 + 5 - 100))}
		}
	}
	return t
}()

// These are the values of [functions.powers].
var floatPowers, fixedPowers = func() (floats [512][16]float32, fixed [512][16]int32) {
	base := math.Ldexp(1, -72)
	for exponent := range 512 {
		if exponent > 0 && exponent&3 == 0 {
			base *= 2
		}
		factor := base * quarterPowers[exponent&3] / transformScale
		for v := range 16 {
			f := float64(v) * math.Cbrt(float64(v)) * factor
			floats[exponent][v] = float32(f)
			fixed[exponent][v] = -1 // A value that is too large has all bits set.
			if f < math.MaxUint32 {
				fixed[exponent][v] = int32(uint32(math.RoundToEven(f)))
			}
		}
	}
	return floats, fixed
}()

// large returns v^(4/3) * 2^(exponent/4) for a value larger than 14.
//
// Parameters:
//   - v: the value.
//   - exponent: the exponent.
func large(v int, exponent int16) int32 {
	r := roots43[4*v+int(exponent&3)]
	shift := uint32(r.shift - int32(exponent>>2))
	if shift > 31 {
		return 0
	}
	return int32((r.value + 1<<shift>>1) >> shift)
}

// readValue reads the remaining bits of a value and its sign.
//
// Parameters:
//   - v: the value from the Huffman code.
//   - exponent: the exponent.
//   - extra: the number of bits to add to the value 15.
func (d *frameDecoder[T, O]) readValue(v int, exponent int16, extra int) T {
	if v < 15 {
		return d.powers[exponent&511][v] * T(1-2*int32(d.bits.Bit()))
	}
	v += int(d.bits.Bits(extra))
	return T(large(v, exponent) * (1 - 2*int32(d.bits.Bit())))
}

// limits contains the end of a granule in the stream.
type limits struct {
	readable int // The position after which the reader must go to the packet.
	end      int // The position of the end.
}

// changeSource goes from the buffer to the packet if the position is after the data of the packets before this one.
//
// Parameters:
//   - l: the limits. The function changes them for the packet.
//
// The result is the position.
func (d *frameDecoder[T, O]) changeSource(l *limits) int {
	position := d.bits.Position()
	if d.layer3.inBuffer && position >= d.bits.size-d.layer3.extra*8 {
		d.leaveBuffer()
		d.bits.Move(position - l.readable)
		now := d.bits.Position()
		l.end += now - position
		l.readable = l.end
		position = now
	}
	return position
}

// readValues reads all frequencies of a granule.
//
// Parameters:
//   - g: the granule.
//   - exponents: the exponent of each frequency.
//   - end: the position of the end of the granule.
func (d *frameDecoder[T, O]) readValues(g *granule[T], exponents *[frequencies]int16, end int) {
	l := limits{min(end, d.bits.size-d.layer3.extra*8), end}
	at := d.readPairs(g, exponents, &l)

	// The highest frequencies are in groups of four small values.
	codes, last := quadTables[g.quadTable&1], 0
	for at <= frequencies-4 {
		position := d.bits.Position()
		if position >= l.readable {
			if position > l.end && last > 0 {
				// The size of this part is not correct. Some encoders do this. Thus ignore the last group.
				at -= 4
				d.bits.Move(last - position)
				break
			}
			if position = d.changeSource(&l); position >= l.readable {
				break
			}
		}
		last = position
		code := d.bits.VLC(codes)
		for i := range 4 {
			g.values[at+i] = 0
			if code&(8>>i) != 0 {
				g.values[at+i] = d.readValue(1, exponents[at+i], 0)
			}
		}
		at += 4
	}
	clear(g.values[at:])
	d.bits.Move(l.end - d.bits.Position())
	d.changeSource(&l)
}

// readPairs reads the low frequencies, which are in groups of two values.
//
// Parameters:
//   - g, exponents: refer to [frameDecoder.readValues].
//   - l: the limits of the granule.
//
// The result is the number of frequencies that the function read.
func (d *frameDecoder[T, O]) readPairs(g *granule[T], exponents *[frequencies]int16, l *limits) (at int) {
	for region, count := range g.regions {
		table := huffmanTables[g.tables[region]]
		if table.index == 0 {
			clear(g.values[at:][:2*count])
			at += 2 * count
			continue
		}
		codes := huffmanCodes[table.index-1]
		for range count {
			if d.bits.Reader.Position() >= l.readable && d.changeSource(l) >= l.readable {
				break
			}
			symbol := d.bits.VLC(codes)
			exponent := exponents[at]
			first, second := int(symbol>>5), int(symbol&15)
			pair := g.values[at:][:2]
			pair[0], pair[1] = 0, 0
			if first != 0 {
				pair[0] = d.readValue(first, exponent, table.extra)
			}
			if second != 0 {
				pair[1] = d.readValue(second, exponent, table.extra)
			}
			at += 2
		}
	}
	return at
}

// These are the factors of the left and the right channel for intensity stereo. FFmpeg has the same numbers.
var (
	floatIntensity = [2][16]float32{
		{0, 2.113248705863952637e-01, 3.660253882408142090e-01, 0.5, 6.339746117591857910e-01, 7.886751294136047363e-01, 1},
		{1, 7.886751294136047363e-01, 6.339746117591857910e-01, 0.5, 3.660253882408142090e-01, 2.113248705863952637e-01, 0},
	}
	fixedIntensity = [2][16]int32{
		{0x000000, 0x1B0CB1, 0x2ED9EC, 0x400000, 0x512614, 0x64F34F, 0x800000},
		{0x800000, 0x64F34F, 0x512614, 0x400000, 0x2ED9EC, 0x1B0CB1, 0x000000},
	}
	floatLowIntensity = lowIntensity[float32]()
	fixedLowIntensity = lowIntensity[int32]()
)

// lowIntensity calculates the factors for intensity stereo with a low sample rate.
func lowIntensity[T number]() (t [2][2][16]T) {
	for i := range 16 {
		for j := range 2 {
			quarters := (j + 1) * ((i + 1) / 2)
			t[j][i&1^1][i] = longFactor[T](math.Ldexp(quarterPowers[-quarters&3], -(quarters+3)/4))
			t[j][i&1][i] = longFactor[T](1)
		}
	}
	return t
}

// These are the factors for [granule.removeAlias]. FFmpeg has the same numbers.
var (
	floatAlias = [8][4]float32{
		{8.574929237365722656e-01, -5.144957900047302246e-01, 3.429971337318420410e-01, -1.371988654136657715e+00},
		{8.817420005798339844e-01, -4.717319905757904053e-01, 4.100100100040435791e-01, -1.353474020957946777e+00},
		{9.496286511421203613e-01, -3.133774697780609131e-01, 6.362511515617370605e-01, -1.263006091117858887e+00},
		{9.833145737648010254e-01, -1.819131970405578613e-01, 8.014013767242431641e-01, -1.165227770805358887e+00},
		{9.955177903175354004e-01, -9.457419067621231079e-02, 9.009436368942260742e-01, -1.090092062950134277e+00},
		{9.991605877876281738e-01, -4.096558317542076111e-02, 9.581949710845947266e-01, -1.040126085281372070e+00},
		{9.998992085456848145e-01, -1.419856864959001541e-02, 9.857006072998046875e-01, -1.014097809791564941e+00},
		{9.999931454658508301e-01, -3.699974622577428818e-03, 9.962931871414184570e-01, -1.003693103790283203e+00},
	}
	fixedAlias = func() (t [8][4]int32) {
		for i, row := range [8][4]uint32{
			{0x36E129F8, 0xDF128056, 0x15F3AA4E, 0xA831565E}, {0x386E75F2, 0xE1CF24A5, 0x1A3D9A97, 0xA960AEB3},
			{0x3CC6B73A, 0xEBF19FA6, 0x28B856E0, 0xAF2AE86C}, {0x3EEEA054, 0xF45B88BC, 0x334A2910, 0xB56CE868},
			{0x3FB6905C, 0xF9F27F18, 0x39A90F74, 0xBA3BEEBC}, {0x3FF23F20, 0xFD60D1E4, 0x3D531104, 0xBD6E92C4},
			{0x3FFE5932, 0xFF175EE4, 0x3F15B816, 0xBF1905B2}, {0x3FFFE34A, 0xFFC3612F, 0x3FC34479, 0xBFC37DE5},
		} {
			for j, v := range row {
				t[i][j] = int32(v)
			}
		}
		return t
	}()
)
