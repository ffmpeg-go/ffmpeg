// Monkey's Audio lossless audio decoder
// Copyright (c) 2007 Benjamin Zores <ben@geexbox.org>
//  based upon libdemac from Dave Chapman.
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

// Ported to Go from libavcodec/apedec.c in FFmpeg 9.1.

package ape

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the first versions with a different format.
const (
	versionRice      = 3860 // The parameter of a Rice code depends on all codes before it.
	versionLongCodes = 3881 // A long Rice code changes the parameter.
	versionRange     = 3900 // The stream has a range coder.
	versionSplit     = 3910 // A long number has two parts.
	versionJoined    = 3930 // The codes of the two channels alternate.
	versionTwoStages = 3950 // The predictor uses the other channel.
	versionAverage   = 3980 // The steps of the filters depend on the average of the samples.
	versionPivot     = 3990 // The limits of the codes are not powers of two.
)

// largestParameter is the largest parameter of a Rice code.
const largestParameter = 24

// riceState finds the parameter of a Rice code from the numbers before it.
type riceState struct {
	k   uint32
	sum uint32
}

// lowerLimit returns the sum below which the parameter becomes smaller.
func (s *riceState) lowerLimit() uint32 {
	if s.k == 0 {
		return 0
	}
	return 1 << (s.k + 4)
}

// adjust changes the parameter after a change of the sum.
func (s *riceState) adjust() {
	if s.sum < s.lowerLimit() {
		s.k--
	} else if s.sum >= 1<<(s.k+5) && s.k < largestParameter {
		s.k++
	}
}

// update adds a number.
//
// Parameters:
//   - v: the number.
func (s *riceState) update(v uint32) {
	s.sum += (v+1)/2 - (s.sum+16)>>5
	s.adjust()
}

// signed converts a number from the stream to a signed number: 0, 1, -1, 2, -2 and so on.
//
// Parameters:
//   - v: the number.
func signed(v uint32) int32 {
	if v&1 != 0 {
		return int32(v>>1) + 1
	}
	return -int32(v >> 1)
}

// entropyDecoder reads the codes of a packet.
type entropyDecoder struct {
	version int
	states  [2]riceState
	bits    bitio.Reader // The codes of the versions before versionRange.
	coder   rangeDecoder // The codes of the other versions.
	failed  bool
}

// startBits prepares the reader for the versions before versionRange.
//
// Parameters:
//   - data: the codes.
//   - offset: the number of bits before the first code.
func (e *entropyDecoder) startBits(data []byte, offset int) {
	e.bits = bitio.NewReader(data)
	e.bits.Skip(offset)
}

// start sets the initial state for a packet.
//
// Parameters:
//   - version: the version of the stream.
//   - data: the codes for a version with a range coder.
func (e *entropyDecoder) start(version int, data []byte) {
	const firstParameter = 10
	first := riceState{k: firstParameter, sum: 16 << firstParameter}
	e.version, e.states, e.failed = version, [2]riceState{first, first}, false
	if version >= versionRange {
		e.coder = rangeDecoder{data: data, position: 1} // The first byte has no function.
		e.coder.start()
	}
}

// read reads the codes of a frame. The result is false if there is an error.
//
// Parameters:
//   - channels: the function fills one or two channels.
func (e *entropyDecoder) read(channels [][]int32) bool {
	e.failed = false
	e.coder.failed = false
	if e.version < versionJoined {
		for ch, dst := range channels {
			state := &e.states[ch]
			if ch > 0 && e.version >= versionRange {
				e.coder.restart()
			}
			switch {
			case e.version < versionRice:
				clear(dst)
				e.readArray(dst, state)
			case e.version < versionRange:
				for i := range dst {
					dst[i] = e.readRice(state)
				}
			default:
				for i := range dst {
					dst[i] = e.readRange(state)
				}
			}
		}
		return !e.failed && !e.coder.failed
	}
	read := e.readRange
	if e.version >= versionPivot {
		read = e.readPivot
	}
	for i := range channels[0] {
		for ch := range channels {
			channels[ch][i] = read(&e.states[ch])
		}
	}
	return !e.failed && !e.coder.failed
}

