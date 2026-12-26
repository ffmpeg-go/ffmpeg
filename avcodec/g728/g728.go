// G.728 decoder
// Copyright (c) 2025 Peter Ross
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

// Ported to Go from libavcodec/g728dec.c in FFmpeg 9.1.

package g728

import (
	"slices"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

const (
	frameSize    = 5
	groups       = 4
	frameSamples = groups * groupSize
	order        = 50
	firstOrder   = 10 // The decoder calculates this number of coefficients one group before the other ones.
	gainOffset   = 32
	loudest      = 4095
)

func init() {
	audiodec.Register(audiodec.Codec{Name: "g728", LongName: "G.728", ChannelsFromData: true, New: newDecoder})
}

// tables contains the values that the decoder calculates one time.
type tables struct {
	speechWindow, bandwidth []float32
	gainWindow              []float32
	amplitudeEnergy         [len(amplitudes)]float32 // The volumes of the amplitudes in decibels.
	shapeEnergy             [len(shapes)]float32     // The volumes of the shapes in decibels.
}

// makeTables calculates the tables.
var makeTables = sync.OnceValue(func() *tables {
	scale := func(src []uint16, factor float32) []float32 {
		dst := make([]float32, len(src))
		for i, v := range src {
			dst[i] = float32(v) * factor
		}
		return dst
	}
	t := &tables{
		speechWindow: scale(speechWindow[:], 1.0/(1<<15)), gainWindow: scale(gainWindow[:], 1.0/(1<<15)),
		bandwidth: scale(speechBandwidth[:], 1.0/(1<<14)),
	}
	slices.Reverse(t.speechWindow) // The tables start with the newest value.
	slices.Reverse(t.gainWindow)
	for i, v := range amplitudes {
		t.amplitudeEnergy[i] = 10 * libm.Log1032(v*v)
	}
	for i, shape := range &shapes {
		var v [groupSize]float32
		for j, s := range shape {
			v[j] = float32(s) * (1.0 / (1 << 11))
		}
		t.shapeEnergy[i] = 10 * libm.Log1032(celp.Dot(v[:], v[:])/groupSize)
	}
	return t
})

// decoder implements [avcodec.Decoder] for G.728.
type decoder struct {
	audiodec.Base
	*tables
	speech, gains predictor
	lpc           [order]float32
	gainLPC       [gainOrder]float32

	// The decoder calculates the next filter in steps, together with the first groups of a frame.
	isPending   bool // There is a next filter.
	next        [order]float32
	correlation [order + 1]float32
	err         float32
}

// newDecoder makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newDecoder(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	decay := func(old float32) float64 { return float64(float32(old * 0.75)) }
	t := makeTables()
	d := &decoder{
		Base: audiodec.NewBase(stream, avutil.SampleFloat), tables: t,
		speech: newPredictor(t.speechWindow, order, frameSamples, frameSamples, decay),
		gains:  newPredictor(t.gainWindow, gainOrder, groups, 1, decay),
	}
	d.Stream.Layout = avutil.Mono
	if d.Stream.SampleRate == 0 {
		d.Stream.SampleRate = 8000
	}
	d.gainLPC[0] = -1
	last := d.gains.history[len(d.gains.history)-groups:]
	for i := range last {
		last[i] = -gainOffset
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *decoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc]. It decodes all frames of the packet.
func (d *decoder) frame(data []byte) (int, error) {
	count := len(data) / frameSize
	if count == 0 {
		return 0, audiodec.ErrPacket
	}
	samples := audiodec.Planes[float32](d.NewFrame(count * frameSamples))[0]
	r := bitio.NewReader(data)
	for i := range count {
		d.decode(samples[i*frameSamples:][:frameSamples], &r)
	}
	return count * frameSize, nil
}

// decode decodes one frame.
//
// Parameters:
//   - dst: the samples.
//   - r: the bits.
func (d *decoder) decode(dst []float32, r *bitio.Reader) {
	for i := range groups {
		d.group(dst[i*groupSize:][:groupSize], r)
		switch i {
		case 0:
			if d.isPending {
				solve(d.next[:], d.correlation[:], firstOrder, d.err, false)
				multiply(d.next[:], d.bandwidth)
			}
			d.adaptGain()
		case 1:
			if d.isPending {
				d.lpc = d.next
			}
		}
	}
	d.speech.correlate(d.correlation[:])
	if d.isPending = d.correlation[order] != 0; d.isPending {
		d.err, _ = solve(d.next[:firstOrder], d.correlation[:firstOrder+1], 0, d.correlation[0], false)
	}
}

// adaptGain calculates the filter for the volume again.
func (d *decoder) adaptGain() {
	var correlation [gainOrder + 1]float32
	d.gains.correlate(correlation[:])
	if correlation[gainOrder] != 0 {
		solve(d.gainLPC[:], correlation[:], 0, correlation[0], false)
		multiply(d.gainLPC[:], gainBandwidth[:])
	}
}

// group makes the next five samples.
//
// Parameters:
//   - dst: the samples.
//   - r: the bits.
func (d *decoder) group(dst []float32, r *bitio.Reader) {
	volume := celp.Clip(d.gains.predict(0, d.gainLPC[:]), -gainOffset, 28)
	shape, amplitude := r.Bits(7), r.Bits(3)
	factor := float32(libm.Pow32(10, float32((volume+gainOffset)*0.05))*amplitudes[amplitude]) * (1.0 / (1 << 11))
	var excitation [groupSize]float32
	for i, v := range shapes[shape] {
		excitation[i] = float32(v) * factor
	}
	samples := d.speech.synthesize(excitation[:], d.lpc[:])
	for i, v := range samples {
		samples[i] = celp.Clip(v, -loudest, loudest)
		dst[i] = samples[i] * (1.0 / (1 << 12))
	}
	d.gains.push(max(-gainOffset, d.amplitudeEnergy[amplitude]+d.shapeEnergy[shape]+volume))
}
