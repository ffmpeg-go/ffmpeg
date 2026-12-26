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

// Ported to Go from libavcodec/g723_1dec.c and libavcodec/g723_1.c in FFmpeg 9.1.

package g723

import (
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
)

const (
	mostPulses = 6
	gainLevels = 24
	invalidLag = 123 // The codes above this one are not valid.
)

// frameKind is the contents of a frame.
type frameKind int

const (
	speechFrame frameKind = iota
	noiseFrame            // The frame describes the noise if nobody speaks.
	emptyFrame            // The noise does not change.
)

// fields contains the values in the data of a frame.
type fields struct {
	kind         frameKind
	isLowRate    bool // The frame has 5.3 kbit/s, not 6.3 kbit/s.
	spectrumCode [3]uint8
	noiseCode    int32
	lags         [subframes / 2]int
	subframes    [subframes]subframeFields
}

// subframeFields contains the values of a subframe.
type subframeFields struct {
	lagOffset int // It is added to the lag. One is subtracted from it.
	pitchGain int
	isTrain   bool // The pulses come again after each lag.
	gain      int
	offset    int // The pulses are at the even or at the odd positions.
	positions uint32
	signs     uint32
}

// read reads the values of a frame. It returns false if a value is not valid.
//
// Parameters:
//   - data: the bytes.
func (f *fields) read(data []byte) bool {
	r := bitio.NewLittleReader(data)
	kind := r.Bits(2)
	if kind == 3 {
		f.kind = emptyFrame
		return true
	}
	for i := len(f.spectrumCode) - 1; i >= 0; i-- {
		f.spectrumCode[i] = uint8(r.Bits(8))
	}
	if kind == 2 {
		f.kind = noiseFrame
		f.noiseCode = int32(r.Bits(6))
		return true
	}
	f.kind, f.isLowRate = speechFrame, kind == 1
	for i := range f.lags {
		if f.lags[i] = int(r.Bits(7)); f.lags[i] > invalidLag {
			return false
		}
		f.lags[i] += shortestLag
		f.subframes[2*i].lagOffset, f.subframes[2*i+1].lagOffset = 1, int(r.Bits(2))
	}
	for i := range f.subframes {
		s := &f.subframes[i]
		code, rows := int(r.Bits(12)), len(pitchGains170)/20
		s.isTrain = false
		if !f.isLowRate && f.lags[i>>1] < subframe-2 {
			s.isTrain = code>>11 != 0
			code &= 1<<11 - 1
			rows = len(pitchGains85) / 20
		}
		if s.pitchGain = code / gainLevels; s.pitchGain >= rows {
			return false
		}
		s.gain = code % gainLevels
	}
	for i := range f.subframes {
		f.subframes[i].offset = int(r.Bits(1))
	}
	f.readPulses(&r)
	return true
}

// readPulses reads the positions and the signs of the pulses.
//
// Parameters:
//   - r: the bits.
func (f *fields) readPulses(r *bitio.LittleReader) {
	if f.isLowRate {
		for i := range f.subframes {
			f.subframes[i].positions = r.Bits(12)
		}
		for i := range f.subframes {
			f.subframes[i].signs = r.Bits(4)
		}
		return
	}
	r.Skip(1)
	// The highest bits of the four codes are together in one number.
	high := r.Bits(13)
	for i, base := range [subframes]uint32{90 * 9, 90, 9, 1} {
		size := 14 + 2*(1-i&1)
		f.subframes[i].positions = high / base << size
		high %= base
	}
	for i := range f.subframes {
		f.subframes[i].positions += r.Bits(14 + 2*(1-i&1))
	}
	for i := range f.subframes {
		f.subframes[i].signs = r.Bits(pulseCounts[i])
	}
}

// spectrum is the shape of the voice, as frequencies (line spectral pairs) or as the coefficients of a filter.
type spectrum [order]int16

// spectrum returns the frequencies of a frame.
//
// Parameters:
//   - last: the frequencies of the last frame.
//   - isBad: the frame has an error. The result then comes only from the last frame.
func (f *fields) spectrum(last *spectrum, isBad bool) (s spectrum) {
	gap, weight := int32(0x100), int32(12288)
	if isBad {
		gap, weight = 0x200, 23552
		f.spectrumCode = [3]uint8{}
	}
	copy(s[:3], spectrumLow[f.spectrumCode[0]][:])
	copy(s[3:6], spectrumMiddle[f.spectrumCode[1]][:])
	copy(s[6:], spectrumHigh[f.spectrumCode[2]][:])
	for i, mean := range &meanSpectrum {
		s[i] += mean + int16(((int32(last[i])-int32(mean))*weight+1<<14)>>15)
	}
	for range order {
		s[0], s[order-1] = max(s[0], 0x180), min(s[order-1], 0x7e00)
		for i := 1; i < order; i++ {
			if t := gap + int32(s[i-1]) - int32(s[i]); t > 0 {
				s[i-1] -= int16(t >> 1)
				s[i] += int16(t >> 1)
			}
		}
		isStable := true
		for i := 1; i < order; i++ {
			isStable = isStable && int32(s[i-1])+gap-int32(s[i])-4 <= 0
		}
		if isStable {
			return s
		}
	}
	return *last
}

// interpolate returns the coefficients of the filter for each subframe.
//
// Parameters:
//   - last: the frequencies of the last frame.
func (s *spectrum) interpolate(last *spectrum) (filters [subframes]spectrum) {
	const one = 1 << 14
	for i := range filters[:subframes-1] {
		weight := int16(i+1) * (one / subframes)
		celp.MixInt16(filters[i][:], s[:], last[:], weight, one-weight, one/2, 14)
	}
	filters[subframes-1] = *s
	for i := range filters {
		filters[i].toFilter()
	}
	return filters
}

// toFilter changes frequencies to the coefficients of a filter.
func (s *spectrum) toFilter() {
	for i, v := range s {
		at, rest := int32(v)>>7&0x1ff, int32(v)&0x7f
		cos := int32(cosines[at])<<16 + (int32(cosines[at+1])-int32(cosines[at]))*((rest<<8+0x80)<<1)
		s[i] = int16(-(addTwice(1<<15, cos) >> 16))
	}
	sum, difference := s.polynomial(0), s.polynomial(1)
	for i := range order / 2 {
		a, b := int64(sum[i+1]+sum[i]), int64(difference[i+1]-difference[i])
		s[i] = int16(celp.ClipInt32((a+b)*8+1<<15) >> 16)
		s[order-1-i] = int16(celp.ClipInt32((a-b)*8+1<<15) >> 16)
	}
}

// polynomial multiplies the factors of each second frequency. All results become smaller by one bit in each step.
//
// Parameters:
//   - first: the index of the first frequency.
func (s *spectrum) polynomial(first int) (f [order/2 + 1]int32) {
	at := func(i int) int32 { return int32(s[first+2*i]) }
	multiply := func(a, b int32) int32 { return a>>16*b*2 + a&0xffff*b>>15 }
	f[0] = 1 << 28
	f[1] = (at(0) + at(1)) << 14
	f[2] = at(0)*at(1) + 2<<28
	for i := 2; i < order/2; i++ {
		v := at(i)
		f[i+1] = celp.ClipInt32(int64(f[i-1]) + int64(multiply(f[i], v)))
		for j := i; j >= 2; j-- {
			f[j] = multiply(f[j-1], v) + f[j]>>1 + f[j-2]>>1
		}
		f[0] >>= 1
		f[1] = (v<<16>>i + f[1]) >> 1
	}
	return f
}
