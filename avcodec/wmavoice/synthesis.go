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
	"fmt"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// lagKind tells how the past signal gives the excitation.
type lagKind uint8

const (
	noLag     lagKind = iota
	smoothLag         // The frame contains one lag, which changes slowly from the last lag.
	blockLag          // Each block contains a lag.
)

// innovationKind tells which signal a frame adds to the excitation.
type innovationKind uint8

const (
	silence      innovationKind = iota // Noise with one volume for the frame.
	blockNoise                         // Noise with a volume for each block.
	windowPulses                       // Pulses near the start of each period.
	trackPulses                        // Pulses on five tracks.
)

// frameMode describes a type of frame.
type frameMode struct {
	shift      int // The logarithm of the number of blocks.
	lag        lagKind
	innovation innovationKind
	pairs      int // The number of tracks that have two pulses.
}

var frameModes = [17]frameMode{
	{0, noLag, silence, 0},
	{1, noLag, blockNoise, 0},
	{1, smoothLag, windowPulses, 0},
	{1, smoothLag, trackPulses, 2},
	{1, smoothLag, trackPulses, 5},
	{2, smoothLag, trackPulses, 0},
	{2, smoothLag, trackPulses, 2},
	{2, smoothLag, trackPulses, 5},
	{1, blockLag, trackPulses, 0},
	{1, blockLag, trackPulses, 2},
	{1, blockLag, trackPulses, 5},
	{2, blockLag, trackPulses, 0},
	{2, blockLag, trackPulses, 2},
	{2, blockLag, trackPulses, 5},
	{3, blockLag, trackPulses, 0},
	{3, blockLag, trackPulses, 2},
	{3, blockLag, trackPulses, 5},
}

var (
	smoothLagFilter = celp.Interpolation{Table: smoothLagTable[:], Steps: 17, Taps: 9}
	blockLagFilter  = celp.Interpolation{Table: blockLagTable[:], Steps: 4, Taps: 8}
)

// lagCode describes the codes for a lag.
type lagCode struct {
	least, most int // The most lag is one more than the largest one.
	bits        int // The number of bits of the lag of a frame.
	first       int // The number of bits of the lag of the first block.
	next        int // The number of bits of the difference between two blocks.
	halfRange   int // The largest difference is one less than this.
	codes       int // The number of codes for a block.
	limits      [4]int
}

// newLagCode returns the codes for a sample rate.
//
// Parameters:
//   - rate: the number of samples in a second.
func newLagCode(rate int) (c lagCode, err error) {
	const mostRate = 22097 // For a higher rate, the history is not sufficient.
	if rate <= 0 || rate > mostRate {
		return c, fmt.Errorf("WMA Voice with %d samples in a second: %w", rate, avutil.ErrUnsupported)
	}
	c.least = (rate<<8/400 + 50) >> 8
	c.most = (rate<<8*37/2000 + 50) >> 8
	size := c.most - c.least
	if c.halfRange = size >> 3 &^ 15; c.halfRange <= 0 {
		return c, fmt.Errorf("invalid sample rate %d: %w", rate, avutil.ErrInvalidData)
	}
	c.limits = [4]int{c.least, size * 25 >> 6, size * 44 >> 6, c.most - 1}
	c.codes = c.limits[2] + c.limits[3] + 1 + 2*(c.limits[1]-2*c.least)
	c.bits, c.first, c.next = bits.Len(uint(size-1)), bits.Len(uint(c.codes-1)), 1+bits.Len(uint(c.halfRange-1))
	return c, nil
}

// quarters returns the lag of a block. The unit is a quarter of a sample. A long lag has a lower resolution.
//
// Parameters:
//   - code: the code.
func (c *lagCode) quarters(code int) int {
	l := &c.limits
	if n := (l[1] - l[0]) << 2; code < n {
		return l[0]<<2 + code
	} else {
		code -= n
	}
	if n := (l[2] - l[1]) << 1; code < n {
		return l[1]<<2 + code<<1
	} else {
		code -= n
	}
	return min(l[2]+code, l[3]) << 2
}

