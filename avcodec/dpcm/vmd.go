// Sierra VMD audio decoder
// Copyright (c) 2004 The FFmpeg Project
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

// Ported to Go from libavcodec/vmdaudio.c in FFmpeg 9.1.

package dpcm

import (
	"encoding/binary"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

// The types of the blocks of Sierra VMD.
const (
	vmdAudio   = 1 // The block has only sound.
	vmdInitial = 2 // The block starts with 32 flags. Each flag that is set is a chunk of silence.
	vmdSilence = 3 // The block is one chunk of silence.
)

// vmdHeader is the size of the header of a block.
const vmdHeader = 16

func init() {
	audiodec.Register(audiodec.Codec{Name: "vmdaudio", LongName: "Sierra VMD audio", New: newVMD})
}

// vmd decodes Sierra VMD. A block contains chunks with a constant number of samples.
type vmd struct {
	decoder
	silence byte // The value of a byte of silence.
	chunk   int  // The size of a chunk in the packet.
}

// newVMD makes a decoder for Sierra VMD.
//
// Parameters:
//   - stream: the format of the stream.
func newVMD(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	samples := avutil.SampleU8
	if stream.BitsPerCodedSample == 16 {
		samples = avutil.SampleS16
	}
	base, err := newDecoder(stream, samples)
	if err != nil {
		return nil, err
	}
	if stream.BlockAlign < 1 || stream.BlockAlign%base.Channels() != 0 {
		return nil, audiodec.ErrHeader
	}
	d := &vmd{decoder: *base, silence: 0x80, chunk: stream.BlockAlign}
	if samples == avutil.SampleS16 {
		d.steps, d.silence = signSteps(), 0
		d.chunk += d.Channels() // The first sample of each channel has two bytes.
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *vmd) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.packet))
}

// packet decodes a packet. It ignores a packet without a full header.
//
// Parameters:
//   - data: the packet.
func (d *vmd) packet(data []byte) error {
	if len(data) < vmdHeader {
		return nil
	}
	silent, kind := 0, data[6]
	switch data = data[vmdHeader:]; kind {
	case vmdAudio:
	case vmdInitial:
		if len(data) < 4 {
			return audiodec.ErrPacket
		}
		silent, data = bits.OnesCount32(binary.BigEndian.Uint32(data)), data[4:]
	case vmdSilence:
		silent, data = 1, nil
	default:
		return audiodec.ErrPacket
	}
	chunks := silent + len(data)/d.chunk
	if chunks == 0 || chunks >= 1<<31/d.Stream.BlockAlign {
		return audiodec.ErrPacket
	}
	out := d.NewFrame(chunks * d.Stream.BlockAlign / d.Channels()).Data[0]
	size := len(out) / chunks
	for i := range silent * size {
		out[i] = d.silence
	}
	for out = out[silent*size:]; len(out) > 0; out, data = out[size:], data[d.chunk:] {
		if d.steps == nil {
			copy(out[:size], data)
		} else {
			d.samples(avutil.View[int16](out[:size]), data[:d.chunk])
		}
	}
	return nil
}

// samples decodes a chunk with samples of 16 bits. The first sample of each channel is not compressed.
//
// Parameters:
//   - out: the output.
//   - data: the chunk.
func (d *vmd) samples(out []int16, data []byte) {
	channels := d.Channels()
	for i := range channels {
		out[i] = int16(binary.LittleEndian.Uint16(data[2*i:]))
		d.last[i] = int32(out[i])
	}
	d.steps.add(out[channels:], data[2*channels:], &d.last, channels)
}
