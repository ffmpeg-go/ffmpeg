// CRI HCA decoder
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

// Ported to Go from libavcodec/hcadec.c in FFmpeg 9.1.

// Package hca contains the decoder for CRI HCA. Many games use this codec for music and speech.
package hca

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/audiodsp"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	bandCount    = 128 // The number of coefficients in a block.
	blockCount   = 8   // The number of blocks in a frame.
	maxScale     = 63  // The highest scale factor.
	sync         = 0xFFFF
	keepLevel    = 15 // The code of an intensity that tells that the last intensities continue.
	resolution   = 8  // The first resolution that has a sign bit in place of a table.
	headerMarker = "HCA\x00"
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "hca", LongName: "CRI HCA", New: newDecoder})
}

// channel contains the data of a channel.
type channel struct {
	role         role
	count        int // The number of bands in the packet.
	coefficients [bandCount]float32
	output       [bandCount]float32 // The output of the transform.
	previous     [bandCount]float32 // The output of the transform for the last block.
	scaleFactors [bandCount]uint8
	groupScales  [bandCount]uint8
	resolutions  [bandCount]uint8
	steps        [bandCount]float32
	intensities  [blockCount]uint8
}

// decoder is the decoder for CRI HCA.
type decoder struct {
	audiodec.Base
	header
	isReady   bool // The decoder has a correct header.
	cipher    *cipher
	levels    [bandCount]int
	transform *tx.Transform[float32]
	channels  []channel
	clear     []byte // The packet without the cipher.
}

// newDecoder creates a decoder. If the stream has no header, the header is in the first packet.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar)}
	if d.Channels() <= 0 || d.Channels() > maxTracks {
		return nil, audiodec.ErrChannels
	}
	var err error
	if d.transform, err = tx.New[float32](tx.MDCT, bandCount, true, 1.0/8, 0); err != nil {
		return nil, err
	}
	if len(stream.Extradata) > 0 {
		err = d.start(stream.Extradata)
	}
	return d, err
}

