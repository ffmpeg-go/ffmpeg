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
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

var errData = fmt.Errorf("invalid Speex data: %w", avutil.ErrInvalidData)

const (
	leastLag = 17
	mostLag  = 144
	before   = 2*mostLag + subframe + 6 // The number of samples before the frame in the excitation.
	after    = 6                        // The number of samples after the frame. They are always zero.
	combSize = 2 * subframe
)

// baseMode describes a mode of the base layer.
type baseMode struct {
	isFine     bool       // The line spectral frequencies have two more corrections.
	hasLag     bool       // The frame contains the lag, and not each subframe.
	lagBits    int        // The number of bits of the lag in a subframe.
	pitchBits  int        // The number of bits of the factors for the pitch. If it is 0, the frame contains one factor.
	pitchGains []int8     // The codebook for the factors.
	gainBits   int        // The number of bits of the volume in a subframe.
	book       *shapeBook // It is nil for noise.
	isTwice    bool       // There are two vectors for each part.
	comb       float32    // The strength of the filter that makes the pitch clearer.
}

// baseModes contains the modes. The first one is for a frame without data.
var baseModes = [9]*baseMode{
	nil,
	{hasLag: true, comb: -1},
	{hasLag: true, pitchBits: 5, pitchGains: pitchGains5[:], book: &shapeBook{10, 4, false, shapes10x16[:]}, comb: 0.6},
	{lagBits: 7, pitchBits: 5, pitchGains: pitchGains5[:], gainBits: 1, book: &shapeBook{10, 5, false, shapes10x32[:]}, comb: 0.55},
	{lagBits: 7, pitchBits: 5, pitchGains: pitchGains5[:], gainBits: 1, book: &shapeBook{8, 7, false, shapes8x128[:]}, comb: 0.45},
	{isFine: true, lagBits: 7, pitchBits: 7, pitchGains: pitchGains7[:], gainBits: 3, book: &bookMedium, comb: 0.25},
	{isFine: true, lagBits: 7, pitchBits: 7, pitchGains: pitchGains7[:], gainBits: 3, book: &bookLarge, comb: 0.15},
	{isFine: true, lagBits: 7, pitchBits: 7, pitchGains: pitchGains7[:], gainBits: 3, book: &bookMedium, isTwice: true, comb: 0.05},
	{hasLag: true, book: &shapeBook{20, 5, false, shapes20x32[:]}, comb: 0.5},
}

var (
	bookMedium = shapeBook{5, 6, false, shapes5x64[:]}
	bookLarge  = shapeBook{5, 8, false, shapes5x256[:]}
)

const vocoderMode = 1

// baseLayer decodes the band below 4000 Hz.
type baseLayer struct {
	common
	stereo     *stereo
	excitation [before + baseFrame + after]float32
	highPass   [2]float32
	vocoder    struct {
		offset       int // The distance to the next pulse.
		pulse, noise float32
		mean         float32
	}
}

// newBaseLayer makes the lowest layer.
//
// Parameters:
//   - s: the parameters for stereo sound. The layer reads them.
func newBaseLayer(s *stereo) *baseLayer {
	return &baseLayer{common: common{isFirst: true, seed: 1000}, stereo: s}
}

// readMode reads the number of the mode. It skips layers for higher bands and messages.
//
// Parameters:
//   - r: the bits.
func (l *baseLayer) readMode(r *bitio.Reader) (int, error) {
	for {
		if r.Left() < 5 {
			return 0, errData
		}
		for layers := 0; r.Flag(); layers++ {
			size := wideSizes[r.Bits(3)] - 4
			if layers == 2 || size < 0 {
				return 0, errData
			}
			r.Skip(size)
			if layers == 0 && r.Left() < 5 {
				return 0, errData
			}
		}
		if r.Left() < 4 {
			return 0, errData
		}
		switch number := int(r.Bits(4)); {
		case number < len(baseModes):
			return number, nil
		case number == 14: // A message for the decoder.
			if code := r.Bits(4); code == 9 {
				l.stereo.read(r)
			} else {
				sizes := [8]int{1, 4, 4, 4, 8, 16, 32, 64}
				r.Skip(sizes[code/2])
			}
		case number == 13: // A message for the user.
			size := int(r.Bits(4))
			r.Skip(5 + 8*size)
		default: // The number 15 is the end of the data.
			return 0, errData
		}
	}
}

