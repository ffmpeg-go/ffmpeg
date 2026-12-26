// Copyright (C) 2008 Michael Niedermayer, 2016 foo86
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

// Ported to Go from libavcodec/synth_filter.c and libavcodec/dcadsp.c in FFmpeg 9.1.

package dca

import (
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// floatArithmetic is the arithmetic for floating-point numbers.
type floatArithmetic struct {
	transform, wideTransform *tx.Transform[float32] // The transforms for 32 and 64 subbands.
}

// newFloatArithmetic makes the transforms.
func newFloatArithmetic() (*floatArithmetic, error) {
	a := new(floatArithmetic)
	var err error
	if a.transform, err = tx.New[float32](tx.MDCT, coreSubbands, true, 1, 0); err != nil {
		return nil, err
	}
	a.wideTransform, err = tx.New[float32](tx.MDCT, maxSubbands, true, 1, 0)
	return a, err
}

// load implements arithmetic. The transform needs an opposite sign for half of the subbands.
func (*floatArithmetic) load(dst []float32, low, wide [][]int32, i int) {
	for band := range dst {
		v := int32(0)
		if band < len(low) {
			v = low[band][i]
		}
		if wide != nil {
			v += wide[band][i]
		}
		if (band-1)&2 != 0 {
			v = -v
		}
		dst[band] = float32(v)
	}
}

// accumulate multiplies the blocks of a filter by a part of the window and adds the products. The slices have these lengths:
//   - sums: 4*n numbers. The first half is for the output, and the second half is for the next block.
//   - window: 4*n numbers.
//   - block: 2*n numbers.
var accumulate = kernel.New(accumulatePlain)

// accumulatePlain is the plain version of accumulate.
func accumulatePlain(sums, window, block []float32) {
	n := len(block) / 2
	a, b, c, d := sums[:n], sums[n:2*n], sums[2*n:3*n], sums[3*n:4*n]
	wa, wb, wc, wd := window[:n], window[n:2*n], window[2*n:3*n], window[3*n:4*n]
	first, second := block[:n], block[n:2*n]
	for i := range a {
		j := n - 1 - i
		a[i] -= float32(wa[i] * first[j])
		b[i] += float32(wb[i] * first[i])
		c[i] += float32(wc[i] * second[i])
		d[i] += float32(wd[i] * second[j])
	}
}

// filter implements arithmetic.
func (f *floatArithmetic) filter(h *history[float32], dst, src []float32, isPerfect bool) {
	size := len(src)
	transform, window, scale := f.transform, usualWindow[:], float32(1.0/(1<<17))
	switch {
	case size == maxSubbands:
		transform, window, scale = f.wideTransform, wideWindow[:], 1.0/(1<<16)
	case isPerfect:
		window = perfectWindow[:]
	}
	blocks := h.blocks[:16*size]
	transform.Real(blocks[h.offset:h.offset+size], src, 1)

	var buffer [2 * maxSubbands]float32
	sums := buffer[:2*size]
	copy(sums, h.overlap[:size])
	for i := 0; i < len(window); i += 2 * size {
		start := (h.offset + i) & (len(blocks) - 1)
		accumulate.Best(sums, window[i:i+2*size], blocks[start:start+size])
	}
	for i, v := range sums[:size] {
		dst[i] = v * scale
	}
	copy(h.overlap[:], sums[size:])
	h.offset = (h.offset - size) & (len(blocks) - 1)
}

// interpolate implements arithmetic.
func (*floatArithmetic) interpolate(dst []float32, src []int32, low int) bool {
	window, factor := lowWindow64[:], 64
	if low == low128 {
		window, factor = lowWindow128[:], 128
	}
	taps := 512 / factor
	for i := lowHistorySize; i < len(src); i++ {
		last := src[i+1-taps : i+1]
		var values [lowHistorySize]float32 // The present sample is the first one.
		for k := range last {
			values[k] = float32(last[taps-1-k])
		}
		first, second := dst[:factor/2], dst[factor/2:factor]
		dst = dst[factor:]
		for j := range first {
			a, b := float32(0), float32(0)
			for k, v := range values[:taps] {
				a += float32(window[j*taps+k] * v)
				b += float32(window[255-j*taps-k] * v)
			}
			first[j], second[j] = a, b
		}
	}
	return true
}

// double implements arithmetic.
func (*floatArithmetic) double(dst, src []float32, last float32) float32 {
	for i, v := range src {
		dst[2*i], dst[2*i+1] = float32(0.25*v)+float32(0.75*last), float32(0.75*v)+float32(0.25*last)
		last = v
	}
	return last
}

// load implements arithmetic.
func (fixedArithmetic) load(dst []int32, low, wide [][]int32, i int) {
	clear(dst)
	for band, samples := range low {
		dst[band] = samples[i]
	}
	for band, samples := range wide {
		dst[band] += samples[i]
	}
}

// accumulateFixed is the same operation as accumulate for integers. But the signs and the order of the blocks are different.
var accumulateFixed = kernel.New(accumulateFixedPlain)

// accumulateFixedPlain is the plain version of accumulateFixed.
//
// Parameters: refer to accumulate.
func accumulateFixedPlain(sums []int64, window, block []int32) {
	n := len(block) / 2
	a, b, c, d := sums[:n], sums[n:2*n], sums[2*n:3*n], sums[3*n:4*n]
	wa, wb, wc, wd := window[:n], window[n:2*n], window[2*n:3*n], window[3*n:4*n]
	first, second := block[:n], block[n:2*n]
	for i := range a {
		j := n - 1 - i
		a[i] += int64(wa[i]) * int64(first[i])
		b[i] += int64(wb[i]) * int64(first[j])
		c[i] += int64(wc[i]) * int64(second[i])
		d[i] += int64(wd[i]) * int64(second[j])
	}
}

// filter implements arithmetic.
func (fixedArithmetic) filter(h *history[int32], dst, src []int32, isPerfect bool) {
	size := len(src)
	window, bits := usualWindowFixed[:], uint(21)
	switch {
	case size == maxSubbands:
		window, bits = wideWindowFixed[:], 20
	case isPerfect:
		window = perfectWindowFixed[:]
	}
	blocks := h.blocks[:16*size]
	if block := blocks[h.offset : h.offset+size]; size == maxSubbands {
		transform64((*[64]int32)(block), (*[64]int32)(src))
	} else {
		transform32((*[32]int32)(block), (*[32]int32)(src))
	}

	var buffer [2 * maxSubbands]int64
	for i, v := range h.overlap[:size] {
		buffer[i] = int64(v) << bits
	}
	for i := 0; i < len(window); i += 2 * size {
		start := (h.offset + i) & (len(blocks) - 1)
		accumulateFixed.Best(buffer[:2*size], window[i:i+2*size], blocks[start:start+size])
	}
	for i := range dst {
		dst[i] = limit(round(buffer[i], bits))
		h.overlap[i] = round(buffer[size+i], bits)
	}
	h.offset = (h.offset - size) & (len(blocks) - 1)
}

// interpolate implements arithmetic.
func (fixedArithmetic) interpolate(dst []int32, src []int32, low int) bool {
	if low != low64 {
		return false
	}
	const taps, factor = 8, 64
	for i := lowHistorySize; i < len(src); i++ {
		last := (*[taps]int32)(src[i+1-taps:])
		first, second := dst[:factor/2], dst[factor/2:factor]
		dst = dst[factor:]
		for j := range first {
			a, b := int64(0), int64(0)
			for k := range last {
				v := int64(last[taps-1-k])
				a += int64(lowWindow64Fixed[j*taps+k]) * v
				b += int64(lowWindow64Fixed[255-j*taps-k]) * v
			}
			first[j], second[j] = limit(round(a, 23)), limit(round(b, 23))
		}
	}
	return true
}

// double implements arithmetic.
func (fixedArithmetic) double(dst, src []int32, last int32) int32 {
	const low, high = 2097471, 6291137 // Approximately 1/4 and 3/4.
	for i, v := range src {
		x, y := int64(v), int64(last)
		dst[2*i], dst[2*i+1] = limit(round(low*x+high*y, 23)), limit(round(high*x+low*y, 23))
		last = v
	}
	return last
}
