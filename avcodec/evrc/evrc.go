// Enhanced Variable Rate Codec, Service Option 3 decoder
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavcodec/evrcdec.c in FFmpeg 9.1.

// Package evrc contains the decoder for EVRC, the speech codec of CDMA mobile phones after QCELP.
//
// A frame has 160 samples in three subframes. The excitation is the excitation from one pitch period before it, with some pulses.
// A frame contains the pitch only one time. The pitch period changes slowly during the frame.
package evrc

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	order           = 10
	frameSamples    = 160
	subframes       = 3
	longestSubframe = 54
	leastLag        = 20
	longestLag      = 120
	memoryLength    = 128
	reserve         = 16 // The number of zeros before a memory. A lag from a damaged frame can be longer than the memory.

	sincSteps = 8 // The number of positions between two samples.
	sincHalf  = 8 // The number of samples on each side of a position.
	sincTaps  = 2*sincHalf + 1
	overlap   = 10 // The number of samples after a subframe that the pitch also gives.
)

const id = avcodec.ID("evrc")

func init() {
	audiodec.Register(audiodec.Codec{
		Name: string(id), LongName: "EVRC (Enhanced Variable Rate Codec)", ChannelsFromData: true, New: newDecoder,
		Options: []string{"postfilter"},
	})
}

// These are the rates of a frame.
const (
	rateSilence = iota
	rateLeast
	rateQuarter
	rateHalf
	rateFull
)

// packetSizes contains the size of a packet for each rate.
var packetSizes = []int{1, 3, 6, 11, 23}

// subframeSizes contains the number of samples in each subframe.
var subframeSizes = [subframes]int{53, 53, longestSubframe}

// These are the positions in the values of a frame.
const (
	atFrequencies = 0
	atLag         = 4
	atLagChange   = 5
	atPitchGains  = 6
	atPulseGains  = 9
	atPulses      = 12 // There are four values for each subframe.
	atEnergy      = 24
	atSpectrum    = 25 // The value is 1 if the spectrum changed much.
	atTeletype    = 26
	valueCount    = 27
)

// layouts contains the fields of a frame for each rate.
var layouts = [rateFull + 1][]celp.Field{
	rateLeast: {{atFrequencies, 2, 4, 0}, {atEnergy, 1, 8, 0}},
	rateHalf: {
		{atFrequencies, 2, 7, 0}, {atFrequencies + 2, 1, 8, 0}, {atLag, 1, 7, 0},
		{atPitchGains, 1, 3, 0}, {atPulses, 1, 10, 0}, {atPulseGains, 1, 4, 0},
		{atPitchGains + 1, 1, 3, 0}, {atPulses + 4, 1, 10, 0}, {atPulseGains + 1, 1, 4, 0},
		{atPitchGains + 2, 1, 3, 0}, {atPulses + 8, 1, 10, 0}, {atPulseGains + 2, 1, 4, 0},
	},
	rateFull: {
		{atSpectrum, 1, 1, 0}, {atFrequencies, 2, 6, 0}, {atFrequencies + 2, 1, 9, 0}, {atFrequencies + 3, 1, 7, 0},
		{atLag, 1, 7, 0}, {atLagChange, 1, 5, 0},
		{atPitchGains, 1, 3, 0}, {atPulses, 3, 8, 0}, {atPulses + 3, 1, 11, 0}, {atPulseGains, 1, 5, 0},
		{atPitchGains + 1, 1, 3, 0}, {atPulses + 4, 3, 8, 0}, {atPulses + 7, 1, 11, 0}, {atPulseGains + 1, 1, 5, 0},
		{atPitchGains + 2, 1, 3, 0}, {atPulses + 8, 3, 8, 0}, {atPulses + 11, 1, 11, 0}, {atPulseGains + 2, 1, 5, 0},
		{atTeletype, 1, 1, 0},
	},
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	postfilter
	usesPostfilter bool
	values         [valueCount]int32
	rate           int
	lsf            [order]float32
	energies       [subframes]float32 // The excitation in each subframe, for the lowest rate.

	lastRate     int // The rate of the last frame, or the rate that replaced it.
	lastLost     bool
	lastLSF      [order]float32
	lag, lastLag float32
	pitchGain    float32 // The mean of the factors for the pitch in the last frame.
	pulseGain    float32 // The mean of the factors for the pulses in the last frame.
	lastEnergy   int32
	fade         float32 // The volume of the excitation in lost frames.
	speech       [order + frameSamples]float32
	memory       excitation
	saved        [reserve + memoryLength]float32 // The memory before the last lost frame.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloat), lastRate: rateLeast, lastLag: 40, fade: 1,
		usesPostfilter: options.Bool("postfilter", true)}
	d.Stream.Layout = avutil.Mono
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = 8000
	}
	for i := range d.lastLSF {
		d.lastLSF[i] = float32(float64(i+1) * 0.048)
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
	isLost := !d.read(data)
	if isLost {
		d.conceal(samples)
	} else {
		d.decode(samples)
	}
	copy(d.speech[:order], d.speech[frameSamples:])
	d.lastLSF, d.lastLost, d.lastRate = d.lsf, isLost, d.rate
	if d.rate != rateLeast {
		d.lastLag = d.lag
	}
	for i, v := range samples {
		samples[i] = float32(v / 32768)
	}
	return nil
}

