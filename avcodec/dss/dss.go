// Digital Speech Standard - Standard Play mode (DSS SP) audio decoder.
//
// Copyright (C) 2014 Oleksij Rempel <linux@rempel-privat.de>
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

// Ported to Go from libavcodec/dss_sp.c in FFmpeg 9.1.

// Package dss contains the decoder for the mode Standard Play of the Digital Speech Standard, which dictation machines use.
//
// The codec is of the CELP type, with integers. A frame has 288 samples in four subframes. The decoder changes them to 264 samples
// with a rate of 11025 samples in a second.
package dss

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
)

const (
	packetSize   = 42
	subframes    = 4
	subframeSize = 72
	order        = 14
	pulses       = 7
	mostLag      = 186
	frameSize    = 264 // The number of samples in a frame after the change of the rate.
	steps        = 11  // The number of steps of the filter between two samples.
	taps         = 6
)

const id = avcodec.ID("dss_sp")

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(id), LongName: "Digital Speech Standard - Standard Play mode (DSS SP)", New: newDecoder,
	})
}

// binomials contains the number of ways to choose k positions from n positions, as binomials[k][n].
var binomials = makeBinomials()

// makeBinomials calculates the table.
func makeBinomials() (table [pulses + 1][subframeSize]uint32) {
	for n := range subframeSize {
		table[0][n] = 1
		for k := 1; k <= pulses && n > 0; k++ {
			table[k][n] = table[k][n-1] + table[k-1][n-1]
		}
	}
	return table
}

// subframe contains the parameters of a subframe.
type subframe struct {
	lag       int
	pitchGain int32
	positions [pulses]int
	values    [pulses]int32
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	excitation [mostLag + subframeSize]int32 // The past excitation, and then the subframe.
	synthesis  [order]int32                  // The past results of the synthesis filter. The newest one is the first one.
	filter     postfilter
	resampler  [taps + subframes*subframeSize]int32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16)}
	d.Stream.SampleRate, d.Stream.Layout = 11025, avutil.Mono
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc].
func (d *decoder) frame(data []byte) (int, error) {
	if len(data) < packetSize {
		return 0, audiodec.ErrPacket
	}
	var list [subframes]subframe
	var lpc [order + 1]int32
	first := readFrame(&list, &lpc, data)

	copy(d.resampler[:taps], d.resampler[len(d.resampler)-taps:])
	for i := range list {
		block := d.excitation[mostLag:]
		d.excite(block, &list[i])
		samples := (*[subframeSize]int32)(d.resampler[taps+i*subframeSize:])
		copy(samples[:], block)
		copy(d.excitation[:], d.excitation[subframeSize:])
		synthesize(samples, &lpc, &d.synthesis)
		d.filter.apply(samples, &lpc, first)
	}
	d.resample(audiodec.Planes[int16](d.NewFrame(frameSize))[0])
	return packetSize, nil
}

// readFrame reads the parameters of a frame. It returns the first reflection coefficient.
//
// Parameters:
//   - list: the parameters of the subframes.
//   - lpc: the coefficients of the synthesis filter.
//   - data: the frame.
func readFrame(list *[subframes]subframe, lpc *[order + 1]int32, data []byte) (first int32) {
	var swapped [packetSize]byte
	for i := range swapped {
		swapped[i] = data[i^1]
	}
	r := bitio.NewReader(swapped[:])
	var k [order]int32
	for i := range k {
		size := 3
		if i < 2 {
			size = 5
		} else if i < 8 {
			size = 4
		}
		k[i] = int32(reflections[i][r.Bits(size)])
	}
	convert(lpc, &k)
	for i := range list {
		list[i].read(&r)
	}
	readLags(list, r.Bits(24))
	return k[0]
}

// read reads the parameters of a subframe without the lag.
//
// Parameters:
//   - r: the data.
func (s *subframe) read(r *bitio.Reader) {
	s.pitchGain = pitchGains[r.Bits(5)]
	code := r.Bits(31)
	gain := int32(pulseGains[r.Bits(6)])
	// The code is a sum with one binomial coefficient for each pulse.
	position := subframeSize - 1
	for i := range s.positions {
		table := &binomials[pulses-i]
		for code < table[position] {
			position--
		}
		code -= table[position]
		s.positions[i] = position
		s.values[i] = (gain*int32(pulseSizes[r.Bits(3)]) + 1<<14) >> 15
	}
}

// readLags calculates the lags of a frame.
//
// Parameters:
//   - list: the subframes.
//   - code: the code for all lags.
func readLags(list *[subframes]subframe, code uint32) {
	const (
		firstCodes = 151
		codes      = 48
		least      = 36
	)
	lag := int(code%firstCodes) + least
	code /= firstCodes
	list[0].lag = lag
	for i := range list[1:] {
		difference := int(code % codes)
		if code /= codes; i == subframes-2 && code != 0 {
			difference = 0 // The code is too large.
		}
		lag = min(max(lag-23, least), mostLag-codes+1) + difference
		list[i+1].lag = lag
	}
}

// convert changes reflection coefficients to the coefficients of the synthesis filter.
//
// Parameters:
//   - lpc: the coefficients of the filter. The first one is 1, with 13 bits after the point.
//   - k: the reflection coefficients, with 15 bits after the point.
func convert(lpc *[order + 1]int32, k *[order]int32) {
	lpc[0] = 1 << 13
	for i, v := range k {
		n := i + 1
		lpc[n] = v >> 2
		for low, high := 1, n-1; low <= n/2; low, high = low+1, high-1 {
			a, b := lpc[low], lpc[high]
			lpc[low] = addProduct(a, v, b)
			lpc[high] = addProduct(b, v, a)
		}
	}
}

