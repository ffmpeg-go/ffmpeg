// Picture of the colors in a palette
// Copyright (c) 2015 Clément Bœsch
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

// Ported to Go from libavfilter/vf_showpalette.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "showpalette", Description: "Display frame palette.", Options: []string{"s"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &paletteViewer{c, o.Int("s", 30, 1, 100)}, nil
		},
	})
}

// paletteViewer draws the palette of a picture as 16 x 16 squares.
type paletteViewer struct {
	context *avfilter.Context
	size    int // The width of a square.
}

// Negotiate implements [avfilter.Negotiator].
func (p *paletteViewer) Negotiate() error {
	p.context.Inputs[0].To.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName("pal8")...)
	p.context.Outputs[0].From.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName("bgra")...)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *paletteViewer) ConfigureOutput(out *avfilter.Link) error {
	out.Width, out.Height = 16*p.size, 16*p.size
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *paletteViewer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(p.context, frame, func(out *avutil.Frame) {
		palette, rows := avutil.View[uint32](frame.Data[1]), pixels.PlaneRows(out)[0]
		for y := range rows.Height {
			row := avutil.View[uint32](rows.Row(y))
			for x := range row {
				row[x] = palette[y/p.size*16+x/p.size]
			}
		}
	})
}
