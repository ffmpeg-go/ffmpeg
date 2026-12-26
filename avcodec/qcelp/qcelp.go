// QCELP decoder
// Copyright (c) 2007 Reynaldo H. Verdejo Pinochet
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

// Ported to Go from libavcodec/qcelpdec.c in FFmpeg 9.1.

// Package qcelp contains the decoder for QCELP (PureVoice), the speech codec of the first CDMA mobile phones.
//
// A frame has 160 samples. Its rate changes with the signal: the full rate has 264 bits in a frame, and the lowest rate for speech
// pauses has 20. A frame that is missing or damaged uses the parameters of the frame before it, with a volume that becomes lower.
package qcelp

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	order        = 10
	frameSamples = 160
	subframe     = 40
	longestLag   = 143
	noiseLength  = 20 // The number of samples from the past that the filter for the noise uses.
)

const id = avcodec.ID("qcelp")

func init() {
	audiodec.Register(audiodec.Codec{Name: string(id), LongName: "QCELP / PureVoice", ChannelsFromData: true, New: newDecoder})
}

// These are the rates of a frame.
const (
	rateLost = iota - 1
	rateSilence
	rateOctave
	rateQuarter
	rateHalf
	rateFull
)

// packetSizes contains the size of a packet for each rate from rateSilence.
var packetSizes = []int{1, 4, 8, 17, 35}

// These are the positions in the values of a frame.
const (
	atSigns       = 0
	atGains       = 16
	atIndexes     = 32
	atLags        = 48
	atFractions   = 52 // The value is 1 if the pitch is between two samples.
	atPitchGains  = 56
	atFrequencies = 60
	atReserved    = 70
	valueCount    = 71
)

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	values [valueCount]int32
	rate   int
	seed   uint16 // The first 16 bits of a frame.

	lastRate   int
	lost       uint8 // The number of lost frames in sequence.
	pauses     uint8 // The number of frames with the lowest rate in sequence.
	last       [order]float32
	lastPause  [order]float32 // The frequencies of the last lost frame or frame with the lowest rate.
	lastGain   float32
	lastCodes  [2]int
	pitchGains [4]float32
	lags       [4]int

	synthesis, enhanced [longestLag + frameSamples]float32 // The memory of the two pitch filters.
	noise               [noiseLength + frameSamples]float32
	speech              [order + frameSamples]float32
	poles               [order + frameSamples]float32
	volume, tilt        float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloat)}
	d.Stream.Layout = avutil.Mono
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = 8000
	}
	for i := range d.last {
		d.last[i] = float32(float64(i+1) / 11)
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.frame))
}

// frame decodes a packet with one frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) frame(data []byte) error {
	samples := audiodec.Planes[float32](d.NewFrame(frameSamples))[0]
	var lsf [order]float32
	if d.read(data) && d.excitation(samples, &lsf) {
		d.lost = 0
	} else {
		d.rate = rateLost
		d.lost++
		d.excitation(samples, &lsf)
	}

	var lpc [order]float32
	for i := range 4 {
		d.filter(&lpc, &lsf, i)
		at := i * subframe
		celp.Synthesize(d.speech[at:at+order+subframe], samples[at:at+subframe], lpc[:])
	}
	d.postfilter(samples, &lpc)
	copy(d.speech[:order], d.speech[frameSamples:])
	d.last, d.lastRate = lsf, d.rate
	return nil
}

// read reads the values of a frame. It returns false if the frame is damaged.
//
// Parameters:
//   - data: the packet.
func (d *decoder) read(data []byte) bool {
	d.rate, data = celp.PacketRate(data, packetSizes)
	switch d.rate {
	case rateLost:
		return false
	case rateSilence:
		return true
	case rateOctave:
		d.seed = binary.BigEndian.Uint16(data)
		if d.seed == 0xffff {
			return false
		}
	}
	r := bitio.NewReader(data)
	celp.ReadFields(&r, layouts[d.rate], d.values[:])
	if d.values[atReserved] != 0 {
		return false
	}
	switch d.rate {
	case rateQuarter:
		// The volume cannot change quickly.
		last := int32(0)
		for i := range 4 {
			change := d.values[atGains+i+1] - d.values[atGains+i]
			if max(change, -change) > 10 || max(change-last, last-change) > 12 {
				return false
			}
			last = change
		}
	case rateHalf, rateFull:
		for i := range 4 {
			if d.values[atFractions+i] != 0 && d.values[atLags+i] >= 124 {
				return false
			}
		}
	}
	return true
}

