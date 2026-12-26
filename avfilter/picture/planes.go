// filters that move components between pictures
// Copyright (c) 2013 Paul B Mahol
// Copyright (c) 2012 Steven Robertson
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

// Ported to Go from libavfilter/vf_extractplanes.c and libavfilter/vf_alphamerge.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "extractplanes", Description: "Extract planes as grayscale frames.", Options: []string{"planes"},
		Inputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			e := &extractPlanes{context: c}
			e.selected = avutil.Flags(o, "planes", planeY, map[string]planeFlags{
				"y": planeY, "u": planeU, "v": planeV, "r": planeRed, "g": planeGreen, "b": planeBlue, "a": planeAlpha,
			})
			// The outputs have the order of the components. For example, y and r are the same component.
			for i, flags := range [4]planeFlags{planeY | planeRed, planeU | planeGreen, planeV | planeBlue, planeAlpha} {
				if e.selected&flags != 0 {
					e.components = append(e.components, i)
				}
			}
			if len(e.components) == 0 {
				return nil, errors.New("select one plane or more")
			}
			c.SetOutputs(avfilter.NumberedPads("out", avutil.MediaVideo, len(e.components)))
			return e, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "alphaextract", Description: "Extract an alpha channel as a grayscale image component.",
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &extractPlanes{context: c, selected: planeAlpha, components: []int{3}}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name:        "alphamerge",
		Description: "Copy the luma value of the second input into the alpha channel of the first input.",
		Options:     avfilter.SyncOptionNames, Timeline: avfilter.InternalTimeline,
		Inputs:  []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}, {Name: "alpha", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &alphaMerge{context: c, options: avfilter.ParseSyncOptions(o)}, nil
		},
	})
}

// planeFlags is a set of components.
type planeFlags int

const (
	planeRed planeFlags = 1 << iota
	planeGreen
	planeBlue
	planeAlpha
	planeY
	planeU
	planeV
)

// extractPlanes sends each selected component to a different output.
type extractPlanes struct {
	context    *avfilter.Context
	selected   planeFlags
	components []int // The component of each output, with the order in the pixel descriptor.
}

// Negotiate implements [avfilter.Negotiator]. The depth of the output depends on the input. Thus the filter waits until
// all formats of the input have the same depth.
func (e *extractPlanes) Negotiate() error {
	in := e.context.Inputs[0]
	available := in.From.PixelFormats
	if available == nil || len(available.Values()) == 0 {
		return avfilter.ErrAgain
	}
	bigEndian := func(d *avutil.PixelDescriptor) bool { return d.Flags&avutil.PixelBigEndian != 0 }
	first := available.Values()[0].Descriptor()
	depth, big := first.Component[0].Depth, bigEndian(first)
	if in.To.PixelFormats == nil {
		in.To.PixelFormats = avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
			c := d.Component[0]
			return extractable(d) && (c.Depth <= 8 || bigEndian(d) == big)
		})
	}
	for _, f := range available.Values() {
		if d := f.Descriptor(); d.Component[0].Depth != depth || bigEndian(d) != big {
			return avfilter.ErrAgain
		}
	}
	gray := avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Components == 1 && d.Flags&^(avutil.PixelBigEndian|avutil.PixelFloat) == 0 && d.Component[0].Depth == depth &&
			d.Component[0].Shift == 0 && bigEndian(d) == big && (depth == 32) == (d.Flags&avutil.PixelFloat != 0)
	})
	in.To.Alphas = avfilter.NewList(avutil.AlphaStraight)
	for _, out := range e.context.Outputs {
		out.From.PixelFormats = gray
	}
	return nil
}

