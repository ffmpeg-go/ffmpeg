// Copyright (c) 2013, The WebRTC project authors. All rights reserved.
//
// Redistribution and use in source and binary forms, with or without
// modification, are permitted provided that the following conditions are
// met:
//
//   * Redistributions of source code must retain the above copyright
//     notice, this list of conditions and the following disclaimer.
//
//   * Redistributions in binary form must reproduce the above copyright
//     notice, this list of conditions and the following disclaimer in
//     the documentation and/or other materials provided with the
//     distribution.
//
//   * Neither the name of Google nor the names of its contributors may
//     be used to endorse or promote products derived from this software
//     without specific prior written permission.
//
// THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
// "AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
// LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
// A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
// HOLDER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
// SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
// LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
// DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
// THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
// (INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
// OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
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

// Ported to Go from libavcodec/ilbcdec.c in FFmpeg 9.1.

// Package ilbc contains the decoder for iLBC, a speech codec for calls over networks that lose packets.
//
// A frame has 20 or 30 ms and does not use the excitation of the frame before it. It contains the samples of a short part, the
// start state, with few bits for each sample. The rest of the excitation comes from there in both directions of the time. The parts
// before the start state are decoded backwards.
package ilbc

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
)

const (
	order          = 10
	subframe       = 40
	mostSubframes  = 6
	stages         = 3            // The number of vectors from the codebook in a part of the excitation.
	stateLength    = 2 * subframe // The start state and the short part beside it.
	memoryLength   = 147          // The samples that are the codebook.
	shortMemory    = 85           // The length of the codebook for the short part.
	margin         = 4            // The number of zeros on each side of the codebook, for the filter.
	halfFilter     = 4
	block20ms      = 38
	block30ms      = 50
	greatestRate30 = 14000
)

const id = avcodec.ID("ilbc")

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(id), LongName: "iLBC (Internet Low Bitrate Codec)", ChannelsFromData: true, New: newDecoder,
	})
}

// These are the positions in the values of a frame.
const (
	atFrequencies = 0
	atStart       = 6 // The subframe where the start state is, from 1.
	atFirst       = 7 // It is 1 if the start state is before the short part.
	atScale       = 8
	atVectors     = 9
	atGains       = atVectors + 5*stages
	atState       = atGains + 5*stages
	valueCount    = atState + 58
)

// layout20 contains the fields of a frame of 20 ms.
var layout20 = []celp.Field{
	{atFrequencies, 1, 6, 0}, {atFrequencies + 1, 2, 7, 0},
	{atStart, 1, 2, 0}, {atFirst, 1, 1, 0}, {atScale, 1, 6, 0},
	{atVectors, 1, 6, 1}, {atGains, 1, 2, 3}, {atGains + 1, 1, 1, 3},
	{atVectors + 3, 1, 7, 1}, {atGains + 3, 1, 1, 4}, {atGains + 4, 1, 1, 3}, {atGains + 6, 1, 1, 4},
	{atState, 57, 1, 2},
	{atGains + 1, 1, 1, 2}, {atGains + 3, 1, 2, 2}, {atGains + 4, 1, 1, 2}, {atGains + 6, 1, 1, 3}, {atGains + 7, 1, 2, 2},
	{atState, 57, 2, 0},
	{atVectors, 1, 1, 0}, {atVectors + 1, 2, 7, 0}, {atGains, 1, 3, 0}, {atGains + 1, 1, 2, 0}, {atGains + 2, 1, 3, 0},
	{atVectors + 3, 1, 1, 0}, {atVectors + 4, 2, 7, 0}, {atVectors + 6, 3, 8, 0},
	{atGains + 3, 2, 2, 0}, {atGains + 5, 2, 3, 0}, {atGains + 7, 1, 2, 0}, {atGains + 8, 1, 3, 0},
}

