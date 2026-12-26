// video crop and pad filters
// Copyright (c) 2007 Bobby Bingham
// Copyright (c) 2008 vmrsss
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

// Ported to Go from libavfilter/vf_crop.c and libavfilter/vf_pad.c in FFmpeg 9.1.

// Package picture has filters that change the size, the position and the aspect ratio of pictures.
package picture

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "crop", Description: "Crop the input video.",
		Commands: avfilter.Only("x", "y"),
		Options:  []string{"out_w", "out_h", "x", "y", "keep_aspect", "exact"},
		Aliases:  map[string]string{"w": "out_w", "h": "out_h"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newCrop,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "pad", Description: "Pad the input video.",
		Options: []string{"width", "height", "x", "y", "color", "eval", "aspect"},
		Aliases: map[string]string{"w": "width", "h": "height"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newPad,
	})
}

// The constants of the expressions for an area. The order must be the same as in areaNames. Each size has two names.
const (
	areaInWidth = 2 * iota
	areaInHeight
	areaOutWidth
	areaOutHeight
	areaAspect
	areaDisplayAspect = iota + 5
	areaShiftX
	areaShiftY
	areaX
	areaY
	areaN
	areaT
)

var areaNames = strings.Fields("in_w iw in_h ih out_w ow out_h oh a sar dar hsub vsub x y n t")

// area calculates the size and the position of a rectangle from expressions. The filters crop and pad use it.
type area struct {
	context                  *avfilter.Context
	widthText, heightText    string
	xText, yText             string
	x, y                     *eval.Expression
	values                   []float64
	inWidth, inHeight        int // The size of the frames for which the results are correct.
	width, height, left, top int
	descriptor               *avutil.PixelDescriptor
}

// configure sets the values that do not depend on the frame.
//
// Parameters:
//   - in: the input of the filter.
func (a *area) configure(in *avfilter.Link) (err error) {
	if a.x, err = eval.Parse(a.xText, areaNames); err != nil {
		return err
	}
	if a.y, err = eval.Parse(a.yText, areaNames); err != nil {
		return err
	}
	a.values = make([]float64, len(areaNames))
	a.descriptor = in.PixelFormat.Descriptor()
	a.inWidth, a.inHeight = in.Width, in.Height
	v := a.values
	v[areaInWidth], v[areaInWidth+1] = float64(in.Width), float64(in.Width)
	v[areaInHeight], v[areaInHeight+1] = float64(in.Height), float64(in.Height)
	v[areaAspect] = float64(in.Width) / float64(in.Height)
	v[areaAspect+1] = 1
	if in.SampleAspect.Num != 0 {
		v[areaAspect+1] = in.SampleAspect.Float()
	}
	v[areaDisplayAspect] = v[areaAspect] * v[areaAspect+1]
	v[areaShiftX], v[areaShiftY] = float64(int(1)<<a.descriptor.ChromaShiftX), float64(int(1)<<a.descriptor.ChromaShiftY)
	for _, i := range []int{areaOutWidth, areaOutWidth + 1, areaOutHeight, areaOutHeight + 1, areaX, areaY, areaT} {
		v[i] = math.NaN()
	}
	return nil
}

// size calculates the width and the height. The two expressions can use the result of the other expression.
//
// Parameters:
//   - whole: converts a result to an integer. The expressions for the other sizes use the integer.
func (a *area) size(whole func(v float64) float64) error {
	set := func(index int, text string) error {
		v, err := eval.Calculate(text, areaNames, a.values)
		a.values[index], a.values[index+1] = whole(v), whole(v)
		return err
	}
	set(areaOutWidth, a.widthText) // An error is possible, because the height is not ready.
	if err := set(areaOutHeight, a.heightText); err != nil {
		return err
	}
	return set(areaOutWidth, a.widthText)
}

// position calculates the position. The two expressions can use the result of the other expression.
func (a *area) position() (x, y float64) {
	v := a.values
	v[areaX] = a.x.Eval(v)
	v[areaY] = a.y.Eval(v)
	v[areaX] = a.x.Eval(v)
	return v[areaX], v[areaY]
}

// crop keeps a rectangle of the picture.
type crop struct {
	area
	keepAspect, exact bool
	aspect            avutil.Rational
}

