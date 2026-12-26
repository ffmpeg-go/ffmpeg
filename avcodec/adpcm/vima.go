// LucasArts VIMA decoder
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavcodec/vima.c in FFmpeg 9.1.

package adpcm

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/adpcm"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

const idVIMA avcodec.ID = "adpcm_vima"

func init() {
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: string(idVIMA), LongName: "LucasArts VIMA audio", ID: idVIMA, Type: avcodec.Audio,
		},
		ChannelsFromData: true,
		New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			d := &vimaDecoder{stream: *stream}
			d.stream.SampleFormat = avutil.SampleS16
			return d, nil
		},
	})
}

// These are the values of the VIMA format.
const (
	vimaHeaderSize = 13
	vimaShortest   = 4 // The number of bits in the shortest code.
	vimaIMA        = 'I'<<24 | 'M'<<16 | 'A'<<8 | '4'
	vimaSkip       = 1<<32 - 1 // A number of samples that shows that the packet has one more header.
)

// vimaChanges gives the change of the index for each code. There is one table for each number of bits, without the sign.
var vimaChanges = [...][]int8{
	{-1, -1, -1, -1, 1, 2, 4, 6},
	{-1, -1, -1, -1, -1, -1, -1, -1, 1, 1, 1, 2, 2, 4, 5, 6},
	{
		-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
		1, 1, 1, 1, 1, 2, 2, 2, 2, 4, 4, 4, 5, 5, 6, 6,
	},
	{
		-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
		-1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1, -1,
		1, 1, 1, 1, 1, 1, 1, 1, 1, 1, 2, 2, 2, 2, 2, 2,
		2, 2, 4, 4, 4, 4, 4, 4, 5, 5, 5, 5, 6, 6, 6, 6,
	},
}

// vimaBits returns the number of bits in the next code.
//
// Parameters:
//   - index: the position of the step.
func vimaBits(index int) int {
	switch {
	case index < 45:
		return vimaShortest
	case index < 59:
		return 5
	case index < 74:
		return 6
	}
	return 7
}

// vimaDifference returns the size of the difference for a code. Each bit of the code adds a part of the step.
//
// Parameters:
//   - code: the code without the sign.
//   - bits: the number of bits in the code.
//   - step: the step.
func vimaDifference(code, bits, step int) (difference int) {
	if code != 0 {
		difference = step >> (bits - 1)
	}
	for bit := 1 << (bits - 2); bit > 0; bit >>= 1 {
		if code&bit != 0 {
			difference += step
		}
		step >>= 1
	}
	return difference
}

// vimaDecoder converts packets to frames. Each packet is independent from the others.
type vimaDecoder struct {
	stream avcodec.Parameters
	frame  avutil.Frame
}

// Parameters returns the format of the frames.
func (d *vimaDecoder) Parameters() *avcodec.Parameters { return &d.stream }

// Decode makes a frame from one packet.
func (d *vimaDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	if len(packet.Data) < vimaHeaderSize {
		return adpcm.ErrPacket
	}
	in := bitio.NewReader(packet.Data)
	count := in.Bits(32)
	if count == vimaSkip {
		in.Skip(32)
		count = in.Bits(32)
	}
	if count > uint32(len(packet.Data)*2) {
		return adpcm.ErrPacket
	}
	var states [2]adpcm.State
	channels := 1
	if states[0].Index = int(in.Signed(8)); states[0].Index < 0 {
		states[0].Index, channels = ^states[0].Index, 2
	}
	states[0].Predictor = int(in.Signed(16))
	if channels == 2 {
		states[1].Index, states[1].Predictor = int(in.Signed(8)), int(in.Signed(16))
	}

	d.stream.Layout = avutil.DefaultLayout(channels)
	if count == 0 {
		return nil
	}
	f := &d.frame
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples = d.stream.SampleFormat, d.stream.SampleRate, d.stream.Layout, int(count)
	f.PTS, f.Duration, f.Key = packet.PTS, packet.Duration, true
	f.AllocateAudio()
	defer f.Release()
	out := avutil.View[int16](f.Data[0])
	if in.Peek(32) == vimaIMA {
		in.Skip(32)
		decodeVIMAasIMA(&in, out, channels)
	} else {
		for c := range channels {
			decodeVIMA(&in, &states[c], out[c:], channels)
		}
	}
	return emit(f)
}

// decodeVIMA reads the samples of one channel.
//
// Parameters:
//   - in: the packet.
//   - s: the state of the channel.
//   - out: the memory for the samples.
//   - channels: the number of channels.
func decodeVIMA(in *bitio.Reader, s *adpcm.State, out []int16, channels int) {
	for i := 0; i < len(out); i += channels {
		s.Index = min(max(s.Index, 0), adpcm.LastIndex)
		bits := vimaBits(s.Index)
		sign := 1 << (bits - 1)
		code := int(in.Bits(bits))
		isNegative := code&sign != 0
		code &^= sign
		if code == sign-1 {
			s.Predictor = int(in.Signed(16)) // The packet contains the sample itself.
		} else {
			difference := vimaDifference(code, bits, int(adpcm.Steps[s.Index]))
			if isNegative {
				difference = -difference
			}
			s.Predictor = adpcm.Clip16(s.Predictor + difference)
		}
		out[i] = int16(s.Predictor)
		s.Index += int(vimaChanges[bits-vimaShortest][code])
	}
}

// decodeVIMAasIMA reads a packet that has the codes of the usual IMA codec. All channels get the same samples.
//
// Parameters:
//   - in: the packet.
//   - out: the memory for the samples.
//   - channels: the number of channels.
func decodeVIMAasIMA(in *bitio.Reader, out []int16, channels int) {
	low := in.Bits(8)
	first := int(low | in.Bits(8)<<8)
	if first < 1<<15 {
		first++ // The C version reads this number as the difference of an MPEG coefficient.
	}
	s := adpcm.State{Predictor: int(int16(first)), Index: min(int(in.Bits(8)), adpcm.LastIndex)}
	for i := 0; i+channels <= len(out); i += channels {
		sample := adpcm.ExpandQT(&s, int(in.Bits(4)))
		for c := range channels {
			out[i+c] = sample
		}
	}
}