// zeros reads the zeros before the next one, and the one.
func (e *entropyDecoder) zeros() uint32 {
	left := max(e.bits.Left(), 0)
	for count := 0; count < left; count += 32 {
		if n := bits.LeadingZeros32(e.bits.Peek(32)); n < 32 {
			e.bits.Skip(n + 1)
			return uint32(count + n)
		}
		e.bits.Skip(32)
	}
	return uint32(left)
}

// readArray reads all codes of a channel for the versions before versionRice.
//
// Parameters:
//   - dst: the function fills it.
//   - state: the state of the channel.
func (e *entropyDecoder) readArray(dst []int32, state *riceState) {
	const (
		firstCount = 5  // The number of codes with the same parameter at the start.
		history    = 64 // The parameter depends on this number of codes.
	)
	read := func(k uint32) int32 { return int32(e.zeros()<<k | e.bits.Bits(int(k))) }
	state.sum = 0
	add := func(i int, k uint32) {
		dst[i] = read(k)
		state.sum += uint32(dst[i])
	}
	for i := range min(len(dst), firstCount) {
		add(i, 10)
	}
	if len(dst) > firstCount {
		state.k = uint32(bits.Len32(state.sum / 10))
		for i := firstCount; i < min(len(dst), history); i++ {
			if state.k >= largestParameter {
				return
			}
			add(i, state.k)
			state.k = uint32(bits.Len32(state.sum / uint32((i+1)*2)))
		}
		if state.k >= largestParameter {
			return
		}
	}
	if len(dst) > history {
		state.k = uint32(bits.Len32(state.sum >> 7))
		high, low := uint32(1)<<(state.k+7), uint32(0)
		if state.k > 0 {
			low = high >> 1
		}
		for i := history; i < len(dst); i++ {
			if e.bits.Left() < 1 {
				e.failed = true
				return
			}
			dst[i] = read(state.k)
			state.sum += uint32(dst[i]) - uint32(dst[i-history])
			for state.sum < low {
				state.k--
				high >>= 1
				if low >>= 1; state.k == 0 {
					low = 0
				}
			}
			for state.sum >= high {
				if state.k++; state.k > largestParameter {
					return
				}
				high <<= 1
				if low <<= 1; low == 0 {
					low = 128
				}
			}
		}
	}
	for i, v := range dst {
		if v&1 != 0 {
			dst[i] = v>>1 + 1
		} else {
			dst[i] = -(v >> 1)
		}
	}
}

// readRice reads a code for the versions before versionRange.
//
// Parameters:
//   - state: the state of the channel.
func (e *entropyDecoder) readRice(state *riceState) int32 {
	const (
		longCode      = 16
		mostParameter = 25
	)
	high := e.zeros()
	if e.version >= versionLongCodes {
		state.k += high / longCode * 4
		high %= longCode
	}
	if state.k > mostParameter {
		e.failed = true
		return 0
	}
	v := high<<state.k + e.bits.Bits(int(state.k))
	state.sum += v - (state.sum+8)>>4
	state.adjust()
	return signed(v)
}

// readRange reads a code for the versions from versionRange to versionPivot.
//
// Parameters:
//   - state: the state of the channel.
func (e *entropyDecoder) readRange(state *riceState) int32 {
	const (
		mostBits    = 16 // The largest number of bits that the range coder can read at once.
		mostBitsOld = 23
	)
	high := e.coder.symbol(&limitsOld)
	k := int(max(state.k, 1) - 1)
	if high == escape {
		k, high = int(e.coder.bits(5)), 0
	}
	var v uint32
	switch {
	case k <= mostBits, e.version < versionSplit && k <= mostBitsOld:
		v = e.coder.bits(k)
	case e.version < versionSplit:
		e.failed = true
		return 0
	default:
		v = e.coder.bits(mostBits)
		v |= e.coder.bits(k-mostBits) << mostBits
	}
	v += high << k
	state.update(v)
	return signed(v)
}

