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

// Ported to Go from libavcodec/g723_1dec.c, libavcodec/g723_1.c and libavcodec/g723_1_parser.c in FFmpeg 9.1.

// Package g723 contains the decoder and the parser for G.723.1, a speech codec for telephone calls on the Internet.
//
// A frame has 240 samples in four subframes. It has 24 bytes (6.3 kbit/s), 20 bytes (5.3 kbit/s), or less bytes if nobody speaks.
// All calculations use integers, and some of them limit the result to the range of the number.
package g723

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/celp"
)

const (
	id           = avcodec.ID("g723_1")
	subframes    = 4
	subframe     = 60
	frameSamples = subframes * subframe
	order        = 10
	shortestLag  = 18
	longestLag   = shortestLag + 127
	mostChannels = 2

	noiseSeed  = 12345
	maxErasure = 3 // After this number of incorrect frames, the decoder makes silence.
)

// frameSizes has the number of bytes in a frame for each kind of frame.
var frameSizes = [4]int{24, 20, 4, 1}

func init() {
	audiodec.Register(audiodec.Codec{Name: string(id), LongName: "G.723.1", Options: []string{"postfilter"}, New: newDecoder})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: string(id), Codecs: []avcodec.ID{id}, New: func() avcodec.FrameParser { return &parser{} },
	})
}

// parser finds the frames of a stream.
type parser struct{ avcodec.Combiner }

// Parse implements [avcodec.FrameParser].
func (p *parser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	frame, used = p.Split(parent, data, func(data []byte) int {
		if len(data) == 0 {
			return avcodec.NotFound
		}
		return frameSizes[data[0]&3] * max(1, stream.Layout.Channels)
	})
	if frame != nil {
		parent.Duration = frameSamples
	}
	return frame, used
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	hasFilter bool // The decoder uses the filters that hide the noise of the codec.
	channels  []channel
}

// channel is the state of one channel.
type channel struct {
	fields
	lastKind frameKind
	erased   int // The number of incorrect frames, up to maxErasure.

	lastSpectrum, noiseSpectrum spectrum
	history                     [longestLag]int16 // The last samples of the excitation.
	excitation                  [longestLag + frameSamples]int16

	// The sound of the frame, with the last samples before it. Some functions use it for the excitation.
	audio  [order + longestLag + frameSamples]int16
	speech [order]int16 // The last samples of the last frame.

	random, noiseRandom int32
	repeatLag           int   // The lag for an incorrect frame, or zero if the voice has no pitch.
	repeatGain          int32 // The volume for an incorrect frame.
	frameEnergy         int32 // The energy of the last frame.
	noiseGain           int32
	postfilter
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16Planar), hasFilter: options.Bool("postfilter", true)}
	if d.Channels() < 1 || d.Channels() > mostChannels {
		return nil, fmt.Errorf("G.723.1 with %d channels is not supported: %w", d.Channels(), audiodec.ErrChannels)
	}
	d.channels = make([]channel, d.Channels())
	for i := range d.channels {
		c := &d.channels[i]
		c.gain = 1 << 12
		c.lastSpectrum, c.noiseSpectrum = meanSpectrum, meanSpectrum
		c.noiseRandom, c.lastKind = noiseSeed, noiseFrame
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc].
func (d *decoder) frame(data []byte) (int, error) {
	used := frameSizes[data[0]&3] * len(d.channels)
	if len(data) < used {
		return len(data), nil // FFmpeg ignores these bytes.
	}
	planes := audiodec.Planes[int16](d.NewFrame(frameSamples))
	size, isBad := len(data)/len(d.channels), false
	for i := range d.channels {
		c := &d.channels[i]
		if !c.read(data[i*size : (i+1)*size]) {
			isBad = true
			if c.kind = c.lastKind; c.kind != speechFrame {
				c.kind = emptyFrame
			}
		}
		c.decode(planes[i], isBad, d.hasFilter)
	}
	return used, nil
}

