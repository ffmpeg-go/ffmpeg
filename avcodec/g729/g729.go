// G.729, G.729 Annex D decoders
// Copyright (c) 2008 Vladimir Voroshilov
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

// Ported to Go from libavcodec/g729dec.c, libavcodec/g729_parser.c, libavcodec/acelp_filters.c, libavcodec/acelp_vectors.c and
// libavcodec/acelp_pitch_delay.c in FFmpeg 9.1.

// Package g729 contains the decoders and the parser for G.729, a speech codec for telephone calls on the Internet, and for Sipro
// ACELP.KELVIN, which puts one more byte before each frame.
//
// A frame has 80 samples in two subframes. It has 10 bytes, or 8 bytes in the version of annex D. All calculations use integers.
// The comments tell the number of bits before and after the point, for example (2.13).
package g729

import (
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	id       = avcodec.ID("g729")
	kelvinID = avcodec.ID("acelp.kelvin")

	subframes    = 2
	subframe     = 40
	order        = 10
	shortestLag  = 20
	longestLag   = 143
	pastSamples  = longestLag + 11 // The number of samples of the excitation that the decoder keeps.
	mostChannels = 2
)

// mode is one of the two versions of the codec.
type mode struct {
	size          int // The number of bytes in a frame.
	lagBits       [subframes]int
	hasParity     bool
	positionBits  int
	trackBits     int // The number of bits for the position of each pulse without the last one.
	pulses        int
	track         []uint8 // The positions of the pulses without the last one.
	lastTrack     []uint8 // The positions of the last pulse.
	first, second [][2]int16
	secondBits    int
	isAnnexD      bool
}

var (
	usualMode = mode{
		size: 10, lagBits: [subframes]int{8, 5}, hasParity: true, positionBits: 13, trackBits: 3, pulses: 4,
		track: usualTrack[:], lastTrack: usualLastTrack[:], first: firstGains[:], second: secondGains[:], secondBits: 4,
	}
	annexD = mode{
		size: 8, lagBits: [subframes]int{8, 4}, positionBits: 9, trackBits: 4, pulses: 2, track: annexDTrack[:],
		lastTrack: annexDLastTrack[:], first: annexDFirstGains[:], second: annexDSecondGains[:], secondBits: 3, isAnnexD: true,
	}
)

func init() {
	audiodec.Register(
		audiodec.Codec{Name: string(id), LongName: "G.729", New: newDecoder},
		audiodec.Codec{Name: string(kelvinID), LongName: "Sipro ACELP.KELVIN", New: newDecoder},
	)
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "g729", Codecs: []avcodec.ID{id, kelvinID},
		New: func() avcodec.FrameParser { return &audiodec.BlockParser{Block: block} },
	})
}

// headerSize returns the number of bytes before each frame.
//
// Parameters:
//   - stream: the format of the stream.
func headerSize(stream *avcodec.Parameters) int {
	if stream.ID == kelvinID {
		return 1
	}
	return 0
}

// block returns the size of a frame and its number of samples, for the parser.
//
// Parameters:
//   - stream: the format of the stream.
func block(stream *avcodec.Parameters) (size, samples int) {
	size = usualMode.size
	if stream.BitRate < 8000 {
		size = annexD.size
	}
	if stream.Layout.Channels > mostChannels {
		size = 0
	} else {
		size = (size + headerSize(stream)) * stream.Layout.Channels
	}
	return size, stream.FrameSize
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	header   int // The number of bytes before a frame.
	channels []channel
}

// channel is the state of one channel.
type channel struct {
	frequencies
	excitation [pastSamples + subframes*subframe]int16
	speech     [order]int16 // The last samples before the postfilter.
	lag        int          // The lag of the last subframe.
	pitchGains [6]int16     // The gains of the last subframes. The newest gain comes first. (1.14)
	pulseGains [2]int16     // (14.1)
	energies   [4]int16     // The energies of the last pulses in relation to the prediction. (5.10)
	random     uint16

	voice, onset int // The levels for [spread].
	isPeriodic   bool

	postfilter
	highPass
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16Planar), header: headerSize(stream)}
	if d.Channels() < 1 || d.Channels() > mostChannels {
		return nil, fmt.Errorf("G.729 with %d channels is not supported: %w", d.Channels(), audiodec.ErrChannels)
	}
	d.Stream.FrameSize = subframes * subframe
	d.channels = make([]channel, d.Channels())
	for i := range d.channels {
		c := &d.channels[i]
		c.frequencies.reset()
		c.volume, c.lag, c.random = 1<<14, shortestLag, 21845
		for j := range c.energies {
			c.energies[j] = -14 << 10
		}
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc].
func (d *decoder) frame(data []byte) (int, error) {
	m := &usualMode
	if len(data)%((usualMode.size+d.header)*len(d.channels)) != 0 {
		if m = &annexD; len(data) != annexD.size*len(d.channels) || d.header != 0 {
			return 0, audiodec.ErrPacket
		}
	} else {
		d.channels[0].onset, d.channels[0].voice = 0, clearVoice
	}
	planes := audiodec.Planes[int16](d.NewFrame(subframes * subframe))
	used := 0
	for i := range d.channels {
		used += d.header
		d.channels[i].decode(planes[i], m, data[used:used+m.size])
		used += m.size
	}
	return used, nil
}

