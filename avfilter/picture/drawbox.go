// filters that draw a box or a grid
// Copyright (c) 2008 Affine Systems, Inc (Michael Sullivan, Bobby Impollonia)
// Copyright (c) 2013 Andrey Utkin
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

// Ported to Go from libavfilter/vf_drawbox.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	aliases := map[string]string{"w": "width", "h": "height", "c": "color", "t": "thickness"}
	for _, v := range []struct {
		name, description, thickness string
		spans                        func(l *lines, y int, draw func(from, to int))
	}{
		{"drawbox", "Draw a colored box on the input video.", "3", (*lines).boxSpans},
		{"drawgrid", "Draw a colored grid on the input video.", "1", (*lines).gridSpans},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description,
			Commands: avfilter.AllOptions,
			Options:  []string{"x", "y", "width", "height", "color", "thickness", "replace"}, Aliases: aliases,
			Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				l := &lines{context: c, spans: v.spans, replace: o.Bool("replace", false)}
				for i, option := range [][2]string{{"x", "0"}, {"y", "0"}, {"width", "0"}, {"height", "0"}, {"thickness", v.thickness}} {
					l.texts[i] = o.String(option[0], option[1])
				}
				text := o.String("color", "black")
				if l.invert = text == "invert"; l.invert {
					return l, nil
				}
				var err error
				l.color, err = avutil.ParseColor(text)
				return l, err
			},
		})
	}
}

// lines draws the lines of a box or of a grid.
type lines struct {
	context       *avfilter.Context
	texts         [5]string // The expressions for x, y, the width, the height and the thickness.
	color         [4]uint8
	invert        bool // Change the values of the picture to their opposites. The color has no effect.
	replace       bool // Replace the color and the alpha. Usually the filter mixes the colors.
	x, y          int
	width, height int // The size of the box, or of a cell of the grid.
	thickness     int
	tables        [4]*pixels.Table
	limit         int // The width of the frame.
	// spans finds the pixels of a row that are in the lines.
	spans func(l *lines, y int, draw func(from, to int))
}

// Negotiate implements [avfilter.Negotiator].
func (l *lines) Negotiate() error {
	l.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		"yuv444p yuv422p yuv420p yuv411p yuv410p yuvj444p yuvj422p yuvj420p yuv440p yuvj440p yuva420p yuva422p yuva444p " +
			"rgb24 bgr24 rgba bgra argb abgr 0rgb 0bgr rgb0 bgr0")...)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *lines) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	const first = 8 // The index of x in the names.
	names := strings.Fields("dar hsub vsub in_h ih in_w iw sar x y w h t fill")
	sample := 1.0
	if in.SampleAspect.Num != 0 {
		sample = in.SampleAspect.Float()
	}
	width, height, unknown := float64(in.Width), float64(in.Height), math.NaN()
	values := []float64{
		width / height * sample, float64(d.ChromaShiftX), float64(d.ChromaShiftY), height, height, width, width, sample,
		unknown, unknown, unknown, unknown, unknown, 0,
	}
	// Each expression can use the results of the other expressions. Thus some repetitions are necessary.
	const repetitions = 6
	for i := range repetitions {
		for j, text := range l.texts {
			// This is the size that fills the picture.
			values[len(values)-1] = [...]float64{
				width, height, width - math.Trunc(values[first]), height - math.Trunc(values[first+1]), math.MaxInt32,
			}[j]
			v, err := eval.Calculate(text, names, values)
			if err != nil && i == repetitions-1 {
				return err
			}
			values[first+j] = v
		}
	}
	for i, v := range values[first:][:5] {
		if limit := float64(math.MaxInt32 / 4); !(math.Abs(v) <= limit) && !(i == 4 && math.Abs(v) <= math.MaxInt32) {
			return errors.New("the position, the size or the thickness is out of range")
		}
	}
	l.x, l.y = int(values[first]), int(values[first+1])
	l.width, l.height, l.thickness = int(values[first+2]), int(values[first+3]), int(values[first+4])
	if l.width <= 0 {
		l.width = in.Width
	}
	if l.height <= 0 {
		l.height = in.Height
	}
	l.prepare(d)
	return nil
}