// read reads the values of a frame, the frequencies and the lag. It returns false if the frame is damaged or empty.
//
// Parameters:
//   - data: the packet.
func (d *decoder) read(data []byte) bool {
	d.rate, data = celp.PacketRate(data, packetSizes)
	switch {
	case d.rate <= rateSilence || d.rate == rateQuarter:
		return false
	case d.rate == rateLeast && d.lastRate == rateFull && !d.lastLost:
		return false
	}
	r := bitio.NewReader(data)
	celp.ReadFields(&r, layouts[d.rate], d.values[:])
	if d.rate == rateLeast {
		if d.values[atFrequencies] == 0xf && d.values[atFrequencies+1] == 0xf && d.values[atEnergy] == 0xff {
			return false
		}
		return d.readFrequencies()
	}
	if d.values == [valueCount]int32{} || !d.readFrequencies() || d.values[atLag] > longestLag-leastLag {
		return false
	}

	lag, change := d.values[atLag]+leastLag, d.values[atLagChange]
	d.lag = float32(lag)
	if change != 0 {
		if last := lag - change + 16; last < leastLag || last > longestLag {
			return false
		}
		if d.rate == rateFull && d.lastLost {
			d.repair(float32(change))
		}
	}
	d.limitLagChange()
	return true
}

// readFrequencies reads the line spectral frequencies. It returns false if they are not correct.
func (d *decoder) readFrequencies() bool {
	codes, lsf := d.values[atFrequencies:], d.lsf[:0]
	var splits []int // The first frequency of each vector after the first one.
	switch d.rate {
	case rateFull:
		lsf = append(lsf, full1[codes[0]][:]...)
		lsf = append(lsf, full2[codes[1]][:]...)
		lsf = append(lsf, full3[codes[2]][:]...)
		lsf = append(lsf, full4[codes[3]][:]...)
		splits = []int{2, 4, 7}
	case rateHalf:
		lsf = append(lsf, half1[codes[0]][:]...)
		lsf = append(lsf, half2[codes[1]][:]...)
		lsf = append(lsf, half3[codes[2]][:]...)
		splits = []int{3, 6}
	default:
		lsf = append(lsf, least1[codes[0]][:]...)
		lsf = append(lsf, least2[codes[1]][:]...)
		splits = []int{5}
	}
	for i := 1; i < order; i++ {
		if lsf[i] <= lsf[i-1] {
			return false
		}
	}
	const leastGap = 0.05 / (2 * math.Pi)
	for _, i := range splits {
		if float64(lsf[i]-lsf[i-1]) <= leastGap {
			return false
		}
	}
	return true
}

// repair calculates the excitation of the last frame, which was lost, again. The new frame contains the lag that it had.
//
// Parameters:
//   - change: the change of the lag, plus 16.
func (d *decoder) repair(change float32) {
	copy(d.memory[:], d.saved[:])
	lag := d.lastLag
	d.lastLag = lag - change + 16
	if math.Abs(float64(d.lag-lag)) > 15 {
		lag = d.lag
	}
	for i, size := range subframeSizes {
		d.memory.addPitch(lagContour(lag, d.lastLag, i), d.pitchGain, size)
		d.memory.advance(size)
	}
}

