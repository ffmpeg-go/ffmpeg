// Direct Stream Transfer (DST) decoder
// Copyright (c) 2014 Peter Ross <pross@xvid.org>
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

// Ported to Go from libavcodec/dstdec.c in FFmpeg 9.1.

package dsd

import (
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/dsd"
)

const (
	dstChannels = 6   // The maximum number of channels.
	dstTables   = 16  // The number of tables of a filter. Each one is for 8 old bits.
	dstFactors  = 128 // The maximum number of factors of a filter.
)

// The predictors for the factors of the filters and for the probabilities.
var (
	dstFilterPredictors      = [3][]int32{{-8}, {-16, 8}, {-9, -5, 6}}
	dstProbabilityPredictors = [3][]int32{{-8}, {-16, 8}, {-24, 24, -8}}
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "dst", LongName: "DST (Digital Stream Transfer)", New: newDST})
}

// dst decodes Direct Stream Transfer, the lossless compression of the Super Audio CD. A filter predicts each bit of a channel from
// the last bits. An arithmetic code contains the errors of the prediction. The output is PCM, as for the other DSD codecs.
type dst struct {
	audiodec.Base
	converters    []dsd.Converter
	samples       int // The number of samples in a frame. A sample is a byte with 8 bits of DSD.
	filters       dstSets
	probabilities dstSets
	tables        [dstChannels]dstFilter
	channels      []dstChannel
	bytes         []byte // The bits of all channels, one channel after the other.
	pcm           []float32
}

// dstSets contains the filters or the tables of probabilities. Some channels can use the same set.
type dstSets struct {
	count   int
	lengths [dstChannels]int
	values  [dstChannels][dstFactors]int32
	sets    [dstChannels]int // The index of the set for each channel.
}

// dstFilter contains the sum of the factors for each value of 8 old bits.
type dstFilter [dstTables][256]int16

// dstChannel is the state of a channel in a frame.
type dstChannel struct {
	filter        *dstFilter
	probabilities []int32
	last          [2]uint64 // The last 128 bits. The newest one is the lowest bit of the first number.
	half          int       // The number of bits at the start of the frame that have the probability 1/2.
	out           []byte
}

// newDST makes a decoder for Direct Stream Transfer.
//
// Parameters:
//   - stream: the format of the stream.
func newDST(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	channels, rate := stream.Layout.Channels, stream.SampleRate
	if channels < 1 {
		return nil, audiodec.ErrChannels
	}
	if rate < 44100/8 || rate > 512*44100 {
		return nil, audiodec.ErrHeader
	}
	bitCount := 588 * (rate * 8 / 44100)
	if channels > dstChannels || bitCount%8 != 0 {
		return nil, avutil.ErrUnsupported
	}
	d := &dst{Base: audiodec.NewBase(stream, avutil.SampleFloat), samples: bitCount / 8}
	d.converters, d.channels = make([]dsd.Converter, channels), make([]dstChannel, channels)
	d.bytes, d.pcm = make([]byte, d.samples*channels), make([]float32, d.samples)
	for i := range d.channels {
		d.channels[i].out = d.bytes[i*d.samples:][:d.samples]
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *dst) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *dst) packet(data []byte) error {
	if len(data) <= 1 {
		return audiodec.ErrPacket
	}
	r := bitio.NewReader(data)
	if r.Flag() {
		if err := d.compressed(&r); err != nil {
			return err
		}
	} else if data[0]&63 != 0 {
		return audiodec.ErrPacket
	} else {
		d.uncompressed(data[1:])
	}
	out := avutil.View[float32](d.NewFrame(d.samples).Data[0])
	for i := range d.channels {
		d.converters[i].Convert(d.pcm, d.channels[i].out)
		for j, v := range d.pcm {
			out[j*len(d.channels)+i] = v
		}
	}
	return nil
}

// uncompressed copies the bits of a packet. If the packet is too short, silence follows.
//
// Parameters:
//   - data: the bits. The channels alternate after each byte.
func (d *dst) uncompressed(data []byte) {
	for i := range d.channels {
		for j := range d.channels[i].out {
			b := byte(dsd.Silence)
			if pos := j*len(d.channels) + i; pos < len(data) {
				b = data[pos]
			}
			d.channels[i].out[j] = b
		}
	}
}

// compressed decodes a packet with compressed bits.
//
// Parameters:
//   - r: the packet, after the first bit.
func (d *dst) compressed(r *bitio.Reader) error {
	if r.Bits(3) != 7 {
		return avutil.ErrUnsupported // The filters can change in the frame. FFmpeg does not have this function.
	}
	isSame := r.Flag()
	if !d.filters.readMap(r, len(d.channels)) {
		return audiodec.ErrPacket
	}
	d.probabilities.count, d.probabilities.sets = d.filters.count, d.filters.sets
	if !isSame && !d.probabilities.readMap(r, len(d.channels)) {
		return audiodec.ErrPacket
	}
	var isHalf [dstChannels]bool
	for i := range d.channels {
		isHalf[i] = r.Flag()
	}
	if !d.filters.read(r, &dstFilterPredictors, 7, 9, true) || !d.probabilities.read(r, &dstProbabilityPredictors, 6, 7, false) ||
		r.Flag() {
		return audiodec.ErrPacket
	}
	coder := dstCoder{r: r, size: 4095, value: r.Bits(12)}
	for i := range d.filters.count {
		if !d.tables[i].make(d.filters.values[i][:d.filters.lengths[i]]) {
			return audiodec.ErrPacket
		}
	}
	for i := range d.channels {
		filter, table := d.filters.sets[i], d.probabilities.sets[i]
		c := &d.channels[i]
		c.filter, c.probabilities = &d.tables[filter], d.probabilities.values[table][:d.probabilities.lengths[table]]
		c.last = [2]uint64{0xaaaaaaaaaaaaaaaa, 0xaaaaaaaaaaaaaaaa}
		if c.half = 0; isHalf[i] {
			c.half = d.filters.lengths[filter]
		}
	}
	coder.bit(uint32(bits.Reverse8(uint8(d.filters.values[0][0]&127))>>1) + 1) // This bit has no effect.
	for i := range d.samples {
		for range 8 {
			for j := range d.channels {
				d.channels[j].decode(&coder, i)
			}
		}
	}
	return nil
}