// newCrop makes the filter crop.
func newCrop(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &crop{
		area: area{
			context: c, widthText: o.String("out_w", "iw"), heightText: o.String("out_h", "ih"),
			xText: o.String("x", "(in_w-out_w)/2"), yText: o.String("y", "(in_h-out_h)/2"),
		},
		keepAspect: o.Bool("keep_aspect", false), exact: o.Bool("exact", false),
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (c *crop) Negotiate() error {
	c.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		packedChroma := d.Flags&(avutil.PixelHardware|avutil.PixelPlanar) == 0 && (d.ChromaShiftX != 0 || d.ChromaShiftY != 0)
		return d.Flags&avutil.PixelBitstream == 0 && !packedChroma
	})})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (c *crop) ConfigureInput(in *avfilter.Link) error {
	if err := c.configure(in); err != nil {
		return err
	}
	if err := c.size(func(v float64) float64 { return v }); err != nil {
		return err
	}
	width, height := c.values[areaOutWidth], c.values[areaOutHeight]
	if math.Abs(width) > math.MaxInt32 || math.Abs(height) > math.MaxInt32 {
		return errors.New("the size of the area is too large")
	}
	c.width, c.height = int(math.RoundToEven(width)), int(math.RoundToEven(height))
	c.align(&c.width, &c.height)
	c.aspect = in.SampleAspect
	if c.keepAspect {
		display := in.SampleAspect.Mul(avutil.Rational{Num: in.Width, Den: in.Height})
		c.aspect, _ = avutil.Reduce(int64(display.Num)*int64(c.height), int64(display.Den)*int64(c.width), math.MaxInt32)
	}
	if c.width <= 0 || c.height <= 0 || c.width > in.Width || c.height > in.Height {
		return fmt.Errorf("the size %dx%d of the area is not in the picture of %dx%d", c.width, c.height, in.Width, in.Height)
	}
	c.left, c.top = (in.Width-c.width)/2, (in.Height-c.height)/2
	c.align(&c.left, &c.top)
	return nil
}

// align moves a position to a chroma sample, if the user did not ask for an exact position.
func (c *crop) align(x, y *int) {
	if c.exact {
		return
	}
	shiftX, shiftY := c.descriptor.ChromaShiftX, c.descriptor.ChromaShiftY
	if c.hardware() {
		shiftX, shiftY = 1, 1 // The format of the pixels is not known.
	}
	*x &^= 1<<shiftX - 1
	*y &^= 1<<shiftY - 1
}

// hardware tells if the frames are in a device. Then the filter changes only the field Crop of the frames.
func (c *crop) hardware() bool { return c.descriptor.Flags&avutil.PixelHardware != 0 }

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (c *crop) ConfigureOutput(out *avfilter.Link) error {
	out.SampleAspect = c.aspect
	if !c.hardware() {
		out.Width, out.Height = c.width, c.height
	}
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (c *crop) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (c *crop) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	out := c.context.Outputs[0]
	if frame.Width != c.inWidth || frame.Height != c.inHeight {
		in.Width, in.Height = frame.Width, frame.Height
		if err := c.ConfigureInput(in); err != nil {
			return err
		}
		c.ConfigureOutput(out)
	}
	c.values[areaN], c.values[areaT] = float64(in.FramesOut), in.PTSSeconds(frame.PTS)
	x, y := c.position()
	// If a result is not a number, the position does not change.
	place(&c.left, x, in.Width-c.width)
	place(&c.top, y, in.Height-c.height)
	c.align(&c.left, &c.top)

	if c.hardware() {
		crop := &frame.Crop
		crop.Left += c.left
		crop.Top += c.top
		crop.Right = frame.Width - crop.Left - crop.Right - c.width
		crop.Bottom = frame.Height - crop.Top - crop.Bottom - c.height
		return out.Push(frame)
	}
	frame.Width, frame.Height = c.width, c.height
	steps := c.descriptor.PixelSteps()
	for p := range frame.Data {
		if p > 0 && c.descriptor.Flags&avutil.PixelPalette != 0 {
			break
		}
		left, top := c.left*steps[p], c.top
		if p == 1 || p == 2 {
			left, top = left>>c.descriptor.ChromaShiftX, top>>c.descriptor.ChromaShiftY
		}
		frame.Data[p] = frame.Data[p][top*frame.Linesize[p]+left:]
	}
	return out.Push(frame)
}

// place changes a position to the result of an expression.
//
// Parameters:
//   - position: the variable.
//   - v: the result.
//   - limit: the largest position.
func place(position *int, v float64, limit int) {
	if !math.IsNaN(v) {
		*position = int(math.RoundToEven(min(max(v, 0), math.MaxInt32)))
	}
	*position = min(*position, limit)
}

