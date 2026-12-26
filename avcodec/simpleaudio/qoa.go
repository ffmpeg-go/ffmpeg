// QOA decoder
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

// Ported to Go from libavcodec/qoadec.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const (
	qoaSlice  = 20                            // The number of samples in a slice. A slice has 64 bits.
	qoaHeader = 8                             // The number of bytes before the state of the channels.
	qoaState  = 2 * 2 * len(qoaLMS{}.history) // The size of the state of a channel in a frame.
)

// qoaDifferences contains the difference for each scale factor and code. The odd codes are the negative values of the even ones.
var qoaDifferences = func() (table [16][8]int32) {
	for i, row := range [16][4]int32{
		{1, 3, 5, 7}, {5, 18, 32, 49}, {16, 53, 95, 147}, {34, 113, 203, 315},
		{63, 210, 378, 588}, {104, 345, 621, 966}, {158, 528, 950, 1477}, {228, 760, 1368, 2128},
		{316, 1053, 1895, 2947}, {422, 1405, 2529, 3934}, {548, 1828, 3290, 5117}, {696, 2320, 4176, 6496},
		{868, 2893, 5207, 8099}, {1064, 3548, 6386, 9933}, {1286, 4288, 7718, 12005}, {1536, 5120, 9216, 14336},
	} {
		for j, v := range row {
			table[i][2*j], table[i][2*j+1] = v, -v
		}
	}
	return table
}()

func init() {
	audiodec.Register(audiodec.Codec{Name: "qoa", LongName: "QOA (Quite OK Audio)", ChannelsFromData: true, New: newQOA})
}

// qoa decodes QOA. Each frame contains the full state of the decoder.
type qoa struct{ decoder }

// qoaLMS predicts a sample from the last four samples of a channel. It uses the sign-sign LMS method.
type qoaLMS struct {
	history, weights [4]int32
}

// newQOA makes a decoder for QOA.
//
// Parameters:
//   - stream: the format of the stream.
func newQOA(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &qoa{newDecoder(stream, avutil.SampleS16)}
	d.decode = audiodec.Whole(d.packet)
	return d, nil
}

// packet decodes a packet, which has one frame.
//
// Parameters:
//   - data: the packet.
func (d *qoa) packet(data []byte) error {
	r := bitio.NewBytes(data)
	channels, rate := int(r.Byte()), int(r.Big24())
	samples, size := int(r.Big16()), int(r.Big16())
	if channels == 0 || rate == 0 {
		return audiodec.ErrPacket
	}
	if channels != d.Channels() {
		d.Stream.Layout = avutil.DefaultLayout(channels)
	}
	d.Stream.SampleRate = rate
	slices := (samples + qoaSlice - 1) / qoaSlice
	if samples == 0 || size > len(data) || len(data) < qoaHeader+channels*(qoaState+8*slices) {
		return audiodec.ErrPacket
	}
	out := avutil.View[int16](d.NewFrame(samples).Data[0])
	codes := data[qoaHeader+channels*qoaState:]
	for i := range channels {
		p := newQOALMS(data[qoaHeader+i*qoaState:][:qoaState])
		for j := range slices {
			slice := binary.BigEndian.Uint64(codes[8*(j*channels+i):])
			p.decode(out[j*qoaSlice*channels+i:], channels, min(qoaSlice, samples-j*qoaSlice), slice)
		}
	}
	return nil
}

// newQOALMS reads the state of a channel.
//
// Parameters:
//   - data: the last four samples and the weights.
func newQOALMS(data []byte) (p qoaLMS) {
	for i := range p.history {
		p.history[i] = int32(int16(binary.BigEndian.Uint16(data[2*i:])))
		p.weights[i] = int32(int16(binary.BigEndian.Uint16(data[2*(i+len(p.history)):])))
	}
	return p
}

// decode decodes a slice.
//
// Parameters:
//   - out: the output, which starts with the first sample of the channel.
//   - channels: the distance between two samples in the output.
//   - samples: the number of samples.
//   - slice: the scale factor and the codes. The first ones are in the highest bits.
func (p *qoaLMS) decode(out []int16, channels, samples int, slice uint64) {
	differences := &qoaDifferences[slice>>60]
	for i := range samples {
		difference := differences[slice>>57&7]
		slice <<= 3
		h, w := &p.history, &p.weights
		sample := clip16((h[0]*w[0]+h[1]*w[1]+h[2]*w[2]+h[3]*w[3])>>13 + difference)
		out[i*channels] = sample
		// The sign of each old sample selects the direction in which its weight changes.
		change := difference >> 4
		for j, v := range h {
			sign := v >> 31
			w[j] += change ^ sign - sign
		}
		h[0], h[1], h[2], h[3] = h[1], h[2], h[3], int32(sample)
	}
}
