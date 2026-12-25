// Raw Video Decoder and Encoder
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/rawdec.c and libavcodec/rawenc.c in FFmpeg 9.1.

// Package rawvideo contains the decoder and the encoder for video without compression.
//
// The code for the tags of the AVI, MOV and NUT formats will come with those formats.
package rawvideo

import (
	"fmt"

	"github.com/ffmpeg-go/ffmpeg/avcodec"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

func init() {
	d := avcodec.Descriptor{Name: "rawvideo", LongName: "raw video", ID: avcodec.RawVideo, Type: avcodec.Video}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: newDecoder})
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{Descriptor: d, New: newEncoder})
}

// codec is the part that the decoder and the encoder have in common.
type codec struct {
	parameters avcodec.Parameters
	frameSize  int
}

// newCodec checks the size and the pixel format of a stream.
//
// Parameters:
//   - stream: the format of the stream.
func newCodec(stream *avcodec.Parameters) (codec, error) {
	size, err := avutil.ImageSize(stream.PixelFormat, stream.Width, stream.Height)
	return codec{*stream, size}, err
}

// Parameters returns the format of the stream.
func (c *codec) Parameters() *avcodec.Parameters { return &c.parameters }

// paletteSize is the number of bytes in a palette.
const paletteSize = 1024

// decoder makes frames that use the memory of the packets.
type decoder struct {
	codec
	frame   avutil.Frame
	palette [paletteSize]byte // The palette of the last frame. A short packet uses it again.
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	c, err := newCodec(stream)
	return &decoder{codec: c}, err
}

// Decode makes a frame from one packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	p := &d.parameters
	data, buffer := packet.Data, packet.Buffer()
	want := d.frameSize
	if p.PixelFormat == avutil.PixelFormatPAL8 {
		want -= paletteSize // The palette is optional.
	}
	if len(data) < want {
		return fmt.Errorf("packet has %d bytes, but a frame needs %d: %w", len(data), want, avutil.ErrInvalidData)
	}
	if p.PixelFormat == avutil.PixelFormatPAL8 {
		if palette := data[want:]; len(palette) <= paletteSize {
			copy(d.palette[:], palette)
		}
		if len(data) != d.frameSize {
			buffer = avutil.NewBuffer(d.frameSize)
			defer buffer.Release()
			copy(buffer.Data, data[:want])
			copy(buffer.Data[want:], d.palette[:])
			data = buffer.Data
		}
	}
	f := &d.frame
	defer f.Release()
	f.PixelFormat, f.Width, f.Height = p.PixelFormat, p.Width, p.Height
	f.PTS, f.Duration = packet.PTS, packet.Duration
	if err := f.SetImage(data); err != nil {
		return err
	}
	f.SetBuffer(buffer)
	return emit(f)
}

// encoder copies the pixels and removes the padding between the rows.
type encoder struct{ codec }

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
func newEncoder(frames *avcodec.Parameters, _ *avutil.Options) (avcodec.Encoder, error) {
	c, err := newCodec(frames)
	c.parameters.ID = avcodec.RawVideo
	c.parameters.BitsPerCodedSample = frames.PixelFormat.Descriptor().BitsPerPixel()
	return &encoder{c}, err
}

// Encode makes a packet from one frame.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	if frame.Width != e.parameters.Width || frame.Height != e.parameters.Height || frame.PixelFormat != e.parameters.PixelFormat {
		return fmt.Errorf("change of the frame format: %w", avutil.ErrUnsupported)
	}
	var packet avcodec.Packet
	packet.Allocate(e.frameSize)
	defer packet.Release()
	if err := frame.CopyImage(packet.Data); err != nil {
		return err
	}
	packet.PTS, packet.Duration = frame.PTS, frame.Duration
	return emit(&packet)
}
