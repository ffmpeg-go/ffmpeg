// filter that puts a video on top of a different video
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2010 Baptiste Coudurier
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

// Ported to Go from libavfilter/vf_overlay.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "overlay", Description: "Overlay a video source on top of the input.",
		Options: []string{"x", "y", "eof_action", "eval", "shortest", "format", "repeatlast", "alpha", "ts_sync_mode"}, Unnamed: 8,
		Inputs:  []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}, {Name: "overlay", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline, New: newOverlay,
	})
}

// overlayFormats has the pixel formats for each value of the option format. The second input always has alpha.
var overlayFormats = map[string]struct{ main, second string }{
	"yuv420":    {"yuv420p yuvj420p yuva420p nv12 nv21", "yuva420p"},
	"yuv420p10": {"yuv420p10 yuva420p10", "yuva420p10"},
	"yuv422":    {"yuv422p yuvj422p yuva422p", "yuva422p"},
	"yuv422p10": {"yuv422p10 yuva422p10", "yuva422p10"},
	"yuv444":    {"yuv444p yuvj444p yuva444p", "yuva444p"},
	"yuv444p10": {"yuv444p10 yuva444p10", "yuva444p10"},
	"rgb":       {"argb rgba abgr bgra rgb24 bgr24", "argb rgba abgr bgra"},
	"gbrp":      {"gbrp gbrap", "gbrap"},
	"auto": {"yuva420p yuva422p yuva444p yuva420p10 yuva422p10 yuva444p10 argb abgr rgba bgra gbrap",
		""}, // The two inputs have the same format.
}

// The variables of the expressions. The order must be the same as in overlayNames. Each size has two names.
const (
	overlayMainWidth = 2 * iota
	overlayMainHeight
	overlayWidth
	overlayHeight
	overlayShiftX
	overlayShiftY = iota + 4
	overlayX
	overlayY
	overlayN
	overlayT
)

var overlayNames = []string{"main_w", "W", "main_h", "H", "overlay_w", "w", "overlay_h", "h", "hsub", "vsub", "x", "y", "n", "t"}

// overlay blends the frames of its second input with the frames of its first input.
type overlay struct {
	avfilter.Synchronizer
	context      *avfilter.Context
	options      avfilter.SyncOptions
	format       string
	alpha        avutil.AlphaMode // The alpha mode of the second input, if the user gave one.
	xText, yText string
	xExpression  *eval.Expression
	yExpression  *eval.Expression
	eachFrame    bool // Calculate the position again for each frame.
	values       []float64
	x, y         int
	alphas       []byte // The opacity of the values in a row.
}

// newOverlay makes the filter overlay.
func newOverlay(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	v := &overlay{
		context: c, options: avfilter.ParseSyncOptions(o), xText: o.String("x", "0"), yText: o.String("y", "0"),
		eachFrame: avutil.Choice(o, "eval", 1, map[string]int{"init": 0, "frame": 1}) == 1,
		format:    o.String("format", "yuv420"),
		alpha: avutil.Choice(o, "alpha", avutil.AlphaUnspecified, map[string]avutil.AlphaMode{
			"auto": avutil.AlphaUnspecified, "unknown": avutil.AlphaUnspecified,
			"straight": avutil.AlphaStraight, "premultiplied": avutil.AlphaPremultiplied,
		}),
	}
	if _, ok := overlayFormats[v.format]; !ok {
		return nil, avutil.ErrUnsupported
	}
	return v, nil
}

