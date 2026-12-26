// ASS and SSA subtitles
// Copyright (c) 2010 Aurelien Jacobs <aurel@gnuage.org>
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

// Ported to Go from libavcodec/assdec.c and libavcodec/assenc.c in FFmpeg 9.1.

package ass

import (
	"errors"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, name := range []string{"ssa", "ass"} {
		d := avcodec.Descriptor{Name: name, LongName: "ASS (Advanced SubStation Alpha) subtitle", ID: avcodec.ASS, Type: avcodec.Subtitle, Preferred: name == "ssa"}
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
			decoder := scriptDecoder{Format{*stream}}
			decoder.Stream.SubtitleHeader = append([]byte{}, stream.Extradata...) // It is not nil for an empty script.
			return &decoder, nil
		}})
		avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{Descriptor: d, New: func(frames *avcodec.Parameters, _ *avutil.Options) (avcodec.Encoder, error) {
			encoder := scriptEncoder{NewFormat(frames, avcodec.ASS)}
			encoder.Stream.Extradata = frames.SubtitleHeader
			return &encoder, nil
		}})
	}
}

// Format is the part of a subtitle decoder or encoder that has the format of its output.
type Format struct{ Stream avcodec.Parameters }

// NewFormat returns the format for an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - id: the codec.
func NewFormat(frames *avcodec.Parameters, id avcodec.ID) Format {
	f := Format{*frames}
	f.Stream.ID = id
	return f
}

// Parameters implements [avcodec.Decoder] and [avcodec.Encoder].
func (f *Format) Parameters() *avcodec.Parameters { return &f.Stream }

// scriptDecoder is the decoder for ASS. A packet is already an event.
type scriptDecoder struct{ Format }

// Decode implements [avcodec.Decoder].
func (d *scriptDecoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if p == nil || len(p.Data) == 0 {
		return nil
	}
	return emit(NewFrame(BeforeZero(string(p.Data))))
}

// ErrOnlyText is the error if an encoder for text gets an image.
var ErrOnlyText = errors.New("the encoder accepts only subtitles with text, not images")

// scriptEncoder is the encoder for ASS. It makes one packet from each event.
type scriptEncoder struct{ Format }

// Encode implements [avcodec.Encoder].
func (e *scriptEncoder) Encode(f *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if f == nil {
		return nil
	}
	for _, r := range f.Subtitle.Regions {
		if r.Pixels != nil {
			return ErrOnlyText
		}
		if err := emit(NewPacket(f, []byte(r.Event))); err != nil {
			return err
		}
	}
	return nil
}

// NewPacket returns a packet with a subtitle.
//
// Parameters:
//   - f: the frame that has the times of the subtitle.
//   - data: the contents of the packet.
func NewPacket(f *avutil.Frame, data []byte) *avcodec.Packet {
	return &avcodec.Packet{
		Data: data, PTS: f.PTS, DTS: f.PTS, Duration: int64(f.Subtitle.End) * 1000, Key: true, Position: -1,
	}
}
