// filter that fades a video in or out
// Copyright (c) 2010 Brandon Mintern
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/vf_fade.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "fade", Description: "Fade in/out input video.",
		Options: []string{"type", "start_frame", "nb_frames", "alpha", "start_time", "duration", "color"},
		Aliases: map[string]string{"t": "type", "s": "start_frame", "n": "nb_frames", "st": "start_time", "d": "duration", "c": "color"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &fade{
				context: c, out: avutil.Choice(o, "type", 0, map[string]int{"in": 0, "out": 1}) == 1,
				startFrame: int64(o.Int("start_frame", 0, 0, math.MaxInt32)), frames: int64(o.Int("nb_frames", 25, 1, math.MaxInt32)),
				alpha:     o.Bool("alpha", false),
				startTime: o.Duration("start_time", 0), duration: o.Duration("duration", 0),
				color: avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor),
			}
			f.black = f.color == [4]uint8{3: 255}
			f.step = 1 << 16 / f.frames
			if f.duration != 0 {
				f.frames = 0
			}
			return f, nil
		},
	})
}

// fadeState tells which part of the effect is complete.
type fadeState int

const (
	fadeWaiting fadeState = iota
	fadeRunning
	fadeDone
)

// fadeUnit is the factor for a picture without a change.
const fadeUnit = math.MaxUint16

// fade mixes the picture with a color. The part of the color changes with the time.
type fade struct {
	context             *avfilter.Context
	out                 bool
	startFrame, frames  int64
	step                int64 // The change of the factor from one frame to the next.
	startTime, duration int64 // In microseconds, and after the configuration in the time base of the input.
	alpha               bool  // Change only the alpha.
	color               [4]uint8
	black               bool
	state               fadeState
	tables              [4]*pixels.Table
	targets             [4]int // The value of each component when the factor is zero.
}

// Negotiate implements [avfilter.Negotiator].
func (f *fade) Negotiate() error {
	const (
		packed  = "rgb24 bgr24 argb abgr rgba bgra "
		yuva    = "yuva420p yuva422p yuva444p "
		yuva16  = "yuva420p9 yuva422p9 yuva444p9 yuva420p10 yuva422p10 yuva444p10 yuva422p12 yuva444p12 yuva420p16 yuva422p16 yuva444p16 "
		rgbaAll = "argb abgr rgba bgra gbrap"
	)
	names := "yuv444p yuv422p yuv420p yuv411p yuv410p yuvj444p yuvj422p yuvj420p yuv440p yuvj440p " + yuva + packed + "gbrp gbrap " +
		"yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv420p12 yuv422p12 yuv444p12 yuv440p12 " +
		"yuv420p14 yuv422p14 yuv444p14 yuv420p16 yuv422p16 yuv444p16 " + yuva16
	switch {
	case f.alpha && f.black:
		names = yuva + yuva16 + rgbaAll
	case f.alpha:
		names = rgbaAll
	case !f.black:
		names = packed + "gbrp"
	}
	formats := avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names)...)}
	if f.alpha || !f.black {
		formats.Alphas = avfilter.NewList(avutil.AlphaUnspecified, avutil.AlphaStraight)
	}
	f.context.SetCommon(formats)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (f *fade) ConfigureInput(in *avfilter.Link) error {
	f.startTime = avutil.RescaleTime(f.startTime, avutil.Microseconds, in.TimeBase)
	f.duration = avutil.RescaleTime(f.duration, avutil.Microseconds, in.TimeBase)

	d := in.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	rgb := d.Flags&avutil.PixelRGB != 0
	fixed := func(int) int { return 0 }
	first, last := 0, 3
	switch {
	case f.alpha:
		first, last = 3, 4
	case rgb && !f.black:
		for i, v := range f.color {
			f.targets[i] = int(v)
		}
	case rgb:
		if d.Flags&avutil.PixelPlanar == 0 {
			last = d.Components // As in FFmpeg, alpha also changes in packed formats.
		}
	default:
		// FFmpeg uses the full range for the 8-bit formats with alpha.
		if !d.ForcedFullRange() && (depth > 8 || !d.HasAlpha()) {
			f.targets[0] = 16 << (depth - 8)
		}
		f.targets[1], f.targets[2] = 1<<(depth-1), 1<<(depth-1)
	}
	for i := first; i < last; i++ {
		if i > first && f.targets[i] == f.targets[i-1] {
			f.tables[i] = f.tables[i-1] // These components have the same values.
		} else {
			f.tables[i] = pixels.NewTable(depth, fixed)
		}
	}
	return nil
}

// factor returns the part of the picture in the result for a fade in.
//
// Parameters:
//   - in: the input.
//   - pts: the time of the frame.
func (f *fade) factor(in *avfilter.Link, pts int64) int {
	count := in.FramesOut
	factor := int64(0)
	// FFmpeg compares the times without the sign.
	if f.state == fadeWaiting && uint64(pts) >= uint64(f.startTime) && count >= f.startFrame {
		f.state = fadeRunning
		if f.startTime == 0 && f.startFrame != 0 {
			f.startTime = pts // The start is a number of frames, and the length can be a time.
		}
		if f.startTime != 0 && f.startFrame == 0 {
			f.startFrame = count
		}
	}
	if f.state == fadeRunning {
		if f.duration == 0 {
			factor = (count - f.startFrame) * f.step
			if count > f.startFrame+f.frames {
				f.state = fadeDone
			}
		} else {
			factor = int64(int32(uint64((pts-f.startTime)*fadeUnit) / uint64(f.duration)))
			if uint64(pts) > uint64(f.startTime+f.duration) {
				f.state = fadeDone
			}
		}
	}
	if f.state == fadeDone {
		factor = fadeUnit
	}
	return int(min(max(factor, 0), fadeUnit))
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *fade) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	factor := f.factor(in, frame.PTS)
	if f.out {
		factor = fadeUnit - factor
	}
	if factor == fadeUnit {
		return f.context.Outputs[0].Push(frame)
	}
	for i, t := range f.tables {
		if t == nil || i > 0 && t == f.tables[i-1] {
			continue
		}
		target, rounding := f.targets[i], 1<<15
		if d := in.PixelFormat.Descriptor(); d.Component[0].Depth == 8 && d.IsYUV() && i > 0 && !f.alpha {
			rounding -= 9 // FFmpeg has an incorrect digit in the constant for 8-bit chroma.
		}
		t.Fill(func(v int) int { return ((v-target)*factor + target<<16 + rounding) >> 16 })
	}
	return pixels.Edit(f.context, frame, func(frame *avutil.Frame) { pixels.ApplyTables(frame, f.tables) })
}