// addProduct returns a+b*c with 16 bits.
//
// Parameters:
//   - a, b, c: the numbers. b has 15 bits after the point.
func addProduct(a, b, c int32) int32 { return clip((a<<15 + b*c + 1<<14) >> 15) }

// clip limits a number to 16 bits.
//
// Parameters:
//   - v: the number.
func clip(v int32) int32 { return int32(celp.ClipInt16(v)) }

// excite calculates the excitation of a subframe.
//
// Parameters:
//   - block: the excitation.
//   - s: the parameters.
func (d *decoder) excite(block []int32, s *subframe) {
	past := d.excitation[mostLag-s.lag : mostLag]
	for i := range block {
		block[i] = clip(s.pitchGain * past[i%len(past)] >> 11)
	}
	for i, position := range s.positions {
		block[position] += s.values[i]
	}
}

// synthesize applies the synthesis filter.
//
// Parameters:
//   - block: the excitation. The function replaces it with the samples.
//   - lpc: the coefficients.
//   - past: the last results. The newest one is the first one.
func synthesize(block *[subframeSize]int32, lpc *[order + 1]int32, past *[order]int32) {
	for i, v := range block {
		sum := v * lpc[0]
		for k, p := range past {
			sum -= p * lpc[k+1]
		}
		sum = (sum + 1<<12) >> 13
		copy(past[1:], past[:])
		past[0] = sum
		block[i] = clip(sum)
	}
}

// whiten applies the inverse of a synthesis filter.
//
// Parameters:
//   - block: the samples. The function replaces them with the result.
//   - lpc: the coefficients.
//   - past: the last samples. The newest one is the first one.
func whiten(block *[subframeSize]int32, lpc *[order + 1]int32, past *[order]int32) {
	for i, v := range block {
		sum := v*lpc[0] + 1<<12
		for k, p := range past {
			sum += p * lpc[k+1]
		}
		copy(past[1:], past[:])
		past[0] = v
		block[i] = clip(sum >> 13)
	}
}

// postfilter makes the strong frequencies stronger. It keeps the volume.
type postfilter struct {
	input  [order]int32 // The last samples before the filter. The newest one is the first one.
	output [order]int32 // The last samples after the filter.
	volume int32
}

// apply changes a subframe.
//
// Parameters:
//   - block: the samples.
//   - lpc: the coefficients of the synthesis filter.
//   - first: the first reflection coefficient.
func (f *postfilter) apply(block *[subframeSize]int32, lpc *[order + 1]int32, first int32) {
	before := min(sizeOf(block), 0xfffff)
	var all uint32 = 1
	for _, v := range block {
		all |= uint32(max(v, -v))
	}
	shift := max(15-bits.Len32(all-1), 0) // The filters use all bits of the numbers.
	scale(block[:], shift-3)
	scale(f.input[:], shift)
	scale(f.output[:], shift)

	last := f.output[0]
	numerator, denominator := weaken(lpc, &narrowWeights), weaken(lpc, &wideWeights)
	whiten(block, &numerator, &f.input)
	synthesize(block, &denominator, &f.output)
	tilt := min(first>>1, 0)
	for i, v := range block {
		block[i] = addProduct(v, tilt, last)
		last = v
	}
	scale(block[:], -shift)
	scale(f.input[:], -shift)
	scale(f.output[:], -shift)

	gain := int32(1)
	if after := sizeOf(block); after >= 64 {
		gain = before << 11 / after
	}
	target := 409 * gain >> 15 << 15
	for i, v := range block {
		f.volume = clip((target + 32358*f.volume) >> 15)
		block[i] = clip(v * f.volume >> 11)
	}
}

// sizeOf returns the sum of the absolute values.
//
// Parameters:
//   - block: the samples.
func sizeOf(block *[subframeSize]int32) (sum int32) {
	for _, v := range block {
		sum += max(v, -v)
	}
	return sum
}

// scale multiplies numbers by a power of two.
//
// Parameters:
//   - list: the numbers.
//   - shift: the exponent. It can be negative.
func scale(list []int32, shift int) {
	for i, v := range list {
		if shift < 0 {
			list[i] = v >> -shift
		} else {
			list[i] = v << shift
		}
	}
}

// weaken multiplies each coefficient of a filter by a weight.
//
// Parameters:
//   - lpc: the coefficients.
//   - weights: the weights. The first one is 1.
func weaken(lpc, weights *[order + 1]int32) (result [order + 1]int32) {
	result[0] = lpc[0]
	for i := 1; i < len(lpc); i++ {
		result[i] = (lpc[i]*weights[i] + 1<<14) >> 15
	}
	return result
}

// resample changes 288 samples to 264 samples.
//
// Parameters:
//   - dst: the result.
func (d *decoder) resample(dst []int16) {
	at, step := taps, 0
	for i := range dst {
		sum := int32(0)
		for k := range taps {
			sum += d.resampler[at-k] * resampleFilter[k*steps+step]
		}
		dst[i] = celp.ClipInt16(sum >> 15)
		at++
		if step++; step == steps {
			step = 0
			at++
		}
	}
}