// excitation calculates the input of the synthesis filter and the line spectral frequencies. It returns false if the frame is
// damaged.
//
// Parameters:
//   - samples: the excitation.
//   - lsf: the frequencies.
func (d *decoder) excitation(samples []float32, lsf *[order]float32) bool {
	var volumes [16]float32
	d.readGains(&volumes)
	d.codebook(samples, &volumes)
	if !d.frequencies(lsf) {
		return false
	}
	d.pitch(samples)
	return true
}

// readGains calculates the factors for the parts of the codebook excitation.
//
// Parameters:
//   - volumes: the factors.
func (d *decoder) readGains(volumes *[16]float32) {
	count, code := 0, 0
	switch d.rate {
	case rateSilence:
		return
	case rateFull:
		count = 16
	case rateHalf:
		count = 4
	case rateQuarter:
		count = 5
	case rateOctave:
		count = 8
		code = 2*int(d.values[atGains]) + min(max((d.lastCodes[0]+d.lastCodes[1])/2-5, 0), 54)
	default:
		count = 4
		code = d.lastCodes[1]
		switch d.lost {
		case 1:
		case 2, 3:
			code -= int(d.lost) - 1
		default:
			code -= 6
		}
		code = max(code, 0)
	}

	if d.rate < rateQuarter { // The volume goes linearly to the new value. This gives a smooth background noise.
		slope := float32(0.5 * float64(gains[code]-d.lastGain) / float64(count))
		for i := range count {
			volumes[i] = d.lastGain + float32(slope*float32(i+1))
		}
		d.lastGain = volumes[count-1]
		d.lastCodes[0], d.lastCodes[1] = d.lastCodes[1], code
		return
	}

	var codes [16]int
	for i := range count {
		codes[i] = 4 * int(d.values[atGains+i])
		if d.rate == rateFull && i&3 == 3 {
			codes[i] += min(max((codes[i-1]+codes[i-2]+codes[i-3])/3-6, 0), 32)
		}
		volumes[i] = gains[codes[i]]
		if d.values[atSigns+i] != 0 {
			volumes[i] = -volumes[i]
			d.values[atIndexes+i] = (d.values[atIndexes+i] - 89) & 127
		}
	}
	d.lastCodes = [2]int{codes[count-2], codes[count-1]}
	d.lastGain = gains[codes[count-1]]

	if d.rate == rateQuarter { // Eight smooth steps replace the five values.
		v := *volumes
		volumes[1] = blend(0.6, v[0], 0.4, v[1])
		volumes[2] = v[1]
		volumes[3] = blend(0.2, v[1], 0.8, v[2])
		volumes[4] = blend(0.8, v[2], 0.2, v[3])
		volumes[5] = v[3]
		volumes[6] = blend(0.4, v[3], 0.6, v[4])
		volumes[7] = v[4]
	}
}

// blend returns the weighted sum of two numbers.
//
// Parameters:
//   - weightA, a: the first number and its weight.
//   - weightB, b: the second number and its weight.
func blend(weightA float64, a float32, weightB float64, b float32) float32 {
	return float32(float64(weightA*float64(a)) + float64(weightB*float64(b)))
}

// noiseScale makes the largest random number equal to the square root of 1.887.
const noiseScale = 1.373681186 / 32768.0

// codebook calculates the excitation without the pitch.
//
// Parameters:
//   - dst: the excitation.
//   - volumes: the factors for its parts.
func (d *decoder) codebook(dst []float32, volumes *[16]float32) {
	switch d.rate {
	case rateFull:
		for i := range 16 {
			fromCodebook(dst[10*i:10*i+10], fullCodebook[:], -int(d.values[atIndexes+i]), scaled(volumes[i], 0.01))
		}
	case rateHalf:
		for i := range 4 {
			fromCodebook(dst[40*i:40*i+40], halfCodebook[:], -int(d.values[atIndexes+i]), scaled(volumes[i], 0.5))
		}
	case rateLost:
		for i := range 4 {
			fromCodebook(dst[40*i:40*i+40], fullCodebook[:], 40*i-44, scaled(volumes[i], 0.01))
		}
	case rateQuarter:
		lsf := d.values[atFrequencies:]
		seed := uint16(lsf[4]&3<<14 | lsf[3]&0x3f<<8 | lsf[2]&0x60<<1 | lsf[1]&7<<3 | lsf[0]&0x38>>3)
		for i := range frameSamples {
			seed = 521*seed + 259
			d.noise[noiseLength+i] = float32(int16(seed))
		}
		for i := range dst {
			window, sum := d.noise[i:i+noiseLength+1], float32(0)
			for j, f := range noiseFilter[:10] {
				sum = float32(float64(sum) + float64(f*float64(window[noiseLength-j]+window[j])))
			}
			sum = float32(float64(sum) + float64(noiseFilter[10]*float64(window[10])))
			dst[i] = scaled(volumes[i/20], noiseScale) * sum
		}
		copy(d.noise[:noiseLength], d.noise[frameSamples:])
	case rateOctave:
		seed := d.seed
		for i := range dst {
			seed = 521*seed + 259
			dst[i] = scaled(volumes[i/20], noiseScale) * float32(int16(seed))
		}
	default:
		clear(dst)
	}
}

