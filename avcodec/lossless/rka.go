// RKA decoder
// Copyright (c) 2023 Paul B Mahol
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

// Ported to Go from libavcodec/rka.c in FFmpeg 9.1.

package lossless

import (
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	rkaHeader   = 16
	rkaFrame    = 131072 // The maximum number of bytes that a frame has after decompression.
	rkaHistory  = 2560   // The number of samples that the decoder keeps from the last segment.
	rkaTaps     = 256
	rkaScales   = 11 // The number of scales for the residual.
	rkaMaxScale = 10
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "rka", LongName: "RKA (RK Audio)", ChannelsFromData: true, New: newRKA})
}

// rka is the decoder for RKA. Each frame starts with the initial state of all models. The frame has segments, and each segment has
// one or more blocks with a linear predictor and the residual of a channel.
type rka struct {
	audiodec.Base
	hasDifference bool // The channels are the mean value and the difference.
	frame         int  // The number of samples in a frame.
	last          int  // The number of samples in the last frame.
	coder         rkaCoder
	channels      []rkaChannel
	mixed         [2][]int32 // The samples of a segment, if the channels are the mean value and the difference.

	// The channels share these models.
	signs    [rkaTaps]rkaBit
	tapCount rkaModel
	tapScale rkaModel
}

// rkaChannel is the state of a channel.
type rkaChannel struct {
	quality int // The number of low bits that are not in the residual. If it is zero, the segment is lossless.
	quota   int // The target for the size of the residual, or zero if the quality does not change.
	segment int // The number of samples in a segment.
	scale   int // The last scale of the residual.
	decoded int // The number of samples in the last segment.

	position    rkaModel
	lowBits     rkaModel
	segments    rkaModel
	taps        [rkaScales]rkaModel
	residuals   [4][rkaScales]rkaResidual
	samples     []int32 // The history and the segment.
	differences []int32 // The difference between two samples. The history is before the segment.
}

