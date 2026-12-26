// RFC 3389 comfort noise generator
// Copyright (c) 2012 Martin Storsjo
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

// Ported to Go from libavcodec/cngdec.c in FFmpeg 9.1.

// Package comfortnoise contains the decoder for the noise of RFC 3389. A telephone sends it if nobody speaks.
//
// A packet has the volume of the noise and the reflection coefficients of a filter. The decoder changes both slowly.
package comfortnoise

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	frameSamples = 640
	order        = 12
	fullEnergy   = 1081109975 // The energy of the volume 0.
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "comfortnoise", LongName: "RFC 3389 comfort noise generator", ChannelsFromData: true, New: newDecoder,
	})
}

// noise describes the noise of a packet.
type noise struct {
	energy     int32
	reflection [order]float32
}

// decoder implements [avcodec.Decoder].
type decoder struct {
	audiodec.Base
	present   noise
	isStarted bool // The field present is valid.
	random    lfg.Generator
	samples   [order + frameSamples]float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	d := &decoder{Base: audiodec.NewBase(stream, avutil.SampleS16), random: lfg.New(0)}
	d.Stream.Layout, d.Stream.SampleRate, d.Stream.FrameSize = avutil.Mono, 8000, frameSamples
	return d, nil
}

// Flush implements [avcodec.Flusher].
func (d *decoder) Flush() { d.isStarted = false }

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, audiodec.Whole(d.decode))
}

// decode decodes a packet.
//
// Parameters:
//   - data: the packet.
func (d *decoder) decode(data []byte) error {
	d.follow(readNoise(data))

	loudness := float32(1)
	for _, r := range &d.present.reflection {
		loudness = float32(float64(loudness) * (1 - float64(float32(r*r))))
	}
	factor := float32(math.Sqrt(float64(float32(loudness*float32(d.present.energy)) / fullEnergy)))
	history, block := d.samples[:order], d.samples[order:]
	copy(history, d.samples[frameSamples:])
	for i := range block {
		block[i] = factor * float32(int32(d.random.Next()&0xffff)-0x8000)
	}
	lpc := filter(&d.present.reflection)
	celp.Synthesize(d.samples[:], block, lpc[:])

	dst := audiodec.Planes[int16](d.NewFrame(frameSamples))[0]
	for i, v := range block {
		if v-v != 0 { // The sample is not a finite number.
			v = 0
		}
		dst[i] = int16(celp.Clip(v, math.MinInt16, math.MaxInt16))
	}
	return nil
}

// readNoise reads the values of a packet.
//
// Parameters:
//   - data: the packet.
func readNoise(data []byte) (n noise) {
	n.energy = int32(fullEnergy * libm.Exp10(-float64(data[0])/10) * 0.75)
	for i, v := range data[1:min(len(data), order+1)] {
		n.reflection[i] = (float32(v) - 127) / 128
	}
	return n
}

// follow changes the present noise in the direction of a different one.
//
// Parameters:
//   - target: the other noise.
func (d *decoder) follow(target noise) {
	if !d.isStarted {
		d.present, d.isStarted = target, true
		return
	}
	d.present.energy = d.present.energy/2 + target.energy/2
	for i, r := range &d.present.reflection {
		d.present.reflection[i] = float32(float64(0.6*float64(r)) + float64(0.4*float64(target.reflection[i])))
	}
}

// filter calculates the coefficients of a filter.
//
// Parameters:
//   - reflection: the reflection coefficients of the filter.
func filter(reflection *[order]float32) (lpc [order]float32) {
	for i, r := range reflection {
		before := lpc
		for j := range i {
			lpc[j] = before[j] + float32(r*before[i-j-1])
		}
		lpc[i] = r
	}
	return lpc
}
