// APAC audio decoder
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


// Ported to Go from libavcodec/apac.c in FFmpeg 9.1.

package lossless

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	apacBlock      = 8   // The usual number of samples in a block.
	apacMostBits   = 17  // The maximum number of bits in a code.
	apacLeastRest  = 16  // The number of bits that the decoder must have before it starts a block.
	apacMostGrowth = 128 // The maximum number of samples for each byte.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "apac", LongName: "Marian's A-pac audio", New: newAPAC})
}

// apac is the decoder for A-pac. A code is a second difference. The blocks can start at any bit and in any packet.
type apac struct {
	audiodec.Base
	channels []apacChannel
	next     int    // The channel of the next block.
	rest     []byte // The data that the decoder did not use.
	skip     int    // The number of bits in the rest that the decoder used.
}

// apacChannel is the state of a channel.
type apacChannel struct {
	samples   []int32 // The samples that are not yet in a frame.
	hasHeader bool    // The decoder has the header of the next block, but not its codes.
	size      int     // The number of bits in a code.
	count     int     // The number of codes in a block.
	last      int32
	slope     int32 // The last difference between two samples.
}

// newAPAC creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newAPAC(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d, depth := &apac{Base: audiodec.NewBase(stream, avutil.SampleU8Planar)}, stream.BitsPerCodedSample
	if d.Channels() < 1 || d.Channels() > 2 {
		return nil, audiodec.ErrChannels
	}
	if depth < 8 || depth > 16 {
		return nil, audiodec.ErrHeader
	}
	if depth > 8 {
		d.Stream.SampleFormat = avutil.SampleS16Planar
	}
	d.channels = make([]apacChannel, d.Channels())
	for i := range d.channels {
		d.channels[i].size, d.channels[i].count = depth, apacBlock
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *apac) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet != nil {
		return d.Run(packet, emit, audiodec.Whole(func(data []byte) error {
			d.rest = append(d.rest, data...)
			return d.frame(false)
		}))
	}
	for len(d.rest) > 0 {
		if err := d.frame(true); err != nil || d.Frame() == nil {
			return err
		}
		if err := d.Send(emit, avutil.NoTimestamp, 0); err != nil {
			return err
		}
	}
	return nil
}

// frame decodes the data and makes a frame, unless the data is not sufficient for a block of each channel.
//
// Parameters:
//   - isLast: no more data follows.
func (d *apac) frame(isLast bool) error {
	r, most := bitio.NewReader(d.rest), len(d.rest)*apacMostGrowth
	r.Skip(d.skip)
	d.skip = 0
	if err := d.readBlocks(&r, isLast); err != nil {
		d.rest = d.rest[:0]
		return err
	}
	for i := range d.channels {
		most = min(most, len(d.channels[i].samples))
	}
	d.skip = r.Position() % 8
	d.rest = d.rest[:copy(d.rest, d.rest[min(r.Position()/8, len(d.rest)):])]
	if most == 0 {
		return nil // FFmpeg returns an empty frame here, unless the stream is at its end.
	}
	f := d.NewFrame(most)
	for i := range d.channels {
		samples := d.channels[i].samples
		if f.SampleFormat == avutil.SampleU8Planar {
			for j, v := range samples[:most] {
				f.Data[i][j] = uint8(v)
			}
		} else {
			dst := avutil.View[int16](f.Data[i])
			for j, v := range samples[:most] {
				dst[j] = int16(v)
			}
		}
		d.channels[i].samples = samples[:copy(samples, samples[most:])]
	}
	return nil
}

// readBlocks decodes blocks until the data is not sufficient for the next one.
//
// Parameters:
//   - r: the data.
//   - isLast: no more data follows.
func (d *apac) readBlocks(r *bitio.Reader, isLast bool) error {
	for r.Left() > 0 {
		for i := d.next; i < len(d.channels); i++ {
			c := &d.channels[i]
			if r.Left() < apacLeastRest && !isLast {
				d.next = i
				return nil
			}
			if !c.hasHeader && c.readHeader(r) {
				c.readHeader(r)
			}
			c.hasHeader = false
			if c.count == 0 {
				continue
			}
			if c.size < 0 || c.size > apacMostBits {
				c.size = d.Stream.BitsPerCodedSample
				return audiodec.ErrPacket
			}
			if r.Left() < c.count*c.size {
				if isLast {
					break
				}
				c.hasHeader, d.next = true, i
				return nil
			}
			for range c.count {
				c.slope += bitio.Unzigzag(r.Bits(c.size))
				c.last += c.slope
				c.samples = append(c.samples, c.last)
			}
		}
		d.next = 0
	}
	return nil
}

// readHeader reads the header of a block, which can change the size of the codes or the number of codes. The result is true if
// a second header follows.
//
// Parameters:
//   - r: the data.
func (c *apacChannel) readHeader(r *bitio.Reader) bool {
	if !r.Flag() {
		return false
	}
	switch r.Bits(2) {
	case 0:
		c.size--
	case 1:
		c.size++
	case 2:
		c.size = int(r.Bits(5))
	default:
		c.count = int(r.Bits(4))
		return true
	}
	return false
}
