// OSQ audio decoder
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

// Ported to Go from libavcodec/osq.c in FFmpeg 9.1.

package lossless

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	osqHeader     = 48 // The size of the header.
	osqPredictors = 15
	osqHistory    = 5 // The number of samples that the decoder keeps for the predictors.
)

// osqCoding is the code of the residual of a channel.
type osqCoding uint32

const (
	osqSilence  osqCoding = iota
	osqRice               // Rice codes with a constant parameter.
	osqAdaptive           // Rice codes whose parameter changes with the samples.
	osqFixed              // Numbers with a constant size.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "osq", LongName: "OSQ (Original Sound Quality)", ChannelsFromData: true, New: newOSQ})
}

// osq is the decoder for OSQ. A block has a predictor and a code for each channel. The residual values of the channels alternate.
type osq struct {
	audiodec.Base
	reservoir     audiodec.Reservoir
	remaining     uint64 // The number of samples for each channel that the file still has.
	block         int    // The number of samples in a block.
	hasDifference bool   // The history of the second channel is the difference to the first channel.
	channels      [2]osqChannel
}

// osqChannel is the state of a channel.
type osqChannel struct {
	predictor uint32
	coding    osqCoding
	size      int               // The parameter of the Rice codes, or the number of bits in a number.
	residual  int32             // The previous residual value.
	history   [osqHistory]int32 // The last samples, with the newest first.
	average   osqAverage
	samples   []int32
}

// newOSQ creates a decoder for OSQ.
//
// Parameters:
//   - stream: the format of the stream.
func newOSQ(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	header := stream.Extradata
	if len(header) < osqHeader || header[0] != 1 {
		return nil, audiodec.ErrHeader
	}
	d := &osq{
		Base:      audiodec.NewBase(stream, avutil.SampleNone),
		remaining: binary.LittleEndian.Uint64(header[16:]),
		block:     int(binary.LittleEndian.Uint16(header[8:])),
	}
	if d.Stream.SampleRate = int(int32(binary.LittleEndian.Uint32(header[4:]))); d.Stream.SampleRate < 1 {
		return nil, audiodec.ErrHeader
	}
	channels := int(header[3])
	if channels < 1 || channels > len(d.channels) {
		return nil, audiodec.ErrChannels
	}
	d.Stream.Layout = avutil.ChannelLayout{Channels: channels}
	d.Stream.BitsPerRawSample = int(header[2])
	switch header[2] {
	case 8:
		d.Stream.SampleFormat = avutil.SampleU8Planar
	case 16:
		d.Stream.SampleFormat = avutil.SampleS16Planar
	case 20, 24:
		d.Stream.SampleFormat = avutil.SampleS32Planar
	default:
		return nil, fmt.Errorf("%w: %d bits per sample", audiodec.ErrHeader, header[2])
	}
	d.reservoir.Size = (d.block*16 + 1024) * channels
	for i := range channels {
		d.channels[i].samples = make([]int32, d.block)
	}
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *osq) Flush() { d.reservoir.Reset() }

// Decode implements [avcodec.Decoder].
func (d *osq) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.reservoir.Decode(&d.Base, packet, emit, func(data []byte, start int) (int, error) {
		samples := int(int32(min(uint64(d.block), d.remaining)))
		if samples == 0 {
			return 8 * len(data), nil
		}
		r := bitio.NewLittleReader(data)
		if err := d.readBlock(&r, samples); err != nil {
			return 0, err
		}
		d.remaining -= uint64(samples)
		d.output(samples)
		return (r.Position() + 7) &^ 7, nil
	})
}

// output makes a frame from the samples of a block.
//
// Parameters:
//   - samples: the number of samples in each channel.
func (d *osq) output(samples int) {
	f := d.NewFrame(samples)
	for i, dst := range f.Data {
		src := d.channels[i].samples[:samples]
		switch f.SampleFormat {
		case avutil.SampleU8Planar:
			for j, v := range src {
				dst[j] = uint8(min(max(int(v)+128, 0), math.MaxUint8))
			}
		case avutil.SampleS16Planar:
			dst := avutil.View[int16](dst)
			for j, v := range src {
				dst[j] = int16(v)
			}
		default:
			dst := avutil.View[int32](dst)
			for j, v := range src {
				dst[j] = v << 8
			}
		}
	}
}

// osqUnsigned reads an unsigned Rice code.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code.
func osqUnsigned(r *bitio.LittleReader, k int) uint32 {
	high := uint32(r.Unary(512))
	return r.Bits(k) | high<<k
}

