// FTR Voice decoder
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

// Ported to Go from libavcodec/ftr.c in FFmpeg 9.1.

// Package ftr contains the decoder and the parser for FTR Voice. A packet has some AAC frames, and each of them has one or more of
// the channels.
package ftr

import (
	"bytes"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/aac"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
)

const (
	mostChannels = 64
	leastRest    = 8 // The minimum number of bytes for a frame and the data after it.
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "ftr", LongName: "FTR Voice", New: newDecoder})
}

// decoder is the decoder for FTR Voice. It gives each AAC frame of a packet to a different AAC decoder.
type decoder struct {
	audiodec.Base
	parts []avcodec.Decoder
}

// newDecoder creates a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleFloatPlanar)}
	if d.Channels() < 1 || d.Channels() > mostChannels {
		return nil, audiodec.ErrChannels
	}
	descriptor, err := avcodec.FindDecoder(avcodec.AAC)
	if err != nil {
		return nil, err
	}
	for range d.Channels() {
		part, err := descriptor.New(&avcodec.Parameters{Type: avcodec.Audio, ID: avcodec.AAC}, avutil.NewOptions(nil))
		if err != nil {
			d.Close()
			return nil, err
		}
		d.parts = append(d.parts, part)
	}
	return d, nil
}

// Close releases the memory of the AAC decoders.
func (d *decoder) Close() {
	for _, part := range d.parts {
		avcodec.Close(part)
	}
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() {
	for _, part := range d.parts {
		if flusher, ok := part.(avcodec.Flusher); ok {
			flusher.Flush()
		}
	}
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame decodes a frame.
//
// Parameters:
//   - data: the packet.
func (d *decoder) frame(data []byte) (used int, err error) {
	defer func() {
		if err != nil {
			d.Discard()
		}
	}()
	for i, channels := 0, 0; channels < d.Channels(); i++ {
		rest := data[used:]
		header, err := aac.ParseADTSHeader(rest)
		if err != nil || len(rest) < leastRest || header.FrameSize > len(rest) {
			return 0, audiodec.ErrPacket
		}
		part := restore(rest[:header.FrameSize])
		used += len(part)
		count := 0
		err = d.parts[i].Decode(&avcodec.Packet{Data: part}, func(f *avutil.Frame) error {
			if count == 0 {
				count = f.Layout.Channels
				return d.join(f, channels)
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
		if count == 0 {
			return 0, audiodec.ErrPacket
		}
		channels += count
	}
	return used, nil
}

// join copies the channels of an AAC frame to the frame of this decoder. The first AAC frame gives the number of samples.
//
// Parameters:
//   - source: the AAC frame.
//   - channel: the first channel.
func (d *decoder) join(source *avutil.Frame, channel int) error {
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = source.SampleRate
	}
	f := d.Frame()
	if f == nil {
		f = d.NewFrame(source.Samples)
	}
	if source.SampleRate != d.Stream.SampleRate || source.Samples != f.Samples || source.SampleFormat != f.SampleFormat ||
		channel+source.Layout.Channels > d.Channels() {
		return audiodec.ErrPacket
	}
	for i, plane := range source.Data {
		copy(f.Data[channel+i], plane)
	}
	return nil
}

// restore returns an AAC frame in its usual form. The format changes some of the bytes of a frame, and a flag in the header shows
// this.
//
// Parameters:
//   - data: the frame.
func restore(data []byte) []byte {
	if len(data) <= 12 || data[3]&0x20 == 0 {
		return data
	}
	data = bytes.Clone(data)
	data[8], data[10] = ^data[10], ^data[8]
	data[9], data[11], data[12] = ^data[9], ^data[11], ^data[12]
	return data
}
