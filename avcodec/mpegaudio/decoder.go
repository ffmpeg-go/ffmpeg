// MPEG Audio decoder
// Copyright (c) 2001, 2002 Fabrice Bellard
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

// Ported to Go from libavcodec/mpegaudiodec_template.c, libavcodec/mpegaudiodec_float.c and libavcodec/mpegaudiodec_fixed.c in FFmpeg 9.1.

package mpegaudio

import (
	"encoding/binary"
	"fmt"
	"slices"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

func init() {
	for _, c := range []struct {
		id   avcodec.ID
		name string
	}{
		{MP1, "MP1 (MPEG audio layer 1)"}, {MP2, "MP2 (MPEG audio layer 2)"}, {MP3, "MP3 (MPEG audio layer 3)"},
		{MP3ADU, "ADU (Application Data Unit) MP3 (MPEG audio layer 3)"},
	} {
		d := avcodec.Descriptor{Name: string(c.id) + "float", LongName: c.name, ID: c.id, Type: avcodec.Audio}
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, Preferred: c.id == MP3 || c.id == MP3ADU, New: newDecoder(&floatFunctions)})
		d.Name = string(c.id)
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: newDecoder(&fixedFunctions)})
	}
}

const (
	backstepSize   = 512 // The largest number of bytes that layer 3 uses from the packets before the present one.
	extraBytes     = 24
	lastBufferSize = 2*backstepSize + extraBytes
)

// frameDecoder decodes the frames of one stream. T is the type of the numbers and O is the type of the output samples.
type frameDecoder[T number, O output] struct {
	*functions[T, O]
	header Header
	adu    bool // Each packet has all its data.
	bits   source

	bandSamples [maxChannels][36][bands]T
	synthesis   [maxChannels]synthesis[T]
	rounding    rounding
	layer3      layer3[T]
}

// decoder converts packets to frames.
type decoder[T number, O output] struct {
	frameDecoder[T, O]
	parameters avcodec.Parameters
	frame      avutil.Frame
	outputs    [maxChannels][]O
}

// newDecoder returns the function that makes a decoder.
//
// Parameters:
//   - f: the functions for the type of the numbers.
func newDecoder[T number, O output](f *functions[T, O]) func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
		d := &decoder[T, O]{parameters: *stream}
		d.functions, d.adu = f, stream.ID == MP3ADU
		d.parameters.SampleFormat = f.format
		return d, nil
	}
}

// Parameters returns the format of the frames.
func (d *decoder[T, O]) Parameters() *avcodec.Parameters { return &d.parameters }

// Decode makes a frame from one packet.
func (d *decoder[T, O]) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	data := packet.Data
	if !d.adu {
		// Some files have zeros between the packets.
		start := slices.IndexFunc(data, func(b byte) bool { return b != 0 })
		data = data[max(start, 0):]
	}
	if len(data) < HeaderSize {
		return fmt.Errorf("the packet is too small: %w", avutil.ErrInvalidData)
	}
	start := binary.BigEndian.Uint32(data)
	switch {
	case d.adu:
		start |= 0xffe00000 // The stream has other data in the synchronization code.
	case start>>8 == 'T'<<16|'A'<<8|'G':
		return nil // An ID3 tag at the end of a file.
	}
	header, err := ParseHeader(start)
	if err != nil {
		return err
	}
	d.header = header
	if !d.adu {
		if header.FrameSize <= 0 {
			return fmt.Errorf("a frame without a size is not supported: %w", avutil.ErrInvalidData)
		}
		data = data[:min(len(data), header.FrameSize)]
	}
	p := &d.parameters
	if p.BitRate == 0 {
		p.BitRate = int64(header.BitRate)
	}
	blocks, err := d.decodeFrame(data)
	if err != nil {
		if len(data) < len(packet.Data) && !d.adu {
			return nil // Other data in the packet can be good. FFmpeg also ignores this error.
		}
		return err
	}
	p.SampleRate, p.Layout, p.FrameSize = header.SampleRate, avutil.DefaultLayout(header.Channels), header.Samples()

	f := &d.frame
	defer f.Release()
	f.SampleFormat, f.SampleRate, f.Layout, f.Samples = p.SampleFormat, p.SampleRate, p.Layout, p.FrameSize
	f.PTS, f.Duration, f.Key = packet.PTS, packet.Duration, true
	f.AllocateAudio()
	for c := range header.Channels {
		d.outputs[c] = avutil.View[O](f.Data[c])
	}
	d.synthesize(d.outputs[:header.Channels], blocks)
	return emit(f)
}

// decodeFrame decodes a packet to samples of the frequency bands. The result is the number of blocks with 32 samples.
//
// Parameters:
//   - data: the packet, with the header.
func (d *frameDecoder[T, O]) decodeFrame(data []byte) (int, error) {
	d.bits = newSource(data[HeaderSize:])
	if d.header.Protected {
		d.bits.Skip(16) // FFmpeg shows a message if the checksum is not correct, and it decodes the frame.
	}
	switch d.header.Layer {
	case 1:
		d.decodeLayer1()
		return 12, nil
	case 2:
		d.decodeLayer2()
		return 36, nil
	}
	return d.decodeLayer3(data[HeaderSize:])
}

// synthesize converts the samples of the frequency bands to the output samples.
//
// Parameters:
//   - outputs: the samples of each channel.
//   - blocks: the number of blocks with 32 samples.
func (d *frameDecoder[T, O]) synthesize(outputs [][]O, blocks int) {
	for c, dst := range outputs {
		s := &d.synthesis[c]
		for i := range blocks {
			buffer := (*[bands + 512]T)(s.buffer[s.offset:])
			d.transform(buffer, &d.bandSamples[c][i])
			copy(buffer[512:], buffer[:bands]) // Thus the window does not need the start of the buffer again.
			d.window((*[bands]O)(dst[bands*i:]), buffer, &d.rounding)
			s.offset = (s.offset - bands) & 511
		}
	}
}

// synthesis is the memory of the synthesis filter for one channel.
type synthesis[T number] struct {
	buffer [2 * 512]T
	offset int
}

// source reads the bits of a frame. As in FFmpeg, its position does not go past the end by more than 8 bits.
type source struct {
	bitio.Reader
	size int // The number of bits.
}

// newSource makes a source.
//
// Parameters:
//   - data: the data.
func newSource(data []byte) source { return source{bitio.NewReader(data), 8 * len(data)} }

// Position returns the number of bits before the next one.
func (s *source) Position() int { return min(s.Reader.Position(), s.size+8) }

// Move changes the position. It stays between the start and the end.
//
// Parameters:
//   - n: the number of bits. It can be negative.
func (s *source) Move(n int) { s.SetPosition(min(max(s.Position()+n, 0), s.size+8)) }
