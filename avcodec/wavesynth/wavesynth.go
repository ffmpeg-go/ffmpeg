// Wavesynth pseudo-codec
// Copyright (c) 2011 Nicolas George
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

// Ported to Go from libavcodec/ffwavesynth.c in FFmpeg 9.1.

// Package wavesynth contains a decoder that makes sine waves and pink noise. It is for tests. The header of the stream describes
// the sounds, and a packet selects a time.
package wavesynth

import (
	"encoding/binary"
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	mostChannels = 32
	packetSize   = 12
	sineBits     = 14
	pinkSize     = 128 // The number of samples of noise that the decoder makes at a time.
	pinkOctaves  = 7

	kindSine  = 'S' | 'I'<<8 | 'N'<<16 | 'E'<<24
	kindNoise = 'N' | 'O'<<8 | 'I'<<16 | 'S'<<24
	sameAs    = 1 << 31 // This flag in a phase tells that the other bits are the number of an interval.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "wavesynth", LongName: "Wave synthesis pseudo-codec", New: newDecoder})
}

// generator is a generator for random numbers.
type generator uint32

const (
	generatorFactor = 1284865837
	generatorStep   = 4150755663
)

// next returns the next number.
func (g *generator) next() int32 {
	*g = *g*generatorFactor + generatorStep
	return int32(*g)
}

// skip ignores numbers.
//
// Parameters:
//   - count: how many numbers the function ignores. The generator starts again after all 32-bit numbers, thus a negative number
//     moves it back.
func (g *generator) skip(count uint32) {
	factor, step := generator(generatorFactor), generator(generatorStep)
	for ; count > 0; count >>= 1 {
		if count&1 != 0 {
			*g = *g*factor + step
		}
		// These are the values for two times as many numbers.
		step *= factor + 1
		factor *= factor
	}
}

// wave contains the values of a sound at one time. All values are fractions in 64 bits.
type wave struct{ phase, frequency, amplitude uint64 }

// interval is a sound with a start and an end.
type interval struct {
	start, end int64
	isNoise    bool
	channels   uint32 // The mask of the channels.

	first         wave   // The values at the start.
	frequencyStep uint64 // The change of the frequency after each sample.
	amplitudeStep uint64 // The change of the amplitude after each sample.
	present       wave
}

// at returns the values of the sound at a time.
//
// Parameters:
//   - time: the number of the sample.
func (v *interval) at(time int64) wave {
	distance := uint64(time - v.start)
	// This is distance*(distance-1)/2 without an overflow.
	pairs := distance >> 1 * (distance - 1)
	if distance&1 != 0 {
		pairs = distance * ((distance - 1) >> 1)
	}
	return wave{
		phase:     v.first.phase + distance*v.first.frequency + pairs*v.frequencyStep,
		frequency: v.first.frequency + distance*v.frequencyStep,
		amplitude: v.first.amplitude + distance*v.amplitudeStep,
	}
}

// sines returns a table with one period of a sine wave.
var sines = sync.OnceValue(func() *[1 << sineBits]int32 {
	table := new([1 << sineBits]int32)
	for i := range table {
		table[i] = int32(math.Floor(32767 * libm.Sin(2*math.Pi*float64(i)/(1<<sineBits))))
	}
	return table
})

// decoder is the decoder.
type decoder struct {
	audiodec.Base
	time      int64 // The number of the next sample.
	intervals []interval
	active    []*interval
	next      int // The number of the next interval that is not active.
	dither    generator

	hasNoise  bool
	random    generator // The generator for the noise.
	noise     [pinkSize]int32
	noiseUsed int // The number of samples in the noise that the decoder used.
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{
		Base:   audiodec.NewBase(stream, avutil.SampleS16),
		dither: 'D' | 'I'<<8 | 'T'<<16 | 'H'<<24, random: 'P' | 'I'<<8 | 'N'<<16 | 'K'<<24, noiseUsed: pinkSize,
	}
	if d.Channels() < 1 || d.Channels() > mostChannels {
		return nil, audiodec.ErrChannels
	}
	if err := d.readIntervals(stream.Extradata); err != nil {
		return nil, err
	}
	d.seek(0)
	return d, nil
}

// readIntervals reads the descriptions of the sounds.
//
// Parameters:
//   - data: the header of the stream.
func (d *decoder) readIntervals(data []byte) error {
	const headSize, sineSize, noiseSize = 24, 20, 8
	if len(data) < 4 {
		return audiodec.ErrHeader
	}
	count := int(binary.LittleEndian.Uint32(data))
	if data = data[4:]; count > len(data)/headSize {
		return audiodec.ErrHeader
	}
	last := int64(math.MinInt64)
	for i := range count {
		if len(data) < headSize {
			return audiodec.ErrHeader
		}
		v := interval{
			start: int64(binary.LittleEndian.Uint64(data)), end: int64(binary.LittleEndian.Uint64(data[8:])),
			channels: binary.LittleEndian.Uint32(data[20:]),
		}
		kind := binary.LittleEndian.Uint32(data[16:])
		data = data[headSize:]
		size := v.end - v.start // It is negative if the number is too large.
		if v.start < last || v.end <= v.start || size < 0 {
			return audiodec.ErrHeader
		}
		last = v.start
		var amplitudes []byte
		switch {
		case kind == kindSine && len(data) >= sineSize && d.Stream.SampleRate > 0:
			amplitudes = data[8:]
			rate, phase := uint64(d.Stream.SampleRate)<<16, binary.LittleEndian.Uint32(data[16:])
			v.first.frequency = divide(number(data), rate)
			v.frequencyStep = uint64(int64(divide(number(data[4:]), rate)-v.first.frequency) / size)
			v.first.phase = uint64(phase) << 33
			if phase&sameAs != 0 {
				if phase &^= sameAs; int(phase) >= i {
					return audiodec.ErrHeader
				}
				v.first.phase = d.intervals[phase].at(v.start).phase
			}
			data = data[sineSize:]
		case kind == kindNoise && len(data) >= noiseSize:
			amplitudes = data
			v.isNoise, d.hasNoise = true, true
			data = data[noiseSize:]
		default:
			return audiodec.ErrHeader
		}
		v.first.amplitude = number(amplitudes) << 32
		v.amplitudeStep = uint64(int64(number(amplitudes[4:])<<32-v.first.amplitude) / size)
		d.intervals = append(d.intervals, v)
	}
	if len(data) > 0 {
		return audiodec.ErrHeader
	}
	return nil
}

