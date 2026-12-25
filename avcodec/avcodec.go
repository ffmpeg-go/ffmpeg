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

// Package avcodec defines the interfaces of decoders and encoders, and finds them by name.
package avcodec

import (
	"fmt"
	"iter"

	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/registry"
)

// MediaType is the type of a stream.
type MediaType = avutil.MediaType

// These are the values of [MediaType].
const (
	Unknown = avutil.MediaUnknown
	Audio   = avutil.MediaAudio
	Video   = avutil.MediaVideo
)

// Parameters describes an encoded stream. It is AVCodecParameters in FFmpeg.
type Parameters struct {
	Type      MediaType
	ID        ID
	Tag       uint32 // The code of the codec in the file, or zero.
	Extradata []byte
	BitRate   int64

	// These fields are for audio.
	SampleFormat       avutil.SampleFormat
	SampleRate         int
	Layout             avutil.ChannelLayout
	BitsPerCodedSample int
	BlockAlign         int // The number of bytes that belong together, or zero.

	// These fields are for video.
	PixelFormat   avutil.PixelFormat
	Width, Height int
	SampleAspect  avutil.Rational // The width of a pixel divided by its height. Zero if it is not known.
	FrameRate     avutil.Rational // Zero if it is not known.
	Color         avutil.Color
}

// Packet holds encoded data.
type Packet struct {
	Data     []byte
	PTS      int64 // The presentation time in the time base of the stream, or avutil.NoTimestamp.
	Duration int64 // In the same time base.
	Position int64 // The position in the input file.
	Corrupt  bool  // True if data is missing.

	buffer *avutil.Buffer
}

// Allocate gives a packet new memory. The old memory of the packet is released.
//
// Parameters:
//   - size: the number of bytes.
func (p *Packet) Allocate(size int) {
	p.buffer.Release()
	p.buffer = avutil.NewBuffer(size)
	p.Data = p.buffer.Data
}

// Buffer returns the memory of the packet. A decoder can use it to make a frame without a copy.
func (p *Packet) Buffer() *avutil.Buffer { return p.buffer }

// SetBuffer connects a packet to memory that it shares. The packet adds its own reference.
//
// Parameters:
//   - b: the memory. It can be nil if the garbage collector owns the memory.
//   - data: the part of the memory that is the packet.
func (p *Packet) SetBuffer(b *avutil.Buffer, data []byte) {
	b.Retain()
	p.buffer.Release()
	p.buffer, p.Data = b, data
}

// Release makes the packet empty and releases its memory. Then the packet can be used again.
func (p *Packet) Release() {
	p.buffer.Release()
	*p = Packet{}
}

// Decoder converts packets to frames.
type Decoder interface {
	// Parameters returns the format of the frames.
	Parameters() *Parameters

	// Decode decodes one packet and calls emit for each complete frame. A nil packet shows the end of the
	// stream. The frame is valid only until emit returns.
	Decode(packet *Packet, emit func(*avutil.Frame) error) error
}

// Encoder converts frames to packets.
type Encoder interface {
	// Parameters returns the format of the packets.
	Parameters() *Parameters

	// Encode encodes one frame and calls emit for each complete packet. A nil frame shows the end of the
	// stream. The packet is valid only until emit returns.
	Encode(frame *avutil.Frame, emit func(*Packet) error) error
}

// Descriptor contains the information that decoders and encoders have in common.
type Descriptor struct {
	Name     string // The name that a user gives, such as "pcm_s16le".
	LongName string
	ID       ID
	Type     MediaType
}

// DecoderDescriptor describes a decoder.
type DecoderDescriptor struct {
	Descriptor

	// New makes a decoder for a stream.
	New func(stream *Parameters, options *avutil.Options) (Decoder, error)
}

// EncoderDescriptor describes an encoder.
type EncoderDescriptor struct {
	Descriptor

	// SampleFormats lists the formats that an audio encoder accepts, with the best one first.
	// For a video encoder that accepts all pixel formats, it is empty.
	SampleFormats []avutil.SampleFormat

	// New makes an encoder for frames with the given format.
	New func(frames *Parameters, options *avutil.Options) (Encoder, error)
}

var (
	decoders registry.Registry[DecoderDescriptor]
	encoders registry.Registry[EncoderDescriptor]
)

// RegisterDecoder adds a decoder. Call it only from an init function.
func RegisterDecoder(d *DecoderDescriptor) { decoders.Add(d.Name, d) }

// RegisterEncoder adds an encoder. Call it only from an init function.
func RegisterEncoder(e *EncoderDescriptor) { encoders.Add(e.Name, e) }

// Decoders returns all decoders in the order of their names.
func Decoders() iter.Seq[*DecoderDescriptor] { return decoders.All() }

// Encoders returns all encoders in the order of their names.
func Encoders() iter.Seq[*EncoderDescriptor] { return encoders.All() }

// DecoderByName returns the decoder with a name.
func DecoderByName(name string) (*DecoderDescriptor, error) {
	if d := decoders.Get(name); d != nil {
		return d, nil
	}
	return nil, fmt.Errorf("unknown decoder %q", name)
}

// EncoderByName returns the encoder with a name.
func EncoderByName(name string) (*EncoderDescriptor, error) {
	if e := encoders.Get(name); e != nil {
		return e, nil
	}
	return nil, fmt.Errorf("unknown encoder %q", name)
}

// FindDecoder returns a decoder for a codec.
func FindDecoder(id ID) (*DecoderDescriptor, error) {
	for d := range decoders.All() {
		if d.ID == id {
			return d, nil
		}
	}
	return nil, fmt.Errorf("decoder for codec %s: %w", id, avutil.ErrUnsupported)
}

// FindEncoder returns an encoder for a codec.
func FindEncoder(id ID) (*EncoderDescriptor, error) {
	for e := range encoders.All() {
		if e.ID == id {
			return e, nil
		}
	}
	return nil, fmt.Errorf("encoder for codec %s: %w", id, avutil.ErrUnsupported)
}