// readPivot reads a code for versionPivot and later versions.
//
// Parameters:
//   - state: the state of the channel.
func (e *entropyDecoder) readPivot(state *riceState) int32 {
	const mostBits = 16
	c := &e.coder
	pivot := max(state.sum>>5, 1)
	high := c.symbol(&limitsNew)
	if high == escape {
		high = c.bits(mostBits) << mostBits
		high |= c.bits(mostBits)
	}
	var v uint32
	if size := bits.Len32(pivot); size <= mostBits {
		v = c.number(pivot)
	} else {
		low := size - mostBits
		v = c.number(pivot>>low+1) << low
		v += c.number(1 << low)
	}
	v += high * pivot
	state.update(v)
	return signed(v)
}

// rangeDecoder is the range coder of Monkey's Audio.
type rangeDecoder struct {
	data      []byte
	position  int // The index of the next byte.
	low, size uint32
	unit      uint32 // The size of one step of the present interval.
	buffer    uint32
	failed    bool
}

// extraBits is the number of bits of the first byte that the decoder uses.
const extraBits = 7

// start reads the first byte.
func (d *rangeDecoder) start() {
	d.buffer = 0
	if d.position < len(d.data) {
		d.buffer = uint32(d.data[d.position])
	}
	d.position++
	d.low, d.size = d.buffer>>(8-extraBits), 1<<extraBits
}

// restart prepares the decoder for the codes of the second channel. The last byte of the first channel is also the first byte of
// the second one.
func (d *rangeDecoder) restart() {
	d.normalize()
	d.position--
	d.start()
}

// normalize reads bytes until the interval is sufficiently large.
func (d *rangeDecoder) normalize() {
	const smallest = 1 << 23
	for d.size <= smallest {
		d.buffer <<= 8
		if d.position < len(d.data) {
			d.buffer += uint32(d.data[d.position])
			d.position++
		} else {
			d.failed = true
		}
		d.low = d.low<<8 | d.buffer>>1&0xFF
		d.size <<= 8
	}
}

// update removes the part of the interval before a symbol.
//
// Parameters:
//   - width: the probability of the symbol.
//   - start: the sum of the probabilities before the symbol.
func (d *rangeDecoder) update(width, start uint32) {
	d.low -= d.unit * start
	d.size = d.unit * width
}

// bits reads a number whose values have the same probability.
//
// Parameters:
//   - n: the number of bits.
func (d *rangeDecoder) bits(n int) uint32 {
	d.normalize()
	d.unit = d.size >> n
	v := d.low / d.unit
	d.update(1, v)
	return v
}

// number reads a number whose values have the same probability.
//
// Parameters:
//   - count: the number of different values.
func (d *rangeDecoder) number(count uint32) uint32 {
	d.normalize()
	d.unit = d.size / count
	v := d.low / d.unit
	d.update(1, v)
	return v
}

// escape is the symbol that tells that a longer number follows.
const escape = 63

// symbol reads the first part of a code.
//
// Parameters:
//   - limits: the sums of the probabilities. The symbols after them have the same probability.
func (d *rangeDecoder) symbol(limits *[22]uint32) uint32 {
	const total = 1 << 16
	d.normalize()
	d.unit = d.size / total
	v := d.low / d.unit
	if v >= limits[len(limits)-1] {
		d.update(1, v)
		if v >= total {
			d.failed = true
		}
		return v - total + 1 + escape
	}
	i := 0
	for limits[i+1] <= v {
		i++
	}
	d.update(limits[i+1]-limits[i], limits[i])
	return uint32(i)
}

// These are the sums of the probabilities of the symbols for the versions before versionPivot, and for the other versions.
var (
	limitsOld = [22]uint32{
		0, 14824, 28224, 39348, 47855, 53994, 58171, 60926, 62682, 63786, 64463, 64878, 65126, 65276, 65365, 65419, 65450, 65469,
		65480, 65487, 65491, 65493,
	}
	limitsNew = [22]uint32{
		0, 19578, 36160, 48417, 56323, 60899, 63265, 64435, 64971, 65232, 65351, 65416, 65447, 65466, 65476, 65482, 65485, 65488,
		65490, 65491, 65492, 65493,
	}
)
