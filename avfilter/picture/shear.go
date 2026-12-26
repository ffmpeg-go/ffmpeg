// filter that moves the rows and the columns of a picture
// Copyright (c) 2021 Paul B Mahol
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

// Ported to Go from libavfilter/vf_shear.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "shear", Description: "Shear transform the input image.",
		Commands: avfilter.AllOptions,
		Options:  []string{"shx", "shy", "fillcolor", "interp"}, Aliases: map[string]string{"c": "fillcolor"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			s := &shear{
				FormatFilter: pixels.NewFormatFilter(c, blurFormats), empty: o.String("fillcolor", "black") == "none",
				across: float32(o.Float("shx", 0, -2, 2)), down: float32(o.Float("shy", 0, -2, 2)),
				smooth: o.NamedInt("interp", 1, 0, 1, map[string]int{"nearest": 0, "bilinear": 1}) == 1,
			}
			if s.empty {
				return s, nil
			}
			var err error
			s.rgba, err = avutil.ParseColor(o.String("fillcolor", "black"))
			return s, err
		},
	})
}

// shear moves each row to the side and each column up or down. The distance is proportional to the position.
type shear struct {
	pixels.FormatFilter
	across, down float32
	smooth       bool // Calculate each value from the 4 values around its position.
	empty        bool // The areas outside the input have no color.
	rgba         [4]uint8
	drawer       *draw.Drawer
	color        draw.Color
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *shear) ConfigureInput(in *avfilter.Link) (err error) {
	if s.drawer, err = draw.New(in.PixelFormat, in.Color); err != nil {
		return err
	}
	s.color = s.drawer.Color(s.rgba)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *shear) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(s.Context, frame, func(out *avutil.Frame) {
		if !s.empty {
			s.drawer.Fill(out, &s.color, 0, 0, out.Width, out.Height)
		}
		d := frame.PixelFormat.Descriptor()
		for plane := range d.Planes() {
			if d.Component[0].Depth > 8 {
				shearPlane[uint16](s, out, frame, plane)
			} else {
				shearPlane[uint8](s, out, frame, plane)
			}
		}
	})
}

// shearPlane moves the values of a plane.
//
// Parameters:
//   - s: the filter.
//   - out: receives the plane. The function does not change the values whose source is outside the input.
//   - in: the input.
//   - plane: the index of the plane.
func shearPlane[T uint8 | uint16](s *shear, out, in *avutil.Frame, plane int) {
	d := in.PixelFormat.Descriptor()
	stepX, stepY := float32(1), float32(1) // The size of a value in pixels.
	if plane == 1 || plane == 2 {
		stepX, stepY = float32(int(1)<<d.ChromaShiftX), float32(int(1)<<d.ChromaShiftY)
	}
	width, height := pixels.PlaneSize(in, plane)
	centerX := float32(float32(float32(stepY*s.across)*float32(height))*0.5) / stepX
	centerY := float32(float32(float32(stepX*s.down)*float32(width))*0.5) / stepY
	if !s.smooth {
		centerX, centerY = float32(int(centerX)), float32(int(centerY))
	}
	// downs has the vertical distance for each column.
	downs := make([]float32, width)
	for x := range downs {
		downs[x] = float32(float32(stepX*s.down)*float32(x)) / stepY
	}
	limit := float64(int(1)<<d.Component[0].Depth - 1)
	for y := range height {
		dst := pixels.PlaneRow[T](out, plane, y, width)
		right := float32(float32(stepY*s.across)*float32(y)) / stepX
		for x := range dst {
			fromX, fromY := float32(x)+right-centerX, float32(y)+downs[x]-centerY
			if !s.smooth {
				// As in the C version, the conversion to an integer is before the comparison.
				fromX, fromY = float32(int(fromX)), float32(int(fromY))
			}
			if !(fromX >= 0 && fromX < float32(width-1) && fromY >= 0 && fromY < float32(height-1)) {
				continue
			}
			column, row := int(fromX), int(fromY)
			above := pixels.PlaneRow[T](in, plane, row, width)[column:][:2]
			if !s.smooth {
				dst[x] = above[0]
				continue
			}
			below := pixels.PlaneRow[T](in, plane, row+1, width)[column:][:2]
			partX, partY := fromX-float32(column), fromY-float32(row)
			sum := float32(float32((1-partX)*(1-partY))*float32(above[0])) + float32(float32(partX*(1-partY))*float32(above[1]))
			sum += float32(float32((1-partX)*partY) * float32(below[0]))
			sum += float32(float32(partX*partY) * float32(below[1]))
			dst[x] = T(min(math.RoundToEven(float64(sum)), limit))
		}
	}
}
