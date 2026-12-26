// Conversion between the numbers of groups for parametric stereo in AAC
// Copyright (c) 2010 Alex Converse <alex.converse@gmail.com>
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

// Ported to Go from libavcodec/aacps.c in FFmpeg 9.1.

package aac

// widened contains the group with the same frequency for each of the 34 groups. The first table is for 20 groups, and the
// second one for 10 groups.
var widened = [2][maxGroups]uint8{
	{0, 0, 1, 2, 2, 3, 4, 4, 5, 5, 6, 7, 8, 8, 9, 9, 10, 11, 12, 13, 14, 14, 15, 15, 16, 16, 17, 17, 18, 18, 18, 18, 19, 19},
	{0, 0, 0, 1, 1, 1, 2, 2, 2, 2, 3, 3, 4, 4, 4, 4, 5, 5, 6, 6, 7, 7, 7, 7, 8, 8, 8, 8, 9, 9, 9, 9, 9, 9},
}

// widenRow converts the values for 20 groups to values for 34 groups.
//
// Parameters:
//   - row: the values.
//   - mean: returns the mean of two values.
func widenRow[V int8 | number](row *[maxGroups]V, mean func(a, b V) V) {
	source := *row
	for i, j := range widened[0] {
		row[i] = source[j]
	}
	row[1], row[4] = mean(source[0], source[1]), mean(source[2], source[3])
}

// convertRow converts the parameters of an envelope to the necessary number of groups.
//
// Parameters:
//   - row: the parameters.
//   - count: the number of groups in the stream. The number for phases is approximately the half.
//   - isWide: true for 34 groups in the output, and false for 20.
func convertRow(row *[maxGroups]int8, count int, isWide bool) {
	source := *row
	mean := func(a, b int8) int8 { return (a + b) / 2 }
	isPhase := count <= phaseCounts[2] && count != groupCounts[0]
	switch {
	case isWide && (count == groupCounts[1] || count == phaseCounts[1]):
		widenRow(row, mean)
	case isWide && (count == groupCounts[0] || count == phaseCounts[0]):
		for i, j := range widened[1] {
			row[i] = source[j]
		}
		if isPhase { // The phases do not have a value for this group.
			row[phaseCounts[2]-1] = 0
		}
	case isWide:
	case count == groupCounts[2] || count == phaseCounts[2]:
		third := func(a, b int8) int8 { return int8((2*int(a) + int(b)) / 3) }
		quarter := func(a, b, c, d int8) int8 { return int8((int(a) + int(b) + int(c) + int(d)) / 4) }
		narrowRow(row, third, mean, quarter)
	case count == groupCounts[0] || count == phaseCounts[0]:
		for i := range groupCounts[1] {
			row[i] = source[i/2]
		}
		if isPhase {
			row[phaseCounts[1]-1] = 0
		}
	}
}

// narrowRow converts the values for 34 groups to values for 20 groups.
//
// Parameters:
//   - row: the values.
//   - third: returns (2*a + b) / 3.
//   - mean: returns the mean of two values.
//   - quarter: returns the mean of four values.
func narrowRow[V int8 | number](row *[maxGroups]V, third, mean func(a, b V) V, quarter func(a, b, c, d V) V) {
	v := *row
	*row = [maxGroups]V{
		third(v[0], v[1]), third(v[2], v[1]), third(v[3], v[4]), third(v[5], v[4]), mean(v[6], v[7]), mean(v[8], v[9]), v[10],
		v[11], mean(v[12], v[13]), mean(v[14], v[15]), v[16], v[17], v[18], v[19], mean(v[20], v[21]), mean(v[22], v[23]),
		mean(v[24], v[25]), mean(v[26], v[27]), quarter(v[28], v[29], v[30], v[31]), mean(v[32], v[33]),
	}
}

// meanGain returns the mean of two gains.
//
// Parameters:
//   - a, b: the gains.
func meanGain[T number](a, b T) T {
	if isFixed[T]() {
		return shiftRight(a, 1) + shiftRight(b, 1)
	}
	return (a + b) / 2
}

// narrowGains converts the gains for 34 groups to gains for 20 groups.
//
// Parameters:
//   - row: the gains.
func narrowGains[T number](row *[maxGroups]T) {
	third := func(a, b T) T { return T((2*a + b) * fromFloat[T](0.33333333, 0)) }
	quarter := func(a, b, c, d T) T { return (a + b + c + d) / 4 }
	if isFixed[T]() {
		third = func(a, b T) T { // 1431655765 is 2/3. As in FFmpeg, the product uses the sum as an unsigned number.
			return T(int32((int64(uint32(int32(a+shiftRight(b, 1))))*1431655765 + 1<<30) >> 31))
		}
		quarter = func(a, b, c, d T) T {
			return shiftRight(a+2, 2) + shiftRight(b+2, 2) + shiftRight(c+2, 2) + shiftRight(d+2, 2)
		}
	}
	narrowRow(row, third, meanGain, quarter)
}

// shiftRight divides an integer by 2^bits and rounds down.
//
// Parameters:
//   - v: the integer.
//   - bits: the number of bits.
func shiftRight[T number](v T, bits int) T { return T(int32(v) >> bits) }