// layout30 contains the fields of a frame of 30 ms.
var layout30 = []celp.Field{
	{atFrequencies, 1, 6, 0}, {atFrequencies + 1, 2, 7, 0}, {atFrequencies + 3, 1, 6, 0}, {atFrequencies + 4, 2, 7, 0},
	{atStart, 1, 3, 0}, {atFirst, 1, 1, 0}, {atScale, 1, 6, 0},
	{atVectors, 1, 4, 3}, {atGains, 1, 1, 4}, {atGains + 1, 1, 1, 3},
	{atVectors + 3, 1, 6, 2}, {atGains + 3, 1, 1, 4}, {atGains + 4, 1, 1, 3},
	{atState, 58, 1, 2},
	{atVectors, 1, 2, 1}, {atGains, 1, 1, 3}, {atGains + 1, 1, 1, 2}, {atVectors + 3, 1, 1, 1},
	{atVectors + 6, 1, 7, 1}, {atVectors + 9, 1, 7, 1}, {atVectors + 12, 1, 7, 1},
	{atGains + 3, 1, 2, 2}, {atGains + 4, 1, 2, 1}, {atGains + 6, 1, 2, 3}, {atGains + 7, 1, 2, 2},
	{atGains + 9, 1, 1, 4}, {atGains + 10, 1, 1, 3}, {atGains + 12, 1, 1, 4}, {atGains + 13, 1, 1, 3},
	{atState, 58, 2, 0},
	{atVectors, 1, 1, 0}, {atVectors + 1, 2, 7, 0}, {atGains, 1, 3, 0}, {atGains + 1, 1, 2, 0}, {atGains + 2, 1, 3, 0},
	{atVectors + 3, 1, 1, 0}, {atVectors + 4, 2, 7, 0}, {atVectors + 6, 1, 1, 0}, {atVectors + 7, 2, 8, 0},
	{atVectors + 9, 1, 1, 0}, {atVectors + 10, 2, 8, 0}, {atVectors + 12, 1, 1, 0}, {atVectors + 13, 2, 8, 0},
	{atGains + 3, 1, 2, 0}, {atGains + 4, 1, 1, 0}, {atGains + 5, 2, 3, 0}, {atGains + 7, 1, 2, 0}, {atGains + 8, 1, 3, 0},
	{atGains + 9, 1, 4, 0}, {atGains + 10, 2, 3, 0}, {atGains + 12, 1, 4, 0}, {atGains + 13, 2, 3, 0},
}

// mode contains the properties of a length of the frames.
type mode struct {
	subframes   int
	stateCount  int // The number of samples in the start state.
	frequencies int // The number of sets of line spectral frequencies.
	layout      []celp.Field
}

var (
	mode20 = mode{4, 57, 1, layout20}
	mode30 = mode{6, 58, 2, layout30}
)

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	mode
	state
}

// state is the part that changes from frame to frame.
type state struct {
	values     [valueCount]int32
	last       [order]int16                    // The line spectral frequencies at the end of the last frame.
	lpc        [mostSubframes][order + 1]int16 // The coefficients of each subframe. The first one is the factor of the input.
	excitation [mostSubframes * subframe]int16
	synthesis  [order + mostSubframes*subframe]int16 // The last results of the last frame, and then the results.

	// These are the last two inputs and results of the high-pass filter. A result has two parts, with 16 and 15 bits.
	inputs  [2]int32
	results [2]struct{ high, low int32 }
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16), mode: mode20}
	switch {
	case stream.BlockAlign == block20ms:
	case stream.BlockAlign == block30ms:
		d.mode = mode30
	case stream.BitRate <= 0:
		return nil, fmt.Errorf("the size of the frames is not known: %w", avutil.ErrInvalidData)
	case stream.BitRate <= greatestRate30:
		d.mode = mode30
	}
	d.Stream.Layout = avutil.Mono
	d.Stream.SampleRate = 8000
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.frame))
}

// frame decodes a packet with one frame. A frame that is marked as empty or that is not correct repeats the last excitation.
//
// Parameters:
//   - data: the packet.
func (d *decoder) frame(data []byte) error {
	count := d.subframes * subframe
	samples := audiodec.Planes[int16](d.NewFrame(count))[0]
	if d.read(data) {
		d.readFilters()
		d.readExcitation()
	}
	for i := range d.subframes {
		at := i * subframe
		recursive(d.synthesis[at:at+order+subframe], d.excitation[at:at+subframe], &d.lpc[i])
	}
	copy(samples, d.synthesis[order:order+count])
	copy(d.synthesis[:order], d.synthesis[count:])
	d.removeLow(samples)
	return nil
}

// read reads the values of a frame. It returns false if the frame has no speech data that is correct.
//
// Parameters:
//   - data: the packet.
func (d *decoder) read(data []byte) bool {
	r := bitio.NewReader(data)
	celp.ReadFields(&r, d.layout, d.values[:])
	isEmpty := r.Bits(1) != 0
	return !isEmpty && d.values[atStart] >= 1 && d.values[atStart] <= 5
}

// readFilters calculates the coefficients of the subframes from the line spectral frequencies.
func (d *decoder) readFilters() {
	var sets [2][order]int16
	for i := range d.frequencies {
		codes := d.values[atFrequencies+3*i:]
		copy(sets[i][:3], frequencyCodebook[3*codes[0]:])
		copy(sets[i][3:6], frequencyCodebook[3*64+3*codes[1]:])
		copy(sets[i][6:], frequencyCodebook[3*(64+128)+4*codes[2]:])
	}
	for range 2 {
		for i := range d.frequencies {
			separate(&sets[i])
		}
	}
	if d.frequencies == 1 {
		for i, w := range weights20 {
			coefficients(&d.lpc[i], &d.last, &sets[0], w)
		}
	} else {
		coefficients(&d.lpc[0], &d.last, &sets[0], weights30[0])
		for i, w := range weights30[1:] {
			coefficients(&d.lpc[i+1], &sets[0], &sets[1], w)
		}
	}
	d.last = sets[d.frequencies-1]
}

