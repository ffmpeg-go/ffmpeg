// Discworld II BMV audio decoder
// Copyright (c) 2011 Konstantin Shishkov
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

// Ported to Go from libavcodec/bmvaudio.c and libavcodec/pafaudio.c in FFmpeg 9.1.

package simpleaudio

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

const (
	bmvSamples = 32               // The number of samples in a block.
	bmvBlock   = 1 + 2*bmvSamples // The size of a block.

	pafList    = 256  // The number of samples in the list of a frame.
	pafSamples = 2205 // The number of samples in a frame.
	pafFrame   = 2 * (pafList + pafSamples)
)

// bmvScales contains the factors for the samples of BMV, multiplied by 32.
var bmvScales = [16]int32{16512, 8256, 4128, 2064, 1032, 516, 258, 192, 129, 88, 64, 56, 48, 40, 36, 32}

func init() {
	audiodec.Register(
		audiodec.Codec{Name: "bmv_audio", LongName: "Discworld II BMV audio", ChannelsFromData: true, New: newBMV},
		audiodec.Codec{Name: "paf_audio", LongName: "Amazing Studio Packed Animation File Audio", New: newPAF},
	)
}

// stereo decodes a codec that always has two channels and that does not use data from other packets.
type stereo struct{ decoder }

// newBMV makes a decoder for Discworld II BMV.
//
// Parameters:
//   - stream: the format of the stream.
func newBMV(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &stereo{newDecoder(stream, avutil.SampleS16)}
	d.Stream.Layout = avutil.DefaultLayout(2)
	d.decode = audiodec.Whole(d.bmv)
	return d, nil
}

// newPAF makes a decoder for Packed Animation File audio.
//
// Parameters:
//   - stream: the format of the stream.
func newPAF(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	if stream.Layout.Channels != 2 {
		return nil, audiodec.ErrChannels
	}
	d := &stereo{newDecoder(stream, avutil.SampleS16)}
	d.Stream.Layout = avutil.DefaultLayout(2)
	d.decode = audiodec.Whole(d.paf)
	return d, nil
}

// bmv decodes a BMV packet. The first byte is the number of blocks. A block has the scales of the two channels in one byte, and
// samples with 8 bits.
//
// Parameters:
//   - data: the packet.
func (d *stereo) bmv(data []byte) error {
	blocks, data := int(data[0]), data[1:]
	if blocks == 0 || len(data) < blocks*bmvBlock {
		return audiodec.ErrPacket
	}
	out := avutil.View[int16](d.NewFrame(blocks * bmvSamples).Data[0])
	for i := range blocks {
		block, samples := data[i*bmvBlock:][:bmvBlock], out[i*2*bmvSamples:][:2*bmvSamples]
		left, right := bmvScales[block[0]>>1&15], bmvScales[block[0]>>5|block[0]&1<<3]
		block = block[1:]
		for j := 0; j < 2*bmvSamples; j += 2 {
			samples[j] = clip16(left * int32(int8(block[j])) >> 5)
			samples[j+1] = clip16(right * int32(int8(block[j+1])) >> 5)
		}
	}
	return nil
}

// paf decodes a packet of Packed Animation File audio. Each frame has a list of 256 samples and the index of each sample in it.
//
// Parameters:
//   - data: the packet.
func (d *stereo) paf(data []byte) error {
	frames := len(data) / pafFrame
	if frames == 0 {
		return audiodec.ErrPacket
	}
	out := avutil.View[int16](d.NewFrame(frames * pafSamples).Data[0])
	var list [pafList]int16
	for i := range frames {
		frame := data[i*pafFrame:][:pafFrame]
		for j := range list {
			list[j] = int16(binary.LittleEndian.Uint16(frame[2*j:]))
		}
		for j, index := range frame[2*pafList:] {
			out[2*i*pafSamples+j] = list[index]
		}
	}
	return nil
}
