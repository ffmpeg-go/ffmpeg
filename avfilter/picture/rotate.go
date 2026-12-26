// filter that rotates a picture by an angle
// Copyright (c) 2013 Stefano Sabatini
// Copyright (c) 2008 Vitor Sessak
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

// Ported to Go from libavfilter/vf_rotate.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "rotate", Description: "Rotate the input image.",
		Commands: avfilter.Only("angle"),
		Options:  []string{"angle", "out_w", "out_h", "fillcolor", "bilinear"},
		Aliases:  map[string]string{"a": "angle", "ow": "out_w", "oh": "out_h", "c": "fillcolor"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			r := &rotate{
				context: c, angleText: o.String("angle", "0"), widthText: o.String("out_w", "iw"), heightText: o.String("out_h", "ih"),
				smooth: o.Bool("bilinear", true),
			}
			if text := o.String("fillcolor", "black"); text != "none" {
				color, err := avutil.ParseColor(text)
				if err != nil {
					return nil, err
				}
				r.fill = &color
			}
			return r, nil
		},
	})
}

// The variables of the expressions. The order must be the same as in rotateNames.
const (
	rotateInWidth   = 0
	rotateInHeight  = 2
	rotateOutWidth  = 4
	rotateOutHeight = 6
	rotateShiftX    = 8
	rotateShiftY    = 9
	rotateNumber    = 10
	rotateTime      = 11
)

var rotateNames = []string{"in_w", "iw", "in_h", "ih", "out_w", "ow", "out_h", "oh", "hsub", "vsub", "n", "t"}

// rotateFunctions calculate the size of a rectangle that contains the rotated picture. The context is the list of the
// variables.
var rotateFunctions = []eval.Function{
	{Name: "rotw", Parameters: 1, Call: func(context any, a, _ float64) float64 {
		v := context.([]float64)
		return extent(v[rotateInWidth], v[rotateInHeight], a)
	}},
	{Name: "roth", Parameters: 1, Call: func(context any, a, _ float64) float64 {
		v := context.([]float64)
		return extent(v[rotateInHeight], v[rotateInWidth], a)
	}},
}

// extent returns the size of a rotated rectangle in one direction.
//
// Parameters:
//   - along: the size of the rectangle in this direction.
//   - across: the size of the rectangle in the other direction.
//   - angle: the angle in radians.
func extent(along, across, angle float64) float64 {
	sine, cosine := float64(float32(libm.Sin(angle))), float64(float32(libm.Cos(angle)))
	return math.Abs(float64(across*sine)) + math.Abs(float64(along*cosine))
}

// rotate rotates a picture around its center.
type rotate struct {
	context                          *avfilter.Context
	angleText, widthText, heightText string
	angle                            *eval.Expression
	values                           []float64
	fill                             *[4]uint8 // The color of the empty areas, or nil.
	smooth                           bool      // Calculate each pixel from the 4 pixels around its position.
	drawer                           *draw.Drawer
	color                            draw.Color
}

// Negotiate implements [avfilter.Negotiator].
func (r *rotate) Negotiate() error {
	r.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		"gbrp gbrap argb rgba abgr bgra 0rgb rgb0 0bgr bgr0 rgb24 bgr24 gray yuv410p yuv444p yuvj444p yuv420p yuvj420p yuva444p yuva420p " +
			"yuv420p10 yuva420p10 yuv444p10 yuva444p10 yuv420p12 yuv444p12 yuv444p16 yuva444p16 yuv420p16 yuva420p16 " +
			"yuv444p9 yuva444p9 yuv420p9 yuva420p9")...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (r *rotate) ConfigureOutput(out *avfilter.Link) (err error) {
	in := r.context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	if r.fill != nil {
		if r.drawer, err = draw.New(in.PixelFormat, in.Color); err != nil {
			return err
		}
		r.color = r.drawer.Color(*r.fill)
	}
	if r.angle, err = eval.Parse(r.angleText, rotateNames, rotateFunctions...); err != nil {
		return err
	}
	width, err := eval.Parse(r.widthText, rotateNames, rotateFunctions...)
	if err != nil {
		return err
	}
	height, err := eval.Parse(r.heightText, rotateNames, rotateFunctions...)
	if err != nil {
		return err
	}
	r.values = make([]float64, len(rotateNames))
	v := r.values
	for i := range v {
		v[i] = math.NaN()
	}
	v[rotateInWidth], v[rotateInWidth+1] = float64(in.Width), float64(in.Width)
	v[rotateInHeight], v[rotateInHeight+1] = float64(in.Height), float64(in.Height)
	v[rotateShiftX], v[rotateShiftY] = float64(int(1)<<d.ChromaShiftX), float64(int(1)<<d.ChromaShiftY)
	set := func(index int, e *eval.Expression) float64 {
		size := e.EvalWith(v, v)
		v[index], v[index+1] = size, size
		return size
	}
	// The width can depend on the height, and the height can depend on the width.
	set(rotateOutWidth, width)
	h := set(rotateOutHeight, height)
	w := set(rotateOutWidth, width)
	if !(w > 0 && h > 0 && w <= math.MaxInt32 && h <= math.MaxInt32) {
		return fmt.Errorf("the size %gx%g of the output is not possible", w, h)
	}
	out.Width, out.Height = int(w+0.5), int(h+0.5)
	return nil
}

