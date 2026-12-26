// Copyright 2002-2008  Xiph.org Foundation
// Copyright 2002-2008  Jean-Marc Valin
// Copyright 2005-2007  Analog Devices Inc.
// Copyright 2005-2008  Commonwealth Scientific and Industrial Research Organisation (CSIRO)
// Copyright 1993, 2002, 2006 David Rowe
// Copyright 2003       EpicGames
// Copyright 1992-1994  Jutta Degener, Carsten Bormann
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions
// are met:
//
// - Redistributions of source code must retain the above copyright
// notice, this list of conditions and the following disclaimer.
//
// - Redistributions in binary form must reproduce the above copyright
// notice, this list of conditions and the following disclaimer in the
// documentation and/or other materials provided with the distribution.
//
// - Neither the name of the Xiph.org Foundation nor the names of its
// contributors may be used to endorse or promote products derived from
// this software without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// ``AS IS'' AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED.  IN NO EVENT SHALL THE FOUNDATION OR
// CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL, SPECIAL,
// EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT LIMITED TO,
// PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE, DATA, OR
// PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY THEORY OF
// LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT (INCLUDING
// NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE OF THIS
// SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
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

// Ported to Go from libavcodec/speexdec.c in FFmpeg 9.1.

package speex

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// layer decodes a band of the signal, together with the bands below it.
type layer interface {
	// decode decodes a frame.
	//
	// Parameters:
	//   - r: the bits.
	//   - out: the samples. The frame can be shorter than the slice.
	//   - innovation: the space for the part of the excitation that does not come from the pitch, or nil.
	decode(r *bitio.Reader, out, innovation []float32) error

	// result returns the properties of the last frame that the layer above it uses.
	result() *common
}

// common contains the parts of all layers.
type common struct {
	isFirst bool           // There is no frame before this one.
	seed    uint32         // The state of the random numbers.
	last    [order]float32 // The line spectral frequencies of the last frame.
	lpc     [order]float32 // The coefficients of the last subframe.
	memory  [order]float32 // The state of the synthesis filter.

	response [subframes]float32 // The response of the inverse filter at the upper end of the band.
	level    [subframes]float32 // The mean of the excitation.
}

// result implements [layer].
func (c *common) result() *common { return c }

// random returns a random number between -0.5 and 0.5.
func (c *common) random() float32 {
	c.seed = 1664525*c.seed + 1013904223
	return math.Float32frombits(0x3f800000|c.seed&0x007fffff) - 1.5
}

// shapeBook describes a codebook. The excitation of a subframe consists of some vectors from the codebook.
type shapeBook struct {
	size    int // The number of samples in a vector.
	bits    int // The number of bits of an index.
	hasSign bool
	shapes  []int8
}

// add adds the vectors from the stream to a block of zeros.
//
// Parameters:
//   - dst: the block.
//   - r: the bits.
//   - volume: the factor for the vectors.
func (b *shapeBook) add(dst []float32, r *bitio.Reader, volume float32) {
	for ; len(dst) > 0; dst = dst[b.size:] {
		unit := float32(1.0 / 32)
		if b.hasSign && r.Flag() {
			unit = -unit
		}
		shape := b.shapes[int(r.Bits(b.bits))*b.size:]
		for i := range dst[:b.size] {
			dst[i] += float32(float32(unit*float32(shape[i])) * volume)
		}
	}
}

// addVector adds a vector from a codebook to line spectral frequencies.
//
// Parameters:
//   - lsf: the frequencies.
//   - r: the bits.
//   - book: the vectors.
//   - scale: the factor for the values of the codebook.
func addVector(lsf []float32, r *bitio.Reader, book []int8, scale float32) {
	vector := book[int(r.Bits(6))*len(lsf):]
	for i := range lsf {
		lsf[i] += float32(scale * float32(vector[i]))
	}
}

// interpolate calculates the line spectral frequencies of a subframe.
//
// Parameters:
//   - lsf: the result.
//   - last: the frequencies of the last frame.
//   - present: the frequencies of this frame.
//   - i: the number of the subframe.
//   - margin: the smallest distance between two frequencies.
func interpolate(lsf, last, present []float32, i int, margin float32) {
	weight := float32((1 + float32(i)) / subframes)
	high := float32(math.Pi - float64(margin))
	for k := range lsf {
		lsf[k] = celp.Clip(float32((1-weight)*last[k])+float32(weight*present[k]), margin, high)
	}
	for k := 1; k < len(lsf)-1; k++ {
		lsf[k] = max(lsf[k], lsf[k-1]+margin)
		if lsf[k] > lsf[k+1]-margin {
			lsf[k] = 0.5 * (lsf[k] + lsf[k+1] - margin)
		}
	}
}

