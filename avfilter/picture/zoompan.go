// a filter that shows a moving and growing part of the picture
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_zoompan.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/swscale"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "zoompan", Description: "Apply Zoom & Pan effect.",
		Options: []string{"zoom", "x", "y", "d", "s", "fps"}, Aliases: map[string]string{"z": "zoom"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &zoomPan{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv410p yuv440p yuva444p yuva422p yuva420p "+
					"yuvj444p yuvj440p yuvj422p yuvj420p yuvj411p gbrp gbrap gray"),
				texts: [4]string{o.String("zoom", "1"), o.String("x", "0"), o.String("y", "0"), o.String("d", "90")},
				size:  avfilter.OptionSize(o, "s", [2]int{1280, 720}),
				rate:  avutil.Option(o, "fps", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
				view:  zoomView{zoom: 1}, scaler: swscale.New(swscale.DefaultOptions()),
			}, nil
		},
	})
}

// The variables of the expressions. The order must be the same as in zoomNames.
const (
	zoomInWidth = iota
	zoomInHeight
	zoomOutWidth
	zoomOutHeight
	zoomIn
	zoomOn
	zoomDuration
	zoomPreviousDuration
	zoomInTime
	zoomOutTime
	zoomFrame
	zoomZoom
	zoomPreviousZoom
	zoomX
	zoomPreviousX
	zoomY
	zoomPreviousY
	zoomAspect
	zoomSampleAspect
	zoomDisplayAspect
	zoomShiftX
	zoomShiftY
	zoomCount
)

// The other names of some variables come after the variables.
var (
	zoomNames = []string{
		"in_w", "in_h", "out_w", "out_h", "in", "on", "duration", "pduration", "in_time", "out_time", "frame", "zoom", "pzoom",
		"x", "px", "y", "py", "a", "sar", "dar", "hsub", "vsub",
		"iw", "ih", "ow", "oh", "it", "time", "ot",
	}
	zoomAliases = [...]int{zoomInWidth, zoomInHeight, zoomOutWidth, zoomOutHeight, zoomInTime, zoomOutTime, zoomOutTime}
)

// zoomView is the part of a picture that the filter shows.
type zoomView struct{ zoom, x, y float64 }

// zoomPan makes several frames from each frame of its input. Each one shows a part of the input.
type zoomPan struct {
	pixels.FormatFilter
	texts            [4]string // The expressions for the zoom factor, the position and the number of frames.
	size             [2]int
	rate             avutil.Rational
	scaler           *swscale.Context
	zoom, x, y       *eval.Expression
	values           [zoomCount + len(zoomAliases)]float64
	view             zoomView // The last view of the previous input frame.
	previousDuration int32
	in               *avutil.Frame // The current frame of the input, or nil.
	duration         int32         // The number of output frames for the current frame.
	index            int           // The number of output frames that the filter made from the current frame.
	pts              int64
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (z *zoomPan) ConfigureOutput(out *avfilter.Link) (err error) {
	out.Width, out.Height = z.size[0], z.size[1]
	out.FrameRate, out.TimeBase = z.rate, z.rate.Inverse()
	for i, e := range []**eval.Expression{&z.zoom, &z.x, &z.y} {
		if *e, err = eval.Parse(z.texts[i], zoomNames); err != nil {
			return err
		}
	}
	return nil
}

// Close implements [avfilter.Closer].
func (z *zoomPan) Close() {
	if z.in != nil {
		z.in.Release()
	}
	z.in = nil
}

// Activate implements [avfilter.Activator].
func (z *zoomPan) Activate() error {
	if z.Context.StopIfClosed() {
		return nil
	}
	in, out := z.Context.Inputs[0], z.Context.Outputs[0]
	if z.in != nil {
		if !out.Wanted() {
			return avfilter.ErrNotReady
		}
		return z.send()
	}
	if z.in = in.Next(); z.in != nil {
		if err := z.start(); err != nil {
			return err
		}
		return z.send()
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, pts)
		return nil
	}
	return z.Context.ForwardRequest()
}

// setAliases copies the values of the variables that have a second name.
func (z *zoomPan) setAliases() {
	for i, index := range zoomAliases {
		z.values[int(zoomCount)+i] = z.values[index]
	}
}

