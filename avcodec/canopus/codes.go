// Codes and matrices of the Canopus HQ, HQA and HQX decoders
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

// Ported to Go from libavcodec/hq_hqadata.h and libavcodec/hqxvlc.h in FFmpeg 9.1.

package canopus

import (
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// A list of codes has groups with this form:
//
//	length:levels levels/run level/runs
//
// The codes are in ascending order, and all codes of a group have the same length. A level that is not zero is for two codes: first
// the positive one and then the negative one. "4..6" is the same as "4 5 6".

// hqCoefficients is the list with the codes for the coefficients of HQ and HQA.
const hqCoefficients = "3:1 | 4:2 0/64 | 5:1/1 3..4 | 6:1/2 2/1 5..6 | 7:1/3 1/4 7..8 | 8:1/5 1/6 2/2 3..4/1 9..11 | 9:1/7 1/8 1/9 1/10 2/3 " +
	"2/4 3/2 5..7/1 12..17 | 10:1/11 1/12 1/13 1/14 2/5 2/6 3/3 3/4 4..5/2 8/1 18..22 | 11:3/5 4..5/3 6/2 9..11/1 0/0..1 | " +
	"12:3/6 4/4 6/3 12..14/1 0/2..5 | 13:2/7 2/8 2/9 2/10 3/7 3/8 5/4 7/3 7..11/2 15..17/1 0/0..63 | 16:0 0/-1 1..255"

// hqxMeans has the lists with the codes for the mean values of HQX with a precision of 9, 10 and 11 bits.
var hqxMeans = [3]string{
	"7:17..24 | 8:33..48 | 5:1 | 8:25..32 | 9:49..64 | 10:65..96 | 5:0 | 6:2..11 | 11:97..128 | 12:129..192 | 7:12..16 | " +
		"13:193..255 | 12:-256",
	"8:33..48 | 9:65..96 | 8:17..32 | 9:49..64 | 10:97..128 | 11:129..192 | 12:257..384 | 5:0 | 6:1..3 | 12:193..256 | " +
		"7:4..16 | 14:385..511 | 13:-512",
	"9:65..96 | 10:129..192 | 8:17..32 | 9:33..64 | 10:97..128 | 11:193..256 | 12:257..384 | 13:513..768 385..512 | 6:0 | " +
		"7:1..8 | 15:769..1023 | 14:-1024 | 8:9..16",
}

// hqxCoefficients has the lists with the codes for the coefficients of HQX. A higher number is for a larger quantizer.
var hqxCoefficients = [6]string{
	"4:1..2 | 5:3..4 1/1 | 6:5..8 | 13:0 | 14:1..255 | 5:0/64 | 7:9..14 2/1 1/2 | 8:15..21 3..4/1 1/3 1/4 0 | 9:22..33 " +
		"5..6/1 2/2 1/5 1/6 | 10:34..50 | 9:0/1 | 10:7..10/1 | 9:0/2 | 10:3/2 | 9:0/3 | 10:2/3 1/7 1/8 | 15:0/0..63 | 11:51..63 " +
		"11..14/1 4..6/2 3/3 | 10:0/4 | 11:2/4 | 10:0/5..6 | 11:1/9 1/10 | 12:15..18/1 7..10/2 4..6/3 2/5 | 11:0/7..10 | " +
		"12:1/11 1/12 1/13 1/14 | 13:19..20/1 3/4 2/6",
	"4:1..2 | 5:3..4 | 4:0/64 | 6:5..8 1..2/1 | 7:9..12 3..4/1 1/2 | 14:0 | 15:1..255 | 8:13..18 5..6/1 2/2 1/3 0 | " +
		"9:19..25 7..8/1 3/2 2/3 1/4 1/5 | 10:26..36 | 9:0/1 | 10:9..12/1 | 9:0/2 | 10:4..6/2 | 9:0/3 | 10:3..4/3 | 9:0/4 | " +
		"10:2/4 | 9:0/5 | 10:1/6 1/7 1/8 | 11:37..48 13..16/1 7..8/2 5..6/3 3..4/4 2/5 | 10:0/6 | 11:2/6 | 10:0/7..9 | 11:1/9 " +
		"1/10 1/11 1/12 | 12:49..63 17..24/1 9..12/2 7..8/3 5..6/4 3..6/5 3..4/6 2/7 2/8 2/9 | 11:0/10 | 12:2/10 | 11:0/11..13 " +
		"| 12:1/13 1/14 | 17:0/0..63 | 13:25..32/1 13..16/2 9..11/3 7/4 3..4/7 3..4/8 3/9 2/11 2/12 | 12:0/14",
	"3:1 | 4:2 | 5:3..4 1/1 | 4:0/64 | 6:5..6 2/1 1/2 | 7:7..9 3/1 1/3 1/4 | 8:10..12 4/1 2/2 1/5 1/6 | 9:13..17 5/1 2/3 " +
		"1/7 1/8 1/9 1/10 0 | 10:18..22 6..7/1 3/2 2/4 2/5 1/11 1/12 1/13 | 15:0/0..63 | 16:0 | 17:1..127 | 11:23..28 8..9/1 " +
		"4/2 3/3 3/4 2/6 2/7 | 12:29..35 | 11:0/1 | 12:10..12/1 | 11:0/2 | 12:5/2 | 11:0/3 | 12:4/3 3/5 2/8 2/9 1/14 1/15 | " +
		"13:36..40 13..15/1 6..7/2 5/3 | 12:0/4 | 13:4/4 | 12:0/5..6 | 13:3/6 | 12:0/7 | 13:3/7 2/10 1/16",
	"3:1 | 4:2 | 3:0/64 | 5:3 1/1 | 6:4..5 2/1 1/2 1/3 | 7:6..7 3/1 1/4 1/5 | 8:8..10 4/1 2/2 1/6 1/7 1/8 | 9:11..13 5/1 " +
		"2/3 1/9 1/10 | 10:14..16 6..7/1 3/2 3/3 2/4 2/5 1/11 1/12 1/13 | 15:0/0..63 | 10:0 | 11:17..20 8..9/1 4/2 3/4 2/6 2/7 " +
		"2/8 1/14 | 16:0 | 17:1..63 | 12:21..23 | 11:0/1 | 12:10..11/1 | 11:0/2 | 12:5..6/2 | 11:0/3 | 12:4/3 | 11:0/4 | 12:3/5 " +
		"3/6 2/9 1/15 | 13:24..26 12..13/1 5/3 4/4 | 12:0/5 | 13:4/5 | 12:0/6..7 | 13:3/7 | 12:0/8 | 13:3/8 | 12:0/9 | 13:1/16",
	"3:1 | 2:0/64 | 4:2 | 5:3 1/1 | 6:4 2/1 1/2 | 7:5 1/3 1/4 | 8:6 3/1 2/2 1/5 1/6 1/7 | 9:7..8 4/1 2/3 1/8 1/9 | 10:9..10 " +
		"5/1 3/2 2/4 2/5 1/10 1/11 | 15:0/0..63 | 10:0 | 11:11..12 6..7/1 3/3 3/4 3/5 2/6 2/7 1/12 1/13 1/14 | 12:13..14 | " +
		"11:0/1 | 12:8/1 4/2 4/3 2/8 2/9 1/15 | 16:0 | 17:1..31 | 13:15 9..10/1 | 12:0/2 | 13:5/2 | 12:0/3 | 13:5/3 | 12:0/4 | " +
		"13:4/4 | 12:0/5 | 13:4/5 | 12:0/6 | 13:3/6 3/7 1/16 1/17",
	"3:1 | 2:0/64 | 4:1/1 | 5:2 | 6:3 2/1 1/2 1/3 1/4 | 7:4 1/5 1/6 1/7 | 8:5 3/1 2/2 2/3 1/8 1/9 | 9:6 4/1 2/4 2/5 1/10 | " +
		"10:7 5/1 3/2 3/3 2/6 | 15:0/0..63 | 11:6..7/1 3/4 3/5 2/7 2/8 2/9 1/11 1/12 1/13 0 | 12:8..9 8/1 4/2 4/3 3/6 1/14 1/15 " +
		"1/16 0/1..3 | 16:0 | 17:1..15",
}

// runBits is the number of bits in a symbol for the number of coefficients. The other bits are the level.
const runBits = 7

// expandCodes makes the table of a list.
//
// Parameters:
//   - size: the number of bits in an index of the table.
//   - list: the list.
//   - symbol: returns the symbol of a level and a run.
func expandCodes(size int, list string, symbol func(level, run int) int32) *bitio.VLC {
	var lengths []int8
	var symbols []int32
	for _, group := range strings.Split(list, " | ") {
		length, items, _ := strings.Cut(group, ":")
		add := func(level, run int) {
			lengths = append(lengths, int8(number(length)))
			symbols = append(symbols, symbol(level, run))
		}
		for _, item := range strings.Fields(items) {
			levels, runs, _ := strings.Cut(item, "/")
			firstLevel, lastLevel := limits(levels)
			firstRun, lastRun := limits(runs)
			for level := firstLevel; level <= lastLevel; level++ {
				for run := firstRun; run <= lastRun; run++ {
					add(level, run)
					if level > 0 {
						add(-level, run)
					}
				}
			}
		}
	}
	return bitio.MustVLC(size, bitio.CodesFromLengths(lengths, symbols))
}

// limits returns the first and the last number of an item in a list of codes.
//
// Parameters:
//   - text: the item, such as "4..6" or "4". An empty text is zero.
func limits(text string) (first, last int) {
	if text == "" {
		return 0, 0
	}
	from, to, isRange := strings.Cut(text, "..")
	if first = number(from); !isRange {
		return first, first
	}
	return first, number(to)
}

// number returns the value of a number in a list of codes.
//
// Parameters:
//   - text: the number.
func number(text string) int {
	n, err := strconv.Atoi(text)
	if err != nil {
		panic(err)
	}
	return n
}

// expandMeans makes the table of a list with mean values.
//
// Parameters:
//   - list: the list.
func expandMeans(list string) *bitio.VLC {
	return expandCodes(9, list, func(level, _ int) int32 { return int32(level) })
}

// expandCoefficients makes the table of a list with coefficients. A symbol has the level and the distance to the position of the
// coefficient. A distance of zero is not correct.
//
// Parameters:
//   - size: the number of bits in an index of the table.
//   - list: the list.
func expandCoefficients(size int, list string) *bitio.VLC {
	return expandCodes(size, list, func(level, run int) int32 { return int32(level<<runBits | (run + 1)) })
}

// readCoefficient reads the code of a coefficient. It returns the level and the distance to the position of the coefficient.
//
// Parameters:
//   - r: the bitstream.
//   - codes: the codes.
func readCoefficient(r *bitio.Reader, codes *bitio.VLC) (level int32, distance int) {
	symbol := r.VLC(codes)
	return symbol >> runBits, int(symbol & (1<<runBits - 1))
}

// hqTables has the tables of HQ and HQA.
type hqTables struct {
	coefficients *bitio.VLC
	// matrices has the quantizers in the sequence of the coefficients. The first index is the number of the quantizer, and the
	// second one is 1 for chroma.
	matrices [len(hqScales)][2][64]int32
}

// newHQTables makes the tables when the first stream needs them.
var newHQTables = sync.OnceValue(func() *hqTables {
	t := &hqTables{coefficients: expandCoefficients(9, hqCoefficients)}
	var factors [8]float64 // The factors that the inverse transform does not apply.
	for i := range factors {
		factors[i] = math.Cos(float64(i)*math.Pi/16) * math.Sqrt2
	}
	factors[0] = 1
	for i, scale := range hqScales {
		for j := range hqWeights {
			weights := &hqWeights[j]
			for k, at := range blocks.Zigzag {
				weight := float64(int(weights[at]) * scale * 1024)
				t.matrices[i][j][k] = int32(float64(float64(weight*factors[at&7])*factors[at>>3]) + 0.5)
			}
			t.matrices[i][j][0] = 1 << 18
		}
	}
	return t
})

// hqScales has the scale of each quantizer of HQ and HQA.
var hqScales = [...]int{
	1, 2, 3, 4, 5, 6, 7, 8, 10, 12, 14, 16, 18, 20, 22, 24, 28, 32, 36, 40, 44, 48, 52, 56, 64, 72, 80, 88, 96, 104, 112, 128, 144, 160,
	176, 192, 208, 224, 416,
}

// hqWeights has the weights of the coefficients of HQ and HQA for luma and for chroma. The first coefficient has no weight.
var hqWeights = [2][64]uint16{
	{
		0, 32, 34, 36, 36, 38, 84, 88,
		16, 17, 18, 18, 19, 38, 43, 45,
		34, 36, 38, 38, 80, 82, 90, 96,
		36, 36, 38, 80, 82, 84, 92, 98,
		36, 38, 80, 82, 84, 86, 96, 202,
		38, 76, 82, 84, 86, 88, 196, 208,
		168, 172, 180, 184, 192, 392, 436, 464,
		352, 360, 384, 392, 808, 832, 928, 984,
	},
	{
		0, 32, 34, 50, 52, 52, 84, 88,
		16, 17, 25, 25, 26, 38, 43, 91,
		34, 50, 52, 54, 80, 82, 182, 192,
		50, 50, 54, 80, 82, 168, 186, 394,
		52, 52, 80, 82, 168, 172, 382, 406,
		52, 76, 82, 168, 172, 354, 394, 418,
		168, 172, 364, 372, 764, 788, 876, 928,
		352, 728, 768, 1576, 1624, 1672, 1856, 1968,
	},
}

// hqQuantizers has the four quantizers that the blocks of a macroblock can select. The index is the number in the macroblock.
var hqQuantizers = [16][4]uint8{
	{0, 1, 3, 7}, {1, 3, 7, 11}, {2, 5, 9, 15}, {3, 7, 11, 17},
	{4, 8, 13, 19}, {5, 9, 15, 21}, {6, 10, 16, 23}, {7, 11, 17, 24},
	{11, 17, 24, 31}, {12, 18, 25, 32}, {13, 19, 26, 33}, {14, 20, 27, 34},
	{15, 21, 28, 35}, {16, 23, 30, 37}, {22, 29, 36, 38}, {29, 36, 38, 38},
}

// hqxTables has the tables of HQX.
type hqxTables struct {
	means        [len(hqxMeans)]*bitio.VLC
	coefficients [len(hqxCoefficients)]*bitio.VLC
}

// newHQXTables makes the tables when the first stream needs them.
var newHQXTables = sync.OnceValue(func() *hqxTables {
	t := new(hqxTables)
	for i, list := range hqxMeans {
		t.means[i] = expandMeans(list)
	}
	for i, list := range hqxCoefficients {
		t.coefficients[i] = expandCoefficients(11, list)
	}
	return t
})

// hqxQuantizers has the four quantizers that the blocks of a macroblock can select. The index is the number in the macroblock.
var hqxQuantizers = [16][4]int32{
	{1, 2, 4, 8}, {1, 3, 6, 12}, {2, 4, 8, 16}, {3, 6, 12, 24}, {4, 8, 16, 32}, {6, 12, 24, 48}, {8, 16, 32, 64}, {10, 20, 40, 80},
	{12, 24, 48, 96}, {16, 32, 64, 128}, {24, 48, 96, 192}, {32, 64, 128, 256}, {48, 96, 192, 384}, {64, 128, 256, 512},
	{96, 192, 384, 768}, {128, 256, 512, 1024},
}

// lumaWeights has the weights of the coefficients of HQX for luma and alpha.
var lumaWeights = [64]uint8{
	16, 16, 16, 19, 19, 19, 42, 44,
	16, 16, 19, 19, 19, 38, 43, 45,
	16, 19, 19, 19, 40, 41, 45, 48,
	19, 19, 19, 40, 41, 42, 46, 49,
	19, 19, 40, 41, 42, 43, 48, 101,
	19, 38, 41, 42, 43, 44, 98, 104,
	42, 43, 45, 46, 48, 98, 109, 116,
	44, 45, 48, 49, 101, 104, 116, 123,
}

// chromaWeights has the weights of the coefficients of HQX for chroma.
var chromaWeights = [64]uint8{
	16, 16, 19, 25, 26, 26, 42, 44,
	16, 19, 25, 25, 26, 38, 43, 91,
	19, 25, 26, 27, 40, 41, 91, 96,
	25, 25, 27, 40, 41, 84, 93, 197,
	26, 26, 40, 41, 84, 86, 191, 203,
	26, 38, 41, 84, 86, 177, 197, 209,
	42, 43, 91, 93, 191, 197, 219, 232,
	44, 91, 96, 197, 203, 209, 232, 246,
}
