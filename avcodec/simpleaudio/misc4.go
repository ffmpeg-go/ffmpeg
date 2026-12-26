// Micronas SC-4 audio decoder
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavcodec/misc4.c in FFmpeg 9.1.

package simpleaudio

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// misc4Bytes is the number of bytes with codes in a frame.
const misc4Bytes = 29

const (
	misc4Fraction = 12 // The number of bits after the point in a prediction.
	misc4Weight   = 26 // The number of bits after the point in a weight.
)

// The tables of Micronas SC-4, with one entry for each code.
var (
	misc4Steps       = [16]uint32{4084, 18, 41, 64, 112, 198, 355, 1122, 1122, 355, 198, 112, 64, 41, 18, 4084}
	misc4Differences = [16]uint32{2048, 4, 135, 213, 273, 323, 373, 425, 425, 373, 323, 273, 213, 135, 4, 2048}
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "misc4", LongName: "Micronas SC-4 Audio", ChannelsFromData: true, New: newMisc4})
}

// misc4 decodes Micronas SC-4.
type misc4 struct {
	decoder
	marker   uint32 // The number at the start of a frame that has more header bytes.
	channels [2]misc4Channel
}

// misc4Channel is the state of a channel.
type misc4Channel struct {
	step        uint32
	prediction  int64
	weights     [6]int64
	differences [6]int64 // The last differences, with the newest one first.
}

// newMisc4 makes a decoder for Micronas SC-4.
//
// Parameters:
//   - stream: the format of the stream.
func newMisc4(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	if n := stream.Layout.Channels; n != 1 && n != 2 {
		return nil, audiodec.ErrChannels
	}
	if stream.SampleRate <= 0 {
		return nil, audiodec.ErrHeader
	}
	d := &misc4{decoder: newDecoder(stream, avutil.SampleS16)}
	switch stream.SampleRate {
	case 8000, 11025:
		d.marker = 0x11b
	case 16000, 32000:
		d.marker = 0x2b2
	}
	d.decode = d.frame
	return d, nil
}

// frame decodes the first frame of a packet.
//
// Parameters:
//   - data: the remaining bytes of the packet.
func (d *misc4) frame(data []byte) (used int, err error) {
	r := bitio.NewBytes(data)
	switch marker := r.Big32(); d.marker {
	case marker:
		r.Seek(5)
	case marker >> 16:
		r.Seek(3)
	default:
		r.Seek(0)
	}
	out := avutil.View[int16](d.NewFrame(2 * misc4Bytes / d.Channels()).Data[0])
	first, second := &d.channels[0], &d.channels[d.Channels()-1]
	for i := range misc4Bytes {
		codes := r.Byte()
		out[2*i], out[2*i+1] = first.decode(codes>>4), second.decode(codes&15)
		if r.Left() == 0 {
			clear(out[2*i+2:])
			return len(data), nil
		}
	}
	if r.Byte() != 0x55 {
		return 0, audiodec.ErrPacket
	}
	return r.Position(), nil
}

// decode decodes a code.
//
// Parameters:
//   - code: the code, from 0 to 15. Its highest bit is the sign of the difference.
func (c *misc4Channel) decode(code byte) int16 {
	size, difference := misc4Differences[code]+c.step>>2, int64(0)
	if exponent := size >> 7; exponent < 16 {
		difference = int64((size&0x7f + 0x80) << 7 >> (14 - exponent))
	}
	if code&8 != 0 {
		difference = -difference
	}
	change := (misc4Steps[code]*32 - c.step) & 0x1ffff // This is a signed number with 17 bits.
	c.step = min(max((change>>5+change>>16<<12+c.step)&0x1fff, 544), 5120)
	return clip16(int32(c.predict(difference) >> (misc4Fraction - 3)))
}

// predict changes the state for a new difference. It returns the sample with the fraction bits.
//
// Parameters:
//   - difference: the difference between the sample and the prediction.
func (c *misc4Channel) predict(difference int64) int64 {
	sample := difference<<misc4Fraction + c.prediction
	sign := int64(0)
	if difference != 0 {
		sign = 1 | difference>>63
	}
	for i, v := range c.differences {
		change := sign << (misc4Weight + 1)
		if v <= 0 {
			change = -change
		}
		c.weights[i] = c.weights[i]*255/256 + change
	}
	copy(c.differences[1:], c.differences[:5])
	c.differences[0] = -difference << (misc4Fraction - 8)
	c.prediction = sample
	for i, v := range c.differences {
		c.prediction += v * c.weights[i] >> misc4Weight
	}
	const limit = 16383 << misc4Fraction
	c.prediction = min(max(c.prediction, -limit), limit) * 9 / 10
	return sample
}