// These are the units of the integer calculations. An angle has 20 bits after the point, and a position has 16 bits.
const (
	angleUnit    = 1 << 20
	positionUnit = 1 << 16
	anglePi      = 3294199
)

// integerSine returns the sine of an angle, multiplied by positionUnit.
//
// Parameters:
//   - a: the angle, multiplied by angleUnit.
func integerSine(a int) int {
	if a < 0 {
		a = anglePi - a
	}
	a %= 2 * anglePi
	if a >= anglePi*3/2 {
		a -= 2 * anglePi
	}
	if a >= anglePi/2 {
		a = anglePi - a
	}
	square, sum := a*a/angleUnit, 0
	for i := 2; i < 11; i += 2 { // These are the terms of the Taylor series.
		sum += a
		a = -a * square / (angleUnit * i * (i + 1))
	}
	return (sum + 8) >> 4
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *rotate) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	link := r.context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	r.values[rotateNumber], r.values[rotateTime] = float64(in.FramesOut), in.PTSSeconds(frame.PTS)
	angle := r.angle.EvalWith(r.values, r.values)
	if r.fill != nil {
		r.drawer.Fill(out, &r.color, 0, 0, out.Width, out.Height)
	}
	steps := in.PixelFormat.Descriptor().PixelSteps()
	units := int(pixels.ToInt32(angle * angleUnit))
	turn := rotation{sine: integerSine(units), cosine: integerSine(units + anglePi/2), smooth: r.smooth}
	for p := range in.PixelFormat.Descriptor().Planes() {
		dst, src := view{data: out.Data[p], stride: out.Linesize[p]}, view{data: frame.Data[p], stride: frame.Linesize[p]}
		dst.width, dst.height = pixels.PlaneSize(out, p)
		src.width, src.height = pixels.PlaneSize(frame, p)
		switch {
		case rotateQuarters(dst, src, steps[p], angle):
		case in.PixelFormat.Descriptor().Component[0].Depth > 8:
			rotatePlane[uint16](turn, dst, src, steps[p]/2)
		default:
			rotatePlane[uint8](turn, dst, src, steps[p])
		}
	}
	return link.Push(out)
}

// rotateQuarters rotates a plane if the angle is a multiple of 90 degrees and the size fits. The result tells if the
// function rotated the plane.
//
// Parameters:
//   - dst, src: the planes.
//   - step: the number of bytes in a pixel.
//   - angle: the angle in radians.
func rotateQuarters(dst, src view, step int, angle float64) bool {
	same := dst.width == src.width && dst.height == src.height
	exchanged := dst.width == src.height && dst.height == src.width
	near := func(v float64) bool { return math.Abs(angle-v) < 0x1p-23 }
	switch {
	case near(0) && same:
		for y := range dst.height {
			copy(dst.row(y)[:dst.width*step], src.row(y))
		}
	case near(math.Pi/2) && exchanged:
		transposePlane(dst, src.upsideDown(), step)
	case near(math.Pi) && same:
		for y := range dst.height {
			to, from := dst.row(y), src.row(src.height-1-y)
			for x := range dst.width {
				copy(to[x*step:][:step], from[(dst.width-1-x)*step:])
			}
		}
	case near(3*math.Pi/2) && exchanged:
		transposePlane(dst.upsideDown(), src, step)
	default:
		return false
	}
	return true
}

// rotation has the properties of a rotation. The sine and the cosine are integers with 16 bits after the point.
type rotation struct {
	sine, cosine int
	smooth       bool
}

// rotatePlane rotates a plane.
//
// Parameters:
//   - r: the rotation.
//   - dst, src: the planes.
//   - step: the number of values in a pixel.
func rotatePlane[T uint8 | uint16](r rotation, dst, src view, step int) {
	// These are the positions in the source for the first pixel of a row.
	left := -(dst.width-1)*r.cosine/2 - (dst.height-1)*r.sine/2 + positionUnit*(src.width-1)/2
	top := (dst.width-1)*r.sine/2 - (dst.height-1)*r.cosine/2 + positionUnit*(src.height-1)/2
	for row := range dst.height {
		x, y := left+row*r.sine, top+row*r.cosine
		line := avutil.View[T](dst.row(row))[:dst.width*step]
		for ; len(line) > 0; line = line[step:] {
			column, height := x>>16, y>>16
			fractionX, fractionY := uint64(x&0xFFFF), uint64(y&0xFFFF)
			x, y = x+r.cosine, y-r.sine
			// One more pixel on each side gives a smooth edge.
			if column < -1 || column > src.width || height < -1 || height > src.height {
				continue
			}
			columnA, rowA := min(max(column, 0), src.width-1), min(max(height, 0), src.height-1)
			a := avutil.View[T](src.row(rowA))
			if !r.smooth {
				copy(line[:step], a[columnA*step:])
				continue
			}
			b := avutil.View[T](src.row(min(rowA+1, src.height-1)))
			columnB := min(columnA+1, src.width-1)
			for i := range step {
				above := (1<<16-fractionX)*uint64(a[columnA*step+i]) + fractionX*uint64(a[columnB*step+i])
				below := (1<<16-fractionX)*uint64(b[columnA*step+i]) + fractionX*uint64(b[columnB*step+i])
				line[i] = T(((1<<16-fractionY)*above + fractionY*below) >> 32)
			}
		}
	}
}
