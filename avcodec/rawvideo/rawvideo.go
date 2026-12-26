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
package rawvideo

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := avcodec.Descriptor{Name: "rawvideo", LongName: "raw video", ID: avcodec.RawVideo, Type: avcodec.Video}
	decoder := d
	decoder.Options = []string{"top"}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: decoder, New: newDecoder})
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

// encoder copies the pixels and removes the padding between the rows.
type encoder struct{ codec }

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
func newEncoder(frames *avcodec.Parameters, _ *avutil.Options) (avcodec.Encoder, error) {
	c, err := newCodec(frames)
	c.parameters.ID = avcodec.RawVideo
	if c.parameters.Tag == 0 {
		c.parameters.Tag = Tag(frames.PixelFormat)
	}
	c.parameters.BitsPerCodedSample = frames.PixelFormat.Descriptor().BitsPerPixel()
	if r := frames.FrameRate; r.Num > 0 && r.Den > 0 {
		c.parameters.BitRate = int64(c.parameters.BitsPerCodedSample) * int64(frames.Width) * int64(frames.Height) * int64(r.Num) / int64(r.Den)
	}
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
	packet.SetTimes(frame)
	return emit(&packet)
}
