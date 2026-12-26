// a blur that adapts to the shapes in a picture
// Copyright (c) 2002 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavfilter/vf_sab.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
	"github.com/avsuite-go/ffmpeg/swscale"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "sab", Description: "Apply shape adaptive blur.", Timeline: avfilter.GenericTimeline,
		Options: []string{
			"luma_radius", "luma_pre_filter_radius", "luma_strength", "chroma_radius", "chroma_pre_filter_radius", "chroma_strength",
		},
		Aliases: map[string]string{
			"lr": "luma_radius", "lpfr": "luma_pre_filter_radius", "ls": "luma_strength",
			"cr": "chroma_radius", "cpfr": "chroma_pre_filter_radius", "cs": "chroma_strength",
		},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			luma := shapeSettings{1, 1, 1}.with(o, "luma", 0)
			return &shapeBlur{
				FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuv410p yuv444p yuv422p yuv411p"),
				planes:       [2]*shapePlane{newShapePlane(luma), newShapePlane(luma.with(o, "chroma", 1))},
			}, nil
		},
	})
}

// shapeSettings has the options of the filter sab for one plane.
type shapeSettings struct{ radius, before, strength float64 }

// with returns the settings from the options for one type of plane. The defaults are the settings s.
//
// Parameters:
//   - o: the options.
//   - plane: the first part of the names.
//   - below: how far a value can be below the lowest value. This selects the default.
func (s shapeSettings) with(o *avutil.Options, plane string, below float64) shapeSettings {
	const low = 0.1
	for _, option := range []struct {
		name  string
		value *float64
		high  float64
	}{{"_radius", &s.radius, 4}, {"_pre_filter_radius", &s.before, 2}, {"_strength", &s.strength, 100}} {
		if v := roundedFloat(o, plane+option.name, *option.value, low-below, option.high); v >= low {
			*option.value = v
		}
	}
	return s
}

// shapeBlur is a blur that uses mainly the neighbors with almost the same value.
type shapeBlur struct {
	pixels.FormatFilter
	planes [2]*shapePlane // For luma and for chroma.
}

// shapePlane has the tables and the memory for one type of plane.
type shapePlane struct {
	before  *planeBlur // Makes the picture that supplies the differences between the values.
	colors  [512]int32 // The weight for each difference. The difference zero is in the middle.
	radius  int
	squares []int32 // The weight for each position in the square of neighbors.
	source  []uint8 // The source with reflected values around it.
	guide   []uint8 // The result of the field before, with reflected values around it.
}

// newShapePlane calculates the tables.
//
// Parameters:
//   - s: the settings.
func newShapePlane(s shapeSettings) *shapePlane {
	const quality = 3
	p := &shapePlane{before: newPlaneBlur(swscale.Point, swscale.GaussianVector(s.before, quality))}
	vector := swscale.GaussianVector(s.strength, 5)
	middle := len(vector) / 2
	for i, weight := range vector {
		if index := i - middle + len(p.colors)/2; index >= 0 && index < len(p.colors) {
			p.colors[index] = int32(float64(weight/vector[middle]*(1<<12)) + 0.5)
		}
	}
	vector = swscale.GaussianVector(s.radius, quality)
	p.radius = len(vector) / 2
	for _, a := range vector {
		for _, b := range vector {
			p.squares = append(p.squares, int32(float64(float64(b*a)*(1<<10))+0.5))
		}
	}
	return p
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *shapeBlur) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	var err error
	drawn := pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		src := pixels.PlaneRows(frame)
		for i, dst := range pixels.PlaneRows(out) {
			if err = s.planes[min(i, 1)].apply(dst, src[i]); err != nil {
				return
			}
		}
	})
	if err != nil {
		return err
	}
	return drawn
}

// apply blurs a plane.
//
// Parameters:
//   - dst: the result.
//   - src: the source.
func (p *shapePlane) apply(dst, src pixels.RowSet) error {
	r := p.radius
	stride := src.Width + 2*r
	if size := stride * (src.Height + 2*r); len(p.source) != size {
		p.source, p.guide = make([]uint8, size), make([]uint8, size)
	}
	inner := func(data []uint8) pixels.RowSet {
		return pixels.RowSet{Data: data[r*stride+r:], Stride: stride, Width: src.Width, Height: src.Height}
	}
	source, guide := inner(p.source), inner(p.guide)
	source.CopyFrom(src)
	if err := p.before.apply(guide, src); err != nil {
		return err
	}
	reflectBorder(p.source, src.Width, src.Height, r)
	reflectBorder(p.guide, src.Width, src.Height, r)
	side := 2*r + 1
	for y := range src.Height {
		for x, row := 0, dst.Row(y); x < len(row); x++ {
			first := y*stride + x
			colors := p.colors[len(p.colors)/2-255+int(p.guide[first+r*stride+r]):][:256]
			sum, weight := int32(0), int32(0)
			for dy := range side {
				at := first + dy*stride
				values, guides, squares := p.source[at:][:side], p.guide[at:][:side], p.squares[dy*side:][:side]
				for dx, square := range squares {
					factor := colors[255-guides[dx]] * square
					sum += int32(values[dx]) * factor
					weight += factor
				}
			}
			row[x] = uint8((sum + weight/2) / weight)
		}
	}
	return nil
}

// reflectBorder writes the values around a picture. The picture has a mirror at the center of its first and last value.
//
// Parameters:
//   - data: the picture with space around it.
//   - width, height: the size of the picture.
//   - border: the size of the space on each side.
func reflectBorder(data []uint8, width, height, border int) {
	stride := width + 2*border
	for y := border; y < border+height; y++ {
		row := data[y*stride:][:stride]
		for i := range border {
			row[border-1-i] = row[border+reflectIndex(-1-i, width-1)]
			row[border+width+i] = row[border+reflectIndex(width+i, width-1)]
		}
	}
	for i := range border {
		copy(data[(border-1-i)*stride:][:stride], data[(border+reflectIndex(-1-i, height-1))*stride:])
		copy(data[(border+height+i)*stride:][:stride], data[(border+reflectIndex(height+i, height-1))*stride:])
	}
}

// reflectIndex returns the position in the picture for a position outside it. Refer to [reflectBorder].
//
// Parameters:
//   - position: the position.
//   - last: the last position in the picture.
func reflectIndex(position, last int) int {
	if last == 0 {
		return 0
	}
	for position < 0 || position > last {
		if position < 0 {
			position = -position
		} else {
			position = 2*last - position
		}
	}
	return position
}
