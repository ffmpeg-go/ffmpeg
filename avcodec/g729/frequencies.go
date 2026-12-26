// LSP routines for ACELP-based codecs
// Copyright (c) 2007 Reynaldo H. Verdejo Pinochet (QCELP decoder)
// Copyright (c) 2008 Vladimir Voroshilov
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

// Ported to Go from libavcodec/g729dec.c and libavcodec/lsp.c in FFmpeg 9.1.

package g729

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// predictions is the number of frames before this one from which the codec predicts the frequencies.
const predictions = 4

// frequencies has the shape of the voice (line spectral pairs) and its history.
type frequencies struct {
	values    [order]int16              // The frequencies of the last frame. (2.13)
	cosines   [order]int16              // The cosines of these frequencies. (0.15)
	errors    [predictions][order]int16 // The errors of the predictions. The newest frame comes first. (2.13)
	predictor int                       // The index of the prediction in the last good frame.
}

// reset sets the state before the first frame.
func (f *frequencies) reset() {
	f.cosines = firstCosines
	for i := range f.errors {
		for j := range f.errors[i] {
			f.errors[i][j] = int16(18717 * (j + 1) >> 3)
		}
	}
}

// read reads the frequencies of a frame and returns the coefficients of the filters for the two subframes. (3.12)
//
// Parameters:
//   - r: the bits.
//   - isLost: the frame is lost. The frequencies then stay the same.
func (f *frequencies) read(r *bitio.Reader, isLost bool) (filters [subframes][order]int16) {
	predictor, first := int(r.Bits(1)), &firstFrequencies[r.Bits(7)]
	low, high := &secondFrequencies[r.Bits(5)], &secondFrequencies[r.Bits(5)]

	var next [order]int16
	if isLost {
		for i, v := range &f.values {
			t := int32(v) << 15
			for k := range f.errors {
				t -= int32(f.errors[k][i]) * int32(errorWeights[f.predictor][k][i])
			}
			next[i] = int16(t >> 15 * int32(inverseSums[f.predictor][i]) >> 12)
		}
	} else {
		f.predictor = predictor
		copy(next[:order/2], low[:])
		copy(next[order/2:], high[order/2:])
		for i := range next {
			next[i] += first[i]
		}
		separate(&next, 10)
		separate(&next, 5)
		for i, v := range &next {
			sum := int32(v) * int32(weightSums[predictor][i])
			for k := range f.errors {
				sum += int32(f.errors[k][i]) * int32(errorWeights[predictor][k][i])
			}
			f.values[i] = int16(sum >> 15)
		}
		f.sort()
	}
	copy(f.errors[1:], f.errors[:])
	f.errors[0] = next

	before := f.cosines
	var middle [order]int16
	for i, v := range &f.values {
		f.cosines[i] = cosine(uint16(int32(v) * 20861 >> 15)) // The factor is 2/pi.
		middle[i] = int16((int32(f.cosines[i]) + int32(before[i])) >> 1)
	}
	return [subframes][order]int16{toFilter(&middle), toFilter(&f.cosines)}
}

// separate moves frequencies that are too near to each other.
//
// Parameters:
//   - values: the frequencies.
//   - gap: the smallest distance.
func separate(values *[order]int16, gap int32) {
	for i := 1; i < order; i++ {
		if t := (int32(values[i-1]) - int32(values[i]) + gap) >> 1; t > 0 {
			values[i-1] -= int16(t)
			values[i] += int16(t)
		}
	}
}

// sort puts the frequencies in the correct order with a minimum distance.
func (f *frequencies) sort() {
	const lowest, gap, highest = 40, 321, 25681 // These are 0.005, 0.0391 and 3.135.
	slices.Sort(f.values[:])
	limit := int32(lowest)
	for i, v := range &f.values {
		f.values[i] = int16(max(int32(v), limit))
		limit = int32(f.values[i]) + gap
	}
	f.values[order-1] = min(f.values[order-1], highest)
}

// cosine returns a cosine. (0.15)
//
// Parameters:
//   - angle: the angle. The number 0x4000 is a half turn.
func cosine(angle uint16) int16 {
	low, high := int32(cosineTable[angle>>8]), int32(cosineTable[angle>>8+1])
	return int16(low + int32(angle&0xff)*(high-low)>>8)
}

// toFilter changes the cosines of the frequencies to the coefficients of a filter. (3.12)
//
// Parameters:
//   - cosines: the cosines.
func toFilter(cosines *[order]int16) (lpc [order]int16) {
	sum, difference := polynomial(cosines[:]), polynomial(cosines[1:])
	for i := range order / 2 {
		a, b := sum[i+1]+sum[i]+1<<10, difference[i+1]-difference[i]
		lpc[i], lpc[order-1-i] = int16((a+b)>>11), int16((a-b)>>11)
	}
	return lpc
}

// polynomial multiplies the factors of each second frequency. (3.22)
//
// Parameters:
//   - cosines: the cosines.
func polynomial(cosines []int16) (f [order/2 + 1]int32) {
	f[0] = 1 << 22
	f[1] = -int32(cosines[0]) << 8
	for i := 2; i <= order/2; i++ {
		v := int32(cosines[2*i-2])
		f[i] = f[i-2]
		for j := i; j > 1; j-- {
			f[j] -= int32(int64(f[j-1])*int64(v)>>14) - f[j-2]
		}
		f[1] -= v << 8
	}
	return f
}
