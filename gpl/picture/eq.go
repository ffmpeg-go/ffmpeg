// a filter that changes the brightness, the contrast, the gamma and the saturation
// Copyright (c) 2014 James Darnley <james.darnley@gmail.com>
// Copyright (c) 2015 Arwa Arif <arwaarif1994@gmail.com>
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_eq.c and libavfilter/vf_eq.h in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// The settings of the filter eq. The order must be the same as in equalizerNames.
const (
	equalizerContrast = iota
	equalizerBrightness
	equalizerSaturation
	equalizerGamma
	equalizerRed
	equalizerGreen
	equalizerBlue
	equalizerWeight
	equalizerCount
)

var equalizerNames = [equalizerCount]string{"contrast", "brightness", "saturation", "gamma", "gamma_r", "gamma_g", "gamma_b", "gamma_weight"}

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "eq", Description: "Adjust brightness, contrast, gamma, and saturation.", Timeline: avfilter.GenericTimeline,
		Options: append(equalizerNames[:], "eval"), Commands: avfilter.Except("eval"), Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newEqualizer,
	})
}

// equalizer changes the brightness, the contrast, the gamma and the saturation of a picture.
type equalizer struct {
	pixels.FormatFilter
	settings  [equalizerCount]*eval.Expression
	eachFrame bool             // Calculate the settings again for each frame.
	tables    [4]*pixels.Table // The new values for each plane. A plane without a table does not change.
}

// newEqualizer makes the filter eq.
func newEqualizer(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	e := &equalizer{
		FormatFilter: pixels.NewFormatFilter(c, "gray yuv410p yuv411p yuv420p yuva420p yuv422p yuva422p yuv444p yuva444p"),
		eachFrame:    avutil.Choice(o, "eval", 0, map[string]int{"init": 0, "frame": 1}) == 1,
	}
	defaults := [equalizerCount]string{"1.0", "0.0", "1.0", "1.0", "1.0", "1.0", "1.0", "1.0"}
	for i, name := range equalizerNames {
		var err error
		if e.settings[i], err = eval.Parse(o.String(name, defaults[i]), []string{"n", "r", "t"}); err != nil {
			return nil, fmt.Errorf("the option %s is not correct: %w", name, err)
		}
	}
	if !e.eachFrame {
		e.configure([]float64{0, 0, 0})
	}
	return e, nil
}

// configure calculates the settings and the tables.
//
// Parameters:
//   - variables: the number of the frame, the frame rate and the time.
func (e *equalizer) configure(variables []float64) {
	setting := func(index int, low, high float64) float64 {
		return float64(float32(clipOrLow(e.settings[index].Eval(variables), low, high)))
	}
	gamma, weight := setting(equalizerGamma, 0.1, 10), setting(equalizerWeight, 0, 1)
	red, green, blue := setting(equalizerRed, 0.1, 10), setting(equalizerGreen, 0.1, 10), setting(equalizerBlue, 0.1, 10)
	saturation := setting(equalizerSaturation, 0, 3)
	e.tables = [4]*pixels.Table{
		equalizerTable(setting(equalizerContrast, -1000, 1000), setting(equalizerBrightness, -1, 1), gamma*green, weight),
		equalizerTable(saturation, 0, math.Sqrt(blue/green), weight),
		equalizerTable(saturation, 0, math.Sqrt(red/green), weight),
	}
}

// clipOrLow moves a number into a range. If the value is not a number, the result is the smallest permitted number.
//
// Parameters:
//   - v: the number.
//   - low, high: the range.
func clipOrLow(v, low, high float64) float64 {
	if v > low {
		return min(v, high)
	}
	return low
}

// equalizerTable returns the new values for a plane, or nil if the plane does not change.
//
// Parameters:
//   - contrast: the factor for the distance to the middle.
//   - brightness: the number that the filter adds. The full range is one.
//   - gamma: the exponent of the curve.
//   - weight: the effect of the curve, from 0 to 1.
func equalizerTable(contrast, brightness, gamma, weight float64) *pixels.Table {
	if contrast == 1 && brightness == 0 && gamma == 1 {
		return nil
	}
	if gamma == 1 && math.Abs(contrast) < 7.9 {
		// FFmpeg uses integers for a straight line.
		factor := int(contrast * 256 * 16)
		offset := int(float64(100*brightness)+100)*511/200 - 128 - factor/32
		return pixels.NewTable(8, func(v int) int { return int(pixels.ClipUint8(v*factor>>12 + offset)) })
	}
	return pixels.NewTable(8, func(old int) int {
		v := float64(contrast*(float64(old)/255-0.5)) + 0.5 + brightness
		if v <= 0 {
			return 0
		}
		v = float64(v*(1-weight)) + float64(libm.Pow(v, 1/gamma)*weight)
		return int(256 * min(v, 255.0/256))
	})
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *equalizer) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if e.eachFrame {
		rate := math.NaN()
		if in.FrameRate.Num != 0 && in.FrameRate.Den != 0 {
			rate = in.FrameRate.Float()
		}
		e.configure([]float64{float64(in.FramesOut), rate, in.PTSSeconds(frame.PTS)})
	}
	return pixels.Edit(e.Context, frame, func(frame *avutil.Frame) { pixels.ApplyTables(frame, e.tables) })
}