// scaled multiplies with the accuracy of 64 bits.
//
// Parameters:
//   - v: the number.
//   - factor: the factor.
func scaled(v float32, factor float64) float32 { return float32(float64(v) * factor) }

// fromCodebook copies a part of a circular codebook.
//
// Parameters:
//   - dst: the result.
//   - book: the codebook with 128 values.
//   - at: the position in the codebook. It can be negative.
//   - volume: the factor for the values.
func fromCodebook[T int8 | int16](dst []float32, book []T, at int, volume float32) {
	for i := range dst {
		dst[i] = volume * float32(book[(at+i)&127])
	}
}

const (
	leastGap  = 0.02
	predictor = 29.0 / 32
)

// frequencies calculates the line spectral frequencies. It returns false if the frame is damaged.
//
// Parameters:
//   - lsf: the frequencies. The value 1 is the half of the sample rate.
func (d *decoder) frequencies(lsf *[order]float32) bool {
	if d.rate != rateOctave && d.rate != rateLost {
		d.pauses = 0
		sum := float32(0)
		for i, table := range [5][][2]uint16{frequencies1[:], frequencies2[:], frequencies3[:], frequencies4[:], frequencies5[:]} {
			for k, step := range table[d.values[atFrequencies+i]] {
				sum = float32(float64(sum) + float64(float64(step)*0.0001))
				lsf[2*i+k] = sum
			}
		}
		if d.rate == rateQuarter {
			return isPlausible(lsf, 0.70, 0.97, 2, 0.08, 3)
		}
		return isPlausible(lsf, 0.66, 0.985, 4, 0.0931, 4)
	}

	last := &d.lastPause
	if d.lastRate != rateOctave && d.lastRate != rateLost {
		last = &d.last
	}
	smooth := float32(0.125)
	if d.rate == rateOctave {
		d.pauses++
		smooth = 0.875
		if d.pauses >= 10 {
			smooth = 0.1
		}
		for i := range lsf {
			step := -leastGap
			if d.values[atFrequencies+i] != 0 {
				step = leastGap
			}
			const rest = (1 - predictor) / 11
			lsf[i] = float32(step + float64(float64(last[i])*predictor) + float64(float64(i+1)*rest))
		}
	} else {
		weight := float32(predictor)
		if d.lost >= 4 {
			weight = scaled(weight, 0.7)
		} else if d.lost > 1 {
			weight = scaled(weight, 0.9)
		}
		for i := range lsf {
			lsf[i] = float32(float32(i+1)*(1-weight)/11) + float32(weight*last[i])
		}
	}
	d.lastPause = *lsf

	// Make sure that the filter is stable.
	low, high := 0.0, 1.0
	for i := range lsf {
		lsf[i] = float32(max(float64(lsf[i]), low+leastGap))
		low = float64(lsf[i])
	}
	for i := order - 1; i >= 0; i-- {
		lsf[i] = float32(min(float64(lsf[i]), high-leastGap))
		high = float64(lsf[i])
	}
	celp.Mix(lsf[:], lsf[:], d.last[:], smooth, float32(1-float64(smooth)))
	return true
}

// isPlausible checks the line spectral frequencies.
//
// Parameters:
//   - lsf: the frequencies.
//   - low, high: the limits of the last frequency.
//   - step: the number of frequencies for which the least distance applies.
//   - gap: the least distance.
//   - from: the first frequency to check.
func isPlausible(lsf *[order]float32, low, high float64, step int, gap float64, from int) bool {
	if last := float64(lsf[order-1]); last <= low || last >= high {
		return false
	}
	for i := from; i < order; i++ {
		if math.Abs(float64(lsf[i]-lsf[i-step])) < gap {
			return false
		}
	}
	return true
}