// separate increases the distance between line spectral frequencies that are too near to each other.
//
// Parameters:
//   - lsf: the frequencies.
func separate(lsf *[order]int16) {
	for i := range order - 1 {
		if low, high := lsf[i], lsf[i+1]; high < low {
			lsf[i], lsf[i+1] = low, low+160
		} else if int32(high)-int32(low) < 319 {
			lsf[i], lsf[i+1] = low-160, high+160
		}
		lsf[i] = min(max(lsf[i], 82), 25723)
	}
}

// coefficients calculates the coefficients of the synthesis filter from the weighted mean of two sets of line spectral
// frequencies.
//
// Parameters:
//   - lpc: the result, with 12 bits after the point.
//   - a, b: the sets.
//   - weight: the weight of a, with 14 bits after the point.
func coefficients(lpc *[order + 1]int16, a, b *[order]int16, weight int32) {
	var lsp [order]int32
	for i := range lsp {
		lsf := int16((weight*int32(a[i]) + (1<<14-weight)*int32(b[i]) + 1<<13) >> 14)
		angle := int32(int16(int32(lsf) * 20861 >> 15)) // The factor is 1/(2*pi) with 17 bits after the point.
		k := min(angle>>8, 63)
		lsp[i] = int32(int16(cosines[k] + cosineSlopes[k]*(angle&0xff)>>12))
	}
	sum, difference := polynomial(lsp[0:]), polynomial(lsp[1:])
	for i := order / 2; i > 0; i-- {
		sum[i] += sum[i-1]
		difference[i] -= difference[i-1]
	}
	lpc[0] = 1 << 12
	for i := 1; i <= order/2; i++ {
		lpc[i] = int16((sum[i] + difference[i] + 1<<12) >> 13)
		lpc[order+1-i] = int16((sum[i] - difference[i] + 1<<12) >> 13)
	}
}

// polynomial multiplies the factors of each second line spectral pair.
//
// Parameters:
//   - lsp: the pairs, with 15 bits after the point. The function uses the values with an even index.
func polynomial(lsp []int32) (f [order/2 + 1]int32) {
	f[0] = 1 << 24
	f[1] = lsp[0] * -1024
	for i := 2; i <= order/2; i++ {
		b := lsp[2*(i-1)]
		f[i] = f[i-2]
		for j := i; j > 1; j-- {
			high := f[j-1] >> 16
			low := (f[j-1] - high<<16) >> 1
			f[j] += f[j-2] - (high*b*4 + low*b>>15*4)
		}
		f[1] -= b << 10
	}
	return f
}

// recursive applies the synthesis filter.
//
// Parameters:
//   - out: the last results before the block, and then the space for the results.
//   - in: the input. It can be the same memory as the space for the results.
//   - lpc: the coefficients.
func recursive(out, in []int16, lpc *[order + 1]int16) {
	out = out[:order+len(in)]
	for n, v := range in {
		past := (*[order]int16)(out[n:])
		sum := int32(lpc[0]) * int32(v)
		for i, p := range past {
			sum -= int32(lpc[order-i]) * int32(p)
		}
		out[n+order] = round12(sum)
	}
}

// convolve applies a filter that uses only the input.
//
// Parameters:
//   - out: the result.
//   - in: the len(filter)-1 values before the block, and then the block.
//   - filter: the coefficients, for the newest value first.
func convolve[T int16 | int32](out, in []int16, filter []T) {
	for n := range out {
		sum, past := int32(0), in[n:n+len(filter)]
		for i, f := range filter {
			sum += int32(f) * int32(past[len(past)-1-i])
		}
		out[n] = round12(sum)
	}
}

// round12 removes the 12 bits after the point.
//
// Parameters:
//   - v: the number.
func round12(v int32) int16 {
	return int16((min(max(v, -1<<27), 1<<27-1-1<<11) + 1<<11) >> 12)
}

// removeLow removes the low frequencies from the samples and doubles their volume.
//
// Parameters:
//   - samples: the samples. The function changes them.
func (d *decoder) removeLow(samples []int16) {
	x, y := d.inputs, d.results
	for i, v := range samples {
		sum := (y[0].low*highPass[3] + y[1].low*highPass[4]) >> 15
		sum += y[0].high*highPass[3] + y[1].high*highPass[4]
		sum = sum*2 + int32(v)*highPass[0] + x[0]*highPass[1] + x[1]*highPass[2]
		x[0], x[1] = int32(v), x[0]
		samples[i] = int16(min(max(sum+1<<10, -1<<26), 1<<26-1) >> 11)
		wide := celp.ClipInt32(int64(sum) << 3)
		y[1] = y[0]
		y[0].high = wide >> 16
		y[0].low = (wide & 0xffff) >> 1
	}
	d.inputs, d.results = x, y
}
