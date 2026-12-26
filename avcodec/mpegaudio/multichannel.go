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

// Ported to Go from libavcodec/mpegaudiodec_template.c in FFmpeg 9.1.

package mpegaudio

import (
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpeg4audio"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	d := avcodec.Descriptor{Name: "mp3on4float", LongName: "MP3onMP4", ID: MP3On4, Type: avcodec.Audio, Preferred: true}
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: newMultichannelDecoder(&floatFunctions)})
	d.Name, d.Preferred = "mp3on4", false
	avcodec.RegisterDecoder(&avcodec.DecoderDescriptor{Descriptor: d, New: newMultichannelDecoder(&fixedFunctions)})
}

// arrangements lists the channels for each channel configuration of MPEG-4. A packet has one frame for each number, and the
// number is the first output channel of this frame.
var arrangements = [8]struct {
	layout string
	first  []int
}{
	1: {"mono", []int{0}},
	2: {"stereo", []int{0}},
	3: {"3.0", []int{2, 0}},
	4: {"4.0", []int{2, 0, 3}},
	5: {"5.0(side)", []int{2, 0, 3}},
	6: {"5.1(side)", []int{2, 0, 4, 3}},
	7: {"7.1", []int{2, 0, 6, 4, 3}},
}

// multichannelDecoder decodes MP3 in MPEG-4. Each packet contains one mono or stereo frame for each group of channels.
type multichannelDecoder[T number, O output] struct {
	outputFrame
	parts           []frameDecoder[T, O]
	first           []int  // The first output channel of each part.
	synchronization uint32 // The start of a header. A packet has the size of the frame in its place.
}

// newMultichannelDecoder returns the function that makes a decoder.
//
// Parameters:
//   - f: the functions for the type of the numbers.
func newMultichannelDecoder[T number, O output](f *functions[T, O]) func(*avcodec.Parameters, *avutil.Options) (avcodec.Decoder, error) {
	return func(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
		if len(stream.Extradata) < 2 {
			return nil, fmt.Errorf("the stream does not have an MPEG-4 audio configuration: %w", avutil.ErrInvalidData)
		}
		config, err := mpeg4audio.Parse(stream.Extradata, true)
		if err != nil {
			return nil, err
		}
		if config.ChannelConfig == 0 || config.ChannelConfig >= len(arrangements) {
			return nil, fmt.Errorf("invalid channel configuration %d: %w", config.ChannelConfig, avutil.ErrInvalidData)
		}
		arrangement := &arrangements[config.ChannelConfig]
		d := &multichannelDecoder[T, O]{
			outputFrame: outputFrame{parameters: *stream}, first: arrangement.first,
			parts: make([]frameDecoder[T, O], len(arrangement.first)), synchronization: 0xfff00000,
		}
		if config.SampleRate < 16000 {
			d.synchronization = 0xffe00000 // MPEG-2.5 has one bit less.
		}
		for i := range d.parts {
			d.parts[i].functions, d.parts[i].adu = f, true
		}
		p := &d.parameters
		p.SampleFormat, p.FrameSize = f.format, maxFrameSize
		p.Layout, err = avutil.ParseLayout(arrangement.layout)
		return d, err
	}
}

// Flush implements [avcodec.Flusher].
func (d *multichannelDecoder[T, O]) Flush() {
	for i := range d.parts {
		d.parts[i].Flush()
	}
}

// Decode makes a frame from one packet.
func (d *multichannelDecoder[T, O]) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	if packet == nil {
		return nil
	}
	f := d.allocate(packet)
	defer f.Release()
	data, channels, samples, bitRate := packet.Data, 0, 0, 0
	for i := range d.parts {
		if len(data) < HeaderSize {
			return fmt.Errorf("the packet is too small: %w", avutil.ErrInvalidData)
		}
		size := min(int(binary.BigEndian.Uint16(data)>>4), len(data), MaxCodedFrameSize)
		if size < HeaderSize {
			return fmt.Errorf("a frame is smaller than its header: %w", avutil.ErrInvalidData)
		}
		part := &d.parts[i]
		var err error
		if part.header, err = ParseHeader(binary.BigEndian.Uint32(data)&0xfffff | d.synchronization); err != nil {
			return err
		}
		channels += part.header.Channels
		if max(channels, d.first[i]+part.header.Channels) > f.Layout.Channels {
			return fmt.Errorf("the frames have more channels than the stream: %w", avutil.ErrInvalidData)
		}
		samples += part.header.Channels * part.decodeInto(f.Data[d.first[i]:][:part.header.Channels], data, size)
		bitRate += part.header.BitRate
		data = data[size:]
	}
	if channels != f.Layout.Channels {
		return fmt.Errorf("the frames have %d of %d channels: %w", channels, f.Layout.Channels, avutil.ErrInvalidData)
	}
	p := &d.parameters
	p.SampleRate, p.BitRate = d.parts[0].header.SampleRate, int64(bitRate)
	f.SampleRate, f.Samples = p.SampleRate, samples/channels
	return emit(f)
}

// decodeInto decodes one frame to some channels of a larger frame. If the frame is damaged, the channels are silent. The
// result is the number of samples in each channel.
//
// Parameters:
//   - planes: the memory for each channel.
//   - data: the frame, with its header. More frames can follow.
//   - size: the number of bytes in the frame.
func (d *frameDecoder[T, O]) decodeInto(planes [][]byte, data []byte, size int) int {
	var outputs [maxChannels][]O
	blocks, err := d.decodeFrame(data, size)
	if err != nil {
		blocks = 0
	}
	for c, plane := range planes {
		outputs[c] = avutil.View[O](plane)
		clear(outputs[c][bands*blocks:])
	}
	d.synthesize(outputs[:len(planes)], blocks)
	if err != nil {
		return maxFrameSize
	}
	return bands * blocks
}
