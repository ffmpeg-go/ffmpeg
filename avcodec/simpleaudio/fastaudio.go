// MOFLEX Fast Audio decoder
// Copyright (c) 2015-2016 Florian Nouwt
// Copyright (c) 2017 Adib Surani
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavcodec/fastaudio.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

const (
	fastSamples = 256 // The number of samples in a block.
	fastPulses  = 21  // The number of pulses in a quarter of a block.
	fastWords   = 10  // The number of 32-bit words in a block.
)

// fastBits contains the number of bits for each reflection coefficient, with the last coefficient first.
var fastBits = [8]int{6, 6, 5, 5, 4, 0, 3, 3}

// fastCoefficients contains the reflection coefficients for each code.
var fastCoefficients = func() (table [8][64]float32) {
	first := append(fastRow(8, -159.5, 160), fastRow(11, -37.5, 40)...)
	first = append(append(append(first, fastRow(27, -13, 20)...), fastRow(11, 27.5, 40)...), fastRow(7, 152.5, 160)...)
	copy(table[0][:], first)
	copy(table[1][:], first)
	copy(table[2][:], append(fastRow(7, -33.5, 40), fastRow(25, -13, 20)...))
	for i := range 32 {
		table[3][i] = -table[2][31-i]
	}
	for i, row := range []struct {
		size       int
		step, base float32
	}{{16, 0.22, 0.6}, {16, 0.20, 0.3}, {8, 0.36, 0.4}, {8, 0.34, 0.2}} {
		for j := range row.size {
			table[4+i][j] = float32(float32(j)*row.step)/3 - row.base
		}
	}
	return table
}()

func init() {
	audiodec.Register(audiodec.Codec{Name: "fastaudio", LongName: "MobiClip FastAudio", New: newFast})
}

// fastRow returns a part of a table whose values increase by a constant.
//
// Parameters:
//   - n: the number of values.
//   - start: the first value, multiplied by scale.
//   - scale: the factor.
func fastRow(n int, start, scale float32) []float32 {
	row := make([]float32, n)
	for i := range row {
		row[i] = (float32(i) + start) / scale
	}
	return row
}

// fast decodes MobiClip FastAudio. A block has pulses that go through a lattice filter and a low-pass filter.
type fast struct {
	decoder
	channels []fastChannel
}

// fastChannel is the state of the filters of a channel.
type fastChannel struct {
	lattice [8]float32
	last    float32
}

// newFast makes a decoder for MobiClip FastAudio.
//
// Parameters:
//   - stream: the format of the stream.
func newFast(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &fast{decoder: newDecoder(stream, avutil.SampleFloatPlanar), channels: make([]fastChannel, stream.Layout.Channels)}
	d.decode = audiodec.Whole(d.packet)
	return d, nil
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *fast) packet(data []byte) error {
	const size = 4 * fastWords
	channels := d.Channels()
	blocks := len(data) / (size * channels)
	if blocks == 0 {
		return audiodec.ErrPacket
	}
	for i, out := range audiodec.Planes[float32](d.NewFrame(blocks * fastSamples)) {
		for j := range blocks {
			d.channels[i].block((*[fastSamples]float32)(out[j*fastSamples:]), data[(j*channels+i)*size:][:size])
		}
	}
	return nil
}

// fastReader reads the codes of a block.
type fastReader struct {
	words    [fastWords]uint32
	position int
}

// bits reads a code. If the code is in two words, its first bits are zero, as in FFmpeg.
//
// Parameters:
//   - n: the number of bits.
func (r *fastReader) bits(n int) int {
	if n == 0 {
		return 0
	}
	r.position += n
	return int(r.words[(r.position-1)/32] >> (-r.position & 31) & (1<<n - 1))
}

// block decodes a block.
//
// Parameters:
//   - out: the output.
//   - data: the block.
func (c *fastChannel) block(out *[fastSamples]float32, data []byte) {
	var r fastReader
	for i := range r.words {
		r.words[i] = binary.LittleEndian.Uint32(data[4*i:])
	}
	var filter [8]float32
	for i, n := range fastBits {
		filter[7-i] = fastCoefficients[i][r.bits(n)]
	}
	var gains, starts [4]int
	for i := range gains {
		gains[3-i] = r.bits(6)
	}
	for i := range starts {
		starts[3-i] = r.bits(2)
	}
	clear(out[:])
	index := 0
	for i := range gains {
		index = r.pulses(out[i*fastSamples/4+starts[i]:], gains[i], index)
	}
	filter[2] = fastCoefficients[5][index]
	c.filter(out, &filter)
}

// pulses reads the pulses of a quarter of a block. It returns the index of a coefficient, which has one bit in each quarter.
//
// Parameters:
//   - out: the output, which starts with the first pulse.
//   - gain: the code of the gain.
//   - index: the index from the last quarter.
func (r *fastReader) pulses(out []float32, gain, index int) int {
	value := math.Float32frombits(uint32(gain+1)<<20) * (1 << 116)
	extra := 0 // The last pulse and the bit of the index.
	for i := range fastPulses {
		code := extra / 2
		if i < fastPulses-1 {
			code = r.bits(3)
		}
		out[3*i] = value * float32(2*code-7)
		if i%10 == 9 {
			extra = 4*extra + r.bits(2)
		}
	}
	return min(2*index+extra%2, 63)
}

// filter applies the filters to a block.
//
// Parameters:
//   - samples: the block.
//   - m: the reflection coefficients.
func (c *fastChannel) filter(samples *[fastSamples]float32, m *[8]float32) {
	f, last := c.lattice, c.last
	for i, x := range samples {
		x -= float32(m[0] * f[0])
		for j := 1; j < len(m); j++ {
			v := f[j]
			x -= float32(m[j] * v)
			f[j-1] = v + float32(m[j]*x)
		}
		f[7] = x
		last = x + float32(last*0.86)
		samples[i] = last * 2
	}
	c.lattice, c.last = f, last
}