// osqSigned reads a signed Rice code. The sign is after the number.
//
// Parameters:
//   - r: the data.
//   - k: the parameter of the code.
func osqSigned(r *bitio.LittleReader, k int) int32 {
	v := int32(osqUnsigned(r, k))
	if r.Flag() {
		return -v
	}
	return v
}

// readParameters reads the predictor and the code of a channel.
//
// Parameters:
//   - r: the data.
func (c *osqChannel) readParameters(r *bitio.LittleReader) error {
	c.residual = 0
	c.predictor = osqUnsigned(r, 5)
	c.coding = osqCoding(osqUnsigned(r, 3))
	if c.predictor >= osqPredictors || c.coding > osqFixed {
		return audiodec.ErrPacket
	}
	if c.coding != osqSilence {
		if c.size = int(osqUnsigned(r, 4)); c.size == 0 || c.size >= 31 {
			return audiodec.ErrPacket
		}
	}
	if c.coding == osqAdaptive {
		c.average = osqAverage{}
	}
	return nil
}

// readBlock reads a block.
//
// Parameters:
//   - r: the data.
//   - samples: the number of samples in each channel.
func (d *osq) readBlock(r *bitio.LittleReader, samples int) error {
	r.Skip(1)
	hasDifference, hasLowZeros := r.Flag(), r.Flag()
	channels := d.channels[:d.Channels()]
	for i := range channels {
		if err := channels[i].readParameters(r); err != nil {
			return err
		}
	}
	first, second := &d.channels[0], &d.channels[1]
	for i := range samples {
		if first.next(r, i, hasLowZeros); r.Left() < 0 {
			return audiodec.ErrPacket
		}
		if len(channels) == 1 {
			continue
		}
		if hasDifference != d.hasDifference {
			d.hasDifference = hasDifference
			for j, v := range first.history[1:] {
				if hasDifference {
					v = -v
				}
				second.history[j] += v
			}
		}
		if second.next(r, i, hasLowZeros); r.Left() < 0 {
			return audiodec.ErrPacket
		}
		if hasDifference {
			second.samples[i] += first.samples[i]
		}
	}
	return nil
}

// next reads the next sample of a channel.
//
// Parameters:
//   - r: the data.
//   - index: the position of the sample in the block.
//   - hasLowZeros: true if the lowest 8 bits of the samples are zero, and are not in the data.
func (c *osqChannel) next(r *bitio.LittleReader, index int, hasLowZeros bool) {
	residual := int32(0)
	switch c.coding {
	case osqRice, osqAdaptive:
		residual = osqSigned(r, c.size)
	case osqFixed:
		shift := 32 - c.size
		residual = int32(r.Bits(c.size)) << shift >> shift
	}
	v := residual + c.predict()
	c.residual = residual
	if hasLowZeros {
		v <<= 8
	}
	c.samples[index] = v
	if c.coding == osqAdaptive {
		c.size = c.average.next(v)
	}
	copy(c.history[1:], c.history[:])
	if hasLowZeros {
		v /= 256
	}
	c.history[0] = v
}

// predict returns the prediction of the next sample.
func (c *osqChannel) predict() int32 {
	a, b, half := c.history[0], c.history[1], c.residual/2
	line, curve := 2*a-b, 3*(a-b)+c.history[2]
	switch c.predictor {
	case 1:
		return a
	case 2:
		return a + half
	case 3:
		return line
	case 4:
		return line + half
	case 5:
		return curve
	case 6:
		return curve + half
	case 7:
		return (line+curve)/2 + half
	case 8:
		return (line + curve) / 2
	case 9:
		return (line*2+curve)/3 + half
	case 10:
		return (line+curve*2)/3 + half
	case 11:
		return (a + b) / 2
	case 12:
		return b
	case 13:
		return (c.history[3] + b) / 2
	case 14:
		return (line+a)/2 + half
	}
	return 0
}

// osqAverage calculates the parameter of adaptive Rice codes from the last samples.
type osqAverage struct {
	values   [3]int64
	position int
	count    int
	sum      int64
}

// next adds a sample and returns the parameter for the next code. The sum has only the last three samples, but the count has all
// samples of the block.
//
// Parameters:
//   - v: the sample.
func (a *osqAverage) next(v int32) int {
	value := max(int64(v), -int64(v))
	a.sum += value - a.values[a.position]
	a.values[a.position] = value
	if a.position++; a.position == len(a.values) {
		a.position = 0
	}
	a.count++
	if a.sum == 0 {
		return 0
	}
	size := bits.Len32(uint32(a.sum/int64(a.count))*2-2) - 1
	if size >= 30 {
		return int(min(max(math.Floor(float64(a.sum)/1.4426952+0.5), 1), 31))
	}
	return max(size, 0)
}
