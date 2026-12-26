// Interface to LAME for MP3 encoding
// Copyright (c) 2002 Lennert Buytenhek <buytenh@gnu.org>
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

// Ported to Go from libavcodec/libmp3lame.c in FFmpeg 9.1.

package lame

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mpegaudio"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avcodec.RegisterEncoder(&avcodec.EncoderDescriptor{
		Descriptor: avcodec.Descriptor{
			Name: "libmp3lame", LongName: "libmp3lame MP3 (MPEG audio layer 3)", ID: mpegaudio.MP3, Type: avcodec.Audio,
			Options: []string{
				"b", "q", "compression_level", "cutoff", "strict", "reservoir", "joint_stereo", "abr", "copyright", "original",
			},
		},
		SampleFormats:  []avutil.SampleFormat{avutil.SampleS32Planar, avutil.SampleFloatPlanar, avutil.SampleS16Planar},
		SampleRates:    []int{44100, 48000, 32000, 22050, 24000, 16000, 11025, 12000, 8000},
		Layouts:        []avutil.ChannelLayout{avutil.Mono, avutil.Stereo},
		SmallLastFrame: true,
		New:            newEncoder,
	})
}

const (
	decoderDelay = 528 + 1 // The delay of a decoder in samples.
	qualityUnit  = 118     // The number of steps between two values of the option q.
	largestLevel = 9.999   // The lowest quality for a variable bit rate.

	// largestSample is the limit for floating-point samples. The usual samples are less than 32768. LAME has no limit, but the
	// numbers in the encoder must not become infinite.
	largestSample = 1 << 26
)

// encoder converts frames to packets.
type encoder struct {
	*compressor
	parameters avcodec.Parameters
	times      avcodec.FrameTimes
}

// newEncoder makes an encoder.
//
// Parameters:
//   - frames: the format of the frames.
//   - options: the options of the encoder.
func newEncoder(frames *avcodec.Parameters, options *avutil.Options) (avcodec.Encoder, error) {
	r := request{
		channels: frames.Layout.Channels, sampleRate: frames.SampleRate, joint: options.Bool("joint_stereo", true),
		effort: options.Int("compression_level", -1, math.MinInt32, math.MaxInt32), cutoff: options.Int("cutoff", 0, math.MinInt32, math.MaxInt32),
		reservoir: options.Bool("reservoir", true), copyright: options.Bool("copyright", false), original: options.Bool("original", true),
		strict: options.Compliance() >= avutil.ComplianceStrict,
	}
	if r.effort != -1 {
		r.effort = min(max(r.effort, 0), 9)
	}
	bitRate := options.Int("b", 0, 0, math.MaxInt32) / 1000
	average := options.Bool("abr", false)
	if q := options.Float("q", -1, -math.MaxFloat32, math.MaxFloat32); q >= 0 {
		r.mode = variableRate
		r.level = min(float32(int(qualityUnit*min(q, 10)))/qualityUnit, largestLevel)
	} else if r.bitRate = bitRate; average && bitRate != 0 {
		r.mode = averageRate
	}
	if err := options.Err(); err != nil {
		return nil, err
	}
	c, err := newCompressor(r)
	if err != nil {
		return nil, err
	}
	const delay = encoderDelay + decoderDelay
	e := &encoder{compressor: c, parameters: *frames, times: avcodec.NewFrameTimes(delay)}
	p := &e.parameters
	p.ID, p.Tag, p.BitRate, p.FrameSize, p.InitialPadding = mpegaudio.MP3, 0, int64(bitRate)*1000, c.frameSize(), delay
	return e, nil
}

// Parameters returns the format of the packets.
func (e *encoder) Parameters() *avcodec.Parameters { return &e.parameters }

// Encode implements [avcodec.Encoder].
func (e *encoder) Encode(frame *avutil.Frame, emit func(*avcodec.Packet) error) error {
	if frame != nil {
		e.add(frame.Samples, func(channel int, out []float32) {
			convertSamples(out, frame.Data[channel], frame.SampleFormat)
		})
		e.times.Add(frame)
		return e.emitNext(emit)
	}
	if e.times.Empty() && len(e.output.data) == 0 {
		return nil
	}
	e.flush()
	for len(e.output.data) > 0 {
		if err := e.emitNext(emit); err != nil {
			return err
		}
	}
	return nil
}

// convertSamples converts samples to the range of 16-bit numbers.
//
// Parameters:
//   - out: the function writes the results here.
//   - plane: the samples of one channel.
//   - format: the format of the samples.
func convertSamples(out []float32, plane []byte, format avutil.SampleFormat) {
	switch format {
	case avutil.SampleS16Planar:
		for i, v := range avutil.View[int16](plane)[:len(out)] {
			out[i] = float32(v)
		}
	case avutil.SampleS32Planar:
		for i, v := range avutil.View[int32](plane)[:len(out)] {
			out[i] = float32(v) * (1. / 65536)
		}
	default:
		for i, v := range avutil.View[float32](plane)[:len(out)] {
			if v *= 32768; v != v {
				v = 0
			}
			out[i] = min(max(v, -largestSample), largestSample)
		}
	}
}

// emitNext makes a packet from the next frame, if it is complete.
//
// Parameters:
//   - emit: the receiver of the packet.
func (e *encoder) emitNext(emit func(*avcodec.Packet) error) error {
	data := e.output.data
	if len(data) < mpegaudio.HeaderSize {
		e.output.data = nil
		return nil
	}
	header, err := mpegaudio.ParseHeader(binary.BigEndian.Uint32(data))
	if err != nil {
		return err
	}
	if header.FrameSize > len(data) {
		return nil
	}
	var packet avcodec.Packet
	defer packet.Release()
	packet.Allocate(header.FrameSize)
	e.output.data = data[:copy(data, data[copy(packet.Data, data):])]
	e.times.Remove(&packet, e.frameSize())
	return emit(&packet)
}
