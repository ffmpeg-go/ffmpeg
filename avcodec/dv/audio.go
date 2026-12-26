// Ulead DV audio decoder
//
// Copyright (c) 2012 Laurent Aimar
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

// Ported to Go from libavcodec/dvaudiodec.c, libavcodec/dvaudio.h and libavcodec/dvaudio_parser.c in FFmpeg 9.1.

package dv

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

const (
	audioSize525 = 7200 // The size of the audio of a frame with 525 lines.
	audioSize625 = 8640
	audioTag525  = 0x0215 // The code of the codec in an AVI file.
	audioTag625  = 0x0216
	audioPack    = 244 // The position of the parameters in the audio of a frame.
	difBlock     = 80  // The size of a block of the tape.
	difHeader    = 8   // The number of bytes before the samples of a block.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "dvaudio", LongName: "Ulead DV Audio", ChannelsFromData: true, New: newAudio})
	avcodec.RegisterParser(&avcodec.ParserDescriptor{
		Name: "dvaudio", Codecs: []avcodec.ID{"dvaudio"}, New: func() avcodec.FrameParser { return audioParser{} },
	})
}

// audioSamples returns the number of samples for each channel in a frame.
//
// Parameters:
//   - pack: the parameters of the audio, without the byte for their type.
//   - size: the size of the audio of a frame.
func audioSamples(pack []byte, size int) int {
	variants := &samples525
	if size == audioSize625 {
		variants = &samples625
	}
	return variants[min(pack[3]>>3&7, 2)] + int(pack[0]&0x3F)
}

// audioParser is the parser for the audio of DV. Each packet of the file is one frame.
type audioParser struct{}

// Parse implements [avcodec.FrameParser].
func (audioParser) Parse(parent *avcodec.Parser, stream *avcodec.Parameters, data []byte) (frame []byte, used int) {
	if len(data) >= audioPack+4 {
		parent.Duration = audioSamples(data[audioPack:], stream.BlockAlign)
	}
	return data, len(data)
}

// audioDecoder is the decoder for the audio of DV that is not together with the video. The blocks have the same sequence of the
// samples as on the tape.
type audioDecoder struct {
	audiodec.Base
	size     int   // The size of a frame.
	is12Bit  bool  // Three bytes contain the samples of the two channels.
	shuffle  []int // The position of each sample of the first channel.
	extended []byte
}

// newAudio creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newAudio(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &audioDecoder{Base: audiodec.NewBase(stream, avutil.SampleS16), is12Bit: stream.BitsPerCodedSample == 12}
	switch {
	case stream.Tag == audioTag525:
		d.size = audioSize525
	case stream.Tag == audioTag625:
		d.size = audioSize625
	case stream.BlockAlign == audioSize525 || stream.BlockAlign == audioSize625:
		d.size = stream.BlockAlign
	default:
		return nil, audiodec.ErrHeader
	}
	d.Stream.Layout = avutil.Stereo
	blocks, width := 15, 2 // The number of blocks for each of the three parts of a channel, and the size of a sample.
	if d.size == audioSize625 {
		blocks = 18
	}
	if d.is12Bit {
		width = 3
	}
	d.shuffle = make([]int, samples625[0]+0x3F)
	for i := range d.shuffle {
		block := (21*(i%3) + 9*(i/3) + i/blocks%3) % (3 * blocks)
		d.shuffle[i] = difBlock*block + width*(i/(3*blocks)) + difHeader
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *audioDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame decodes the first frame of a packet. It returns the size of the frame.
//
// Parameters:
//   - data: the packet.
func (d *audioDecoder) frame(data []byte) (used int, err error) {
	if len(data) < d.size {
		return 0, audiodec.ErrPacket
	}
	samples := audioSamples(data[audioPack:], d.size)
	out := avutil.View[int16](d.NewFrame(samples).Data[0])
	if len(data) < d.size+2 { // The last samples of an incorrect frame can be after its end.
		d.extended = append(append(d.extended[:0], data...), 0, 0)
		data = d.extended
	}
	for i, position := range d.shuffle[:samples] {
		var left, right uint16
		if d.is12Bit {
			v := data[position:][:3]
			left = Expand12(uint16(v[0])<<4 | uint16(v[2]>>4))
			right = Expand12(uint16(v[1])<<4 | uint16(v[2]&0xF))
		} else {
			left = binary.BigEndian.Uint16(data[position:])
			right = binary.BigEndian.Uint16(data[position+d.size/2:])
		}
		out[2*i], out[2*i+1] = int16(left), int16(right)
	}
	return d.size, nil
}

// Expand12 changes a sample with 12 bits to 16 bits. The code of a sample is similar to a number with an exponent.
//
// Parameters:
//   - sample: the sample.
func Expand12(sample uint16) uint16 {
	if sample >= 0x800 {
		sample |= 0xF000
	}
	switch shift := sample & 0xF00 >> 8; {
	case shift < 2 || shift > 13:
		return sample
	case shift < 8:
		shift--
		return (sample - 256*shift) << shift
	default:
		shift = 14 - shift
		return (sample+256*shift+1)<<shift - 1
	}
}