// start calculates the variables that are the same for all output frames of an input frame.
func (z *zoomPan) start() (err error) {
	in, out := z.Context.Inputs[0], z.Context.Outputs[0]
	d, v := in.PixelFormat.Descriptor(), &z.values
	v[zoomInWidth], v[zoomInHeight] = float64(z.in.Width), float64(z.in.Height)
	v[zoomOutWidth], v[zoomOutHeight] = float64(out.Width), float64(out.Height)
	v[zoomIn], v[zoomOn] = float64(in.FramesOut-1), float64(out.FramesIn)
	v[zoomX], v[zoomY], v[zoomZoom] = 0, 0, 1
	v[zoomPreviousX], v[zoomPreviousY], v[zoomPreviousZoom] = z.view.x, z.view.y, z.view.zoom
	v[zoomPreviousDuration] = float64(z.previousDuration)
	v[zoomAspect], v[zoomSampleAspect] = float64(z.in.Width)/float64(z.in.Height), 1
	if in.SampleAspect.Num != 0 {
		v[zoomSampleAspect] = in.SampleAspect.Float()
	}
	v[zoomDisplayAspect] = v[zoomAspect] * v[zoomSampleAspect]
	v[zoomShiftX], v[zoomShiftY] = float64(int(1)<<d.ChromaShiftX), float64(int(1)<<d.ChromaShiftY)
	z.setAliases()
	duration, err := eval.Calculate(z.texts[3], zoomNames, v[:])
	z.duration = pixels.ToInt32(duration)
	v[zoomDuration] = float64(z.duration)
	z.index = 0
	return err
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

// send makes the next frame from the current frame of the input.
func (z *zoomPan) send() error {
	in, out := z.Context.Inputs[0], z.Context.Outputs[0]
	v := &z.values
	v[zoomInTime], v[zoomOutTime] = in.PTSSeconds(z.in.PTS), out.PTSSeconds(z.pts)
	v[zoomFrame], v[zoomOn] = float64(z.index), float64(out.FramesIn)
	z.setAliases()

	// Each expression can use the results of the previous ones.
	view := zoomView{zoom: clipOrLow(z.zoom.Eval(v[:]), 1, 10)}
	v[zoomZoom] = view.zoom
	width, height := int(float64(z.in.Width)*(1/view.zoom)), int(float64(z.in.Height)*(1/view.zoom))
	view.x = clipOrLow(z.x.Eval(v[:]), 0, float64(z.in.Width-width))
	v[zoomX] = view.x
	view.y = clipOrLow(z.y.Eval(v[:]), 0, float64(z.in.Height-height))
	v[zoomY] = view.y

	frame, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	part := cut(z.in, int(view.x), int(view.y), width, height)
	part.Color = frame.Color
	if err := z.scaler.Scale(frame, part); err != nil {
		frame.Release()
		return err
	}
	frame.PTS = z.pts
	z.pts++
	if z.index++; z.index >= int(z.duration) {
		z.view, z.previousDuration = view, z.duration
		z.Close()
	}
	return out.Push(frame)
}

// cut returns a rectangle of a picture that has one component in each plane. The rectangle uses the memory of the picture,
// thus it is correct only while the picture exists. The position moves to the nearest chroma sample.
//
// Parameters:
//   - frame: the picture. Its values must have 8 bits.
//   - x, y: the position of the rectangle.
//   - width, height: the size of the rectangle.
func cut(frame *avutil.Frame, x, y, width, height int) *avutil.Frame {
	d := frame.PixelFormat.Descriptor()
	part := &avutil.Frame{PixelFormat: frame.PixelFormat, Width: width, Height: height, Linesize: frame.Linesize}
	for i := range d.Planes() {
		planeX, planeY := x>>d.ChromaShiftX, y>>d.ChromaShiftY
		if i == 0 || i == 3 {
			planeX, planeY = planeX<<d.ChromaShiftX, planeY<<d.ChromaShiftY
		}
		part.Data = append(part.Data, frame.Data[i][planeY*frame.Linesize[i]+planeX:])
	}
	return part
}