// decode implements [layer].
func (l *baseLayer) decode(r *bitio.Reader, out, innovation []float32) error {
	number, err := l.readMode(r)
	if err != nil {
		return err
	}
	if innovation != nil {
		innovation = innovation[:baseFrame]
		clear(innovation)
	}
	out = out[:baseFrame]
	copy(l.excitation[:], l.excitation[baseFrame:])
	frame := l.excitation[before : before+baseFrame]
	mode := baseModes[number]
	if mode == nil {
		l.continueNoise(out, frame)
		return nil
	}

	var lsf [order]float32
	readFrequencies(&lsf, r, mode.isFine)
	if l.isFirst {
		l.last = lsf
	}
	lag, pitchGain := 0, float32(0)
	if mode.hasLag {
		lag = leastLag + int(r.Bits(7))
		if mode.pitchBits == 0 {
			pitchGain = 0.066667 * float32(r.Bits(4))
		}
	}
	gain := libm.Exp32(float32(r.Bits(5)) / 3.5)
	if number == vocoderMode {
		r.Skip(4) // This tells if the encoder stops the transmission during the pauses.
	}

	best := bestLag{lag: 40}
	for i := range subframes {
		at := i * subframe
		block := frame[at : at+subframe]
		clear(block)
		var pitch [subframe]float32
		var taps [3]float32
		if mode.pitchBits == 0 {
			taps[1] = min(pitchGain, 0.99)
			l.repeat(block, before+at-lag, taps[1])
			copy(pitch[:], block)
		} else {
			if !mode.hasLag {
				lag = leastLag + int(r.Bits(mode.lagBits))
			}
			vector := mode.pitchGains[4*r.Bits(mode.pitchBits):]
			for k := range taps {
				taps[k] = float32(0.015625*float32(vector[k])) + 0.5
			}
			l.addPitch(&pitch, before+at, lag, &taps)
		}
		for k, v := range pitch {
			pitch[k] = sanitize(v)
		}
		best.update(lag, &taps)

		volume := gain
		switch mode.gainBits {
		case 3:
			volume = gains3[r.Bits(3)] * gain
		case 1:
			volume = gains1[r.Bits(1)] * gain
		}
		var fresh [subframe]float32
		if mode.book == nil {
			for k := range fresh {
				fresh[k] = l.random() * volume
			}
		} else {
			mode.book.add(fresh[:], r, volume)
			if mode.isTwice {
				mode.book.add(fresh[:], r, float32(0.454545*volume))
			}
		}
		for k, v := range fresh {
			block[k] = pitch[k] + v
		}
		if innovation != nil {
			copy(innovation[at:], fresh[:])
		}
		if number == vocoderMode {
			l.vocode(block, &fresh, lag, pitchGain, gain)
		}
	}

	// The output has a delay of one subframe.
	if mode.comb > 0 {
		l.enhance(out[:combSize], before-subframe, best.lag, mode.comb)
		l.enhance(out[combSize:], before+subframe, best.lag, mode.comb)
	} else {
		copy(out, l.excitation[before-subframe:])
	}
	for i := range subframes {
		at := i * subframe
		var mixed, lpc [order]float32
		interpolate(mixed[:], l.last[:], lsf[:], i, 0.002)
		coefficients(lpc[:], mixed[:])
		response := float32(1)
		for k := 0; k < order; k += 2 {
			response += lpc[k+1] - lpc[k]
		}
		l.response[i] = response
		l.level[i] = meanLevel(frame[at : at+subframe])
		block := out[at : at+subframe]
		synthesize(block, block, l.lpc[:], l.memory[:])
		l.lpc = lpc
	}
	l.removeLow(out)
	l.last, l.isFirst = lsf, false
	return nil
}

// continueNoise makes a frame of noise with the level of the last frame.
//
// Parameters:
//   - out: the samples.
//   - frame: the excitation.
func (l *baseLayer) continueNoise(out, frame []float32) {
	var lpc [order]float32
	power := float32(0.93)
	for i, v := range l.lpc {
		lpc[i] = power * v
		power *= 0.93
	}
	level := meanLevel(frame)
	for i := range frame {
		frame[i] = l.random() * level
	}
	synthesize(out, frame, lpc[:], l.memory[:])
}