// coefficients changes line spectral frequencies to the coefficients of the synthesis filter. The coefficients are the impulse
// response of two chains of filters.
//
// Parameters:
//   - lpc: the coefficients.
//   - lsf: the frequencies.
func coefficients(lpc, lsf []float32) {
	type section struct{ factor, z1, z2 float32 }
	var chains [2][order / 2]section
	for i, v := range lsf {
		chains[i&1][i/2].factor = -2 * libm.Cos32(v)
	}
	half := len(lsf) / 2
	var ends [2]float32
	v := [2]float32{1, 1}
	for k := range len(lsf) + 1 {
		for b := range chains {
			sections := chains[b][:half]
			for i := range sections {
				s := &sections[i]
				next := v[b] + float32(s.factor*s.z1) + s.z2
				s.z1, s.z2 = v[b], s.z1
				v[b] = next
			}
		}
		if k > 0 {
			lpc[k-1] = 0.5 * ((v[0] + ends[0]) + (v[1] - ends[1]))
		}
		ends, v = v, [2]float32{}
	}
}

// synthesize applies the synthesis filter.
//
// Parameters:
//   - dst: the result. It can be the same memory as src.
//   - src: the excitation.
//   - lpc: the coefficients.
//   - memory: the state. It has the length of lpc.
func synthesize(dst, src, lpc, memory []float32) {
	last := len(lpc) - 1
	memory = memory[:len(lpc)]
	for i, v := range src {
		v += memory[0]
		dst[i] = v
		for k, f := range lpc[:last] {
			memory[k] = memory[k+1] - float32(f*v)
		}
		memory[last] = -float32(lpc[last] * v)
	}
}

// meanLevel returns the root of the mean energy of a block.
//
// Parameters:
//   - block: the block.
func meanLevel(block []float32) float32 {
	return sqrt(0.1 + celp.Dot(block, block)/float32(len(block)))
}

const (
	bandTaps = 64
	bandHalf = bandTaps / 2
	mostBand = 320
)

// bandLayer decodes a higher band.
type bandLayer struct {
	common
	low        layer
	size       int     // The number of samples in a frame of one band.
	folding    float32 // The volume of the lower band, if it gives the excitation of this band.
	modes      []*wideMode
	excitation [2 * subframe]float32 // The excitation of the last subframe.
	past       [2][bandHalf]float32  // The last samples of the lower and of the higher band.
}

// wideMode describes a mode of the higher band.
type wideMode struct {
	book    *shapeBook // It is nil if the lower band gives the excitation.
	isTwice bool       // There are two vectors for each part.
}

// wideModes contains the modes. If the value is nil, the frame does not contain the band.
var wideModes = [5]*wideMode{
	nil, {}, {book: &wideBookLow}, {book: &wideBookHigh}, {book: &wideBookHigh, isTwice: true},
}

var (
	wideBookLow  = shapeBook{10, 5, false, wideShapes10x32[:]}
	wideBookHigh = shapeBook{8, 7, true, wideShapes8x128[:]}
)

// newBandLayer makes a layer for a higher band.
//
// Parameters:
//   - low: the layer below it.
//   - size: the number of samples in a frame of one band.
//   - folding: the volume of the lower band in the excitation.
//   - modes: the modes that are valid.
func newBandLayer(low layer, size int, folding float32, modes []*wideMode) *bandLayer {
	return &bandLayer{common: common{isFirst: true, seed: 1000}, low: low, size: size, folding: folding, modes: modes}
}

// decode implements [layer].
func (l *bandLayer) decode(r *bitio.Reader, out, innovation []float32) error {
	if len(out) < 2*l.size {
		return errData
	}
	out = out[:2*l.size]
	high := out[l.size:] // It first contains the innovation of the lower band, and then the samples of the higher band.
	if err := l.low.decode(r, out, high); err != nil {
		return err
	}
	number := 0
	if r.Left() > 0 && r.Peek(1) != 0 {
		r.Skip(1)
		if number = int(r.Bits(3)); number != 0 && (number >= len(l.modes) || l.modes[number] == nil) {
			return errData
		}
	}
	clear(innovation)
	mode := l.modes[number]
	if mode == nil {
		for i := range high {
			high[i] = 1e-15
		}
		l.isFirst = true
		synthesize(high, high, l.lpc[:wideOrder], l.memory[:])
		l.join(out)
		return nil
	}

	var lsf [wideOrder]float32
	for i := range lsf {
		lsf[i] = float32(0.3125*float32(i)) + 0.75
	}
	addVector(lsf[:], r, wideSpectrum1[:], 1.0/256)
	addVector(lsf[:], r, wideSpectrum2[:], 1.0/512)
	if l.isFirst {
		copy(l.last[:], lsf[:])
	}
	for i := range subframes {
		l.subframe(r, mode, i, lsf[:], high, innovation)
	}
	l.join(out)
	copy(l.last[:], lsf[:])
	l.isFirst = false
	return nil
}

