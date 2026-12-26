// The adaptive quantizers
// Copyright (C) 2003-2025 x264 project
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

// Ported to Go from encoder/ratecontrol.c in x264 core 165, commit b35605ac.

package x264

import "math"

// energyOf returns the variance of a block, multiplied by the number of samples.
//
// Parameters:
//   - f: gets the sums of the plane if store is true.
//   - plane: the plane.
//   - sum, squares: the sum of the samples, and the sum of their squares.
//   - shift: the logarithm of the number of samples.
//   - store: add the sums to the picture.
func energyOf[P sample](f *frame[P], plane int, sum, squares uint32, shift int, store bool) uint32 {
	if store {
		f.sampleSums[plane] += sum
		f.sampleSquares[plane] += uint64(squares)
	}
	return squares - uint32(uint64(sum)*uint64(sum)>>shift)
}

// energy returns the energy of the details of a macroblock in all planes.
//
// Parameters:
//   - f: the picture.
//   - x, y: the macroblock.
//   - field: the macroblock has the rows of one field.
//   - store: add the sums to the picture.
func (h *coder[P]) energy(f *frame[P], x, y int, field, store bool) (total uint32) {
	position := func(plane, height int) (pix []P, stride int) {
		at := f.at[plane] + 16*x
		if field {
			return f.planes[plane][at+(height*(y&^1)+y&1)*f.stride:], 2 * f.stride
		}
		return f.planes[plane][at+height*y*f.stride:], f.stride
	}
	format := h.chromaFormat()
	for plane := range pick(format == chroma444, 3, 1) {
		pix, stride := position(plane, 16)
		sum, squares := h.k.sums[size16x16](pix, stride)
		total += energyOf(f, plane, sum, squares, 8, store)
	}
	if format == chroma420 || format == chroma422 {
		var pair [16 * 16]P
		height := 16 >> h.chromaShiftY
		pix, stride := position(1, height)
		separate(pair[:], 16, pair[8:], 16, pix, stride, 8, height)
		for i := range 2 {
			sum, squares := h.k.sums[pick(height == 16, size8x16, size8x8)](pair[8*i:], 16)
			total += energyOf(f, 1+i, sum, squares, 7-h.chromaShiftY, store)
		}
	}
	return total
}

// macroblockEnergy returns the energy of a macroblock, and adds its sums to the picture.
//
// Parameters:
//   - f, x, y: refer to [coder.energy].
func (h *coder[P]) macroblockEnergy(f *frame[P], x, y int) uint32 {
	total := h.energy(f, x, y, h.param.Interlaced, true)
	if h.mb.adaptiveFields {
		// The type of the macroblock pair is not known. Use the better type.
		total = min(total, h.energy(f, x, y, false, false))
	}
	return total
}

// eachEnergy calculates the energy of all macroblocks.
//
// Parameters:
//   - f: the picture.
//   - use: gets the results.
func (h *coder[P]) eachEnergy(f *frame[P], use func(at int, energy uint32)) {
	for y := range h.mb.height {
		for x := range h.mb.width {
			use(x+y*h.mb.width, h.macroblockEnergy(f, x, y))
		}
	}
}

// adaptQuantizers finds the changes of the quantizers for the macroblocks from their energy. The eye sees errors in flat areas
// more easily.
//
// Parameters:
//   - f: the picture.
//   - changes: the changes that the user selected, or nil.
func (h *coder[P]) adaptQuantizers(f *frame[P], changes []float32) {
	f.sampleSums, f.sampleSquares = [3]uint32{}, [3]uint64{}
	rate := &h.param.Rate
	switch {
	case rate.AQ == AQNone || rate.AQStrength == 0:
		if rate.AQ != AQNone {
			// The macroblock tree uses these tables.
			for i := range f.quantizerOffsets {
				change := float32(0)
				if changes != nil {
					change = changes[i]
				}
				h.storeOffset(f, i, change)
			}
		}
		if h.param.Analysis.WeightedP == weightNone {
			return
		}
		h.eachEnergy(f, func(int, uint32) {})
	default:
		h.adaptToEnergy(f)
		for i, v := range f.quantizerOffsets {
			if changes != nil {
				v += changes[i]
			}
			h.storeOffset(f, i, v)
		}
	}
	// Remove the mean value from the sums of the squares.
	for i := range f.sampleSquares {
		count := uint64(16*h.mb.width>>pick(i > 0, h.chromaShiftX, 0)) * uint64(16*h.mb.height>>pick(i > 0, h.chromaShiftY, 0))
		sum := uint64(f.sampleSums[i])
		f.sampleSquares[i] -= (sum*sum + count/2) / count
	}
}

// storeOffset stores the change of the quantizer for a macroblock.
//
// Parameters:
//   - f: the picture.
//   - at: the macroblock.
//   - v: the change.
func (h *coder[P]) storeOffset(f *frame[P], at int, v float32) {
	f.quantizerOffsets[at], f.offsetsAQ[at] = v, v
	if h.frames.haveLow {
		f.inverseScales[at] = uint16(scaleFor(v))
	}
}

// adaptToEnergy calculates the changes of the quantizers from the energy.
//
// Parameters:
//   - f: the picture. It gets the changes.
func (h *coder[P]) adaptToEnergy(f *frame[P]) {
	rate, offsets := &h.param.Rate, f.quantizerOffsets
	extraBits := depthOf[P]() - 8
	if rate.AQ == AQVariance {
		strength, middle := rate.AQStrength*1.0397, 14.427+float32(2*extraBits)
		h.eachEnergy(f, func(at int, energy uint32) {
			fraction, exponent := log2Parts(max(energy, 1))
			offsets[at] = strength * (exponent - middle + fraction)
		})
		return
	}
	root := func(v float32) float32 { return float32(math.Sqrt(float64(v))) }
	scale := 1 / float32(int(1)<<(2*extraBits))
	var mean, meanSquare float32
	h.eachEnergy(f, func(at int, energy uint32) {
		square := root(root(float32(float32(energy)*scale) + 1))
		v := root(square)
		offsets[at] = v
		mean += v
		meanSquare += square
	})
	mean /= float32(h.mb.count)
	meanSquare /= float32(h.mb.count)
	strength := rate.AQStrength * mean
	mean += (14 - meanSquare) * 0.5 / mean
	for i, v := range offsets {
		offsets[i] = float32(strength * (v - mean))
		if rate.AQ == AQAutoVarianceBiased {
			offsets[i] += float32(rate.AQStrength * (1 - float32(14/float32(v*v))))
		}
	}
}
