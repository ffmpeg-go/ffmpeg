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

package ilbc

import "slices"

// codebook contains the excitation from which the next part comes, with the margins.
type codebook [margin + memoryLength + margin]int16

// samples returns the part without the margins.
func (c *codebook) samples() []int16 { return c[margin : margin+memoryLength] }

// load replaces the content. The samples go to the end, and zeros go before them.
//
// Parameters:
//   - samples: the samples. If there are too many, the function uses the last ones, or the first ones if isReversed is true.
//   - isReversed: true to change the direction of the time.
func (c *codebook) load(samples []int16, isReversed bool) {
	dst := c.samples()
	clear(dst)
	if isReversed {
		reverse(dst[max(len(dst)-len(samples), 0):], samples)
	} else {
		copy(dst[len(dst)-len(samples):], samples)
	}
}

// push appends the samples of a subframe and removes the oldest ones.
//
// Parameters:
//   - samples: the samples.
func (c *codebook) push(samples []int16) {
	dst := c.samples()
	copy(dst, dst[len(samples):])
	copy(dst[len(dst)-len(samples):], samples)
}

// reverse copies samples in the opposite order.
//
// Parameters:
//   - dst: the result.
//   - src: the samples. If there are more than in the result, the function uses the first ones.
func reverse(dst, src []int16) {
	copy(dst, src[:len(dst)])
	slices.Reverse(dst)
}

// readExcitation decodes the excitation of the frame.
func (d *decoder) readExcitation() {
	var memory codebook
	start := (int(d.values[atStart]) - 1) * subframe // The first sample of the start state and the short part.
	end := start + stateLength
	excitation := d.excitation[:d.subframes*subframe]
	lpc := &d.lpc[start/subframe]

	// The short part is after the start state, or before it and backwards.
	if d.values[atFirst] != 0 {
		middle := start + d.stateCount
		d.readState(excitation[start:middle], lpc)
		memory.load(excitation[start:middle], false)
		d.construct(excitation[middle:end], memory[memoryLength-shortMemory:], 0)
	} else {
		middle := end - d.stateCount
		d.readState(excitation[middle:end], lpc)
		memory.load(excitation[middle:end], true)
		d.construct(excitation[start:middle], memory[memoryLength-shortMemory:], 0)
		slices.Reverse(excitation[start:middle])
	}

	part := 1
	if end < len(excitation) {
		memory.load(excitation[start:end], false)
		for at := end; at < len(excitation); at += subframe {
			dst := excitation[at : at+subframe]
			d.construct(dst, memory[:], part)
			memory.push(dst)
			part++
		}
	}
	if start > 0 {
		memory.load(excitation[start:], true)
		for at := start - subframe; at >= 0; at -= subframe {
			dst := excitation[at : at+subframe]
			d.construct(dst, memory[:], part)
			memory.push(dst)
			slices.Reverse(dst)
			part++
		}
	}
}

// readState decodes the samples of the start state. The filter with all frequencies runs in a circle: its results after the end are
// added at the start.
//
// Parameters:
//   - dst: the samples.
//   - lpc: the coefficients of the subframe.
func (d *decoder) readState(dst []int16, lpc *[order + 1]int16) {
	var levels, moved [order + 2*58]int16
	count := len(dst)
	scale := d.values[atScale]
	shift := uint(17)
	if scale < 37 {
		shift = 22
	} else if scale < 59 {
		shift = 19
	}
	for i, code := range d.values[atState : atState+count] {
		levels[order+count-1-i] = int16((stateScales[scale]*stateLevels[code] + 1<<(shift-1)) >> shift)
	}
	backwards := *lpc
	slices.Reverse(backwards[:])
	convolve(moved[:count+order], levels[:], backwards[:])
	recursive(levels[:order+2*count], moved[:2*count], lpc)
	for i := range dst {
		dst[i] = levels[order+count-1-i] + levels[order+2*count-1-i]
	}
}

// construct decodes a part of the excitation as the sum of three vectors from the codebook.
//
// Parameters:
//   - dst: the result.
//   - memory: the codebook with its margins. The function sets the margins to zero.
//   - part: the number of the part in the frame.
func (d *decoder) construct(dst, memory []int16, part int) {
	clear(memory[:margin])
	clear(memory[len(memory)-margin:])
	codes := d.values[atVectors+stages*part:]
	gains := d.values[atGains+stages*part:]

	var vectors [stages][subframe]int16
	for i := range vectors {
		index := int(codes[i])
		if part == 1 && i > 0 { // These vectors do not use a range in the middle of the codebook.
			if index >= 108 {
				index += 128
			} else if index >= 44 {
				index += 64
			}
		}
		vector(vectors[i][:len(dst)], memory, index)
	}
	first := dequantize(16384, gains1[gains[0]])
	second := dequantize(first, gains2[gains[1]])
	third := dequantize(second, gains3[gains[2]])
	for i := range dst {
		sum := first*int32(vectors[0][i]) + second*int32(vectors[1][i]) + third*int32(vectors[2][i])
		dst[i] = int16((sum + 1<<13) >> 14)
	}
}

// dequantize returns the factor of a stage.
//
// Parameters:
//   - last: the factor of the stage before it.
//   - gain: the value from the table.
func dequantize(last, gain int32) int32 {
	return int32(int16((max(last, -last, 1638)*gain + 1<<13) >> 14))
}

// vector gets a vector from the codebook. The first part of the codebook contains each position in the memory, and then, for full
// subframes, short periods that repeat. The second part is the same after a filter.
//
// Parameters:
//   - dst: the vector. All its values are zero before the call.
//   - memory: the memory with its margins.
//   - index: the number of the vector.
func vector(dst, memory []int16, index int) {
	end := len(memory) - margin
	positions := len(memory) - 2*margin - len(dst) + 1
	size := positions
	if len(dst) == subframe {
		size += subframe / 2
	}
	isFiltered := index >= size
	if isFiltered {
		index -= size
	}
	at := end - len(dst) - index
	switch {
	case index < positions && !isFiltered:
		copy(dst, memory[at:])
	case index < positions:
		convolve(dst, memory[at+halfFilter-len(codebookFilter)+1:], codebookFilter[:])
	case !isFiltered:
		repeat(dst, memory[:end], index-positions+len(dst)/2)
	default:
		var filtered [subframe + 5]int16
		convolve(filtered[:len(dst)+5], memory[end-len(dst)-2*halfFilter:], codebookFilter[:])
		repeat(dst, filtered[:], index-positions+len(dst)-20)
	}
}

// repeat makes a vector from the last period of a signal. The end of the first period changes slowly into the next one.
//
// Parameters:
//   - dst: the vector.
//   - signal: the signal.
//   - period: the length of the period.
func repeat(dst, signal []int16, period int) {
	end := len(signal)
	copy(dst, signal[end-period:])
	fades := min(len(fade), period)
	for i := range fades {
		before := int32(signal[end-period-fades+i]) * fade[i] >> 15
		last := int32(signal[end-fades+i]) * fade[fades-1-i] >> 15
		dst[period-fades+i] = int16(before + last)
	}
	copy(dst[period:], signal[end-period:])
}