// synthesizer changes superframes to samples.
type synthesizer struct {
	spectrum     spectrum
	lags         lagCode
	modes        [25]int8    // The type of frame for each code, or -1.
	filter       *postfilter // It is nil if the stream does not use it.
	hasResiduals bool        // Refer to [spectrum.readSuperframe].

	window      pulseWindow
	lastLag     int
	lastKind    lagKind
	lagStep     int // The change of the lag for each sample. The unit is 1/65536.
	silenceGain float32
	counter     int        // The number of frames. It selects the noise.
	gainErrors  [6]float32 // The logarithms of the last factors for the pulses.

	excitation [mostHistory + superframeSize + 12]float32
	synthesis  [mostOrder + superframeSize]float32
	samples    [superframeSize]float32
}

// readModes reads the table with the type of frame for each code.
//
// Parameters:
//   - data: the table.
func (s *synthesizer) readModes(data []byte) error {
	for i := range s.modes {
		s.modes[i] = -1
	}
	r := bitio.NewReader(data)
	var counts [8]int
	for i := range frameModes {
		length := int(r.Bits(3))
		if counts[length] > 3 {
			return fmt.Errorf("invalid table for WMA Voice frames: %w", avutil.ErrInvalidData)
		}
		s.modes[3*length+counts[length]] = int8(i)
		counts[length]++
	}
	return nil
}

// history returns the number of samples of the past in the excitation.
func (s *synthesizer) history() int { return s.lags.most + 8 }

// reset removes the past signal.
func (s *synthesizer) reset() {
	s.spectrum.reset()
	clear(s.excitation[:])
	clear(s.synthesis[:])
	s.gainErrors = [6]float32{}
	if s.filter != nil {
		s.filter.reset()
	}
}

// synthesize decodes a superframe. It returns the number of samples.
//
// Parameters:
//   - r: the data.
//   - end: the number of bits in the data.
func (s *synthesizer) synthesize(r *bitio.Reader, end int) (count int, err error) {
	if !r.Flag() {
		return 0, fmt.Errorf("WMA Pro in a WMA Voice stream: %w", avutil.ErrUnsupported)
	}
	count = superframeSize
	if r.Flag() {
		if count = int(r.Bits(12)); count > superframeSize {
			return 0, errData
		}
	}
	var lsf [frames]frequencies
	if s.hasResiduals {
		s.spectrum.readSuperframe(&lsf, r)
	}
	last := &s.spectrum.last
	for i := range lsf {
		if !s.hasResiduals {
			s.spectrum.readFrame(&lsf[i], r)
		}
		if err := s.frame(r, i, last, &lsf[i]); err != nil {
			return 0, err
		}
		last = &lsf[i]
	}
	if r.Flag() { // There is more data, with an unknown function.
		r.Skip(10 * (int(r.Bits(4)) + 1))
	}
	if r.Position() > end {
		s.reset()
		return 0, errData
	}
	s.spectrum.last = lsf[frames-1]
	copy(s.excitation[:], s.excitation[superframeSize:][:s.history()])
	copy(s.synthesis[:], s.synthesis[superframeSize:][:s.spectrum.order])
	if s.filter != nil {
		s.filter.keepHistory()
	}
	return count, nil
}

// readMode reads the type of a frame. The code has pairs of bits. Each pair with two ones moves to the next group of three types.
//
// Parameters:
//   - r: the data.
func (s *synthesizer) readMode(r *bitio.Reader) int {
	group, code := 0, r.Bits(2)
	for ; code == 3 && group < 6; group++ {
		code = r.Bits(2)
	}
	return int(s.modes[3*group+int(code)])
}