// readMap reads the index of the set for each channel. It returns false if an index is not correct.
//
// Parameters:
//   - r: the packet.
//   - channels: the number of channels.
func (s *dstSets) readMap(r *bitio.Reader, channels int) bool {
	s.count, s.sets = 1, [dstChannels]int{}
	if r.Flag() {
		return true
	}
	for i := 1; i < channels; i++ {
		index := int(r.Bits(bits.Len(uint(s.count))))
		if index > s.count {
			return false
		}
		if index == s.count {
			s.count++
		}
		s.sets[i] = index
	}
	return true
}

// read reads the values of the sets. It returns false if they are not correct.
//
// Parameters:
//   - r: the packet.
//   - predictors: the predictors for the values.
//   - lengthBits: the number of bits of a length.
//   - valueBits: the number of bits of a value.
//   - isSigned: the values have a sign. If not, the lowest value is 1.
func (s *dstSets) read(r *bitio.Reader, predictors *[3][]int32, lengthBits, valueBits int, isSigned bool) bool {
	for i := range s.count {
		s.lengths[i] = int(r.Bits(lengthBits)) + 1
		values := s.values[i][:s.lengths[i]]
		isCoded, method := r.Flag(), 0
		first := len(values) // The number of values that are not compressed.
		if isCoded {
			if method = int(r.Bits(2)); method == len(predictors) {
				return false
			}
			first = method + 1
		}
		for j := range first {
			// The first values can be more than the length.
			if isSigned {
				s.values[i][j] = r.Signed(valueBits)
			} else {
				s.values[i][j] = int32(r.Bits(valueBits)) + 1
			}
		}
		if !isCoded {
			continue
		}
		k := int(r.Bits(3))
		for j := first; j < len(values); j++ {
			x := int32(0)
			for n, factor := range predictors[method] {
				x += factor * values[j-n-1]
			}
			v := int32(r.Golomb(k, max(r.Left(), 0), 0))
			if v != 0 && r.Flag() {
				v = -v
			}
			if x >= 0 {
				v -= (x + 4) / 8
			} else {
				v += (3 - x) / 8
			}
			if !isSigned && (v < 1 || v > 1<<valueBits) {
				return false
			}
			values[j] = v
		}
	}
	return true
}

// make calculates the tables of a filter. It returns false if a sum has more than 16 bits.
//
// Parameters:
//   - factors: the factors of the filter. The first one is for the newest bit.
func (f *dstFilter) make(factors []int32) bool {
	for i := range f {
		part := factors[min(8*i, len(factors)):min(8*i+8, len(factors))]
		for value := range f[i] {
			sum := int64(0)
			for j, factor := range part {
				sum += int64(value>>j&1*2-1) * int64(factor)
			}
			if sum != int64(int16(sum)) {
				return false
			}
			f[i][value] = int16(sum)
		}
	}
	return true
}

// decode decodes a bit of a channel.
//
// Parameters:
//   - coder: the arithmetic code.
//   - sample: the position of the byte in the frame.
func (c *dstChannel) decode(coder *dstCoder, sample int) {
	low, high, f := c.last[0], c.last[1], c.filter
	sum := f[0][low&255] + f[1][low>>8&255] + f[2][low>>16&255] + f[3][low>>24&255] +
		f[4][low>>32&255] + f[5][low>>40&255] + f[6][low>>48&255] + f[7][low>>56] +
		f[8][high&255] + f[9][high>>8&255] + f[10][high>>16&255] + f[11][high>>24&255] +
		f[12][high>>32&255] + f[13][high>>40&255] + f[14][high>>48&255] + f[15][high>>56]
	probability := uint32(128)
	if c.half > 0 {
		c.half--
	} else {
		probability = uint32(c.probabilities[min(int(max(int32(sum), -int32(sum))>>3), len(c.probabilities)-1)])
	}
	bit := uint32(uint16(sum)>>15) ^ coder.bit(probability)
	c.out[sample] = c.out[sample]<<1 | byte(bit)
	c.last = [2]uint64{low<<1 | uint64(bit), high<<1 | low>>63}
}

// dstCoder reads an arithmetic code.
type dstCoder struct {
	r           *bitio.Reader
	size, value uint32
}

// bit reads a bit.
//
// Parameters:
//   - probability: the probability of the value 0, multiplied by 256.
func (c *dstCoder) bit(probability uint32) uint32 {
	zero := (c.size>>8 | c.size>>7&1) * probability
	one := c.size - zero
	bit := uint32(1)
	if c.value < one {
		c.size = one
	} else {
		c.size, c.value, bit = zero, c.value-one, 0
	}
	if c.size < 2048 {
		n := 12 - bits.Len32(c.size)
		c.size, c.value = c.size<<n, c.value<<n|c.r.Bits(n)
	}
	return bit
}
