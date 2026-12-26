// filters that put pictures next to each other
// Copyright (c) 2015 Paul B. Mahol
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

// Ported to Go from libavfilter/vf_stack.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	register := func(name, description string, options []string, prepare func(s *stack, o *avutil.Options) (inputs int, err error)) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: options, Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				s := &stack{context: c, shortest: o.Bool("shortest", false)}
				inputs, err := prepare(s, o)
				if err != nil {
					return nil, err
				}
				c.SetInputs(avfilter.NumberedPads("input", avutil.MediaVideo, inputs))
				return s, nil
			},
		})
	}
	line := []string{"inputs", "shortest"}
	register("hstack", "Stack video inputs horizontally.", line, func(s *stack, o *avutil.Options) (int, error) {
		inputs := o.Int("inputs", 2, 2, maxInputs)
		s.arrange = gridOf(inputs)
		return inputs, nil
	})
	register("vstack", "Stack video inputs vertically.", line, func(s *stack, o *avutil.Options) (int, error) {
		s.arrange = gridOf(1)
		return o.Int("inputs", 2, 2, maxInputs), nil
	})
	register("xstack", "Stack video inputs into custom layout.", []string{"inputs", "layout", "grid", "shortest", "fill"}, prepareLayout)
}

// maxInputs is the largest number of inputs.
const maxInputs = 1 << 15

// arrangement finds the positions of the pictures.
//
// Parameters:
//   - inputs: the pictures.
//
// The result has the position of each picture.
type arrangement func(inputs []*avfilter.Link) ([][2]int, error)

// stack makes one picture from the pictures of all inputs.
type stack struct {
	avfilter.Synchronizer
	context   *avfilter.Context
	shortest  bool // Stop when one of the inputs is at its end.
	arrange   arrangement
	positions [][2]int
	fill      *[4]uint8 // The color of the empty areas, or nil.
	drawer    *draw.Drawer
	color     draw.Color
}

// prepareLayout reads the options of the filter xstack. The result is the number of inputs.
//
// Parameters:
//   - s: the filter.
//   - o: the options.
func prepareLayout(s *stack, o *avutil.Options) (int, error) {
	inputs := o.Int("inputs", 2, 2, maxInputs)
	layout, grid := o.String("layout", ""), avfilter.OptionSize(o, "grid", [2]int{})
	if text := o.String("fill", "none"); text != "none" {
		if color, err := avutil.ParseColor(text); err == nil {
			s.fill = &color
		}
	}
	switch {
	case layout != "" && grid != [2]int{}:
		return 0, errors.New("the options layout and grid are not possible at the same time")
	case layout != "":
		s.arrange = func(inputs []*avfilter.Link) ([][2]int, error) { return parseLayout(layout, inputs) }
		return inputs, nil
	case grid == [2]int{}:
		if inputs != 2 {
			return 0, errors.New("the option layout or grid is necessary")
		}
		grid = [2]int{2, 1}
	}
	s.arrange = gridOf(grid[0])
	if grid[0]*grid[1] > maxInputs {
		return 0, errors.New("the grid is too large")
	}
	return grid[0] * grid[1], nil
}

// gridOf returns an arrangement in rows. In each row, all pictures have the same height, and all rows have the same width.
//
// Parameters:
//   - columns: the number of pictures in a row.
func gridOf(columns int) arrangement {
	return func(inputs []*avfilter.Link) ([][2]int, error) {
		positions := make([][2]int, len(inputs))
		x, y, width := 0, 0, 0
		for i, in := range inputs {
			first := inputs[i-i%columns]
			if in.Height != first.Height {
				return nil, fmt.Errorf("the height %d of input %d does not agree with the height %d of its row", in.Height, i, first.Height)
			}
			positions[i] = [2]int{x, y}
			x += in.Width
			if (i+1)%columns != 0 {
				continue
			}
			if y > 0 && x != width {
				return nil, fmt.Errorf("the width %d of the row with input %d does not agree with the width %d of the first row", x, i, width)
			}
			x, y, width = 0, y+in.Height, x
		}
		return positions, nil
	}
}

