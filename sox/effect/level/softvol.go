// libSoX effect: Soft volume control
// Copyright 2025 Martin Guy <martinwguy@gmail.com>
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

// Ported to Go from src/softvol.c in sox_ng 14.9.0.1.

package level

import (
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/sox/effect"
)

func init() {
	effect.Register(&effect.Descriptor{Name: "softvol", Usage: "[volume(1) [double-time(0) [headroom-dB(0)]]]", Gain: true, New: newSoftVolume})
}

// softVolume is the effect "softvol". It decreases the volume when a sample becomes too large, and then increases it
// slowly.
type softVolume struct {
	context    *effect.Context
	volume     float32
	doubleTime float32 // In this number of seconds, the volume becomes two times as large. Zero keeps the volume.
	step       float32 // The factor for the volume after each frame.
	limit      int32   // The maximum sample.
}

// newSoftVolume makes the effect "softvol".
func newSoftVolume(args []string) (effect.Effect, error) {
	a := effect.Arguments{List: args}
	s := &softVolume{
		volume:     float32(a.Number("volume", 1, 0, math.MaxFloat32)),
		doubleTime: float32(a.Number("time", 0, 0, math.MaxFloat32)),
	}
	headroom := float32(a.Number("headroom", 0, 0, math.MaxFloat32))
	s.limit = int32(effect.MaxSample * effect.FromDecibels(-float64(headroom)))
	return s, a.Finish()
}

// Start implements [effect.Effect].
func (s *softVolume) Start(c *effect.Context) ([]effect.Processor, error) {
	s.context, s.step = c, 1
	if s.doubleTime != 0 {
		s.step = libm.Pow32(2, 1/(s.doubleTime*float32(c.In.Rate)))
	}
	return effect.Together(s), nil
}

// Flow implements [effect.Processor].
func (s *softVolume) Flow(in, out []int32) (int, int, error) {
	channels := s.context.In.Channels
	n := min(len(in), len(out)) / channels * channels
	for start := 0; start < n; start += channels {
		frame := in[start : start+channels]
		var peak float32
		for _, v := range frame {
			peak = max(peak, float32(math.Abs(float64(v))))
		}
		if peak*s.volume > float32(s.limit) {
			s.volume = float32(s.limit) / peak
		}
		for i, v := range frame {
			out[start+i] = effect.Truncate(float64(float32(v)*s.volume), &s.context.Clips)
		}
		s.volume *= s.step
	}
	return n, n, nil
}
