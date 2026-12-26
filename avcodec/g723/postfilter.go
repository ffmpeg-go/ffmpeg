// G.723.1 compatible decoder
// Copyright (c) 2006 Benjamin Larsson
// Copyright (c) 2010 Mohamed Naufal Basheer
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

// Ported to Go from libavcodec/g723_1dec.c in FFmpeg 9.1.

package g723

import "github.com/avsuite-go/ffmpeg/internal/celp"

// pitchFilter describes the filter that makes the pitch of a subframe clearer. It adds the signal of a different time.
type pitchFilter struct {
	distance    int // The distance to the other signal. It is negative for the signal before the subframe.
	gain, other int16
}

// emphasizePitch filters the excitation.
//
// Parameters:
//   - audio: the excitation with the volume from [normalize]. The function replaces it with the result.
func (c *channel) emphasizePitch(audio []int16) {
	var filters [subframes]pitchFilter
	for i := range filters {
		filters[i] = newPitchFilter(audio, longestLag+i*subframe, c.lags[i>>1], c.isLowRate)
	}
	for i, f := range filters {
		at := longestLag + i*subframe
		celp.MixInt16(audio[i*subframe:][:subframe], c.excitation[at:], c.excitation[at+f.distance:], f.gain, f.other, 1<<14, 15)
	}
}

// newPitchFilter finds the filter for a subframe.
//
// Parameters:
//   - signal: the excitation.
//   - at: the position of the subframe.
//   - lag: the lag of the subframe.
//   - isLowRate: refer to [fields].
func newPitchFilter(signal []int16, at, lag int, isLowRate bool) pitchFilter {
	next, nextSimilarity := findPitch(signal, at, subframe, lag, 1)
	last, lastSimilarity := findPitch(signal, at, subframe, lag, -1)
	if next == 0 && last == 0 {
		return pitchFilter{gain: 0x7fff}
	}
	size := func(at int) int32 { return energy(signal[at : at+subframe]) }
	values := [5]int32{size(at), nextSimilarity, 0, lastSimilarity, 0}
	if next != 0 {
		values[2] = size(at + next)
	}
	if last != 0 {
		values[4] = size(at - last)
	}
	largest := int32(0)
	for _, v := range values {
		largest = max(largest, v)
	}
	for i, v := range values {
		values[i] = v << (30 - celp.Log2(largest)) >> 16
	}
	useLast := next == 0
	if next != 0 && last != 0 {
		square := func(v int32) int32 { return (v*v + 1<<14) >> 15 }
		useLast = values[4]*square(values[1]) < values[2]*square(values[3])
	}
	f := pitchFilter{distance: next}
	similarity, other := values[1], values[2]
	if useLast {
		f.distance, similarity, other = -last, values[3], values[4]
	}
	f.setGains(values[0], similarity, other, isLowRate)
	return f
}

// setGains calculates the factors for the two signals.
//
// Parameters:
//   - target: the energy of the subframe.
//   - similarity: the correlation of the two signals.
//   - other: the energy of the other signal.
//   - isLowRate: refer to [fields].
func (f *pitchFilter) setGains(target, similarity, other int32, isLowRate bool) {
	f.gain = 0x7fff
	if similarity*similarity<<1 <= target*other>>1 {
		return
	}
	weight := int32(0x1800)
	if isLowRate {
		weight = 0x2000
	}
	gain := weight
	if similarity < other {
		gain = similarity << 15 / other * weight >> 15
	}
	result := add(target<<15+similarity*gain<<1, gain*gain>>15*other+1<<15) >> 16
	ratio := int32(0x7fff)
	if target < result<<1 {
		ratio = target << 14 / result
	}
	f.gain = halfRoot(ratio << 16)
	f.other = celp.ClipInt16(gain * int32(f.gain) >> 15)
}

// postfilter is the filter that makes the noise of the codec less clear.
type postfilter struct {
	zeros      [order]int16 // The last samples of the last frame.
	poles      [order]int32 // The last results.
	reflection int32
	gain       int32
}

// apply filters a frame.
//
// Parameters:
//   - dst: the result.
//   - speech: space for order samples, and then the samples of the frame.
//   - filters: the filter of each subframe.
func (p *postfilter) apply(dst, speech []int16, filters *[subframes]spectrum) {
	var signal [order + frameSamples]int32
	copy(speech, p.zeros[:])
	copy(signal[:], p.poles[:])
	for i := range filters {
		var zeros, poles [order]int32
		for k, v := range &filters[i] {
			zeros[k] = (-int32(v)*int32(zeroFactors[k]) + 1<<14) >> 15
			poles[k] = (-int32(v)*int32(poleFactors[k]) + 1<<14) >> 15
		}
		at := i * subframe
		in, out := speech[at:at+order+subframe], signal[at:at+order+subframe]
		for m := range subframe {
			sum := int64(0)
			for k := range order {
				sum -= int64(zeros[k]*int32(in[m+order-1-k]) - poles[k]*(out[m+order-1-k]>>16))
			}
			out[m+order] = celp.ClipInt32(int64(in[m+order])<<16 + sum*8 + 1<<15)
		}
	}
	copy(p.zeros[:], speech[frameSamples:])
	copy(p.poles[:], signal[frameSamples:])

	for i := range subframes {
		at := i * subframe
		p.finish(dst[at:at+subframe], speech[order+at:][:subframe], signal[order+at-1:])
	}
}

// finish makes the high frequencies louder and gives the subframe the volume that it had before the filter.
//
// Parameters:
//   - dst: the result.
//   - speech: the samples before the filter.
//   - signal: the samples after the filter, with one sample before the subframe.
func (p *postfilter) finish(dst, speech []int16, signal []int32) {
	scale := normalize(dst, speech)
	power := energy(dst)
	tilt := power >> 16
	if tilt != 0 {
		tilt = dot(dst[:subframe-1], dst[1:]) >> 2 / tilt
	}
	p.reflection = (3*p.reflection + tilt + 2) >> 2
	tilt = -p.reflection >> 1 &^ 3
	for i := range dst {
		dst[i] = int16(addTwice(signal[i+1], signal[i]>>16*tilt) >> 16)
	}
	if shift := 2*scale + 4; shift < 0 {
		power = celp.ClipInt32(int64(power) << -shift)
	} else {
		power >>= shift
	}
	p.scale(dst, power)
}

// scale changes the volume of a subframe slowly.
//
// Parameters:
//   - samples: the subframe.
//   - power: the necessary energy.
func (p *postfilter) scale(samples []int16, power int32) {
	present := int32(0)
	for _, v := range samples {
		present = addTwice(present, int32(v>>2)*int32(v>>2))
	}
	gain := int32(1 << 12)
	if power != 0 && present != 0 {
		a, b := 30-celp.Log2(power), 30-celp.Log2(present)
		ratio := power << a >> 1 >> 1 / (present << b >> 16)
		gain = int32(halfRoot(ratio << 16 >> min(max(5+a-b, 0), 31)))
	}
	for i, v := range samples {
		p.gain = (15*p.gain + gain + 1<<3) >> 4
		samples[i] = celp.ClipInt16((int32(v)*(p.gain+p.gain>>4) + 1<<10) >> 11)
	}
}
