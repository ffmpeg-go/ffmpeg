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

// Package audiodec contains the parts that most audio decoders have in common: the format of the stream, the memory of the
// frame, and the loop that divides a packet into frames.
//
// A decoder embeds [Base] and gives it a function that decodes one frame:
//
//	type decoder struct {
//		audiodec.Base
//	}
//
//	func (d *decoder) Decode(p *avcodec.Packet, emit func(*avutil.Frame) error) error { return d.Run(p, emit, d.frame) }
package audiodec

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

var (
	// ErrChannels is the error for a number of channels that a codec does not permit.
	ErrChannels = errors.New("invalid number of channels")
	// ErrHeader is the error for a missing or incorrect header of the stream.
	ErrHeader = fmt.Errorf("incorrect header of the audio stream: %w", avutil.ErrInvalidData)
	// ErrPacket is the error for a packet with an incorrect size or incorrect contents.
	ErrPacket = fmt.Errorf("incorrect audio packet: %w", avutil.ErrInvalidData)
)

// Base is the part that the decoders have in common.
type Base struct {
	Stream avcodec.Parameters // The format of the stream and of the frames.

	frame    avutil.Frame
	hasFrame bool
}

// NewBase returns the part for a stream.
//
// Parameters:
//   - stream: the format of the stream.
//   - format: the format of the samples in the frames.
func NewBase(stream *avcodec.Parameters, format avutil.SampleFormat) Base {
	b := Base{Stream: *stream}
	b.Stream.SampleFormat = format
	return b
}

// Parameters returns the format of the frames.
func (b *Base) Parameters() *avcodec.Parameters { return &b.Stream }

// Channels returns the number of channels.
func (b *Base) Channels() int { return b.Stream.Layout.Channels }

// NewFrame prepares the memory for the next frame. The memory can contain old samples. The frame has the format of the stream.
//
// Parameters:
//   - samples: the number of samples in each channel.
func (b *Base) NewFrame(samples int) *avutil.Frame {
	f := &b.frame
	f.Release()
	f.SampleFormat, f.SampleRate, f.Layout = b.Stream.SampleFormat, b.Stream.SampleRate, b.Stream.Layout
	f.Samples, f.Key = samples, true
	if f.RawBits = 0; f.SampleFormat.Packed() == avutil.SampleS32 {
		f.RawBits = b.Stream.BitsPerRawSample
	}
	f.AllocateAudio()
	b.hasFrame = true
	return f
}

// Frame returns the present frame, or nil if there is none.
func (b *Base) Frame() *avutil.Frame {
	if !b.hasFrame {
		return nil
	}
	return &b.frame
}

// Discard removes the present frame. A decoder uses it if it finds an error after [Base.NewFrame].
func (b *Base) Discard() {
	b.frame.Release()
	b.hasFrame = false
}

// FrameFunc decodes the first frame of a packet and calls [Base.NewFrame] for its samples. It returns the number of bytes that
// the frame uses. If it does not make a frame, it does not call NewFrame. If it returns zero together with a frame, Run calls it
// again with the same data.
type FrameFunc func(data []byte) (used int, err error)

// Run implements [avcodec.Decoder] for a codec whose packets can have several frames. Only the first frame gets the time of the
// packet.
//
// Parameters:
//   - packet, emit: refer to [avcodec.Decoder].
//   - decode: the function that decodes a frame.
func (b *Base) Run(packet *avcodec.Packet, emit func(*avutil.Frame) error, decode FrameFunc) error {
	if packet == nil {
		return nil
	}
	defer b.Discard()
	pts := packet.PTS
	for data := packet.Data; len(data) > 0; {
		used, err := decode(data)
		if err != nil {
			return err
		}
		if !b.hasFrame {
			if used <= 0 {
				return ErrPacket // The loop must come to an end.
			}
		} else if err := b.Send(emit, pts, packet.Duration); err != nil {
			return err
		}
		data, pts = data[min(used, len(data)):], avutil.NoTimestamp
	}
	return nil
}

// Send gives the present frame to the caller of the decoder. [Base.Run] calls it. A decoder with a delay also calls it for its last
// frames, when the packet is nil.
//
// Parameters:
//   - emit: refer to [avcodec.Decoder].
//   - pts, duration: the time of the frame.
func (b *Base) Send(emit func(*avutil.Frame) error, pts, duration int64) error {
	b.frame.PTS, b.frame.Duration = pts, duration
	defer b.Discard()
	return emit(&b.frame)
}

// Until calls a function until there is a frame, or until it used all data. It is for a function that can return zero without a
// frame, but that always makes progress.
//
// Parameters:
//   - data: the data.
//   - decode: the function.
func (b *Base) Until(data []byte, decode FrameFunc) (used int, err error) {
	for used < len(data) && !b.hasFrame {
		n, err := decode(data[used:])
		if err != nil {
			return 0, err
		}
		used += n
	}
	return used, nil
}

// Whole changes a function that always uses the full packet to a [FrameFunc].
//
// Parameters:
//   - decode: the function.
func Whole(decode func(data []byte) error) FrameFunc {
	return func(data []byte) (int, error) { return len(data), decode(data) }
}

// Planes returns the samples of each plane of a frame.
//
// Parameters:
//   - f: the frame. T must be the type of its samples.
func Planes[T uint8 | int16 | int32 | float32](f *avutil.Frame) [][]T {
	planes := make([][]T, len(f.Data))
	for i, data := range f.Data {
		planes[i] = avutil.View[T](data)
	}
	return planes
}

// Codec describes a decoder for [Register].
type Codec struct {
	Name     string     // The name of the decoder.
	ID       avcodec.ID // The codec. If it is empty, it is the same as the name.
	LongName string
	Options  []string // The names of the options that the decoder reads.

	Preferred        bool // Refer to [avcodec.Descriptor].
	ChannelsFromData bool // Refer to [avcodec.DecoderDescriptor].

	New func(stream *avcodec.Parameters, options *avutil.Options) (avcodec.Decoder, error)
}

// Register adds decoders to the list of FFmpeg components.
//
// Parameters:
//   - codecs: the decoders.
func Register(codecs ...Codec) {
	for _, c := range codecs {
		if c.ID == "" {
			c.ID = avcodec.ID(c.Name)
		}
		avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{
			Descriptor: avcodec.Descriptor{
				Name: c.Name, LongName: c.LongName, ID: c.ID, Type: avcodec.Audio, Options: c.Options, Preferred: c.Preferred,
			},
			ChannelsFromData: c.ChannelsFromData,
			New:              c.New,
		})
	}
}
