// Common parts of the filters that show the values of a picture as a graph
// Copyright (c) 2012-2016 Paul B Mahol
// Copyright (c) 2013 Marton Balint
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

// Ported to Go from libavfilter/vf_waveform.c, libavfilter/vf_vectorscope.c and libavfilter/vf_histogram.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// scopeFormats is the common part of the filters whose output has the depth and the color model of the input, but no chroma
// subsampling.
type scopeFormats struct {
	context *avfilter.Context
	inputs  string // The names of the input formats.
}

// scopeOutputs are the output formats for YUV and for RGB with each depth.
var scopeOutputs = [2]map[int]string{
	{8: "yuva444p yuv444p", 9: "yuva444p9 yuv444p9", 10: "yuva444p10 yuv444p10", 12: "yuva444p12 yuv444p12"},
	{8: "gbrap gbrp", 9: "gbrp9", 10: "gbrp10 gbrap10", 12: "gbrp12 gbrap12"},
}

// limitInputs sets the formats of the input. The result is false if the filter before this one has no formats at this time.
func (s *scopeFormats) limitInputs() bool {
	in := s.context.Inputs[0]
	if in.From.PixelFormats == nil || len(in.From.PixelFormats.Values()) == 0 {
		return false
	}
	if in.To.PixelFormats == nil {
		in.To.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName(s.inputs)...)
	}
	return true
}

// Negotiate implements [avfilter.Negotiator]. The filter waits until all formats of the input have the same depth.
func (s *scopeFormats) Negotiate() error {
	if !s.limitInputs() {
		return avfilter.ErrAgain
	}
	outputs := ""
	for _, f := range s.context.Inputs[0].From.PixelFormats.Values() {
		d := f.Descriptor()
		names := scopeOutputs[bit(d.Flags&avutil.PixelRGB != 0)][d.Component[0].Depth]
		if names == "" || outputs != "" && names != outputs {
			return avfilter.ErrAgain
		}
		outputs = names
	}
	s.context.Outputs[0].From.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName(outputs)...)
	return nil
}

// bit returns 1 if a condition is true.
//
// Parameters:
//   - condition: the condition.
func bit(condition bool) int {
	if condition {
		return 1
	}
	return 0
}

// scopeEnvelopes are the values of the option envelope. Each type has one bit.
var scopeEnvelopes = map[string]int{"none": 0, "instant": envelopeInstant, "peak": envelopePeak, "peak+instant": envelopeInstant | envelopePeak}

const (
	envelopeInstant = 1 // Mark the limits of the graph.
	envelopePeak    = 2 // Mark the limits of all graphs until now.
)

// canvas gives access to the pixels of a picture with planes of the same size.
type canvas[T uint8 | uint16] struct {
	planes        [][]T
	width, height int
	origin        int  // The index of the pixel at the start of row 0.
	stride        int  // The distance to the next row.
	inverted      bool // Row 0 is at the bottom.
}

// newCanvas prepares the access to a picture.
//
// Parameters:
//   - frame: the picture.
//   - inverted: put row 0 at the bottom.
func newCanvas[T uint8 | uint16](frame *avutil.Frame, inverted bool) *canvas[T] {
	c := &canvas[T]{width: frame.Width, height: frame.Height, inverted: inverted}
	c.stride = frame.Linesize[0] / frame.PixelFormat.Descriptor().Component[0].Step
	for p := range frame.PixelFormat.Descriptor().Planes() {
		c.planes = append(c.planes, pixels.PlaneRow[T](frame, p, 0, c.stride*(c.height-1)+c.width))
	}
	if inverted {
		c.origin, c.stride = c.stride*(c.height-1), -c.stride
	}
	return c
}

// index returns the position of a pixel in a plane.
//
// Parameters:
//   - x, y: the pixel.
func (c *canvas[T]) index(x, y int) int { return c.origin + y*c.stride + x }

// clear fills the picture.
//
// Parameters:
//   - color: the value for each plane.
func (c *canvas[T]) clear(color [4]T) {
	for i, plane := range c.planes {
		fillRow(plane, color[i])
	}
}

// ink mixes a color with the pixels of a graph.
type ink[T uint8 | uint16] struct {
	color   [4]T
	opacity float32
	invert  bool // Mix the inverse of the pixel. Each color is then the largest value.
}

// dot changes one pixel.
//
// Parameters:
//   - pixel: the pixel in the plane.
//   - plane: the index of the plane.
func (k *ink[T]) dot(pixel *T, plane int) {
	v := int(k.color[plane])
	if k.invert {
		v -= int(*pixel)
	}
	*pixel = T(float32(float32(*pixel)*(1-k.opacity)) + float32(float32(v)*k.opacity))
}

// text writes characters of 8 x 8 pixels.
//
// Parameters:
//   - k: the ink.
//   - x, y: the position of the first character.
//   - text: the characters.
//   - vertical: turn the characters by 90 degrees clockwise, and put them below each other.
func (c *canvas[T]) text(k *ink[T], x, y int, text string, vertical bool) {
	const size = 8
	for p, plane := range c.planes {
		for i, character := range []byte(text) {
			for row := range size {
				bits := draw.CGA.Row(character, row)
				for column := range size {
					if bits&(0x80>>column) == 0 {
						continue
					}
					left, top := x+i*size+column, y+row
					if vertical {
						left, top = x+size-1-row, y+i*(size+2)+column
					} else if c.inverted {
						top = y + size - 1 - row
					}
					if left < c.width && top < c.height {
						k.dot(&plane[c.index(left, top)], p)
					}
				}
			}
		}
	}
}