// readFrequencies reads the line spectral frequencies.
//
// Parameters:
//   - lsf: the frequencies.
//   - r: the bits.
//   - isFine: true if there are two more corrections.
func readFrequencies(lsf *[order]float32, r *bitio.Reader, isFine bool) {
	for i := range lsf {
		lsf[i] = float32(0.25*float32(i)) + 0.25
	}
	low, high := lsf[:order/2], lsf[order/2:]
	addVector(lsf[:], r, spectrum[:], 1.0/256)
	addVector(low, r, spectrumLow1[:], 1.0/512)
	if isFine {
		addVector(low, r, spectrumLow2[:], 1.0/1024)
	}
	addVector(high, r, spectrumHigh1[:], 1.0/512)
	if isFine {
		addVector(high, r, spectrumHigh2[:], 1.0/1024)
	}
}

// repeat fills a block of the excitation with samples from before. The lag can be shorter than the block.
//
// Parameters:
//   - block: the block.
//   - from: the index of the first sample to copy.
//   - gain: the factor.
func (l *baseLayer) repeat(block []float32, from int, gain float32) {
	for i := range block {
		block[i] = l.excitation[from+i] * gain
	}
}

// addPitch calculates the excitation from three samples around the lag. If the lag is short, the period occurs two times.
//
// Parameters:
//   - dst: the result. All its values are zero before the call.
//   - at: the index of the subframe in the excitation.
//   - lag: the lag.
//   - taps: the factors for the samples. The first one is for the oldest sample.
func (l *baseLayer) addPitch(dst *[subframe]float32, at, lag int, taps *[3]float32) {
	for i := range 3 {
		distance, gain := lag+1-i, taps[2-i]
		end := min(subframe, distance)
		for k, v := range l.excitation[at-distance:][:end] {
			dst[k] += float32(gain * v)
		}
		for k := end; k < min(subframe, distance+lag); k++ {
			dst[k] += float32(gain * l.excitation[at+k-distance-lag])
		}
	}
}

// sanitize replaces numbers that are very small or not valid with zero, and limits the others.
//
// Parameters:
//   - v: the number.
func sanitize(v float32) float32 {
	if size := max(v, -v); size >= 1e-8 && size <= math.MaxFloat32 {
		return celp.Clip(v, -32000, 32000)
	}
	return 0
}

// bestLag finds the lag of the subframe where the pitch is clearest.
type bestLag struct {
	lag  int
	gain float32
}

// update examines a subframe.
//
// Parameters:
//   - lag: its lag.
//   - taps: the factors for the pitch.
func (b *bestLag) update(lag int, taps *[3]float32) {
	side := func(v float32) float32 {
		if v > 0 {
			return v
		}
		return -0.5 * v
	}
	gain := max(taps[1], -taps[1]) + side(taps[0]) + side(taps[2])

	// isMultiple tells if b is about 2, 3 or 4 times a.
	isMultiple := func(a, b int) bool {
		for factor := 2; factor <= 4; factor++ {
			if difference := factor*a - b; max(difference, -difference) <= factor {
				return true
			}
		}
		return false
	}
	isLonger := isMultiple(b.lag, lag)
	if gain > b.gain && !isLonger || gain > float32(0.6*b.gain) && isMultiple(lag, b.lag) ||
		float32(0.67*gain) > b.gain && isLonger {
		b.lag = lag
		b.gain = max(b.gain, gain)
	}
}

// vocode replaces the excitation of a subframe with one pulse for each period, together with noise.
//
// Parameters:
//   - block: the excitation.
//   - noise: the noise.
//   - lag: the period.
//   - pitchGain: the factor for the pitch.
//   - gain: the volume.
func (l *baseLayer) vocode(block []float32, noise *[subframe]float32, lag int, pitchGain, gain float32) {
	s := &l.vocoder
	voice := celp.Clip(1.5*(pitchGain-0.2), 0, 1)
	clear(block)
	for ; s.offset < subframe; s.offset += lag {
		if s.offset >= 0 {
			block[s.offset] = sqrt(2*float32(lag)) * float32(voice*gain)
		}
	}
	s.offset -= subframe
	for i, v := range block {
		sum := float32(0.7*v) + float32(0.3*s.pulse)
		sum += float32((1 - float32(0.85*voice)) * noise[i])
		sum -= float32(float32(0.15*voice) * s.noise)
		s.pulse, s.noise = v, noise[i]
		s.mean = float32(0.8*s.mean) + float32(0.2*sum)
		block[i] = sum - s.mean
	}
}