// newRKA creates a decoder for RKA.
//
// Parameters:
//   - stream: the format of the stream.
func newRKA(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header := stream.Extradata
	if len(header) < rkaHeader {
		return nil, audiodec.ErrHeader
	}
	channels, depth := int(header[12]), int(header[13])
	d := &rka{Base: audiodec.NewBase(stream, avutil.SampleS16Planar), hasDifference: channels == 2 && header[15]&1 != 0}
	switch depth {
	case 8:
		d.Stream.SampleFormat = avutil.SampleU8Planar
	case 16:
	default:
		return nil, audiodec.ErrHeader
	}
	if channels < 1 || channels > 2 {
		return nil, audiodec.ErrChannels
	}
	d.Stream.Layout, d.Stream.BitsPerRawSample = avutil.ChannelLayout{Channels: channels}, depth
	block := channels * depth / 8
	d.frame = rkaFrame / block
	d.last = int(binary.LittleEndian.Uint32(header[4:])) / block % d.frame
	quality, quota := int(header[14]&15), 0
	if header[15]&4 != 0 && quality > 0 {
		quality, quota = 2, min(quality, 8)
	}
	if d.hasDifference {
		d.mixed = [2][]int32{make([]int32, d.frame), make([]int32, d.frame)}
	}
	d.channels = make([]rkaChannel, channels)
	for i := range d.channels {
		buffers := make([]int32, 2*(rkaHistory+rkaFrame))
		d.channels[i] = rkaChannel{
			quality: quality, quota: quota, segment: int(uint32(stream.SampleRate<<13/44100) &^ 3),
			samples: buffers[:rkaHistory+rkaFrame], differences: buffers[rkaHistory+rkaFrame:],
		}
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *rka) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet. The packet ends at the end of a segment.
//
// Parameters:
//   - data: the packet.
func (d *rka) packet(data []byte) error {
	d.coder = newRKACoder(data)
	d.reset()
	f := d.NewFrame(d.frame)
	for position := 0; position < f.Samples; {
		count := 0
		for i := range d.channels {
			c := &d.channels[i]
			var isCorrect bool
			if count, isCorrect = d.readSegment(c); !isCorrect || position+count > f.Samples {
				return audiodec.ErrPacket
			}
			if count == 0 {
				f.Samples = position
				break
			}
			if !d.hasDifference {
				rkaOutput(f, i, position, c.samples[rkaHistory:][:count])
			}
		}
		if d.hasDifference {
			second := d.channels[1].samples[rkaHistory:][:count]
			for i, mean := range d.channels[0].samples[rkaHistory:][:count] {
				d.mixed[0][i] = (mean*2 + second[i] + 1) >> 1
				d.mixed[1][i] = (mean*2 - second[i] + 1) >> 1
			}
			rkaOutput(f, 0, position, d.mixed[0][:count])
			rkaOutput(f, 1, position, d.mixed[1][:count])
		}
		position += count
	}
	if f.Samples < d.frame && f.Samples > d.last {
		f.Samples = d.last
	}
	if f.Samples == 0 {
		return audiodec.ErrPacket
	}
	return nil
}

// rkaOutput writes a segment to a frame.
//
// Parameters:
//   - f: the frame.
//   - channel, position: where to write the samples.
//   - samples: the samples.
func rkaOutput(f *avutil.Frame, channel, position int, samples []int32) {
	if f.SampleFormat == avutil.SampleU8Planar {
		dst := f.Data[channel][position:][:len(samples)]
		for i, v := range samples {
			dst[i] = uint8(v + 0x7F)
		}
		return
	}
	dst := avutil.View[int16](f.Data[channel])[position:][:len(samples)]
	for i, v := range samples {
		dst[i] = int16(v)
	}
}

// reset sets the initial state of a frame.
func (d *rka) reset() {
	for i := range d.signs {
		d.signs[i] = rkaBit{1, 1}
	}
	d.tapCount.reset(rkaTaps)
	d.tapScale.reset(16)
	for i := range d.channels {
		c := &d.channels[i]
		clear(c.samples)
		clear(c.differences)
		c.scale = 1
		for j := range c.taps {
			c.taps[j].reset(32)
			for k := range c.residuals {
				c.residuals[k][j].reset(j + k/2)
			}
		}
		c.position.reset(16)
		c.segments.reset(8)
		c.lowBits.reset(32)
	}
}

// readSegment reads the next segment of a channel. It returns the number of samples, which is zero at the end of the data.
//
// Parameters:
//   - c: the channel.
func (d *rka) readSegment(c *rkaChannel) (count int, isCorrect bool) {
	if d.coder.data.Left() <= 0 {
		return 0, true
	}
	copy(c.samples[:rkaHistory], c.samples[c.decoded:])
	copy(c.differences[:rkaHistory], c.differences[c.decoded:])
	count = c.segment
	sizes := []int{count}
	switch mode, _ := c.segments.read(&d.coder, 5); mode {
	case 1:
		sizes = []int{count / 2, count / 2}
	case 2:
		sizes = []int{count / 2, count / 4, count / 4}
	case 3:
		sizes = []int{count / 4, count / 4, count / 2}
	case 4:
		sizes = []int{count / 4, count / 4, count / 4, count / 4}
	case 5:
		number, isCorrect := d.coder.number(uint32(count) / 4)
		if !isCorrect {
			return 0, false
		}
		d.coder.update(number, 1)
		count = int(number) * 4
		sizes[0] = count
	}
	start := rkaHistory
	for _, size := range sizes {
		if !d.readBlock(c, start, size) {
			return 0, false
		}
		start += size
	}
	c.decoded = count
	return count, true
}

// rkaMinimum contains the smallest quality for each quota.
var rkaMinimum = [9]int{0, 3, 3, 2, 2, 1, 1, 1, 1}

// readBlock reads a block, which has a predictor and a residual. The result is false if the data is incorrect.
//
// Parameters:
//   - c: the channel.
//   - start, size: the position of the block in the samples of the channel.
func (d *rka) readBlock(c *rkaChannel, start, size int) bool {
	lowBits := 0
	if c.quality == 0 {
		v, _ := c.lowBits.read(&d.coder, 15)
		lowBits = v & 31
	}
	var buffer [rkaTaps]int32
	taps, isCorrect := d.readTaps(c, &buffer)
	if !isCorrect {
		return false
	}
	if size <= 1 {
		return true
	}
	split := size / 2
	if size >= 512 {
		split = size >> 4
	}
	last := int32(0)
	for end := start + size; start < end; {
		step, _ := c.position.read(&d.coder, rkaMaxScale)
		c.scale = (c.scale + step) % rkaScales
		count := min(split, end-start)
		sum := uint32(0)
		for i := start; i < start+count; i++ {
			if i >= len(c.samples) {
				return false
			}
			level := 0
			switch size := max(last, -last) >> c.scale; {
			case size >= 15:
				level = 3
			case size >= 7:
				level = 2
			case size >= 4:
				level = 1
			}
			v, isCorrect := c.residuals[level][c.scale].read(&d.coder)
			if !isCorrect {
				return false
			}
			last = v
			prediction := (32 + audiodsp.Product.Best(taps, c.differences[i-len(taps):])) >> 6
			before := c.samples[i-1]
			if c.quality == 0 {
				difference := prediction + v
				if lowBits != 0 {
					difference = (v+prediction>>lowBits)<<lowBits + c.differences[i-1]&(1<<lowBits-1)
				}
				c.differences[i], c.samples[i] = difference, difference+before
				continue
			}
			v = prediction + before + v<<c.quality
			if d.Stream.BitsPerRawSample == 16 {
				v = min(max(v, math.MinInt16), math.MaxInt16)
			} else {
				v = min(max(v, math.MinInt8), math.MaxInt8)
			}
			difference := v - before
			c.differences[i], c.samples[i] = difference, v
			sum += uint32(max(difference, -difference))
		}
		if c.quota != 0 {
			c.quality = max(bits.Len32(sum<<6/uint32(count))-c.quota-7, rkaMinimum[c.quota])
		}
		start += count
	}
	return true
}

// readTaps reads the coefficients of a predictor. The result is false if the data is incorrect.
//
// Parameters:
//   - c: the channel.
//   - buffer: the memory for the coefficients. The function returns a part of it, with the first coefficient at the end.
func (d *rka) readTaps(c *rkaChannel, buffer *[rkaTaps]int32) (taps []int32, isCorrect bool) {
	count, _ := d.tapCount.read(&d.coder, rkaTaps)
	if count == 0 {
		return nil, true
	}
	scale, _ := d.tapScale.read(&d.coder, rkaMaxScale)
	taps = buffer[:min(count, len(buffer))]
	for i := range taps {
		if (i == 8 || i == 20) && scale > 0 {
			scale--
		}
		if scale > rkaMaxScale {
			return nil, false
		}
		high, _ := c.taps[scale].read(&d.coder, 31)
		if high == 31 {
			number, _ := d.coder.number(65536)
			d.coder.update(number, 1)
			high = int(number)
		}
		if high == 0 {
			continue
		}
		low := uint32(0)
		if scale > 0 {
			low, _ = d.coder.number(1 << scale)
			d.coder.update(low, 1)
		}
		tap := int32(low) + 1 + int32(high-1)<<scale
		sign, isCorrect := d.signs[i].read(&d.coder)
		if !isCorrect {
			return nil, false
		}
		if sign {
			tap = -tap
		}
		if i < 15 {
			tap *= 2 // The first coefficients have one fraction bit less than the others.
		}
		taps[len(taps)-1-i] = tap
	}
	return taps, true
}

// rkaCoder is a range decoder.
type rkaCoder struct {
	data             bitio.Bytes
	low, size, value uint32
}

// newRKACoder starts a decoder.
//
// Parameters:
//   - data: the packet.
func newRKACoder(data []byte) rkaCoder {
	c := rkaCoder{data: bitio.NewBytes(data), size: math.MaxUint32}
	c.value = c.data.Big32()
	return c
}

// normalize reads more data if the interval is not large. The result is false at the end of the data.
func (c *rkaCoder) normalize() bool {
	return c.low^(c.size+c.low) > 0xFFFFFF && c.size > 0xFFFF || c.fill()
}

// fill reads more data until the interval is large. The result is false at the end of the data.
func (c *rkaCoder) fill() bool {
	for {
		if c.low^(c.size+c.low) > 0xFFFFFF {
			if c.size > 0xFFFF {
				return true
			}
			c.size = -c.low & 0xFFFF
		}
		if c.data.Left() <= 0 {
			return false
		}
		c.value = c.value<<8 | uint32(c.data.Byte())
		c.size <<= 8
		c.low <<= 8
	}
}

// bit reads a bit. The result is false if the data ends after it.
//
// Parameters:
//   - zeros, ones: the frequencies of the two values.
func (c *rkaCoder) bit(zeros, ones uint32) (bit, isCorrect bool) {
	unit := c.size / (zeros + ones)
	if limit := zeros * unit; c.value-c.low < limit {
		c.size = limit
	} else {
		c.low += limit
		c.size = ones * unit
		bit = true
	}
	return bit, c.normalize()
}

// evenBit reads a bit whose values have the same probability.
func (c *rkaCoder) evenBit() (bit, isCorrect bool) {
	c.size >>= 1
	if c.value-c.low >= c.size {
		c.low += c.size
		bit = true
	}
	return bit, c.normalize()
}

// number finds the position in the interval. The function update must follow it.
//
// Parameters:
//   - total: the sum of all frequencies.
func (c *rkaCoder) number(total uint32) (position uint32, isCorrect bool) {
	if total == 0 {
		return 0, false
	}
	if c.size /= total; c.size == 0 {
		return 0, false
	}
	return (c.value - c.low) / c.size, true
}

// update changes the interval to the interval of a symbol.
//
// Parameters:
//   - first: the sum of the frequencies of all lower symbols.
//   - frequency: the frequency of the symbol.
func (c *rkaCoder) update(first, frequency uint32) {
	c.low += c.size * first
	c.size *= frequency
	c.normalize()
}

// rkaBit is an adaptive model of a bit. It has the frequencies of the two values.
type rkaBit [2]uint32

// read reads a bit. The result is false if the data ends after it.
//
// Parameters:
//   - c: the data.
func (b *rkaBit) read(c *rkaCoder) (bit, isCorrect bool) {
	b.limit(4096)
	if bit, isCorrect = c.bit(b[0], b[1]); isCorrect {
		b.add(bit, 1)
	}
	return bit, isCorrect
}

// limit divides the frequencies by two if their sum is large.
//
// Parameters:
//   - most: the largest sum.
func (b *rkaBit) limit(most uint32) {
	if b[0]+b[1] > most {
		b[0], b[1] = b[0]>>1+1, b[1]>>1+1
	}
}

// add increases the frequency of a value.
//
// Parameters:
//   - bit: the value.
//   - step: the increase.
func (b *rkaBit) add(bit bool, step uint32) {
	if bit {
		b[1] += step
	} else {
		b[0] += step
	}
}

// rkaModel is an adaptive model of a number. The frequencies are in a binary indexed tree. A number that the model does not know
// follows an escape.
type rkaModel struct {
	size        int // The number of possible values.
	known       int // The number of values that the model knows.
	last        int
	limit       uint16 // The sum of frequencies at which the model divides them by two.
	total       uint16 // The sum of the frequencies.
	escapes     uint16 // The frequency of the escape.
	tree        [rkaTaps + 5]uint16
	occurrences [rkaTaps + 5]uint16 // How frequently each value came after an escape.
}

// reset sets the initial state.
//
// Parameters:
//   - size: the number of possible values.
func (m *rkaModel) reset(size int) {
	m.size, m.known, m.limit, m.total, m.escapes = size, 0, 2000, 0, 0
	clear(m.tree[:size+5])
	clear(m.occurrences[:size+5])
}

// add changes the frequency of a value.
//
// Parameters:
//   - value: the value.
//   - step: the change.
func (m *rkaModel) add(value int, step uint16) {
	m.total += step
	m.tree[value] += step
	if value > 0 {
		for value += value & -value; value < m.size; value += value & -value {
			m.tree[value] += step
		}
	}
}

// frequency returns the frequency of a value.
//
// Parameters:
//   - value: the value.
func (m *rkaModel) frequency(value int) int32 {
	frequency := int32(m.tree[value])
	if value > 0 {
		for i := value - 1; i != value&(value-1); i &= i - 1 {
			frequency -= int32(m.tree[i])
		}
	}
	return frequency
}

// halve divides the frequencies by two.
func (m *rkaModel) halve() {
	for i := m.size - 1; i >= 0; i-- {
		frequency := m.frequency(i)
		rest := -frequency
		if frequency > 0 {
			rest++
		}
		m.add(i, uint16(rest>>1))
	}
	if m.limit < 8000 {
		m.limit += 200
	}
	m.escapes = (m.escapes + 1) >> 1
}

// read reads a number. The result is false if the data ends after it.
//
// Parameters:
//   - c: the data.
//   - most: the largest permitted value.
func (m *rkaModel) read(c *rkaCoder, most int) (value int, isCorrect bool) {
	most = min(most, m.size-1)
	if m.total >= m.limit {
		m.halve()
	}
	isKnown := m.escapes != 0
	if isKnown && m.known != m.size {
		isEscape, isCorrect := c.bit(uint32(m.total), uint32(m.escapes))
		isKnown = isCorrect && !isEscape
	}
	switch {
	case !isKnown:
		value = m.readNew(c, most)
	case m.known <= 1:
		value = m.last
	default:
		value = m.readKnown(c, most)
	}
	m.add(value, 1)
	return value, true
}

// readKnown reads a number that the model knows.
//
// Parameters:
//   - c, most: refer to [rkaModel.read].
func (m *rkaModel) readKnown(c *rkaCoder, most int) (value int) {
	total := uint32(m.total)
	if most != m.size-1 {
		total = uint32(m.tree[0])
		for i := most; i > 0; i &= i - 1 {
			total += uint32(m.tree[i])
		}
	}
	position, _ := c.number(total)
	first := uint32(0)
	if zeros := uint32(m.tree[0]); position >= zeros {
		first = zeros
		rest := position - zeros
		for step := m.size / 2; step > 0; step /= 2 {
			if v := uint32(m.tree[value+step]); rest >= v {
				value += step
				rest -= v
				first += v
			}
		}
		value++
	}
	c.update(first, uint32(m.frequency(value)))
	return value
}

// readNew reads a number that the model does not know. The data has its position in the list of the unknown numbers.
//
// Parameters:
//   - c, most: refer to [rkaModel.read].
func (m *rkaModel) readNew(c *rkaCoder, most int) (value int) {
	m.escapes++
	total := uint32(m.size - m.known)
	if most != m.size-1 {
		total = 1
		for _, count := range m.occurrences[:most] {
			if count == 0 {
				total++
			}
		}
	}
	position, _ := c.number(total)
	first := uint32(0)
	for ; value < most && first < position; value++ {
		if m.occurrences[value] == 0 {
			first++
		}
	}
	if m.occurrences[value] != 0 {
		for value++; value < m.size && m.occurrences[value] != 0; value++ {
		}
	}
	c.update(first, 1)
	m.occurrences[value]++
	m.known++
	m.last = value
	return value
}

const rkaPrefixes = 64 // The number of steps in the unary code of a residual value.

// rkaResidual is an adaptive model of the residual.
type rkaResidual struct {
	scale      int // The number of low bits that have no model.
	isNotZero  rkaBit
	isNegative rkaBit
	isEnd      [rkaPrefixes + 1]rkaBit // The unary code of the high bits.
}

// reset sets the initial state.
//
// Parameters:
//   - scale: the number of low bits.
func (m *rkaResidual) reset(scale int) {
	m.scale = scale
	m.isNotZero = rkaBit{1, uint32(min(1<<(scale>>1)+3, 20))}
	m.isNegative = rkaBit{1, 1}
	for i := range m.isEnd {
		m.isEnd[i] = rkaBit{4, 1}
	}
}

// read reads a value. The result is false if the data ends after it.
//
// Parameters:
//   - c: the data.
func (m *rkaResidual) read(c *rkaCoder) (v int32, isCorrect bool) {
	m.isNotZero.limit(4000)
	m.isNegative.limit(4000)
	isNotZero, isCorrect := c.bit(m.isNotZero[0], m.isNotZero[1])
	if !isCorrect {
		return 0, false
	}
	if m.isNotZero.add(isNotZero, 2); !isNotZero {
		return 0, true
	}
	isNegative, isCorrect := c.bit(m.isNegative[0], m.isNegative[1])
	if !isCorrect {
		return 0, false
	}
	m.isNegative.add(isNegative, 1)
	low := uint32(0)
	if m.scale > 0 {
		low, _ = c.number(1 << m.scale)
		c.update(low, 1)
	}
	high, isEnd := 0, false
	for ; high <= rkaPrefixes; high++ {
		model := &m.isEnd[high]
		model.limit(2000)
		if isEnd, isCorrect = c.bit(model[0], model[1]); !isCorrect {
			return 0, false
		}
		if model.add(isEnd, 4); isEnd {
			break
		}
	}
	if !isEnd {
		// The rest is a multiple of 64 in a unary code and a number below 64.
		for {
			bit, isCorrect := c.evenBit()
			if bit || !isCorrect {
				break
			}
			high += rkaPrefixes
		}
		rest, _ := c.number(rkaPrefixes)
		c.update(rest, 1)
		high += int(rest)
	}
	v = int32(low) + 1 + int32(high<<m.scale)
	if isNegative {
		v = -v
	}
	return v, true
}