// pad adds borders to the picture.
type pad struct {
	area
	rgba          [4]uint8
	displayAspect avutil.Rational
	eachFrame     bool
	drawer        *draw.Drawer
	color         draw.Color
}

// newPad makes the filter pad.
func newPad(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	return &pad{
		area: area{
			context: c, widthText: o.String("width", "iw"), heightText: o.String("height", "ih"),
			xText: o.String("x", "0"), yText: o.String("y", "0"),
		},
		rgba:          avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor),
		eachFrame:     avutil.Choice(o, "eval", 0, map[string]int{"init": 0, "frame": 1}) == 1,
		displayAspect: avutil.Option(o, "aspect", avutil.Rational{}, avfilter.ParseFraction),
	}, nil
}

// Negotiate implements [avfilter.Negotiator].
func (p *pad) Negotiate() error {
	p.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(draw.Supported)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (p *pad) ConfigureInput(in *avfilter.Link) (err error) {
	if err = p.configure(in); err != nil {
		return err
	}
	if p.drawer, err = draw.New(in.PixelFormat, in.Color); err != nil {
		return err
	}
	p.color = p.drawer.Color(p.rgba)
	if err = p.size(math.Trunc); err != nil {
		return err
	}
	v := p.values
	p.width, p.height = int(v[areaOutWidth]), int(v[areaOutHeight])
	if p.width == 0 {
		p.width = in.Width
	}
	if p.height == 0 {
		p.height = in.Height
	}
	if ratio := p.displayAspect; ratio.Num != 0 && ratio.Den != 0 {
		if in.SampleAspect.Num != 0 {
			ratio = ratio.Mul(in.SampleAspect.Inverse())
		}
		width, height := int64(p.width), int64(p.height)
		if needed := avutil.Rescale(width, int64(ratio.Den), int64(ratio.Num), avutil.RoundNearest); height < needed {
			p.height = int(needed)
		} else {
			p.width = int(avutil.Rescale(height, int64(ratio.Num), int64(ratio.Den), avutil.RoundNearest))
		}
	}
	v[areaOutWidth], v[areaOutWidth+1] = float64(p.width), float64(p.width)
	v[areaOutHeight], v[areaOutHeight+1] = float64(p.height), float64(p.height)
	x, y := p.position()
	if math.IsNaN(x) || math.IsNaN(y) {
		return errors.New("the position of the picture is not a number")
	}
	p.left, p.top = int(x), int(y)
	if p.left < 0 || p.left+in.Width > p.width {
		p.left = (p.width - in.Width) / 2
	}
	if p.top < 0 || p.top+in.Height > p.height {
		p.top = (p.height - in.Height) / 2
	}
	d := p.drawer
	p.width, p.height = d.AlignX(p.width, avutil.RoundDown), d.AlignY(p.height, avutil.RoundDown)
	p.left, p.top = d.AlignX(p.left, avutil.RoundDown), d.AlignY(p.top, avutil.RoundDown)
	if p.left < 0 || p.top < 0 || p.left+in.Width > p.width || p.top+in.Height > p.height {
		return fmt.Errorf("the picture of %dx%d at %d,%d is not in the area of %dx%d",
			in.Width, in.Height, p.left, p.top, p.width, p.height)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *pad) ConfigureOutput(out *avfilter.Link) error {
	out.Width, out.Height = p.width, p.height
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (p *pad) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (p *pad) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out := p.context.Outputs[0]
	if frame.Width != p.inWidth || frame.Height != p.inHeight || frame.PixelFormat != in.PixelFormat {
		if !p.eachFrame {
			return errors.New("the size or the format of the frames changed")
		}
		in.Width, in.Height, in.PixelFormat, in.SampleAspect = frame.Width, frame.Height, frame.PixelFormat, frame.SampleAspect
		if err := p.ConfigureInput(in); err != nil {
			return err
		}
		p.ConfigureOutput(out)
	}
	result, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	result.CopyProperties(frame)
	d := p.drawer
	// The size of the picture without a part of a chroma sample.
	width, height := d.AlignX(in.Width, avutil.RoundDown), d.AlignY(in.Height, avutil.RoundDown)
	d.Fill(result, &p.color, 0, 0, p.width, p.top)
	d.Fill(result, &p.color, 0, p.top+height, p.width, p.height-p.top-height)
	d.Fill(result, &p.color, 0, p.top, p.left, frame.Height)
	d.Copy(result, frame, p.left, p.top, 0, 0, frame.Width, frame.Height)
	d.Fill(result, &p.color, p.left+width, p.top, p.width-p.left-width, frame.Height)
	return out.Push(result)
}