// parseLayout reads the positions of the pictures.
//
// Parameters:
//   - layout: the positions with "|" between them. A position is x_y, and each part is a sum. The items of a sum are numbers,
//     the widths of inputs, such as w0, and the heights of inputs, such as h1.
//   - inputs: the pictures.
func parseLayout(layout string, inputs []*avfilter.Link) ([][2]int, error) {
	texts := strings.Split(layout, "|")
	if len(texts) < len(inputs) {
		return nil, fmt.Errorf("the layout has %d positions for %d inputs", len(texts), len(inputs))
	}
	positions := make([][2]int, len(inputs))
	for i := range positions {
		x, y, _ := strings.Cut(texts[i], "_")
		for axis, sum := range []string{x, y} {
			for item := range strings.SplitSeq(sum, "+") {
				number := strings.TrimLeft(item, "wh")
				v, err := strconv.Atoi(number)
				if err != nil || v < 0 || v > math.MaxInt32 {
					return nil, fmt.Errorf("%q is not correct in the layout", item)
				}
				if number != item {
					if v >= len(inputs) || v == i || len(item)-len(number) != 1 {
						return nil, fmt.Errorf("the input of %q is not possible in the position of input %d", item, i)
					}
					if other := inputs[v]; item[0] == 'w' {
						v = other.Width
					} else {
						v = other.Height
					}
				}
				positions[i][axis] += v
			}
		}
	}
	return positions, nil
}

// Negotiate implements [avfilter.Negotiator].
func (s *stack) Negotiate() error {
	supported := func(d *avutil.PixelDescriptor) bool {
		return d.Flags&(avutil.PixelBitstream|avutil.PixelHardware|avutil.PixelPalette) == 0
	}
	if s.fill != nil {
		supported = draw.Supported
	}
	s.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(supported)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *stack) ConfigureOutput(out *avfilter.Link) (err error) {
	links := s.context.Inputs
	first := links[0]
	out.FrameRate, out.SampleAspect = first.FrameRate, first.SampleAspect
	if s.positions, err = s.arrange(links); err != nil {
		return err
	}
	out.Width, out.Height = 0, 0
	inputs := make([]avfilter.SyncInput, len(links))
	for i, in := range links {
		out.Width = max(out.Width, s.positions[i][0]+in.Width)
		out.Height = max(out.Height, s.positions[i][1]+in.Height)
		if in.FrameRate != first.FrameRate {
			out.FrameRate = avutil.Rational{Num: 1} // The frame rate of the output is not constant.
		}
		inputs[i] = avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity}
		if s.shortest {
			inputs[i].After = avfilter.ExtensionStop
		}
	}
	if max(out.Width, out.Height) > math.MaxInt32 {
		return errors.New("the size of the output is too large")
	}
	if s.fill != nil {
		if s.drawer, err = draw.New(first.PixelFormat, first.Color); err != nil {
			return err
		}
		s.color = s.drawer.Color(*s.fill)
	}
	err = s.Start(s.context, avfilter.SyncOptions{RepeatLast: true}, s.makeFrame, inputs...)
	out.TimeBase = s.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (s *stack) makeFrame() error {
	link := s.context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.PTS = avutil.RescaleTime(s.PTS, s.TimeBase, link.TimeBase)
	if s.fill != nil {
		s.drawer.Fill(out, &s.color, 0, 0, out.Width, out.Height)
	}
	d := link.PixelFormat.Descriptor()
	for i, position := range s.positions {
		in := s.Current(i)
		widths, err := avutil.ImageLinesizes(in.PixelFormat, in.Width)
		if err != nil {
			return err
		}
		left, err := avutil.ImageLinesizes(in.PixelFormat, position[0])
		if err != nil {
			return err
		}
		for p := range out.Data {
			start := d.PlaneHeight(p, position[1])*out.Linesize[p] + left[p]
			avutil.CopyRows(out.Data[p][start:], in.Data[p], out.Linesize[p], in.Linesize[p], widths[p], d.PlaneHeight(p, in.Height))
		}
	}
	return link.Push(out)
}