// number reads a signed number with 32 bits.
//
// Parameters:
//   - data: the number is at its start.
func number(data []byte) uint64 { return uint64(int32(binary.LittleEndian.Uint32(data))) }

// divide returns a/b as a fraction in 64 bits. The result is correct if a is less than b. For the other numbers, it is the same as
// in FFmpeg.
//
// Parameters:
//   - a, b: the numbers.
func divide(a, b uint64) uint64 {
	step := 16
	if b < 1<<32 {
		step = 32
	}
	result := uint64(0)
	for range 64 / step {
		a <<= step
		result = result<<step | a/b
		a %= b
	}
	return result
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet makes the sound for a packet.
//
// Parameters:
//   - data: the packet, which has the time and the number of samples.
func (d *decoder) packet(data []byte) error {
	if len(data) != packetSize {
		return audiodec.ErrPacket
	}
	time, size := int64(binary.LittleEndian.Uint64(data)), int64(int32(binary.LittleEndian.Uint32(data[8:])))
	if time != d.time {
		d.seek(time)
	}
	channels := d.Channels()
	if size <= 0 || size*int64(channels)*2 > math.MaxInt32 {
		return audiodec.ErrPacket
	}
	dst := avutil.View[int16](d.NewFrame(int(size)).Data[0])
	for ; len(dst) >= channels; dst = dst[channels:] {
		d.start(d.time)
		samples := d.sample()
		for i, v := range samples[:channels] {
			dst[i] = int16(v >> 16)
		}
		d.time++
	}
	return nil
}

// start makes the intervals active that start at a time or before it.
//
// Parameters:
//   - time: the number of the sample.
func (d *decoder) start(time int64) {
	for ; d.next < len(d.intervals) && time >= d.intervals[d.next].start; d.next++ {
		if v := &d.intervals[d.next]; time < v.end {
			v.present = v.at(time)
			d.active = append(d.active, v)
		}
	}
}

// seek goes to a different time.
//
// Parameters:
//   - time: the number of the next sample.
func (d *decoder) seek(time int64) {
	d.active, d.next = d.active[:0], 0
	d.start(time)
	d.dither.skip(uint32(time) - uint32(d.time))
	if d.hasNoise {
		last, next := (d.time+pinkSize-1)&^(pinkSize-1), time&^(pinkSize-1)
		d.random.skip(uint32(next-last) * 2)
		if d.noiseUsed = pinkSize; next != time {
			d.makeNoise()
			d.noiseUsed = int(time - next)
		}
	}
	d.time = time
}

// makeNoise makes pink noise. It is the sum of white noises. Each of them changes half as frequently as the one before it. This is
// the Voss-McCartney algorithm.
func (d *decoder) makeNoise() {
	var octaves [pinkOctaves]int32
	sum := int32(0)
	for i := range d.noise {
		for j := range min(bits.TrailingZeros(uint(i)), pinkOctaves) {
			sum -= octaves[j]
			octaves[j] = d.random.next() >> 3
			sum += octaves[j]
		}
		d.noise[i] = sum + d.random.next()>>3
	}
	d.random.next() // Each call uses two numbers for each sample.
}

// sample returns the next sample of each channel, with 16 fraction bits.
func (d *decoder) sample() (samples [mostChannels]int32) {
	noise := int32(0)
	if d.hasNoise {
		if d.noiseUsed == pinkSize {
			d.makeNoise()
			d.noiseUsed = 0
		}
		noise = d.noise[d.noiseUsed] >> 16
		d.noiseUsed++
	}
	active, all := d.active[:0], uint32(0)
	for _, v := range d.active {
		if d.time >= v.end {
			continue
		}
		active = append(active, v)
		value := noise
		if !v.isNoise {
			value = sines()[v.present.phase>>(64-sineBits)]
			v.present.phase += v.present.frequency
			v.present.frequency += v.frequencyStep
		}
		value *= int32(v.present.amplitude >> 32)
		v.present.amplitude += v.amplitudeStep
		all |= v.channels
		add(&samples, v.channels, value)
	}
	d.active = active
	add(&samples, all, d.dither.next()>>16)
	return samples
}

// add adds a value to some of the channels.
//
// Parameters:
//   - samples: the function changes them.
//   - mask: the mask of the channels.
//   - value: the value.
func add(samples *[mostChannels]int32, mask uint32, value int32) {
	for ; mask != 0; mask &= mask - 1 {
		samples[bits.TrailingZeros32(mask)] += value
	}
}