// removeLow removes the low frequencies from the samples.
//
// Parameters:
//   - samples: the samples.
func (l *baseLayer) removeLow(samples []float32) {
	a, b := l.highPass[0], l.highPass[1]
	for i, x := range samples {
		y := float32(0.96446*x) + a
		a = b + float32(-1.92879*x) + float32(1.92683*y)
		b = float32(0.96446*x) - float32(0.93071*y)
		samples[i] = y
	}
	l.highPass = [2]float32{a, b}
}

// enhance makes the pitch clearer. It adds the period before each sample, and the period after it or two periods before it.
//
// Parameters:
//   - dst: the result.
//   - at: the index of the first sample in the excitation.
//   - lag: the period.
//   - strength: the strength of the effect.
func (l *baseLayer) enhance(dst []float32, at, lag int, strength float32) {
	const longLag = 40 // For a longer lag, there are not enough samples after the block.
	src := l.excitation[at : at+combSize]
	var periods [2][combSize]float32
	l.shift(&periods[0], at, lag)
	other, weights := -lag, [2]float32{0.6, 0.6}
	if lag > longLag {
		other, weights = 2*lag, [2]float32{0.7, 0.3}
	}
	l.shift(&periods[1], at, other)

	low := float32(0.4*strength) + 0.07
	slope := 0.5 + float32(1.72*(low-0.07))
	size := sqrt(1 + dot8(src, src))
	var gains [2]float32
	for i := range periods {
		period := periods[i][:]
		periodSize := sqrt(1000 + dot8(period, period))
		match := float32(1)
		if product := dot8(period, src); !(product > float32(periodSize*size)) {
			match = product / size / periodSize
		}
		gain := low / max(1-float32(float32(slope*match)*match), low)
		gains[i] = float32(weights[i]*gain) * (size / periodSize)
	}
	for i, v := range src {
		dst[i] = v + float32(gains[0]*periods[0][i]) + float32(gains[1]*periods[1][i])
	}
	fresh, original := max(meanLevel(dst), 1), max(meanLevel(src), 1)
	scale := min(original, fresh) / fresh
	for i := range dst {
		dst[i] *= scale
	}
}

// shift copies the samples from one period before a block. It finds the distance with the best match, with a resolution of a
// quarter of a sample.
//
// Parameters:
//   - dst: the samples.
//   - at: the index of the block in the excitation.
//   - lag: the period. A negative one is for samples after the block.
func (l *baseLayer) shift(dst *[combSize]float32, at, lag int) {
	const positions = 7
	from := at - lag - positions/2
	block := l.excitation[at : at+combSize]
	var matches [4][positions]float32
	for i := range positions {
		matches[0][i] = dot8(block, l.excitation[from+i:])
	}
	for i, filter := range &shiftFilters {
		for k := range positions {
			sum := float32(0)
			for n := max(3-k, 0); n < min(10-k, positions); n++ {
				sum += float32(filter[n] * matches[0][k+n-3])
			}
			matches[i+1][k] = sum
		}
	}
	step, position, greatest := 0, 0, matches[0][0]
	for i := range matches {
		for k, v := range matches[i] {
			if v > greatest {
				step, position, greatest = i, k, v
			}
		}
	}
	if step == 0 {
		copy(dst[:], l.excitation[from+position:])
		return
	}
	filter, src := &shiftFilters[step-1], l.excitation[from+position-3:]
	for i := range dst {
		sum := float32(0)
		for k, v := range (*[positions]float32)(src[i:]) {
			sum += float32(v * filter[k])
		}
		dst[i] = sum
	}
}

// dot8 does the same as [celp.Dot], but it first adds the products in groups of eight.
//
// Parameters:
//   - a, b: the blocks. The length of a is a multiple of 8.
func dot8(a, b []float32) float32 {
	b = b[:len(a)]
	sum := float32(0)
	for ; len(a) >= 8; a, b = a[8:], b[8:] {
		p, q := (*[8]float32)(a), (*[8]float32)(b)
		part := float32(p[0]*q[0]) + float32(p[1]*q[1])
		part += float32(p[2] * q[2])
		part += float32(p[3] * q[3])
		part += float32(p[4] * q[4])
		part += float32(p[5] * q[5])
		part += float32(p[6] * q[6])
		part += float32(p[7] * q[7])
		sum += part
	}
	return sum
}