// pitch adds the pitch to the excitation.
//
// Parameters:
//   - samples: the excitation. The function changes it.
func (d *decoder) pitch(samples []float32) {
	if d.rate < rateHalf && d.rate != rateSilence && !(d.rate == rateLost && d.lastRate >= rateHalf) {
		copy(d.synthesis[:longestLag], samples[frameSamples-longestLag:])
		copy(d.enhanced[:longestLag], samples[frameSamples-longestLag:])
		d.pitchGains, d.lags = [4]float32{}, [4]int{}
		return
	}

	limit := float32(1)
	if d.rate >= rateHalf {
		for i := range 4 {
			lag := int(d.values[atLags+i])
			d.lags[i] = lag + 16
			d.pitchGains[i] = 0
			if lag != 0 {
				d.pitchGains[i] = float32(float32(d.values[atPitchGains+i]+1) * 0.25)
			}
		}
	} else {
		if d.rate == rateLost {
			limit = 0
			if d.lost < 3 {
				limit = float32(0.9 - float64(0.3*float64(int(d.lost)-1)))
			}
		}
		for i := range d.pitchGains {
			d.pitchGains[i] = min(d.pitchGains[i], limit)
		}
		clear(d.values[atFractions : atFractions+4])
	}

	d.addPitch(&d.synthesis, samples)
	filtered := d.synthesis[longestLag:]
	for i := range d.pitchGains {
		d.pitchGains[i] = 0.5 * min(d.pitchGains[i], 1)
	}
	d.addPitch(&d.enhanced, filtered)
	copy(samples, d.enhanced[longestLag:])
	for at := 0; at < frameSamples; at += subframe {
		part := filtered[at : at+subframe]
		celp.SetEnergy(samples[at:at+subframe], celp.Dot(part, part))
	}
}

// addPitch adds to each sample a part of the result from one period before it.
//
// Parameters:
//   - memory: the last results. The new results are after them.
//   - in: the samples.
func (d *decoder) addPitch(memory *[longestLag + frameSamples]float32, in []float32) {
	copy(memory[longestLag:], in)
	for i, gain := range d.pitchGains {
		if gain == 0 {
			continue
		}
		at := longestLag + subframe*i
		if d.values[atFractions+i] == 0 {
			for n := at; n < at+subframe; n++ {
				memory[n] += float32(gain * memory[n-d.lags[i]])
			}
			continue
		}
		for n := at; n < at+subframe; n++ {
			window, sum := (*[8]float32)(memory[n-d.lags[i]-4:]), float32(0)
			for j, f := range halfSample {
				sum += float32(f * (window[j] + window[7-j]))
			}
			memory[n] += float32(gain * sum)
		}
	}
	copy(memory[:longestLag], memory[frameSamples:])
}

// filter calculates the coefficients of the synthesis filter for a subframe.
//
// Parameters:
//   - lpc: the coefficients. They stay the same if the subframe has no new ones.
//   - lsf: the line spectral frequencies.
//   - i: the number of the subframe.
func (d *decoder) filter(lpc, lsf *[order]float32, i int) {
	weight := float32(1)
	if d.rate >= rateQuarter {
		weight = float32(i+1) / 4
	} else if d.rate == rateOctave && i == 0 {
		weight = 0.625
	}
	mixed := *lsf
	switch {
	case weight != 1:
		celp.Mix(mixed[:], lsf[:], d.last[:], weight, 1-weight)
	case d.rate >= rateQuarter || d.rate == rateLost && i == 0:
	case d.rate == rateSilence && i == 0:
		mixed = d.last
	default:
		return
	}
	var lsp [order]float64
	for k, v := range mixed {
		lsp[k] = libm.Cos(math.Pi * float64(v))
	}
	celp.Coefficients(lpc[:], lsp[:])
	celp.ExpandBandwidth(lpc[:], lpc[:], 0.9883)
}

// These are the powers of 0.625 and 0.775.
var (
	zeroPowers = [order]float32{
		0.625000, 0.390625, 0.244141, 0.152588, 0.095367, 0.059605, 0.037253, 0.023283, 0.014552, 0.009095,
	}
	polePowers = [order]float32{
		0.775000, 0.600625, 0.465484, 0.360750, 0.279582, 0.216676, 0.167924, 0.130141, 0.100859, 0.078166,
	}
)

// postfilter makes the noise between the peaks of the spectrum quieter.
//
// Parameters:
//   - dst: the samples of the frame.
//   - lpc: the coefficients of the synthesis filter.
func (d *decoder) postfilter(dst []float32, lpc *[order]float32) {
	var zeros, poles [order]float32
	for i, v := range lpc {
		zeros[i], poles[i] = v*zeroPowers[i], v*polePowers[i]
	}
	celp.Whiten(dst, d.speech[:], zeros[:])
	celp.Synthesize(d.poles[:], dst, poles[:])
	copy(dst, d.poles[order:])
	copy(d.poles[:order], d.poles[frameSamples:])

	celp.CompensateTilt(dst, 0.3, &d.tilt)
	speech := d.speech[order:]
	celp.FollowEnergy(dst, celp.Dot(speech, speech), 0.9375, &d.volume)
}
