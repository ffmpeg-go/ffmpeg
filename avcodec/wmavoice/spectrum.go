// Windows Media Audio Voice decoder
//
// Copyright (c) 2009 Ronald S. Bultje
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

// Ported to Go from libavcodec/wmavoice.c in FFmpeg 9.1.

package wmavoice

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// frequencies contains the line spectral frequencies of a frame.
type frequencies [mostOrder]float64

// vectorBook describes a codebook for some line spectral frequencies.
type vectorBook struct {
	bits     int
	from, to int // The indexes of the values that the function changes.
	vectors  []uint8
	scale    float64
	offset   float64 // The unit is pi.
}

// Each list has the books for all frequencies of a frame, or for the corrections of the first two frames.
var (
	books10 = []vectorBook{
		{8, 0, 10, vectors10[:], 5.2187144800e-3, -2.15522e-1},
		{6, 0, 10, vectors10[2560:], 1.4626986422e-3, -6.1646e-2},
		{5, 0, 10, vectors10[3200:], 9.6179549166e-4, -3.3486e-2},
		{5, 0, 10, vectors10[3520:], 1.1325736225e-3, -5.7408e-2},
	}
	books16 = []vectorBook{
		{8, 0, 5, vectors16Low[:], 3.3439586280e-3, -1.27576e-1},
		{6, 0, 5, vectors16Low[1280:], 6.9908173703e-4, -2.4292e-2},
		{7, 5, 10, vectors16Middle[:], 3.3216608306e-3, -1.28094e-1},
		{6, 5, 10, vectors16Middle[640:], 1.0334960326e-3, -3.2128e-2},
		{7, 10, 16, vectors16High[:], 3.1899104283e-3, -1.29816e-1},
	}
	residualBooks10 = []vectorBook{
		{7, 0, 20, residuals10[:], 2.5807601174e-3, -1.07448e-1},
		{6, 0, 20, residuals10[2560:], 1.2354460219e-3, -5.2706e-2},
		{6, 0, 20, residuals10[3840:], 1.1763821673e-3, -5.1634e-2},
	}
	residualBooks16 = []vectorBook{
		{7, 0, 10, residuals16Low[:], 1.2232979501e-3, -5.5830e-2},
		{7, 10, 20, residuals16Middle[:], 1.4062241527e-3, -5.2908e-2},
		{7, 20, 32, residuals16High[:], 1.6114744851e-3, -5.4776e-2},
	}
)

// readVectors reads the sum of some vectors.
//
// Parameters:
//   - dst: the sum. All its values are zero before the call.
//   - r: the data.
//   - books: the codebooks.
func readVectors(dst []float64, r *bitio.Reader, books []vectorBook) {
	for i := range books {
		b := &books[i]
		part, offset := dst[b.from:b.to], float64(pi*b.offset)
		for k, v := range b.vectors[int(r.Bits(b.bits))*len(part):][:len(part)] {
			part[k] += offset + float64(b.scale*float64(v))
		}
	}
}

// spectrum reads the line spectral frequencies.
type spectrum struct {
	order         int
	mean          []float64
	books         []vectorBook
	residualBooks []vectorBook
	weights       func(code, frame int) []float32 // It returns the weights of the last superframe.
	last          frequencies                     // The frequencies of the last frame of the last superframe.
}

// newSpectrum returns the reader for a stream.
//
// Parameters:
//   - isLong: true for 16 frequencies, and false for 10 frequencies.
//   - otherWeights: true for the second table of weights.
//   - otherMean: true for the second table of mean values.
func newSpectrum(isLong, otherWeights, otherMean bool) spectrum {
	mean, table10, table16 := 0, &weights10, &weights16
	if otherWeights {
		table10, table16 = &weights10Other, &weights16Other
	}
	if otherMean {
		mean = 1
	}
	s := spectrum{
		order: 10, mean: mean10[mean][:], books: books10, residualBooks: residualBooks10,
		weights: func(code, frame int) []float32 { return table10[code][frame][:] },
	}
	if isLong {
		s = spectrum{
			order: 16, mean: mean16[mean][:], books: books16, residualBooks: residualBooks16,
			weights: func(code, frame int) []float32 { return table16[code][frame][:] },
		}
	}
	s.reset()
	return s
}

// reset sets the last frequencies to those of a flat spectrum.
func (s *spectrum) reset() {
	for i := range s.last[:s.order] {
		s.last[i] = float64(pi*float64(i+1)) / float64(s.order+1)
	}
}

// readFrame reads the frequencies of a frame.
//
// Parameters:
//   - lsf: the frequencies.
//   - r: the data.
func (s *spectrum) readFrame(lsf *frequencies, r *bitio.Reader) {
	*lsf = frequencies{}
	readVectors(lsf[:], r, s.books)
	for i, mean := range s.mean {
		lsf[i] += mean
	}
	s.stabilize(lsf)
}

// readSuperframe reads the frequencies of three frames. The data contains the frequencies of the last frame, and the difference of
// the others to the values between the last superframe and that frame.
//
// Parameters:
//   - lsf: the frequencies.
//   - r: the data.
func (s *spectrum) readSuperframe(lsf *[frames]frequencies, r *bitio.Reader) {
	var present frequencies
	var residuals [2 * mostOrder]float64
	readVectors(present[:], r, s.books)
	code := int(r.Bits(5))
	readVectors(residuals[:], r, s.residualBooks)
	for k := range 2 {
		weights := s.weights(code, k)
		for i, mean := range s.mean {
			v := float64(float64(weights[i])*(s.last[i]-mean-present[i])) + present[i]
			lsf[k][i] = mean + (v - residuals[2*i+k])
		}
	}
	for i, mean := range s.mean {
		lsf[2][i] = present[i] + mean
	}
	for k := range lsf {
		s.stabilize(&lsf[k])
	}
}

// stabilize makes sure that the frequencies are in the correct order, with a distance between them.
//
// Parameters:
//   - lsf: the frequencies.
func (s *spectrum) stabilize(lsf *frequencies) {
	const (
		low  float64 = 0.0015
		high float64 = 0.9985
		gap  float64 = 0.0125
	)
	unit := float64(pi) // A variable makes sure that each product has the same precision as in C.
	list := lsf[:s.order]
	list[0] = max(list[0], unit*low)
	for i := 1; i < len(list); i++ {
		list[i] = max(list[i], list[i-1]+float64(unit*gap))
	}
	list[len(list)-1] = min(list[len(list)-1], unit*high)
	slices.Sort(list)
}

// coefficients calculates the synthesis filter.
//
// Parameters:
//   - lpc: the coefficients. Its length is the order.
//   - lsf: the frequencies.
func coefficients(lpc []float32, lsf *frequencies) {
	var lsp frequencies
	for i := range lpc {
		lsp[i] = libm.Cos(lsf[i])
	}
	celp.Coefficients(lpc, lsp[:])
}