// limitLagChange makes the lag constant in the frame if it changed much.
func (d *decoder) limitLagChange() {
	if math.Abs(float64(d.lag-d.lastLag)) > 15 {
		d.lastLag = d.lag
	}
}

// lagContour returns the lag at the start of a subframe, at its end, and at the end of the subframe after it.
//
// Parameters:
//   - lag: the lag at the end of the frame.
//   - last: the lag at the end of the last frame.
//   - i: the number of the subframe.
func lagContour(lag, last float32, i int) (contour [3]float32) {
	weights := [subframes + 2]float32{0, 0.3313, 0.6625, 1, 1}
	for k := range contour {
		w := weights[i+k]
		contour[k] = float32(float64((1-float64(w))*float64(last)) + float64(float32(w*lag)))
	}
	return contour
}

// decode calculates the samples of a correct frame.
//
// Parameters:
//   - samples: the samples.
func (d *decoder) decode(samples []float32) {
	if d.rate == rateLeast {
		d.lastEnergy = d.values[atEnergy]
		for i, v := range energies[d.lastEnergy] {
			d.energies[i] = float32(libm.Exp10(float64(v)))
		}
	} else {
		d.pitchGain, d.pulseGain = 0, 0
	}
	at := 0
	for i, size := range subframeSizes {
		contour := [3]float32{leastLag, leastLag, leastLag}
		if d.rate != rateLeast {
			contour = lagContour(d.lag, d.lastLag, i)
		}
		var lpc [order]float32
		d.filter(&lpc, i)
		if d.values[atSpectrum] != 0 && d.lastLost {
			celp.ExpandBandwidth(lpc[:], lpc[:], 0.75)
		}

		lag, block := middleLag(&contour), d.memory.block(size)
		if d.rate == rateLeast {
			fill(block, d.energies[i])
		} else {
			step := 0.25
			if d.rate == rateHalf {
				step = 0.5
			}
			pulseGain := float32(libm.Exp(step * float64(d.values[atPulseGains+i]+1)))
			pitchGain := pitchGains[d.values[atPitchGains+i]]
			d.pitchGain += pitchGain / subframes
			d.pulseGain += pulseGain / subframes

			d.memory.addPitch(contour, pitchGain, size)
			var pulses [longestSubframe + 6]float32
			d.readPulses(&pulses, d.values[atPulses+4*i:])
			repeat := celp.Clip(pitchGain, 0.2, 0.9)
			for k := lag; k < size; k++ {
				pulses[k] += float32(repeat * pulses[k-lag])
			}
			for k := range block {
				block[k] += float32(pulseGain * pulses[k])
			}
			d.fade = float32(min(float64(d.fade)+0.2, 1))
		}
		d.memory.advance(size)

		speech := d.synthesize(at, block, &lpc)
		if d.usesPostfilter {
			d.apply(samples[at:at+size], speech, &lpc, lag, d.rate)
		} else {
			copy(samples[at:], speech)
		}
		at += size
	}
}

// conceal calculates the samples of a lost frame from the parameters of the last frame.
//
// Parameters:
//   - samples: the samples.
func (d *decoder) conceal(samples []float32) {
	for i, v := range d.lastLSF {
		if d.rate != rateLeast {
			v = float32(float64(float64(v)*0.875) + float64(0.125*float64(i+1)*0.048))
		}
		d.lsf[i] = v
	}
	if d.lastLost {
		d.pitchGain *= 0.75
	}
	if d.rate == rateFull {
		copy(d.saved[:], d.memory[:])
	}
	if d.lastRate == rateLeast {
		d.rate = rateLeast
		sum := float32(0)
		for _, v := range energies[d.lastEnergy] {
			sum += v
		}
		fill(d.energies[:], float32(libm.Exp10(float64(sum/subframes))))
	} else {
		d.rate = rateFull
		d.lag = d.lastLag
	}
	d.limitLagChange()

	at := 0
	for i, size := range subframeSizes {
		contour := [3]float32{leastLag, leastLag, leastLag}
		if d.rate != rateLeast {
			if d.pitchGain < 0.3 {
				copy(contour[:], unknownLags[i:])
			} else {
				contour = lagContour(d.lag, d.lastLag, i)
			}
		}
		var lpc [order]float32
		d.filter(&lpc, i)

		block := d.memory.block(size)
		if d.rate == rateLeast {
			fill(block, d.energies[i])
		} else {
			d.memory.addPitch(contour, d.pitchGain, size)
			for k := range block {
				block[k] *= d.fade
			}
			d.fade = float32(max(float64(d.fade)-0.05, 0))
		}
		d.memory.advance(size)
		if d.rate != rateLeast && float64(d.pitchGain) < 0.4 { // The memory does not get this constant.
			level := float32(0.1 * float64(d.pulseGain))
			for k := range block {
				block[k] += level
			}
		}
		d.apply(samples[at:at+size], d.synthesize(at, block, &lpc), &lpc, middleLag(&contour), d.rate)
		at += size
	}
}

