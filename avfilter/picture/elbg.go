// The filter elbg.
// Copyright (c) 2013 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_elbg.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/elbg"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "elbg", Description: "Apply posterize effect, using the ELBG algorithm.",
		Options: []string{"codebook_length", "nb_steps", "seed", "pal8", "use_alpha"},
		Aliases: map[string]string{"l": "codebook_length", "n": "nb_steps", "s": "seed"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			p := &posterizer{context: c, colors: o.Int("codebook_length", 256, 1, math.MaxInt32), steps: o.Int("nb_steps", 1, 1, math.MaxInt32), palette: o.Bool("pal8", false), alpha: o.Bool("use_alpha", false)}
			if p.palette && p.colors > 256 {
				return nil, errors.New("a palette cannot have more than 256 colors")
			}
			seed := o.Int("seed", -1, -1, math.MaxUint32)
			if seed < 0 {
				seed = int(rand.Uint32())
			}
			p.random = lfg.New(uint32(seed))
			return p, nil
		},
	})
}

// posterizer decreases the number of colors. It finds the best colors for each frame.
type posterizer struct {
	context  *avfilter.Context
	colors   int  // The number of colors.
	steps    int  // The largest number of steps of the algorithm.
	palette  bool // The output has a palette.
	alpha    bool // The filter keeps the alpha. If not, all pixels become opaque.
	random   lfg.Generator
	codebook *elbg.Codebook
	points   []int32 // The pixels. Each pixel has the values blue, green, red and alpha.
}

// Negotiate implements [avfilter.Negotiator].
func (p *posterizer) Negotiate() error {
	list := func(names string) avfilter.Formats {
		return avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names)...)}
	}
	formats := list("argb rgba abgr bgra rgb24 bgr24")
	if !p.palette {
		p.context.SetCommon(formats)
		return nil
	}
	p.context.Inputs[0].To, p.context.Outputs[0].From = formats, list("pal8")
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *posterizer) ConfigureOutput(*avfilter.Link) error {
	in := p.context.Inputs[0]
	p.points = make([]int32, 4*in.Width*in.Height)
	p.codebook = elbg.New(p.colors, 4, &p.random)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *posterizer) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	d := frame.PixelFormat.Descriptor()
	step := d.Component[0].Step
	red, green, blue, alpha := d.Component[0].Offset, d.Component[1].Offset, d.Component[2].Offset, d.Component[3].Offset
	hasAlpha := d.Flags&avutil.PixelAlpha != 0
	src, points := pixels.PlaneRows(frame)[0], p.points
	for y := range src.Height {
		for row := src.Row(y); len(row) >= step; row = row[step:] {
			points[0], points[1], points[2], points[3] = int32(row[blue]), int32(row[green]), int32(row[red]), 0xFF
			if p.alpha && hasAlpha {
				points[3] = int32(row[alpha])
			}
			points = points[4:]
		}
	}
	p.codebook.Find(p.points, p.steps)
	entries, nearest := p.codebook.Entries, p.codebook.Nearest

	if p.palette {
		return pixels.Draw(p.context, frame, func(out *avutil.Frame) {
			colors := avutil.View[uint32](out.Data[1])
			clear(colors)
			for i := range p.colors {
				e := entries[4*i:][:4]
				colors[i] = uint32(e[3]<<24 | e[2]<<16 | e[1]<<8 | e[0])
			}
			dst := pixels.RowSet{Data: out.Data[0], Stride: out.Linesize[0], Width: out.Width, Height: out.Height}
			for y := range dst.Height {
				row := dst.Row(y)
				for x := range row {
					row[x] = uint8(nearest[y*out.Width+x])
				}
			}
		})
	}
	return pixels.Edit(p.context, frame, func(frame *avutil.Frame) {
		dst, index := pixels.PlaneRows(frame)[0], 0
		for y := range dst.Height {
			for row := dst.Row(y); len(row) >= step; row = row[step:] {
				e := entries[4*int(nearest[index]):][:4]
				row[blue], row[green], row[red] = uint8(e[0]), uint8(e[1]), uint8(e[2])
				if hasAlpha {
					row[alpha] = uint8(e[3])
				}
				index++
			}
		}
	})
}