// start prepares the decoder for a new header.
//
// Parameters:
//   - data: the header.
func (d *decoder) start(data []byte) (err error) {
	d.isReady = false
	d.channels = make([]channel, d.Channels())
	if d.header, err = readHeader(data); err != nil {
		return err
	}
	d.cipher = newCipher(d.header.cipher, d.key, d.subkey)
	d.levels = d.hearingLevels(d.Stream.SampleRate)
	for i, role := range d.roles(d.Channels()) {
		if i < len(d.channels) {
			d.channels[i].role, d.channels[i].count = role, d.baseBands
			if role != follower {
				d.channels[i].count += d.stereoBands
			}
		}
	}
	d.isReady = true
	return nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	for i := range d.channels {
		d.channels[i].previous = [bandCount]float32{}
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	data, err := d.open(packet.Data)
	if err != nil || len(data) == 0 {
		return err
	}
	d.decode(data)
	return d.Send(emit, packet.PTS, packet.Duration)
}

// open reads the header, if there is one, and removes the cipher. It returns the data of the frame, which is empty if the packet
// has only a header.
//
// Parameters:
//   - data: the packet.
func (d *decoder) open(data []byte) ([]byte, error) {
	if len(data) <= 8 {
		return nil, audiodec.ErrPacket
	}
	start := 0
	if data[0] != 0xFF || data[1] != 0xFF {
		start = int(data[6])<<8 | int(data[7])
		if string(data[:4]) != headerMarker || start > len(data) {
			return nil, audiodec.ErrPacket
		}
		if err := d.start(data[:start]); err != nil || start == len(data) {
			return nil, err
		}
	}
	if !d.isReady {
		return nil, audiodec.ErrHeader
	}
	data = data[start:]
	if d.key != 0 || d.subkey != 0 {
		d.clear = d.cipher.apply(d.clear, data)
		data = d.clear
	}
	if len(data) < 2 || data[0] != 0xFF || data[1] != 0xFF {
		return nil, audiodec.ErrPacket
	}
	return data, nil
}

// decode decodes a frame.
//
// Parameters:
//   - data: the data of the frame.
func (d *decoder) decode(data []byte) {
	r := bitio.NewReader(data)
	r.Skip(16)
	noise := int(r.Bits(9)) << 8
	noise -= int(r.Bits(7))
	for i := range d.channels {
		d.readScales(&d.channels[i], &r, noise)
	}
	outputs := audiodec.Planes[float32](d.NewFrame(blockCount * bandCount))
	for block := range blockCount {
		for i := range d.channels {
			d.channels[i].readCoefficients(&r)
		}
		for i := range d.channels {
			d.extend(&d.channels[i])
		}
		for i := range d.channels {
			if d.channels[i].role == leader {
				d.split(&d.channels[i], &d.channels[i+1], block)
			}
		}
		for i := range d.channels {
			c := &d.channels[i]
			d.transform.Real(c.output[:], c.coefficients[:], 1)
			audiodsp.Overlap.Best(outputs[i][block*bandCount:][:bandCount], c.previous[bandCount/2:], c.output[:bandCount/2], window[:])
			c.previous = c.output
		}
	}
}

// readScales reads the scale factors of a channel and calculates the resolution of each band.
//
// Parameters:
//   - c: the channel.
//   - r: the packet.
//   - noise: the noise level of the frame.
func (d *decoder) readScales(c *channel, r *bitio.Reader, noise int) {
	c.readScaleFactors(r)
	if c.role == follower {
		if c.intensities[0] = uint8(r.Bits(4)); c.intensities[0] < keepLevel {
			for i := range c.intensities[1:] {
				c.intensities[1+i] = uint8(r.Bits(4))
			}
		}
	} else {
		for i := range d.groups {
			c.groupScales[i] = uint8(r.Bits(6))
		}
	}
	for i, factor := range c.scaleFactors[:c.count] {
		c.resolutions[i] = 0
		if factor != 0 {
			distance := d.levels[i] + (noise+i)>>8 - int(factor)*5>>1 + 2
			c.resolutions[i] = resolutions[min(max(distance, 0), len(resolutions)-1)]
		}
		c.steps[i] = scaleValues[factor] * stepSizes[c.resolutions[i]]
	}
}

// readScaleFactors reads the scale factors of a channel. Usually the packet has the differences between them.
//
// Parameters:
//   - r: the packet.
func (c *channel) readScaleFactors(r *bitio.Reader) {
	factors := c.scaleFactors[:c.count]
	switch bits := int(r.Bits(3)); {
	case bits > 5:
		for i := range factors {
			factors[i] = uint8(r.Bits(6))
		}
	case bits > 0:
		factor, escape := int(r.Bits(6)), 1<<bits-1
		c.scaleFactors[0] = uint8(factor)
		for i := 1; i < len(factors); i++ {
			if delta := int(r.Bits(bits)); delta == escape {
				factor = int(r.Bits(6))
			} else {
				factor = min(max(factor+delta-escape>>1, 0), maxScale)
			}
			factors[i] = uint8(factor)
		}
	default:
		c.scaleFactors = [bandCount]uint8{}
	}
}

// readCoefficients reads the coefficients of a block.
//
// Parameters:
//   - r: the packet.
func (c *channel) readCoefficients(r *bitio.Reader) {
	for i := range c.count {
		scale := int(c.resolutions[i])
		if scale == 0 {
			c.coefficients[i] = 0
			continue
		}
		bits := int(codeBits[scale])
		code := int(r.Peek(bits))
		value := 0
		if scale < resolution {
			value = int(shortCodeValues[scale<<4+code])
			bits = int(shortCodeBits[scale<<4+code])
		} else {
			value = (code>>1 ^ -(code & 1)) + code&1 // The lowest bit is the sign.
			if value == 0 {
				bits-- // A zero has no sign.
			}
		}
		r.Skip(bits)
		c.coefficients[i] = float32(value) * c.steps[i]
	}
	clear(c.coefficients[c.count:])
}

// extend calculates the highest bands from the bands below them, in the opposite direction.
//
// Parameters:
//   - c: the channel.
func (d *decoder) extend(c *channel) {
	if c.role == follower || d.groupBands == 0 {
		return
	}
	target := d.baseBands + d.stereoBands
	source := target - 1
	for _, scale := range c.groupScales[:d.groups] {
		for i := 0; i < d.groupBands && target < d.bands && source >= 0; i++ {
			difference := min(max(int(scale)-int(c.scaleFactors[source]), -64), 63)
			c.coefficients[target] = scaleRatios[64+difference] * c.coefficients[source]
			target++
			source--
		}
	}
	c.coefficients[bandCount-1] = 0
}

// split calculates the high bands of two channels from those of the first one.
//
// Parameters:
//   - first, second: the channels.
//   - block: the position of the block in the frame.
func (d *decoder) split(first, second *channel, block int) {
	left := intensityRatios[second.intensities[block]]
	right := left - 2
	for i := d.baseBands; i < d.bands; i++ {
		v := first.coefficients[i]
		first.coefficients[i], second.coefficients[i] = v*left, v*right
	}
}