// subframe decodes a subframe of the higher band.
//
// Parameters:
//   - r: the bits.
//   - mode: the mode.
//   - i: the number of the subframe.
//   - lsf: the line spectral frequencies of the frame.
//   - band: the innovation of the lower band. The function replaces the part for the subframe with the samples.
//   - innovation: refer to the interface layer.
func (l *bandLayer) subframe(r *bitio.Reader, mode *wideMode, i int, lsf, band, innovation []float32) {
	size := l.size / subframes
	band = band[i*size : (i+1)*size]
	var mixed, lpc [wideOrder]float32
	interpolate(mixed[:], l.last[:], lsf, i, 0.05)
	coefficients(lpc[:], mixed[:])

	// The filters of both bands must have the same volume at the frequency where the bands meet.
	low, high := float32(1), float32(1)
	for k := 0; k < wideOrder; k += 2 {
		high += lpc[k+1] - lpc[k]
		low += lpc[k] + lpc[k+1]
	}
	l.response[i] = low
	below := l.low.result()
	ratio := (below.response[i] + 0.01) / (high + 0.01)

	var fresh [2 * subframe]float32
	excitation := fresh[:size]
	if mode.book == nil {
		gain := libm.Exp32(float32(0.125*float32(int(r.Bits(5))-10))) / ratio
		for k := 0; k < size; k += 2 {
			excitation[k] = float32(l.folding*band[k]) * gain
			excitation[k+1] = float32(-l.folding*band[k+1]) * gain
		}
	} else {
		scale := float32(float32(0.87360*wideGains[r.Bits(4)])*below.level[i]) / ratio
		mode.book.add(excitation, r, scale)
		if mode.isTwice {
			mode.book.add(excitation, r, 0.4*scale)
		}
	}
	if innovation != nil {
		for k, v := range excitation {
			innovation[2*(i*size+k)] = v
		}
	}

	synthesize(band, l.excitation[:size], l.lpc[:wideOrder], l.memory[:])
	l.excitation = fresh
	copy(l.lpc[:], lpc[:])
	l.level[i] = meanLevel(excitation)
}

// join makes one signal from the samples of two bands.
//
// Parameters:
//   - samples: the lower band and then the higher band. The function replaces them with the signal.
func (l *bandLayer) join(samples []float32) {
	// The newest sample is the first one here.
	var bands [2][mostBand + bandHalf]float32
	for b := range bands {
		for i, v := range samples[b*l.size : (b+1)*l.size] {
			bands[b][l.size-1-i] = v
		}
		copy(bands[b][l.size:], l.past[b][:])
		copy(l.past[b][:], bands[b][:])
	}
	for i := 0; i < l.size; i += 2 {
		at := l.size - 2 - i
		low, high := bands[0][at:at+bandHalf+1], bands[1][at:at+bandHalf+1]
		var y0, y1, y2, y3 float32
		lowA, highA := low[0], high[0]
		for k := 0; k+2 < len(low); k += 2 {
			f := (*[4]float32)(bandFilter[2*k:])
			lowB, highB := low[k+1], high[k+1]
			y0 += float32(f[0] * (lowB - highB))
			y1 += float32(f[1] * (lowB + highB))
			y2 += float32(f[0] * (lowA - highA))
			y3 += float32(f[1] * (lowA + highA))
			lowA, highA = low[k+2], high[k+2]
			y0 += float32(f[2] * (lowA - highA))
			y1 += float32(f[3] * (lowA + highA))
			y2 += float32(f[2] * (lowB - highB))
			y3 += float32(f[3] * (lowB + highB))
		}
		out := (*[4]float32)(samples[2*i:])
		out[0], out[1], out[2], out[3] = 2*y0, 2*y1, 2*y2, 2*y3
	}
}
