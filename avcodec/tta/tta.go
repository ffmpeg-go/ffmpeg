// TTA (The Lossless True Audio) decoder
// Copyright (c) 2006 Alex Beregszaszi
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

// Ported to Go from libavcodec/tta.c, libavcodec/ttadata.c and libavcodec/ttadsp.c in FFmpeg 9.1.

// Package tta contains the decoder for True Audio, a lossless audio codec.
//
// Each frame has approximately one second of sound and does not use the frames before it. A sample is the sum of the previous
// sample, the result of an adaptive filter with 8 factors, and a Rice code.
package tta

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "tta", LongName: "TTA (True Audio)", Options: []string{"password"}, New: newDecoder})
}

// errPassword is the error for an encrypted stream.
var errPassword = errors.New("the TTA stream is encrypted, use the option password")

const (
	headerSize      = 22
	formatEncrypted = 2
	maxChannels     = 16
	order           = 8 // The number of factors of the filter.
)

// layouts gives the loudspeakers for 2 to 8 channels.
var layouts = [...]string{"stereo", "2.1", "quad", "", "5.1", "6.1(back)", "7.1(wide)"}

// decoder converts packets to frames.
type decoder struct {
	audiodec.Base
	key           [order]int32 // The first factors of the filter, which depend on the password.
	sampleSize    int          // The number of bytes in a sample.
	frameSamples  int          // The number of samples in each frame but the last one.
	lastSamples   int          // The number of samples in the last frame, or zero.
	samples       []int32      // The channels alternate.
	channelStates []channel
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
//   - options: the options of the decoder.
func newDecoder(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error) {
	password := options.String("password", "")
	header := stream.Extradata
	if len(header) < headerSize || string(header[:4]) != "TTA1" {
		return nil, audiodec.ErrHeader
	}
	word := func(offset int) int { return int(binary.LittleEndian.Uint16(header[offset:])) }
	format, channels, size := word(4), word(6), word(8)
	rate, total := binary.LittleEndian.Uint32(header[10:]), binary.LittleEndian.Uint32(header[14:])
	d := &decoder{sampleSize: (size + 7) / 8}
	switch {
	case format > formatEncrypted, rate == 0, rate > 0x7FFFFF:
		return nil, audiodec.ErrHeader
	case channels == 0 || channels > maxChannels:
		return nil, audiodec.ErrChannels
	case format == formatEncrypted:
		if password == "" {
			return nil, errPassword
		}
		for i, sum := 0, passwordSum(password); i < order; i++ {
			d.key[i] = int32(int8(sum >> (8 * i)))
		}
	}
	formats := map[int]avutil.SampleFormat{1: avutil.SampleU8, 2: avutil.SampleS16, 3: avutil.SampleS32}
	sampleFormat, ok := formats[d.sampleSize]
	if !ok {
		return nil, fmt.Errorf("TTA samples with %d bits: %w", size, avutil.ErrUnsupported)
	}
	d.Base = audiodec.NewBase(stream, sampleFormat)
	d.Stream.BitsPerRawSample, d.Stream.SampleRate = size, int(rate)
	d.Stream.Layout = avutil.ChannelLayout{Channels: channels}
	if i := channels - 2; i >= 0 && i < len(layouts) && layouts[i] != "" {
		d.Stream.Layout, _ = avutil.ParseLayout(layouts[i])
	}
	d.frameSamples = 256 * int(rate) / 245
	d.lastSamples = int(total % uint32(d.frameSamples))
	d.channelStates = make([]channel, channels)
	return d, nil
}

// passwordSum returns the check of a password, which gives the first factors of the filters.
//
// Parameters:
//   - password: the password.
func passwordSum(password string) uint64 {
	const polynomial = 0x42F0E1EBA9EA3693
	sum := uint64(math.MaxUint64)
	for _, b := range []byte(password) {
		sum ^= uint64(b) << 56
		for range 8 {
			sum = sum<<1 ^ polynomial&uint64(int64(sum)>>63)
		}
	}
	return ^sum
}

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decodePacket))
}

// decodePacket reads the samples of a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decodePacket(data []byte) error {
	const checkSize = 32 // The number of bits in the check at the end.
	channels := len(d.channelStates)
	smallest := d.frameSamples
	if d.lastSamples > 0 {
		smallest = d.lastSamples
	}
	if len(data)*8 < smallest*channels+checkSize { // Each sample has one bit or more.
		return audiodec.ErrPacket
	}
	shift := 10
	if d.sampleSize == 2 {
		shift = 9
	}
	for i := range d.channelStates {
		d.channelStates[i] = newChannel(shift, &d.key)
	}
	predictionShift := 5
	if d.sampleSize == 1 {
		predictionShift = 4
	}
	r := bitio.NewLittleReader(data)
	d.samples = d.samples[:0]
	for i := 1; i <= d.frameSamples; i++ {
		for ch := range d.channelStates {
			c := &d.channelStates[ch]
			code, ok := c.read(&r)
			if !ok {
				return audiodec.ErrPacket
			}
			last := int64(c.last)
			c.last = c.filter(code, shift) + int32((last<<predictionShift-last)>>predictionShift)
			d.samples = append(d.samples, c.last)
		}
		if channels > 1 {
			joinChannels(d.samples[len(d.samples)-channels:])
		}
		if i == d.lastSamples && r.Left()/8 == checkSize/8 {
			break
		}
	}
	r.Align()
	if r.Left() < checkSize {
		return audiodec.ErrPacket
	}
	d.store(d.NewFrame(len(d.samples) / channels))
	return nil
}

