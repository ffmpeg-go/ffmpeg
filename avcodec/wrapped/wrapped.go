// Codec for packets that contain a frame
// Copyright (c) 2015 Luca Barbato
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

// Ported to Go from libavcodec/wrapped_avframe.c in FFmpeg 9.1.

// Package wrapped contains the codec that puts a video frame in a packet without a change. A source of frames in the
// program uses it to go through the functions for files.
package wrapped

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := avcodec.Descriptor{
		Name: string(avcodec.WrappedFrame), LongName: "AVFrame to AVPacket passthrough", ID: avcodec.WrappedFrame, Type: avcodec.Video,
	}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: newDecoder})
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{Descriptor: d, New: newEncoder})
}

// codec is the decoder and the encoder.
type codec struct{ parameters avcodec.Parameters }

// decoder gets the frames from the packets.
type decoder struct{ codec }

// encoder puts the frames in packets.
type encoder struct{ codec }

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	return &decoder{codec{*stream}}, nil
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
func newEncoder(frames *avcodec.Parameters, _ *avutil.Options) (avcodec.Encoder, error) {
	e := &encoder{codec{*frames}}
	e.parameters.ID = avcodec.WrappedFrame
	return e, nil
}

// Parameters returns the format of the stream.
func (c *codec) Parameters() *avcodec.Parameters { return &c.parameters }

// Decode gets the frame from a packet.
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	if packet.Frame == nil {
		return fmt.Errorf("the packet has no frame: %w", avutil.ErrInvalidData)
	}
	f := packet.Frame.Share()
	defer f.Release()
	f.PTS, f.Duration = packet.PTS, packet.Duration
	return emit(f)
}

// Encode puts a frame in a packet.
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame == nil {
		return nil
	}
	packet := avcodec.Packet{Frame: frame.Share()}
	defer packet.Release()
	packet.SetTimes(frame)
	return emit(&packet)
}