// prepare calculates the new value for each value of a component.
//
// Parameters:
//   - d: the pixel format.
func (l *lines) prepare(d *avutil.PixelDescriptor) {
	rgb := d.Flags&avutil.PixelRGB != 0
	if l.invert {
		inverse := pixels.NewTable(8, func(v int) int { return 255 - v })
		l.tables[0] = inverse
		if rgb {
			l.tables[1], l.tables[2] = inverse, inverse
		}
		return
	}
	color := l.color
	if !rgb {
		// This is the matrix of ITU-R BT.601 with a precision of 10 bits, as in FFmpeg.
		r, g, b := int(color[0]), int(color[1]), int(color[2])
		const half = 1 << 9
		color[0] = uint8((263*r + 516*g + 100*b + half + 16<<10) >> 10)
		color[1] = uint8((-152*r-298*g+450*b+half-1)>>10 + 128)
		color[2] = uint8((450*r-377*g-73*b+half-1)>>10 + 128)
	}
	alpha := float64(color[3]) / 255
	if l.replace && d.HasAlpha() {
		for i, v := range color {
			l.tables[i] = pixels.NewTable(8, func(int) int { return int(v) })
		}
		return
	}
	for i, v := range color[:3] {
		l.tables[i] = pixels.NewTable(8, func(old int) int {
			if rgb { // FFmpeg uses a different precision for these formats.
				return int(float32((1-float32(alpha))*float32(old)) + float32(float32(alpha)*float32(v)))
			}
			return int(float64((1-alpha)*float64(old)) + float64(alpha*float64(v)))
		})
	}
}

// boxSpans calls a function for the parts of a row that are in the lines of the box.
//
// Parameters:
//   - y: the row.
//   - draw: gets the first pixel and the pixel after the last one.
func (l *lines) boxSpans(y int, draw func(from, to int)) {
	y -= l.y
	if y < 0 || y >= l.height {
		return
	}
	left, right := l.x+l.thickness, l.x+l.width-l.thickness
	if y < l.thickness || l.height-1-y < l.thickness || left >= right {
		draw(l.x, l.x+l.width)
		return
	}
	if l.thickness > 0 {
		draw(l.x, left)
		draw(right, l.x+l.width)
	}
}

// gridSpans is [lines.boxSpans] for a grid.
func (l *lines) gridSpans(y int, draw func(from, to int)) {
	if modulo(y-l.y, l.height) < l.thickness || l.width <= l.thickness {
		draw(0, l.limit)
		return
	}
	if l.thickness > 0 {
		for x := -modulo(-l.x, l.width); x < l.limit; x += l.width {
			draw(x, x+l.thickness)
		}
	}
}

// modulo returns the rest of a division. The result is never negative.
//
// Parameters:
//   - a, b: the numbers. The number b must be positive.
func modulo(a, b int) int {
	if a %= b; a < 0 {
		a += b
	}
	return a
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (l *lines) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (l *lines) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(l.context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		l.limit = frame.Width
		for y := range frame.Height {
			l.spans(l, y, func(from, to int) {
				if from, to = max(from, 0), min(to, frame.Width); from < to {
					l.drawSpan(frame, d, y, from, to)
				}
			})
		}
	})
}

// drawSpan draws on a part of a row. As in FFmpeg, the function changes a chroma value again for each pixel that uses it.
//
// Parameters:
//   - frame: the picture.
//   - d: the pixel format.
//   - y: the row.
//   - from, to: the first pixel and the pixel after the last one.
func (l *lines) drawSpan(frame *avutil.Frame, d *avutil.PixelDescriptor, y, from, to int) {
	for i, t := range l.tables {
		if t == nil {
			continue
		}
		c := d.Component[i]
		shiftX, shiftY := 0, 0
		if c.Plane == 1 || c.Plane == 2 {
			shiftX, shiftY = d.ChromaShiftX, d.ChromaShiftY
		}
		row := frame.Data[c.Plane][(y>>shiftY)*frame.Linesize[c.Plane]:]
		if shiftX == 0 {
			t.Apply(row[from*c.Step+c.Offset:to*c.Step], c.Step)
			continue
		}
		for x := from; x < to; x++ {
			v := &row[x>>shiftX]
			*v = t.Byte(*v)
		}
	}
}