// codes contains the values in the data of a subframe.
type codes struct {
	lag           uint32
	hasError      bool // The lag is not correct.
	positions     uint32
	signs         uint32
	first, second uint32 // The indexes of the gains.
}

// read reads the values of a subframe.
//
// Parameters:
//   - r: the bits.
//   - m: the version of the codec.
//   - index: the index of the subframe.
func (c *codes) read(r *bitio.Reader, m *mode, index int) {
	c.lag = r.Bits(m.lagBits[index])
	if index == 0 && m.hasParity {
		c.hasError = uint32(bits.OnesCount32(c.lag>>2)&1) == r.Bit()
	}
	c.positions, c.signs = r.Bits(m.positionBits), r.Bits(m.pulses)
	c.first, c.second = r.Bits(3), r.Bits(m.secondBits)
}

// decode makes the samples of a frame.
//
// Parameters:
//   - dst: the samples.
//   - m: the version of the codec.
//   - data: the bytes of the frame. If all are zero, the frame is lost.
func (c *channel) decode(dst []int16, m *mode, data []byte) {
	isLost := true
	for _, v := range data {
		isLost = isLost && v == 0
	}
	r := bitio.NewReader(data)
	filters := c.frequencies.read(&r, isLost)

	isPeriodic, firstLag := false, 0
	for i := range subframes {
		var code codes
		code.read(&r, m, i)
		lag := c.readLag(&code, m, i, isLost) // It has the unit 1/3 sample.
		rounded := min((lag+1)/3, longestLag)
		if i == 0 {
			firstLag = rounded
		}

		var pulses [subframe]int16
		c.placePulses(&pulses, &code, m, isLost)
		if rounded < subframe { // This makes the pitch clearer.
			gain := min(max(c.pitchGains[0], 3277), 13017)
			celp.MixInt16(pulses[rounded:], pulses[rounded:], pulses[:], 1<<14, gain, 0, 14)
		}
		c.readGains(&pulses, &code, m, isLost)

		at := pastSamples + i*subframe
		repeatPitch(c.excitation[:], at, lag)
		excitation := c.excitation[at : at+subframe]
		pitchGain, pulseGain := c.pitchGains[0], c.pulseGains[0]
		if isLost && c.isPeriodic {
			pulseGain = 0
		} else if isLost {
			pitchGain = 0
		}
		celp.MixInt16(excitation, excitation, pulses[:], pitchGain, pulseGain, 1<<13, 14)

		var speech [order + subframe]int16
		c.synthesize(&speech, excitation, &pulses, filters[i][:], m)
		if c.postfilter.apply(&speech, &filters[i], firstLag) {
			isPeriodic = true
		}
		c.highPass.apply(dst[i*subframe:][:subframe], speech[order:])

		if isLost {
			c.lag = min(c.lag+1, longestLag)
		} else {
			c.lag = rounded
		}
	}
	c.isPeriodic = isPeriodic
	copy(c.excitation[:pastSamples], c.excitation[subframes*subframe:])
}

// nextRandom returns the next random number.
func (c *channel) nextRandom() uint32 {
	c.random = 31821*c.random + 13849
	return uint32(c.random)
}

// readLag returns the lag of a subframe. Its unit is 1/3 sample.
//
// Parameters:
//   - code: the values of the subframe.
//   - m: the version of the codec.
//   - index: the index of the subframe.
//   - isLost: the frame is lost.
func (c *channel) readLag(code *codes, m *mode, index int, isLost bool) int {
	v := int(code.lag)
	if isLost || code.hasError {
		return 3 * c.lag
	}
	if index == 0 {
		if v += 58; v > 254 {
			return 3*v - 510
		}
		return v
	}
	least := 3 * min(max(c.lag-5, shortestLag), longestLag-9)
	switch {
	case !m.isAnnexD:
		return least + v - 2
	case v < 4:
		return least + 3*v
	case v < 12:
		return least + v + 6
	}
	return least + 3*v - 18
}

