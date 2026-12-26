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

const (
	block       = 2 * subframe
	noisePulses = 11 // The number of pulses in a block of the noise.
)

// setNoise calculates the volume and the spectrum of the noise.
func (c *channel) setNoise() {
	if c.kind == noiseFrame {
		switch code := c.noiseCode; {
		case code < 0x10:
			c.frameEnergy = code << 6
		case code < 0x20:
			c.frameEnergy = (code - 8) << 7
		default:
			c.frameEnergy = (code - 20) << 8
		}
		c.noiseSpectrum = c.fields.spectrum(&c.lastSpectrum, false)
	} else if c.lastKind == speechFrame {
		c.frameEnergy = c.estimateNoise()
	}
	if c.lastKind == speechFrame {
		c.noiseGain = c.frameEnergy
	} else {
		c.noiseGain = (c.noiseGain*7 + c.frameEnergy) >> 3
	}
}

// estimateNoise returns the volume of the noise from the energy of the last frame with speech.
func (c *channel) estimateNoise() int32 {
	const factor = 273
	// The energy has a different number of bits after the point in each frame.
	shift, energy := 16-2*int(c.noiseGain), int64(c.frameEnergy)
	if shift > 0 {
		energy = int64(celp.ClipInt32(energy << min(shift, 31)))
	} else {
		energy >>= min(-shift, 63)
	}
	x := celp.ClipInt32(energy * factor >> 16)

	bits, segment := 3, int32(0)
	switch {
	case x >= 231233:
		return 0x3f
	case x >= 18432:
		bits, segment = 4, 3
	case x >= 2048:
		segment = 1
	}
	distance := func(v int32) int32 {
		t := segment*32 + v<<segment
		return t*t - x
	}
	v := int32(1) << bits
	for step := v >> 1; step > 0; step >>= 1 {
		if distance(v) <= 0 {
			v += step
		} else {
			v -= step
		}
	}
	// One of the two nearest values is the result.
	direction := int32(1)
	y := distance(v)
	if y > 0 {
		direction = -1
	}
	result := (segment-1)*16 + v
	if distance(v+direction) >= y {
		result += direction
	}
	return result
}

// next returns a random number from 0 to limit-1.
//
// Parameters:
//   - limit: the number of possible results.
func (c *channel) next(limit int32) int32 {
	c.noiseRandom = (c.noiseRandom*521 + 259) & 0xffff
	return c.noiseRandom & 0x7fff * limit >> 15
}

// pulse is one pulse of the noise.
type pulse struct {
	at   int
	sign int32
}

// makeNoise makes the excitation for a frame of noise. It is at the start of the field audio.
func (c *channel) makeNoise() {
	c.lags = [2]int{int(c.next(21)) + 123, int(c.next(19)) + 123}
	for i, offset := range [subframes]int{1, 0, 1, 3} {
		c.subframes[i].pitchGain, c.subframes[i].lagOffset = int(c.next(50))+1, offset
	}
	pulses := c.randomPulses()

	audio := c.audio[order:]
	copy(audio, c.history[:])
	for i := range pulses {
		for j := range 2 {
			c.repeatPitch(audio[j*subframe:], audio[j*subframe:], 2*i+j)
		}
		c.addPulses(audio[:block], &pulses[i])
		copy(audio[longestLag:], audio[:block]) // The next block uses these samples as its past.
		audio = audio[block:]
	}
	copy(c.history[:], audio)
}

// randomPulses returns the pulses for the two blocks of a frame.
func (c *channel) randomPulses() (pulses [subframes / 2][noisePulses]pulse) {
	var offsets [subframes]int
	for i := range pulses {
		code := c.next(1 << 13)
		offsets[2*i], offsets[2*i+1] = int(code&1), int(code>>1&1)+subframe
		for j := range pulses[i] {
			pulses[i][j].sign = (code>>(2+j)&1*2 - 1) << 14
		}
	}
	for i, offset := range offsets {
		var free [subframe / 2]int
		for j := range free {
			free[j] = j
		}
		list := pulses[i>>1][:pulseCounts[0]]
		if i&1 != 0 {
			list = pulses[i>>1][pulseCounts[0]:]
		}
		count := len(free)
		for j := range list {
			at := c.next(int32(count))
			list[j].at = 2*free[at] + offset
			count--
			free[at] = free[count]
		}
	}
	return pulses
}

// addPulses adds the pulses to a block so that the block gets the energy of the noise.
//
// Parameters:
//   - samples: the block.
//   - pulses: the pulses.
func (c *channel) addPulses(samples []int16, pulses *[noisePulses]pulse) {
	all := int32(0)
	for _, v := range samples {
		all |= max(int32(v), -int32(v))
	}
	shift := 0
	if all != 0 {
		shift = max(celp.Log2(min(all, 0x7fff))-10, -2)
	}
	var scaled [block]int32
	sum := int64(0)
	for i, v := range samples {
		scaled[i] = int32(v) << max(-shift, 0) >> max(shift, 0)
		sum += int64(scaled[i] * scaled[i])
	}

	// The factor x of the pulses is a solution of the equation x*x + 2*b*x + e = 0.
	const inverse = 2979 // This is 2^15/11.
	b := int32(0)
	for _, p := range pulses {
		b += scaled[p.at] * p.sign
	}
	b = int32((int64(b*2)*inverse + 1<<29) >> 30)
	e := c.noiseGain * (c.noiseGain * subframe >> 5)
	if s := 2*shift + 3; s >= 0 {
		e >>= s
	} else {
		e <<= -s
	}
	e = int32(int64(celp.ClipInt32(sum<<1)-e) * inverse >> 15)
	x := -b
	if d := b*b*2 - e; d > 0 {
		root := int32(halfRoot(d))
		if x = root - b; max(root+b, -root-b) < max(x, -x) {
			x = -root - b
		}
	}
	if shift++; shift < 0 {
		x >>= -shift
	} else {
		x <<= shift
	}
	x = min(max(x, -10000), 10000)
	for _, p := range pulses {
		samples[p.at] = celp.ClipInt16(int32(samples[p.at]) + x*p.sign>>15)
	}
}
