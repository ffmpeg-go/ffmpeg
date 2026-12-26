// Opus encoder
// Copyright (c) 2017 Rostislav Pehlivanov <atomnuker@gmail.com>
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

// Ported to Go from libavcodec/opus/enc.c in FFmpeg 9.1.

package opus

import (
	"encoding/binary"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/vorbis"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "opus", LongName: longName, ID: avcodec.Opus, Type: avcodec.Audio, Experimental: true,
			Options: []string{"b", "opus_delay", "apply_phase_inv", "strict"},
		},
		SampleFormats:  []avutil.SampleFormat{avutil.SampleFloatPlanar},
		SampleRates:    []int{SampleRate},
		Layouts:        []avutil.ChannelLayout{vorbis.Layout(1), vorbis.Layout(2)},
		SmallLastFrame: true,
		New:            newEncoder,
	})
}

const (
	encoderPadding  = 120 // The number of samples that the decoder must ignore at the start.
	minBitRate      = 6000
	maxChannelRate  = 255000
	maxEncoderDelay = (encoderSteps - 1) * 2.5
	silentFrameSize = 2       // The number of bytes in a silent frame.
	fullBandConfig  = 28 << 3 // The first byte of a packet with music and all frequencies.
)

// inputFrame contains the samples of each channel. A short frame has zeros at the end.
type inputFrame [2][]float32

// encoder converts frames to packets. It uses only the method for music.
type encoder struct {
	parameters avcodec.Parameters
	times      avcodec.FrameTimes
	size       int // The logarithm of the number of short blocks in a frame of the input.
	analyzer   *analyzer
	celt       *celtEncoder
	queue      []inputFrame // The last frame that is in a packet, and the next frames.
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	channels := frames.Layout.Channels
	if channels > 2 || channels < 1 || frames.SampleRate != SampleRate {
		return nil, fmt.Errorf("the Opus encoder needs 1 or 2 channels at %d Hz: %w", SampleRate, avutil.ErrUnsupported)
	}
	bitRate := options.Int("b", 0, 0, math.MaxInt32)
	delay := float32(options.Float("opus_delay", maxEncoderDelay, 2.5, maxEncoderDelay))
	keepPhase := !options.Bool("apply_phase_inv", true)
	if bitRate == 0 {
		bitRate = 48000 * channels
	}
	bitRate = min(max(bitRate, minBitRate), maxChannelRate*channels)

	e := &encoder{parameters: *frames, times: avcodec.NewFrameTimes(encoderPadding)}
	e.size = min(bits.Len(uint(int(float32(delay*SampleRate)/1000)/shortBlock))-1, analysisSize)
	samples := shortBlock << e.size
	var err error
	if e.analyzer, err = newAnalyzer(channels, samples, bitRate, delay); err != nil {
		return nil, err
	}
	if e.celt, err = newCeltEncoder(channels, e.size, keepPhase); err != nil {
		return nil, err
	}
	e.queue = append(e.queue, e.newFrame(nil))

	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.FrameSize, p.InitialPadding = avcodec.Opus, 0, int64(bitRate), samples, encoderPadding
	header := append([]byte("OpusHead\x01"), byte(channels))
	header = binary.LittleEndian.AppendUint16(header, encoderPadding)
	header = binary.LittleEndian.AppendUint32(header, SampleRate)
	p.Extradata = append(header, 0, 0, 0) // The gain is 0, and the mapping of the channels is the usual one.
	return e, nil
}

// newFrame copies the samples of a frame.
//
// Parameters:
//   - frame: the frame, or nil for a silent one.
func (e *encoder) newFrame(frame *avutil.Frame) inputFrame {
	var f inputFrame
	for c := range e.parameters.Layout.Channels {
		f[c] = make([]float32, shortBlock<<e.size)
		if frame != nil {
			copy(f[c], avutil.View[float32](frame.Data[c])[:frame.Samples])
		}
	}
	return f
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame != nil {
		e.times.Add(frame)
		e.queue = append(e.queue, e.newFrame(frame))
		if !e.analyzer.add(e.queue) {
			return nil
		}
		return e.encodePacket(emit)
	}
	for !e.times.Empty() {
		if err := e.encodePacket(emit); err != nil {
			return err
		}
	}
	return nil
}

// encodePacket makes one packet from the first frames in the queue.
//
// Parameters:
//   - emit: the receiver of the packet.
func (e *encoder) encodePacket(emit func(*avcodec.Packet) error) error {
	size, frames, isSilent := e.analyzer.packet(e.size)
	samples := shortBlock << size
	steps := frames << (size - e.size) // The number of frames of the input in the packet.
	for len(e.queue) <= steps {
		e.queue = append(e.queue, e.newFrame(nil))
	}

	bits, frameBytes := 0, silentFrameSize
	if isSilent {
		e.celt.encodeSilence()
	} else {
		e.celt.encode(e.queue[0], e.queue[1], e.analyzer)
		bits = e.celt.bits
		frameBytes = bits / 8
	}
	first := byte(fullBandConfig | size<<3 | (e.parameters.Layout.Channels-1)<<2)
	header := []byte{first}
	switch {
	case frames == 2:
		header[0] |= 1
	case frames > 2:
		header = []byte{first | 3, byte(frames)}
	}

	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(len(header) + frames*frameBytes)
	data := packet.Data[copy(packet.Data, header):]
	for ; len(data) > 0; data = data[frameBytes:] {
		e.celt.writer.finish(data[:frameBytes])
	}

	e.analyzer.remove(steps, samples, bits)
	e.queue = e.queue[:copy(e.queue, e.queue[steps:])]
	e.times.Remove(&packet, frames*samples)
	return emit(&packet)
}