// frame decodes a frame.
//
// Parameters:
//   - r: the data.
//   - index: the number of the frame in the superframe.
//   - last, present: the line spectral frequencies of the last frame and of this one.
func (s *synthesizer) frame(r *bitio.Reader, index int, last, present *frequencies) error {
	number := s.readMode(r)
	if number < 0 {
		return errData
	}
	mode := &frameModes[number]
	blocks := 1 << mode.shift
	var lags [8]int // The unit is a quarter of a sample.
	finalLag := 0
	if mode.lag == smoothLag {
		finalLag = min(s.lags.least+int(r.Bits(s.lags.bits)), s.lags.most-1)
		difference := finalLag - s.lastLag
		if s.lastKind == noLag || 20*max(difference, -difference) > finalLag+s.lastLag {
			s.lastLag = finalLag
		}
		for i := range blocks {
			weight := 2*i + 1
			lags[i] = (weight*finalLag + (2*blocks-weight)*s.lastLag + blocks) >> (mode.shift + 1) << 2
		}
		s.lagStep = (finalLag - s.lastLag) * (1 << 16) / frameSize
	}
	switch mode.innovation {
	case silence:
		s.silenceGain = silenceGains[r.Bits(8)]
	case windowPulses:
		s.window.read(r, lags[0]>>2, lags[1]>>2)
	}

	order := s.spectrum.order
	size, code := frameSize>>mode.shift, 0
	for i := range blocks {
		if mode.lag == blockLag {
			if i == 0 {
				code = int(r.Bits(s.lags.first))
			} else {
				code += int(r.Bits(s.lags.next)) - s.lags.halfRange
			}
			lags[i] = s.lags.quarters(code)
			code = min(max(code, s.lags.halfRange), s.lags.codes-s.lags.halfRange)
			finalLag = lags[i] >> 2
		}
		start := index*frameSize + i*size
		excitation := s.excitation[s.history()+start:][:size]
		if mode.lag == noLag {
			s.addNoise(excitation, r, mode, i)
		} else {
			s.addPulses(excitation, r, mode, i, start, lags[i])
		}
		var lpc [mostOrder]float32
		var lsf frequencies
		weight := float64(float32((float64(i) + 0.5) / float64(blocks)))
		for k, v := range last[:order] {
			lsf[k] = v + float64(weight*(present[k]-v))
		}
		coefficients(lpc[:order], &lsf)
		celp.Synthesize(s.synthesis[start:], excitation, lpc[:order])
	}

	out, synthesis := s.samples[index*frameSize:][:frameSize], s.synthesis[index*frameSize:][:order+frameSize]
	if s.filter == nil {
		copy(out, synthesis[order:])
	} else {
		var middle frequencies
		for k, v := range last[:order] {
			middle[k] = 0.5 * (v + present[k])
		}
		for i, lsf := range []*frequencies{&middle, present} {
			var lpc [mostOrder]float32
			coefficients(lpc[:order], lsf)
			at := i * filterSize
			s.filter.apply(out[at:][:filterSize], synthesis[at:], lpc[:order], index*frameSize+at, mode.innovation, lags[0]>>2)
		}
	}

	if s.counter++; s.counter >= 0xffff {
		s.counter = 0
	}
	s.lastKind, s.lastLag = mode.lag, finalLag
	return nil
}

// noiseStart returns the position in the table of noise for a block.
//
// Parameters:
//   - block: the number of the block.
//   - size: the number of samples.
func (s *synthesizer) noiseStart(block, size int) int {
	x := block*1877 + s.counter
	if x >= 0xffff {
		x -= 0xffff
	}
	return int(uint16(49995*x/(x%9*5+6))) % (len(noise) - size)
}

// addNoise fills the excitation of a block with noise.
//
// Parameters:
//   - dst: the excitation.
//   - r: the data.
//   - mode: the type of the frame.
//   - block: the number of the block.
func (s *synthesizer) addNoise(dst []float32, r *bitio.Reader, mode *frameMode, block int) {
	start, gain := 0, s.silenceGain
	if mode.innovation == silence {
		start = s.noiseStart(block, len(dst))
	} else {
		start = int(r.Bits(8))
		gain = noiseGains[r.Bits(6)]
	}
	s.gainErrors = [6]float32{}
	scaleNoise(dst, start, gain)
}

// scaleNoise copies noise to a block.
//
// Parameters:
//   - dst: the block.
//   - start: the position of the noise in the table.
//   - gain: the volume.
func scaleNoise(dst []float32, start int, gain float32) {
	for i, v := range noise[start:][:len(dst)] {
		dst[i] = v * gain
	}
}