// decode makes the samples of a frame.
//
// Parameters:
//   - dst: the samples.
//   - isBad: the frame has an error.
//   - hasFilter: refer to [decoder].
func (c *channel) decode(dst []int16, isBad, hasFilter bool) {
	var filters [subframes]spectrum
	audio := c.audio[order:]
	if c.kind == speechFrame {
		present := c.fields.spectrum(&c.lastSpectrum, isBad)
		filters = present.interpolate(&c.lastSpectrum)
		c.lastSpectrum = present
		if !isBad {
			c.erased = 0
		} else if c.erased != maxErasure {
			c.erased++
		}
		copy(c.excitation[:], c.history[:])
		switch c.erased {
		case 0:
			c.excite()
			if hasFilter {
				c.emphasizePitch(audio)
			} else {
				audio = c.excitation[longestLag:]
			}
			copy(c.history[:], c.excitation[frameSamples:])
		case maxErasure:
			c.repeatGain = (c.repeatGain*3 + 2) >> 2
			clear(c.excitation[:])
			clear(c.history[:])
			clear(audio[:frameSamples])
		default:
			c.repeatGain = (c.repeatGain*3 + 2) >> 2
			c.repeat(audio)
			copy(c.history[:], audio[frameSamples-longestLag:])
		}
		c.noiseRandom = noiseSeed
	} else {
		c.setNoise()
		c.makeNoise()
		filters = c.noiseSpectrum.interpolate(&c.lastSpectrum)
		c.lastSpectrum = c.noiseSpectrum
	}
	c.lastKind = c.kind

	copy(c.audio[:order], c.speech[:])
	for i := range subframes {
		at := i * subframe
		celp.SynthesizeInt16(c.audio[at:], audio[at:at+subframe], filters[i][:], celp.Rounding{Add: 1 << 12, Shift: 1})
	}
	copy(c.speech[:], c.audio[frameSamples:])
	if hasFilter {
		c.postfilter.apply(dst, c.audio[:order+frameSamples], &filters)
		return
	}
	for i, v := range c.audio[order : order+frameSamples] {
		dst[i] = celp.ClipInt16(2 * int32(v))
	}
}

// excite makes the excitation of a frame with speech.
func (c *channel) excite() {
	c.repeatGain = int32(pulseGains[(c.subframes[2].gain+c.subframes[3].gain)>>1])
	for i := range subframes {
		out := c.excitation[longestLag+i*subframe:][:subframe]
		c.placePulses(out, i)
		var past [subframe]int16
		c.repeatPitch(past[:], c.excitation[i*subframe:], i)
		for j, v := range out {
			out[j] = celp.ClipInt16(int32(celp.ClipInt16(int32(v)*2)) + int32(past[j]))
		}
	}
	c.classify()
}

// placePulses makes the pulses of a subframe.
//
// Parameters:
//   - dst: the subframe.
//   - index: the index of the subframe.
func (c *channel) placePulses(dst []int16, index int) {
	clear(dst)
	f, lag := &c.subframes[index], c.lags[index>>1]
	gain := pulseGains[f.gain]
	if !c.isLowRate {
		if f.positions >= positionLimits[index] {
			return
		}
		row, code := mostPulses-pulseCounts[index], f.positions
		for i := 0; i < subframe/2 && row < mostPulses; i++ {
			// The code tells the number of the present combination in all combinations of positions.
			if t := combinations[row][i]; code >= t {
				code -= t
				continue
			}
			row++
			if dst[f.offset+2*i] = gain; f.signs>>(mostPulses-row)&1 != 0 {
				dst[f.offset+2*i] = -gain
			}
		}
		if f.isTrain {
			pulses := [subframe]int16(dst)
			for start := lag; start < subframe; start += lag {
				for i, v := range pulses[:subframe-start] {
					dst[start+i] += v
				}
			}
		}
		return
	}
	for i := range 4 {
		at := int(f.positions>>(3*i)&7)<<3 + f.offset + 2*i
		if at >= subframe {
			continue
		}
		if dst[at] = -gain; f.signs>>i&1 != 0 {
			dst[at] = gain
		}
	}
	if lag += int(pitchPairs[2*f.pitchGain]) + f.lagOffset - 1; lag < subframe-2 {
		factor := int32(pitchPairs[2*f.pitchGain+1])
		for i := lag; i < subframe; i++ {
			dst[i] += int16(factor * int32(dst[i-lag]) >> 15)
		}
	}
}

