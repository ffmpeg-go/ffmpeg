// RealAudio 2.0 (28.8K)
// Copyright (c) 2003 The FFmpeg project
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

// Ported to Go from libavcodec/ra288.c in FFmpeg 9.1.

package g728

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/audiodec"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/celp"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// These numbers are for a frame of RealAudio.
const (
	realFrameSize  = 38
	realGroups     = 32
	realOrder      = 36
	realAdaptation = 8 // The number of groups between two calculations of the filters.
	realGainOffset = 32
)

func init() {
	audiodec.Register(audiodec.Codec{
		Name: "real_288", ID: "ra_288", LongName: "RealAudio 2.0 (28.8K)", ChannelsFromData: true, New: newReal,
	})
}

// realDecoder implements [avcodec.Decoder] for RealAudio.
type realDecoder struct {
	audiodec.Base
	speech, gains predictor
	speechLPC     [realOrder]float32
	gainLPC       [gainOrder]float32
}

// newReal makes a decoder.
//
// Parameters:
//   - stream: the format of the stream.
func newReal(stream *avcodec.Parameters, _ *avutil.Options) (avcodec.Decoder, error) {
	decay := func(old float32) float64 { return float64(old) * 0.5625 }
	d := &realDecoder{
		Base:   audiodec.NewBase(stream, avutil.SampleFloat),
		speech: newPredictor(realSpeechWindow[:], realOrder, realAdaptation*groupSize, realAdaptation/2*groupSize, decay),
		gains:  newPredictor(realGainWindow[:], gainOrder, realAdaptation, realAdaptation/2, decay),
	}
	d.Stream.Layout = avutil.Mono
	if d.Stream.BlockAlign != realFrameSize {
		return nil, fmt.Errorf("RealAudio 2.0 with blocks of %d bytes is not supported: %w", d.Stream.BlockAlign, avutil.ErrInvalidData)
	}
	return d, nil
}

// Decode implements [avcodec.Decoder].
func (d *realDecoder) Decode(packet *avcodec.Packet, emit func(*avutil.Frame) error) error {
	return d.Run(packet, emit, d.frame)
}

// frame implements [audiodec.FrameFunc].
func (d *realDecoder) frame(data []byte) (int, error) {
	if len(data) < realFrameSize {
		return 0, audiodec.ErrPacket
	}
	samples := audiodec.Planes[float32](d.NewFrame(realGroups * groupSize))[0]
	r := bitio.NewLittleReader(data[:realFrameSize])
	for i := range realGroups {
		gain := amplitudes[r.Bits(3)]
		copy(samples[i*groupSize:], d.group(gain, &shapes[r.Bits(6+i&1)]))
		if i%realAdaptation == 3 {
			adapt(&d.speech, d.speechLPC[:], realSpeechBandwidth[:])
			adapt(&d.gains, d.gainLPC[:], gainBandwidth[:])
		}
	}
	return realFrameSize, nil
}

// group makes the next five samples.
//
// Parameters:
//   - gain, shape: the excitation.
func (d *realDecoder) group(gain float32, shape *[groupSize]int16) []float32 {
	volume := celp.Clip(d.gains.predict(realGainOffset, d.gainLPC[:]), 0, 60)
	// The constant is ln(10)/20.
	factor := libm.FastExp(float64(float64(volume)*0.1151292546497)) * float64(gain) * (1.0 / (1 << 23))
	var excitation [groupSize]float32
	for i, v := range shape {
		excitation[i] = float32(float64(v) * factor)
	}
	energy := max(celp.Dot(excitation[:], excitation[:]), groupSize/float32(1<<24))
	d.gains.push(float32(float64(10*libm.Log10(float64(energy))) + energyOffset))
	return d.speech.synthesize(excitation[:], d.speechLPC[:])
}

// energyOffset changes the energy of an excitation to the level of its volume.
var energyOffset = float64(10*libm.Log10((1<<24)/5.0)) - realGainOffset

// adapt calculates a filter again. If the result is not stable, the filter contains the coefficients up to this point.
//
// Parameters:
//   - p: the values for the filter.
//   - lpc: the coefficients.
//   - bandwidth: the factors for the coefficients.
func adapt(p *predictor, lpc, bandwidth []float32) {
	var correlation [mostOrder + 1]float32
	p.correlate(correlation[:len(lpc)+1])
	if _, ok := solve(lpc, correlation[:len(lpc)+1], 0, correlation[0], true); ok {
		multiply(lpc, bandwidth)
	}
}