// addPulses calculates the excitation of a block from the past excitation and from pulses.
//
// Parameters:
//   - dst: the excitation.
//   - r: the data.
//   - mode: the type of the frame.
//   - block: the number of the block.
//   - start: the position of the block in the superframe.
//   - lag: the lag. The unit is a quarter of a sample.
func (s *synthesizer) addPulses(dst []float32, r *bitio.Reader, mode *frameMode, block, start, lag int) {
	pulses := celp.Pulses{Lag: lag >> 2, Factor: 1}
	if mode.innovation == windowPulses {
		if !s.window.addPulses(&pulses, r, block) {
			scaleNoise(dst, s.noiseStart(block, len(dst)), s.silenceGain)
			r.Skip(8)
			return
		}
	} else {
		readTracks(&pulses, r, 5-mode.shift, mode.pairs)
	}
	var memory [frameSize / 2]float32
	innovation := memory[:len(dst)]
	pulses.Add(innovation, 1)

	weights := [6]float32{0.8169, -0.06545, 0.1726, 0.0185, -0.0359, 0.0458}
	code := r.Bits(7)
	level := pulseGains[code]
	gain := libm.Exp32(float32(float64(celp.Dot(s.gainErrors[:], weights[:])) - 5.2409161640 + float64(level)))
	count := 8 >> mode.shift
	copy(s.gainErrors[count:], s.gainErrors[:])
	for i := range s.gainErrors[:count] {
		s.gainErrors[i] = celp.Clip(level, -2.9957322736, 1.6094379124) // The logarithms of 0.05 and of 5.
	}

	at := s.history() + start
	if mode.lag == smoothLag {
		s.repeatSmooth(at, block*len(dst), len(dst))
	} else if step := lag & 3; step != 0 {
		blockLagFilter.Apply(s.excitation[:], at, at-lag>>2, step, len(dst))
	} else {
		for i := range dst {
			dst[i] = s.excitation[at-lag>>2+i]
		}
	}
	celp.Mix(dst, dst, innovation, pitchGains[code], gain)
}

// repeatSmooth copies a part of the past excitation, with a lag that changes for each sample.
//
// Parameters:
//   - at: the position of the block in the excitation.
//   - position: the position of the block in the frame.
//   - size: the number of samples.
func (s *synthesizer) repeatSmooth(at, position, size int) {
	const one = 1 << 16
	for i := 0; i < size; {
		exact := s.lastLag*one + s.lagStep*(position+i)
		lag := (exact + 0x6fff) >> 16
		step := (lag*one-exact)*8 + 0x58000
		count := size
		if s.lagStep != 0 {
			next := step &^ (one - 1) // The place where the filter uses a different step.
			if s.lagStep < 0 {
				next = (step + one) &^ (one - 1)
			}
			count = min(max((step-next)/s.lagStep/8, 1), size-i)
		}
		smoothLagFilter.Apply(s.excitation[:], at+i, at+i-lag, step>>16, count)
		i += count
	}
}

// readTracks reads the pulses of a block. A pulse of a track can be at each fifth position.
//
// Parameters:
//   - pulses: the pulses.
//   - r: the data.
//   - size: the number of bits of a position.
//   - pairs: the number of tracks that have two pulses.
func readTracks(pulses *celp.Pulses, r *bitio.Reader, size, pairs int) {
	pulses.Single = ^uint(0)
	for track := range 5 {
		sign := float32(-1)
		if r.Flag() {
			sign = 1
		}
		first := int(r.Bits(size))
		addPulse(pulses, track+5*first, sign)
		if track < pairs {
			second := int(r.Bits(size))
			if first < second {
				sign = -sign
			}
			addPulse(pulses, track+5*second, sign)
		}
	}
}

// addPulse adds a pulse to a list.
//
// Parameters:
//   - pulses: the list.
//   - position: the position.
//   - sign: the sign.
func addPulse(pulses *celp.Pulses, position int, sign float32) {
	pulses.Positions[pulses.Count], pulses.Signs[pulses.Count] = position, sign
	pulses.Count++
}