// repeatPitch makes the part of the excitation that comes from the excitation before it.
//
// Parameters:
//   - dst: the subframe.
//   - past: the last longestLag samples of the excitation. It can be the same memory as dst.
//   - index: the index of the subframe.
func (c *channel) repeatPitch(dst, past []int16, index int) {
	const taps = 5
	f, pitch := &c.subframes[index], c.lags[index>>1]
	lag := pitch + f.lagOffset - 1
	var signal [subframe + taps - 1]int16
	source := past[longestLag-taps/2-lag : longestLag]
	copy(signal[:2], source)
	for i := range signal[2:] {
		signal[2+i] = source[2+i%lag]
	}
	weights := pitchGains170[f.pitchGain*20:]
	if !c.isLowRate && pitch < subframe-2 {
		weights = pitchGains85[f.pitchGain*20:]
	}
	weights = weights[:taps]
	for i := range dst[:subframe] {
		sum := int32(celp.DotInt16(weights, signal[i:]))
		dst[i] = int16(addTwice(1<<15, add(sum, sum)) >> 16)
	}
}

// classify finds the pitch for the case that the next frame is incorrect. It also keeps the energy for the case that the next
// frame has only noise.
func (c *channel) classify() {
	c.repeatLag = 0
	signal := c.audio[order:]
	c.noiseGain = int32(normalize(signal, c.excitation[:]))
	const at, size = longestLag + 2*subframe, 2 * subframe
	block := signal[at : at+size]
	lag, similarity := findPitch(signal, at, size, c.lags[1], -1)
	similarity = add(similarity, 1<<15) >> 16
	c.frameEnergy = add(energy(block), 1<<15) >> 16
	if similarity <= 0 {
		return
	}
	best := add(energy(signal[at-lag:at-lag+size]), 1<<15) >> 16
	if best*c.frameEnergy>>3 < similarity*similarity {
		c.repeatLag = lag
	}
}

// repeat makes the excitation for an incorrect frame.
//
// Parameters:
//   - dst: the excitation.
func (c *channel) repeat(dst []int16) {
	dst = dst[:frameSamples]
	if lag := c.repeatLag; lag != 0 {
		for i := range dst[:lag] {
			dst[i] = int16(int32(c.excitation[longestLag+i-lag]) * 3 >> 2)
		}
		for i := lag; i < len(dst); i++ {
			dst[i] = dst[i-lag]
		}
		return
	}
	for i := range dst {
		c.random = int32(int16(c.random*521 + 259))
		dst[i] = int16(c.repeatGain * c.random >> 15)
	}
	clear(c.excitation[:])
}

// These functions limit each result to the range of a 32-bit number.

// add returns the sum of two numbers.
//
// Parameters:
//   - a, b: the numbers.
func add(a, b int32) int32 { return celp.ClipInt32(int64(a) + int64(b)) }

// addTwice adds a number two times.
//
// Parameters:
//   - a: the first number.
//   - b: the number that is added.
func addTwice(a, b int32) int32 { return add(a, add(b, b)) }

// dot returns the sum of the products of two blocks, multiplied by 2.
//
// Parameters:
//   - a, b: the blocks. The function uses len(a) numbers.
func dot(a, b []int16) int32 {
	sum := int32(celp.DotInt16(a, b))
	return add(sum, sum)
}

// energy returns the energy of a block, multiplied by 2.
//
// Parameters:
//   - a: the block.
func energy(a []int16) int32 { return dot(a, a) }

// halfRoot returns the square root of v/2 as an even number.
//
// Parameters:
//   - v: the number.
func halfRoot(v int32) int16 { return int16(uint32(math.Sqrt(float64(uint32(v)<<1)))>>1) &^ 1 }

// normalize changes the volume of a block so that its largest sample has 12 bits. It returns the number of bits of the change.
//
// Parameters:
//   - dst: the result.
//   - src: the block.
func normalize(dst, src []int16) int {
	all := int32(0)
	for _, v := range src {
		all |= max(int32(v), -int32(v))
	}
	shift := max(14-celp.Log2(all), 0)
	for i, v := range src {
		dst[i] = int16(int32(v) << shift >> 3)
	}
	return shift - 3
}

// findPitch finds the lag for which a block is most similar to the signal around it. It returns zero if there is none.
//
// Parameters:
//   - signal: the signal.
//   - at, size: the position and the size of the block.
//   - lag: the approximate lag.
//   - direction: 1 to compare with the samples after the block, or -1 for those before it.
func findPitch(signal []int16, at, size, lag, direction int) (best int, similarity int32) {
	lag = min(longestLag-3, lag)
	last := lag + 3
	if direction > 0 {
		last = min(frameSamples+longestLag-at-size, last)
	}
	block := signal[at : at+size]
	for i := lag - 3; i <= last; i++ {
		if v := dot(block, signal[at+direction*i:]); v > similarity {
			best, similarity = i, v
		}
	}
	return best, similarity
}