// placePulses makes the pulses of a subframe. (2.13)
//
// Parameters:
//   - dst: the subframe, which contains zeros.
//   - code: the values of the subframe.
//   - m: the version of the codec.
//   - isLost: the frame is lost. The function then uses random values.
func (c *channel) placePulses(dst *[subframe]int16, code *codes, m *mode, isLost bool) {
	if isLost {
		code.positions = c.nextRandom() & (1<<m.positionBits - 1)
		code.signs = c.nextRandom()
	}
	positions := code.positions
	for i := range m.pulses {
		at := 0
		if i < m.pulses-1 {
			at = i + int(m.track[positions&(1<<m.trackBits-1)])
			positions >>= m.trackBits
		} else {
			at = int(m.lastTrack[positions])
		}
		if code.signs>>i&1 != 0 {
			dst[at] += 1<<13 - 1
		} else {
			dst[at] -= 1 << 13
		}
	}
}

// readGains calculates the gains of the two parts of the excitation.
//
// Parameters:
//   - pulses: the pulses.
//   - code: the values of the subframe.
//   - m: the version of the codec.
//   - isLost: the frame is lost.
func (c *channel) readGains(pulses *[subframe]int16, code *codes, m *mode, isLost bool) {
	last := c.pitchGains[0]
	copy(c.pitchGains[1:], c.pitchGains[:])
	c.pulseGains[1] = c.pulseGains[0]
	energy := int32(0)
	if isLost {
		c.pitchGains[0] = int16(29491 * int32(last) >> 15)
		c.pulseGains[0] = int16(2007 * int32(c.pulseGains[0]) >> 11)
		sum := int32(0)
		for _, v := range &c.energies {
			sum += int32(v)
		}
		energy = max(sum>>2, -10<<10) - 4<<10
	} else {
		first, second := m.first[code.first], m.second[code.second]
		c.pitchGains[0] = first[0] + second[0]
		factor := int32(first[1]) + int32(second[1])
		if m.isAnnexD {
			factor = max(factor, 1024) >> 1
		}
		c.pulseGains[0] = c.predictGain(factor, pulses)
		energy = 6165 * (log2(factor)>>2 - 13<<13) >> 13
	}
	copy(c.energies[1:], c.energies[:])
	c.energies[0] = int16(energy)
}

// predictGain returns the gain of the pulses. The energies of the last pulses give a prediction, and the data has its error.
//
// Parameters:
//   - factor: the error of the prediction.
//   - pulses: the pulses.
func (c *channel) predictGain(factor int32, pulses *[subframe]int16) int16 {
	const mean = 1018156 // This is the mean energy in decibels, and an offset for the units. (7.13)
	energy := int32(mean << 10)
	for i, v := range &c.energies {
		energy += int32(v) * energyWeights[i]
	}
	gain := float64(factor) * libm.Exp10(float64(energy)/(20<<23)) / math.Sqrt(float64(dot(pulses[:], pulses[:])))
	return int16(int32(gain) >> 12)
}

// synthesize makes the speech of a subframe from the excitation.
//
// Parameters:
//   - speech: the result, with order samples before the subframe.
//   - excitation: the excitation.
//   - pulses: the part of the excitation that contains the pulses.
//   - lpc: the coefficients of the filter.
//   - m: the version of the codec.
func (c *channel) synthesize(speech *[order + subframe]int16, excitation []int16, pulses *[subframe]int16, lpc []int16, m *mode) {
	copy(speech[:], c.speech[:])
	rounding := celp.Rounding{Add: 0x800, Strict: true}
	isGood := celp.SynthesizeInt16(speech[:], excitation, lpc, rounding)
	if !isGood {
		for i := range c.excitation {
			c.excitation[i] >>= 2
		}
	}
	if m.isAnnexD {
		c.classify()
		var spreadOut [subframe]int16
		spread(&spreadOut, excitation, pulses, &shapes[c.voice], int32(c.pulseGains[0]))
		excitation = spreadOut[:]
	}
	if !isGood || m.isAnnexD {
		rounding.Strict = false
		celp.SynthesizeInt16(speech[:], excitation, lpc, rounding)
	}
	copy(c.speech[:], speech[subframe:])
}

