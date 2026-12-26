// filters that calculate a new value for each value of a picture
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_lut.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"
	"strconv"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
)

// These are the pixel formats of the filters lut, lutyuv and lutrgb.
const (
	lutYUVFormats = yuvFormats8 + yuvFormats16 + "yuva444p16 yuva422p16 yuva420p16 "
	lutRGBFormats = "argb rgba abgr bgra rgb24 bgr24 rgb48 rgba64 gbrp gbrap gbrp9 gbrp10 gbrap10 gbrp12 gbrp14 gbrp16 gbrap12 gbrap16 "
)

func init() {
	aliases := map[string]string{}
	for i, name := range []string{"y", "u", "v", "a", "r", "g", "b"} {
		aliases[name] = "c" + strconv.Itoa(i%4)
	}
	for _, v := range []struct{ name, video, formats string }{
		{"lut", "RGB/YUV", lutRGBFormats + lutYUVFormats + grayFormats},
		{"lutyuv", "YUV", lutYUVFormats},
		{"lutrgb", "RGB", lutRGBFormats},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: "Compute and apply a lookup table to the " + v.video + " input video.",
			Options: []string{"c0", "c1", "c2", "c3"}, Aliases: aliases,
			Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				l := &lut{context: c, formats: v.formats}
				for i := range l.texts {
					l.texts[i] = o.String("c"+strconv.Itoa(i), "clipval")
				}
				return l, nil
			},
		})
	}
}

// lut changes each component with an expression.
type lut struct {
	context *avfilter.Context
	formats string
	texts   [4]string
	tables  [4]*table
}

// Negotiate implements [avfilter.Negotiator].
func (l *lut) Negotiate() error {
	l.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(l.formats)...)})
	return nil
}

// The variables of the expressions. The order must be the same as in lutNames.
const (
	lutWidth = iota
	lutHeight
	lutValue
	lutHighest
	lutLowest
	lutNegative
	lutClipped
)

var lutNames = []string{"w", "h", "val", "maxval", "minval", "negval", "clipval"}

// lutFunctions are the functions in the expressions. The context is the list of the variables. FFmpeg also has a function
// clip with one parameter, but the usual function clip with three parameters hides it.
var lutFunctions = []eval.Function{
	{Name: "gammaval", Parameters: 1, Call: func(context any, a, _ float64) float64 {
		return correct(context, func(level float64) float64 { return math.Pow(level, a) })
	}},
	{Name: "gammaval709", Parameters: 1, Call: func(context any, a, _ float64) float64 {
		return correct(context, func(level float64) float64 {
			if level < 0.018 {
				return 4.5 * level
			}
			return float64(1.099*math.Pow(level, 1/a)) - 0.099
		})
	}},
}

// correct changes the value of a component that is clipped to its range.
//
// Parameters:
//   - context: the list of the variables.
//   - curve: changes the value. The range of the value is 0 to 1.
func correct(context any, curve func(level float64) float64) float64 {
	v := context.([]float64)
	size := v[lutHighest] - v[lutLowest]
	return float64(curve((v[lutClipped]-v[lutLowest])/size)*size) + v[lutLowest]
}

// toInt32 removes the fraction of a number. As in the C version on x86, the result is the smallest integer if the number
// is too large.
//
// Parameters:
//   - v: the number.
func toInt32(v float64) int32 {
	if !(v > math.MinInt32-1 && v < math.MaxInt32+1) {
		return math.MinInt32
	}
	return int32(v)
}

// componentRange returns the smallest and the largest value of a component.
//
// Parameters:
//   - d: the pixel format.
//   - index: the component.
func componentRange(d *avutil.PixelDescriptor, index int) (low, high int) {
	scale := 1 << (d.Component[0].Depth - 8)
	switch {
	case d.IsYUV() && d.Components > 2 && !d.ForcedFullRange():
		return [4]int{16, 16, 16, 0}[index] * scale, [4]int{235 * scale, 240 * scale, 240 * scale, 256*scale - 1}[index]
	case d.Flags&avutil.PixelPlanar == 0 && d.Components > 1:
		return 0, 256*scale - 1
	}
	return 0, 255 * scale
}

// ConfigureInput implements [avfilter.InputConfigurer]. It calculates the tables.
func (l *lut) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	values := make([]float64, len(lutNames))
	values[lutWidth], values[lutHeight] = float64(in.Width), float64(in.Height)
	_, limit := componentRange(d, 3)
	for i := range d.Components {
		expression, err := eval.Parse(l.texts[i], lutNames, lutFunctions...)
		if err != nil {
			return err
		}
		low, high := componentRange(d, i)
		values[lutLowest], values[lutHighest] = float64(low), float64(high)
		l.tables[i] = newTable(d.Component[0].Depth, func(v int) int {
			values[lutValue] = float64(v)
			values[lutClipped] = float64(min(max(v, low), high))
			values[lutNegative] = float64(min(max(low+high-v, low), high))
			result := expression.EvalWith(values, values)
			if math.IsNaN(result) {
				err = fmt.Errorf("the result of %q for the value %d of component %d is not a number", l.texts[i], v, i)
			}
			return min(max(int(toInt32(result)), 0), limit)
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (l *lut) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return edit(l.context, frame, func(frame *avutil.Frame) { applyTables(frame, l.tables) })
}