// joinChannels calculates the samples of all channels from the differences between them.
//
// Parameters:
//   - samples: one sample for each channel.
func joinChannels(samples []int32) {
	last := len(samples) - 1
	next := samples[last] + samples[last-1]/2
	samples[last] = next
	for i := last - 1; i >= 0; i-- {
		next -= samples[i]
		samples[i] = next
	}
}

// store writes the samples to the frame.
//
// Parameters:
//   - frame: the frame.
func (d *decoder) store(frame *avutil.Frame) {
	switch d.sampleSize {
	case 1:
		dst := frame.Data[0][:len(d.samples)]
		for i, v := range d.samples {
			dst[i] = byte(v + 0x80)
		}
	case 2:
		dst := avutil.View[int16](frame.Data[0])[:len(d.samples)]
		for i, v := range d.samples {
			dst[i] = int16(v)
		}
	default:
		dst := avutil.View[int32](frame.Data[0])[:len(d.samples)]
		for i, v := range d.samples {
			dst[i] = v << 8
		}
	}
}

// channel contains the state of one channel.
type channel struct {
	last       int32 // The last sample.
	low, high  riceState
	error      int32 // The last code.
	weights    [order]int32
	directions [order]int32 // The changes of the weights.
	history    [order]int32 // Old samples and the differences between them.
}

// newChannel returns the state at the start of a frame.
//
// Parameters:
//   - shift: the number of fractional bits of the weights.
//   - key: the first weights.
func newChannel(shift int, key *[order]int32) channel {
	first := riceState{k: 10, sum: riceLimits[10]}
	return channel{low: first, high: first, weights: *key}
}

// riceState finds the parameter of a Rice code from the numbers before it.
type riceState struct {
	k   uint32
	sum uint32 // 16 times the average.
}

// riceLimits gives the average for which each parameter is best.
var riceLimits = func() (limits [64]uint32) {
	for i := range limits {
		limits[i] = 1 << min(i+4, 31)
	}
	limits[36] = math.MaxUint32 // The parameter cannot become larger.
	return limits
}()

// update adds a number.
//
// Parameters:
//   - v: the number.
func (s *riceState) update(v uint32) {
	s.sum += v - s.sum>>4
	switch {
	case s.k > 0 && s.sum < riceLimits[s.k&63]:
		s.k--
	case s.sum > riceLimits[(s.k+1)&63]:
		s.k++
	}
}

// ones reads the ones before the next zero, and the zero.
//
// Parameters:
//   - r: the reader.
func ones(r *bitio.LittleReader) (count uint32) {
	for {
		n := bits.TrailingZeros32(^r.Peek(32))
		count += uint32(n)
		if n < 32 {
			r.Skip(n + 1)
			return count
		}
		r.Skip(32)
	}
}

// read reads one code. The result is false if the packet is too short or the code is too long.
//
// Parameters:
//   - r: the reader.
func (c *channel) read(r *bitio.LittleReader) (code int32, ok bool) {
	const maxBits = 25
	v := ones(r)
	isHigh := v > 0
	k := c.low.k
	if isHigh {
		v--
		k = c.high.k
	}
	if r.Left() < int(k) || k > maxBits || v > math.MaxInt32>>k {
		return 0, false
	}
	v = v<<k + r.Bits(int(k))
	if isHigh {
		c.high.update(v)
		v += 1 << min(c.low.k, 31)
	}
	c.low.update(v)
	if v&1 != 0 {
		return 1 + int32(v)>>1, true
	}
	return -(int32(v) >> 1), true
}

// filter adds the prediction of the filter to a code. The weights change in the direction of the last code.
//
// Parameters:
//   - code: the code.
//   - shift: the number of fractional bits of the weights.
func (c *channel) filter(code int32, shift int) int32 {
	w, dx, h := &c.weights, &c.directions, &c.history
	switch {
	case c.error < 0:
		for i, d := range dx {
			w[i] -= d
		}
	case c.error > 0:
		for i, d := range dx {
			w[i] += d
		}
	}
	sum := int32(1) << (shift - 1)
	for i, v := range h {
		sum += v * w[i]
	}
	copy(dx[:4], dx[1:5])
	dx[4] = h[4]>>30 | 1
	dx[5] = (h[5]>>30 | 2) &^ 1
	dx[6] = (h[6]>>30 | 2) &^ 1
	dx[7] = (h[7]>>30 | 4) &^ 3

	c.error = code
	code += sum >> shift

	copy(h[:4], h[1:5])
	first := code - h[7]
	second := first - h[6]
	h[4], h[5], h[6], h[7] = second-h[5], second, first, code
	return code
}