// fill sets all values of a block.
//
// Parameters:
//   - block: the block.
//   - v: the value.
func fill(block []float32, v float32) {
	for i := range block {
		block[i] = v
	}
}

// middleLag returns the lag in the middle of a subframe.
//
// Parameters:
//   - contour: the lags from lagContour.
func middleLag(contour *[3]float32) int {
	return int(math.RoundToEven(float64((contour[1] + contour[0]) / 2)))
}

// filter calculates the coefficients of the synthesis filter for a subframe.
//
// Parameters:
//   - lpc: the coefficients.
//   - i: the number of the subframe.
func (d *decoder) filter(lpc *[order]float32, i int) {
	weight := [subframes]float32{0.1667, 0.5, 0.8333}[i]
	var lsf [order]float32
	celp.Mix(lsf[:], d.lastLSF[:], d.lsf[:], float32(1-float64(weight)), weight)
	var lsp [order]float64
	celp.Cosines(lsp[:], lsf[:])

	// The coefficients are the impulse response of a filter with two branches. Each branch is a chain of filters.
	var chains [2]struct{ a1, a2 [order / 2]float32 }
	for k := range order + 1 {
		sum := float32(0)
		for b := range chains {
			c, v := &chains[b], float32(0)
			if k < 2 {
				v = 0.25
				if k == 1 && b == 1 {
					v = -0.25
				}
			}
			for n := range c.a1 {
				next := float32(float64(v) - float64(2*lsp[2*n+b]*float64(c.a1[n])) + float64(c.a2[n]))
				c.a2[n], c.a1[n] = c.a1[n], v
				v = next
			}
			sum += v
		}
		if k > 0 {
			lpc[k-1] = 2 * sum
		}
	}
}

// readPulses reads the pulses of a subframe.
//
// Parameters:
//   - dst: the pulses. All its values are zero before the call.
//   - codes: the values of the frame.
func (d *decoder) readPulses(dst *[longestSubframe + 6]float32, codes []int32) {
	sign := func(isNegative bool) float32 {
		if isNegative {
			return -1
		}
		return 1
	}
	if d.rate == rateHalf { // There are three pulses.
		code := codes[0]
		first := sign(code&0x200 != 0)
		dst[code&7*7+4] += first
		dst[code>>3&7*7+2] -= first
		dst[code>>6&7*7] += first
		return
	}

	// There are eight pulses in five tracks. One track has two values with two pulses less.
	offset := codes[3] >> 9 & 3
	for i, code := range codes[:3] {
		track := (int32(i) + offset) % 5
		first, second := code&0x7f/11*5+track, code&0x7f%11*5+track
		dst[first] = sign(code&0x80 != 0)
		if second < first {
			dst[second] = -dst[first]
		} else {
			dst[second] += dst[first]
		}
	}
	code := codes[3]
	dst[code&0x7f/11*5+(3+offset)%5] = sign(code&0x100 != 0)
	dst[code&0x7f%11*5+(4+offset)%5] = sign(code&0x80 != 0)
}

// synthesize applies the synthesis filter to a subframe and returns the speech.
//
// Parameters:
//   - at: the number of samples in the frame before the subframe.
//   - block: the excitation.
//   - lpc: the coefficients.
func (d *decoder) synthesize(at int, block []float32, lpc *[order]float32) []float32 {
	out := d.speech[at : at+order+len(block)]
	recursive(out, block, lpc)
	return out[order:]
}
