// filter that changes the hue and the saturation
// Copyright (c) 2003 Michael Niedermayer
// Copyright (c) 2012 Jeremy Tran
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

// Ported to Go from libavfilter/vf_hue.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "hue", Description: "Adjust the hue and saturation of the input video.", Options: []string{"h", "s", "H", "b"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: newHue,
	})
}

// hueNames are the names of the variables in the expressions.
var hueNames = []string{"n", "pts", "r", "t", "tb"}

// hue turns the vector of the two chroma values and changes its length. It can also change the brightness.
type hue struct {
	context                       *avfilter.Context
	angle, saturation, brightness *eval.Expression
	degrees                       bool    // The unit of the angle.
	level                         float32 // The brightness in table.
	table                         *pixels.Table
}

// newHue makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newHue(c *avfilter.Context, o *avutil.Options) (_ avfilter.Filter, err error) {
	h := &hue{context: c}
	degrees, radians := o.String("h", ""), o.String("H", "")
	if degrees != "" && radians != "" {
		return nil, errors.New("the options h and H are not possible at the same time")
	}
	h.degrees = degrees != ""
	for _, e := range []struct {
		dst  **eval.Expression
		text string
	}{{&h.angle, degrees + radians}, {&h.saturation, o.String("s", "1")}, {&h.brightness, o.String("b", "0")}} {
		if e.text == "" {
			e.text = "0"
		}
		if *e.dst, err = eval.Parse(e.text, hueNames); err != nil {
			return nil, err
		}
	}
	return h, nil
}

// Negotiate implements [avfilter.Negotiator].
func (h *hue) Negotiate() error {
	h.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		"yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuva444p yuva422p yuva420p " +
			"yuv444p10 yuv422p10 yuv420p10 yuv440p10 yuva444p10 yuva422p10 yuva420p10")...)})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (h *hue) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	values := []float64{float64(in.FramesOut), math.NaN(), math.NaN(), in.PTSSeconds(frame.PTS), in.TimeBase.Float()}
	if frame.PTS != avutil.NoTimestamp {
		values[1] = float64(frame.PTS)
	}
	if in.FrameRate.Num != 0 && in.FrameRate.Den != 0 {
		values[2] = in.FrameRate.Float()
	}
	limited := func(e *eval.Expression) float32 { return min(max(float32(e.Eval(values)), -10), 10) }
	saturation, brightness := float64(limited(h.saturation)), limited(h.brightness)
	angle := float32(h.angle.Eval(values))
	if h.degrees {
		angle = float32(float64(angle) * math.Pi / 180)
	}
	sine := int(math.RoundToEven(libm.Sin(float64(angle)) * (1 << 16) * saturation))
	cosine := int(math.RoundToEven(libm.Cos(float64(angle)) * (1 << 16) * saturation))

	depth := in.PixelFormat.Descriptor().Component[0].Depth
	if brightness != 0 && (h.table == nil || brightness != h.level) {
		unit := 25.5
		if depth > 8 {
			unit = 102.4
		}
		h.level = brightness
		h.table = pixels.NewTable(depth, func(v int) int {
			return min(max(int(float64(v)+float64(float64(brightness)*unit)), 0), 1<<depth-1)
		})
	}
	return pixels.Edit(h.context, frame, func(frame *avutil.Frame) {
		if depth > 8 {
			turnChroma[uint16](frame, sine, cosine)
		} else {
			turnChroma[uint8](frame, sine, cosine)
		}
		if brightness != 0 {
			pixels.ApplyTables(frame, [4]*pixels.Table{h.table})
		}
	})
}

// turnChroma turns the vector of the two chroma values.
//
// Parameters:
//   - frame: the picture.
//   - sine, cosine: the sine and the cosine of the angle, multiplied by the saturation and by 65536.
func turnChroma[T uint8 | uint16](frame *avutil.Frame, sine, cosine int) {
	limit := 1<<frame.PixelFormat.Descriptor().Component[0].Depth - 1
	middle := (limit + 1) / 2
	offset := middle<<16 + 1<<15
	width, height := pixels.PlaneSize(frame, 1)
	for y := range height {
		us, vs := pixels.PlaneRow[T](frame, 1, y, width), pixels.PlaneRow[T](frame, 2, y, width)
		for x := range us {
			u, v := min(int(us[x]), limit)-middle, min(int(vs[x]), limit)-middle
			us[x] = T(min(max((cosine*u-sine*v+offset)>>16, 0), limit))
			vs[x] = T(min(max((sine*u+cosine*v+offset)>>16, 0), limit))
		}
	}
}