// Negotiate implements [avfilter.Negotiator].
func (o *overlay) Negotiate() error {
	inputs := o.context.Inputs
	if o.alpha != avutil.AlphaUnspecified {
		inputs[1].To.Alphas = avfilter.NewList(o.alpha)
	}
	names := overlayFormats[o.format]
	if names.second != "" {
		inputs[1].To.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName(names.second)...)
	}
	o.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names.main)...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (o *overlay) ConfigureOutput(out *avfilter.Link) (err error) {
	main, second := o.context.Inputs[0], o.context.Inputs[1]
	if o.xExpression, err = eval.Parse(o.xText, overlayNames); err != nil {
		return err
	}
	if o.yExpression, err = eval.Parse(o.yText, overlayNames); err != nil {
		return err
	}
	d := second.PixelFormat.Descriptor()
	o.values = make([]float64, len(overlayNames))
	v := o.values
	v[overlayShiftX], v[overlayShiftY] = float64(int(1)<<d.ChromaShiftX), float64(int(1)<<d.ChromaShiftY)
	v[overlayX], v[overlayY], v[overlayT] = math.NaN(), math.NaN(), math.NaN()
	o.place([2]int{main.Width, main.Height}, [2]int{second.Width, second.Height})
	out.TimeBase = main.TimeBase
	return o.Start(o.context, o.options, o.makeFrame,
		avfilter.SyncInput{Level: 2, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity},
		avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionNone, After: avfilter.ExtensionInfinity},
	)
}

// AcceptsAllSizes tells the links that the size of the frames can change.
func (o *overlay) AcceptsAllSizes() {}

// place calculates the position of the second picture.
//
// Parameters:
//   - main, second: the width and the height of the pictures.
func (o *overlay) place(main, second [2]int) {
	v := o.values
	for i := range 2 {
		v[overlayMainWidth+2*i], v[overlayMainWidth+2*i+1] = float64(main[i]), float64(main[i])
		v[overlayWidth+2*i], v[overlayWidth+2*i+1] = float64(second[i]), float64(second[i])
	}
	v[overlayX] = o.xExpression.Eval(v)
	v[overlayY] = o.yExpression.Eval(v)
	v[overlayX] = o.xExpression.Eval(v) // The expression can use y.
	d := o.context.Inputs[0].PixelFormat.Descriptor()
	o.x, o.y = align(v[overlayX], d.ChromaShiftX), align(v[overlayY], d.ChromaShiftY)
}

// align moves a position to a chroma sample.
//
// Parameters:
//   - v: the position. If it is not a number, the result is out of each picture.
//   - shift: the chroma subsampling.
func align(v float64, shift int) int {
	if math.IsNaN(v) {
		return math.MaxInt32
	}
	return int(toInt32(v)) &^ (1<<shift - 1)
}

// makeFrame sends one picture to the output.
func (o *overlay) makeFrame() error {
	in, out := o.context.Inputs[0], o.context.Outputs[0]
	main, second := o.Take(0), o.Current(1)
	main.PTS = avutil.RescaleTime(o.PTS, o.TimeBase, out.TimeBase)
	if o.context.Disabled || second == nil {
		return out.Push(main)
	}
	if o.eachFrame {
		o.values[overlayN], o.values[overlayT] = float64(in.FramesOut), in.PTSSeconds(main.PTS)
		o.place([2]int{main.Width, main.Height}, [2]int{second.Width, second.Height})
	}
	if o.x >= main.Width || o.x+second.Width < 0 || o.y >= main.Height || o.y+second.Height < 0 {
		return out.Push(main)
	}
	return edit(o.context, main, func(main *avutil.Frame) { o.blend(main, second) })
}

// blend puts the second picture on the first one.
//
// Parameters:
//   - main, second: the pictures.
func (o *overlay) blend(main, second *avutil.Frame) {
	d := main.PixelFormat.Descriptor()
	b := blender{
		main: main, second: second, x: o.x, y: o.y, overlay: o, mainAlpha: d.HasAlpha(),
		mainStraight: d.HasAlpha() && o.context.Inputs[0].Color.Alpha != avutil.AlphaPremultiplied,
		straight:     o.context.Inputs[1].Color.Alpha != avutil.AlphaPremultiplied,
	}
	switch {
	case d.Flags&avutil.PixelPlanar == 0:
		b.packed()
	case d.Component[0].Depth > 8:
		blendPlanes[uint16](&b)
	default:
		blendPlanes[uint8](&b)
	}
}
