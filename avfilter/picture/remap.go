// movement of pixels to any position
// Copyright (c) 2016 Floris Sluiter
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

// Ported to Go from libavfilter/vf_remap.c in FFmpeg 9.1.

package picture

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "remap", Description: "Remap pixels.", Options: []string{"format", "fill"},
		Inputs: []avfilter.Pad{
			{Name: "source", Type: avutil.MediaVideo}, {Name: "xmap", Type: avutil.MediaVideo}, {Name: "ymap", Type: avutil.MediaVideo},
		},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			r := &remapper{context: c, color: avutil.Option(o, "fill", [4]uint8{3: 255}, avutil.ParseColor)}
			r.formats = "yuva444p yuv444p yuvj444p rgb24 bgr24 argb abgr rgba bgra yuv444p9 yuv444p10 yuv444p12 yuv444p14 yuv444p16 " +
				"yuva444p9 yuva444p10 yuva444p12 yuva444p16 rgb48 bgr48 rgba64 bgra64 " + planarRGB
			if o.NamedInt("format", 0, 0, 1, map[string]int{"color": 0, "gray": 1}) == 1 {
				r.formats = pixels.GrayFormats
			}
			return r, nil
		},
	})
}

// remapper reads each pixel from a different position. The two other inputs have the column and the row of the position.
type remapper struct {
	avfilter.Synchronizer
	context *avfilter.Context
	formats string
	color   [4]uint8 // The color for the positions outside the picture.
}

// Negotiate implements [avfilter.Negotiator].
func (r *remapper) Negotiate() error {
	list := func(names string) avfilter.Formats {
		return avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names)...)}
	}
	source, position := list(r.formats), list("gray16")
	r.context.Inputs[0].To, r.context.Outputs[0].From = source, source
	r.context.Inputs[1].To, r.context.Inputs[2].To = position, position
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (r *remapper) ConfigureOutput(out *avfilter.Link) error {
	columns, rows := r.context.Inputs[1], r.context.Inputs[2]
	if columns.Width != rows.Width || columns.Height != rows.Height {
		return fmt.Errorf("the positions have different sizes: %dx%d and %dx%d", columns.Width, columns.Height, rows.Width, rows.Height)
	}
	out.Width, out.Height = columns.Width, columns.Height
	positions := avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionNone, After: avfilter.ExtensionInfinity}
	err := r.Start(r.context, avfilter.SyncOptions{RepeatLast: true}, r.makeFrame,
		avfilter.SyncInput{Level: 2, Before: avfilter.ExtensionStop, After: avfilter.ExtensionStop}, positions, positions)
	out.TimeBase = r.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (r *remapper) makeFrame() error {
	in, columns, rows := r.Take(0), r.Current(1), r.Current(2)
	in.PTS = avutil.RescaleTime(r.PTS, r.TimeBase, r.context.Outputs[0].TimeBase)
	return pixels.Draw(r.context, in, func(out *avutil.Frame) {
		d := in.PixelFormat.Descriptor()
		color := r.color
		if d.Flags&avutil.PixelRGB == 0 {
			color = limitedBT709(color)
		}
		outside := columns == nil || rows == nil // Before the first position, no pixel has a position.
		for i, c := range d.Component[:d.Components] {
			fill := uint16(color[i]) << (c.Depth - 8)
			for y := range out.Height {
				var across, down []uint16
				if !outside {
					across, down = pixels.PlaneRow[uint16](columns, 0, y, out.Width), pixels.PlaneRow[uint16](rows, 0, y, out.Width)
				}
				if c.Depth > 8 {
					remapRow[uint16](out, in, c, y, across, down, fill)
				} else {
					remapRow[uint8](out, in, c, y, across, down, fill)
				}
			}
		}
	})
}

// remapRow makes one row of a component.
//
// Parameters:
//   - out: receives the values.
//   - in: the picture.
//   - c: the component.
//   - y: the index of the row.
//   - across, down: the column and the row of each source position. If they are nil, all positions are outside the picture.
//   - fill: the value for a position outside the picture.
func remapRow[T uint8 | uint16](out, in *avutil.Frame, c avutil.PixelComponent, y int, across, down []uint16, fill uint16) {
	size := (c.Depth + 7) / 8
	step, offset, stride := c.Step/size, c.Offset/size, in.Linesize[c.Plane]/size
	dst := pixels.PlaneRow[T](out, c.Plane, y, out.Width*step)[offset:]
	src := avutil.View[T](in.Data[c.Plane])[offset:]
	if across == nil {
		for x := 0; x < len(dst); x += step {
			dst[x] = T(fill)
		}
		return
	}
	width, height := in.Width, in.Height
	down = down[:len(across)]
	for x, column := range across {
		if column, row := int(column), int(down[x]); column < width && row < height {
			dst[x*step] = src[row*stride+column*step]
		} else {
			dst[x*step] = T(fill)
		}
	}
}