// These are the values of the field voice.
const (
	noVoice = iota
	unclearVoice
	clearVoice
)

// classify finds the strength of the voice for annex D.
func (c *channel) classify() {
	if c.pulseGains[0]>>1 > c.pulseGains[1] {
		c.onset = 2
	} else {
		c.onset = max(c.onset-1, 0)
	}
	const low, high = 9830, 14745 // These are 0.6 and 0.9.
	voice := unclearVoice
	if c.pitchGains[0] >= high {
		voice = clearVoice
	} else if c.pitchGains[0] <= low {
		voice = noVoice
	}
	count := 0
	for _, v := range &c.pitchGains {
		if v < low {
			count++
		}
	}
	switch {
	case c.onset != 0:
		voice = min(voice+1, clearVoice)
	case count > 2:
		voice = noVoice
	case voice > c.voice+1:
		voice--
	}
	c.voice = voice
}

// spread changes the shape of the pulses in an excitation. Without a clear voice, separate pulses are an unwanted sound.
//
// Parameters:
//   - dst: the result.
//   - excitation: the excitation.
//   - pulses: the pulses.
//   - shape: the shape of one pulse. It continues at the start of the subframe.
//   - gain: the gain of the pulses.
func spread(dst *[subframe]int16, excitation []int16, pulses, shape *[subframe]int16, gain int32) {
	var changed [subframe]int16
	for i, v := range pulses {
		if v == 0 {
			continue
		}
		for k, s := range shape {
			changed[(i+k)%subframe] += int16(int32(v) * int32(s) >> 15)
		}
	}
	scale := func(v int16) int16 { return int16((gain*int32(v) + 0x2000) >> 14) }
	for i, v := range excitation {
		dst[i] = v - scale(pulses[i]) + scale(changed[i])
	}
}

// repeatPitch makes a part of the excitation from the excitation before it.
//
// Parameters:
//   - signal: the excitation.
//   - at: the position of the subframe.
//   - lag: the lag. Its unit is 1/3 sample.
func repeatPitch(signal []int16, at, lag int) {
	interpolate(signal[at:at+subframe], signal, at-lag/3, lagFilter[:], 6, lag%3*2)
}

// interpolate reads a signal between two samples.
//
// Parameters:
//   - dst: the result. It can be a part of the signal.
//   - signal: the signal.
//   - from: the position of the source.
//   - filter: the right half of the filter.
//   - steps: the number of positions in one sample.
//   - step: the position between two samples. It moves the source to the past.
func interpolate(dst, signal []int16, from int, filter []int16, steps, step int) {
	taps := (len(filter) - 1) / steps
	for n := range dst {
		sum, center := int32(1<<14), from+n
		for i := range taps {
			sum += int32(signal[center+i])*int32(filter[i*steps+step]) + int32(signal[center-1-i])*int32(filter[(i+1)*steps-step])
		}
		dst[n] = int16(sum >> 15)
	}
}

// highPass is a filter that removes the low frequencies.
type highPass struct {
	last   [2]int32 // The last results. (14.14)
	before [2]int16 // The last samples.
}

// apply filters a subframe.
//
// Parameters:
//   - dst: the result.
//   - src: the samples.
func (h *highPass) apply(dst, src []int16) {
	for i, v := range src {
		sum := int32(int64(h.last[0])*15836>>13) + int32(int64(h.last[1])*-7667>>13)
		sum += 7699 * (int32(v) - 2*int32(h.before[0]) + int32(h.before[1]))
		dst[i] = celp.ClipInt16((sum + 0x800) >> 12)
		h.last[1], h.last[0] = h.last[0], sum
		h.before[1], h.before[0] = h.before[0], v
	}
}

// dot returns the sum of the products of two blocks, limited to the range of a 32-bit number.
//
// Parameters:
//   - a, b: the blocks. The function uses len(a) numbers.
func dot(a, b []int16) int32 { return celp.ClipInt32(celp.DotInt16(a, b)) }

// log2 returns the logarithm of a number to the base 2, multiplied by 32768.
//
// Parameters:
//   - v: the number.
func log2(v int32) int32 {
	power := celp.Log2(v)
	fraction := uint32(v) << (31 - power)
	i, rest := fraction>>26&31, int32(fraction>>11&0x7fff)
	low, high := int32(logarithms[i]), int32(logarithms[i+1])
	return int32(power)<<15 + low + rest*(high-low)>>15
}