// extractable tells if the filter supports a format. The bits of each value must be in the low bits of whole bytes.
//
// Parameters:
//   - d: the format.
func extractable(d *avutil.PixelDescriptor) bool {
	const excluded = avutil.PixelHardware | avutil.PixelPalette | avutil.PixelBitstream | avutil.PixelXYZ | avutil.PixelBayer
	if d.Components == 0 || d.Flags&excluded != 0 {
		return false
	}
	planar := d.Components == 1
	for i, c := range d.Component[:d.Components] {
		if c.Shift != 0 || c.Depth < 8 || c.Depth != d.Component[0].Depth {
			return false
		}
		planar = planar || i > 0 && c.Plane != 0
	}
	if d.Component[0].Depth == 32 {
		return d.Flags&avutil.PixelFloat != 0
	}
	if d.Flags&avutil.PixelFloat != 0 {
		return false
	}
	// The formats with chroma pairs, such as nv12 and yuyv422, are not possible.
	return !d.IsYUV() || d.Planes() >= 3
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (e *extractPlanes) ConfigureInput(in *avfilter.Link) error {
	d := in.PixelFormat.Descriptor()
	available := planeY
	switch {
	case d.Flags&avutil.PixelRGB != 0:
		available = planeRed | planeGreen | planeBlue
	case d.Components > 2:
		available |= planeU | planeV
	}
	if d.HasAlpha() {
		available |= planeAlpha
	}
	if e.selected&^available != 0 {
		return fmt.Errorf("the pixel format %s does not have the selected planes", d.Name)
	}
	return nil
}

// component returns the component of an output.
//
// Parameters:
//   - output: the index of the output.
func (e *extractPlanes) component(output int) avutil.PixelComponent {
	d := e.context.Inputs[0].PixelFormat.Descriptor()
	// The alpha of a gray format is the second component.
	return d.Component[min(e.components[output], d.Components-1)]
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (e *extractPlanes) ConfigureOutput(out *avfilter.Link) error {
	in := e.context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	for i, link := range e.context.Outputs {
		if link == out && d.IsYUV() && (e.components[i] == 1 || e.components[i] == 2) {
			out.Width = (in.Width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX
			out.Height = (in.Height + 1<<d.ChromaShiftY - 1) >> d.ChromaShiftY
		}
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (e *extractPlanes) Activate() error {
	return e.context.Distribute(func(output int, frame *avutil.Frame) (*avutil.Frame, error) {
		link := e.context.Outputs[output]
		out, err := link.NewVideoFrame()
		if err != nil {
			return nil, err
		}
		out.CopyProperties(frame)
		if e.components[output] == 3 {
			out.Color.Range = avutil.RangeFull
		}
		c := e.component(output)
		size := (c.Depth + 7) >> 3
		for y := range link.Height {
			dst := out.Data[0][y*out.Linesize[0]:][:link.Width*size]
			src := frame.Data[c.Plane][y*frame.Linesize[c.Plane]+c.Offset:]
			if c.Step == size {
				copy(dst, src)
				continue
			}
			for x := range link.Width {
				copy(dst[x*size:][:size], src[x*c.Step:])
			}
		}
		return out, nil
	})
}

// alphaMerge uses the gray values of the second input as the alpha of the first input.
type alphaMerge struct {
	avfilter.Synchronizer
	context *avfilter.Context
	options avfilter.SyncOptions
}

// Negotiate implements [avfilter.Negotiator].
func (a *alphaMerge) Negotiate() error {
	a.context.Inputs[1].To.PixelFormats = avfilter.NewList(avfilter.PixelFormatsByName("gray")...)
	a.context.Outputs[0].From.Alphas = avfilter.NewList(avutil.AlphaStraight)
	a.context.SetCommon(avfilter.Formats{
		PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName("yuva444p yuva422p yuva420p gbrap rgba bgra argb abgr")...),
	})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (a *alphaMerge) ConfigureOutput(out *avfilter.Link) error {
	main, alpha := a.context.Inputs[0], a.context.Inputs[1]
	if main.Width != alpha.Width || main.Height != alpha.Height {
		return fmt.Errorf("the pictures have different sizes: %dx%d and %dx%d", main.Width, main.Height, alpha.Width, alpha.Height)
	}
	out.TimeBase = main.TimeBase
	return a.StartPair(a.context, a.options, a.merge)
}

// merge sends one picture to the output.
func (a *alphaMerge) merge() error {
	out := a.context.Outputs[0]
	main, alpha := a.TakePair()
	main.Color.Alpha = out.Color.Alpha
	if alpha == nil {
		return out.Push(main)
	}
	return pixels.Edit(a.context, main, func(main *avutil.Frame) {
		c := main.PixelFormat.Descriptor().Component[3]
		for y := range main.Height {
			src := alpha.Data[0][y*alpha.Linesize[0]:][:main.Width]
			dst := main.Data[c.Plane][y*main.Linesize[c.Plane]+c.Offset:]
			if c.Step == 1 {
				copy(dst, src)
				continue
			}
			for x, v := range src {
				dst[x*c.Step] = v
			}
		}
	})
}
