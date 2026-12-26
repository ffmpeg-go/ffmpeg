// filters that change each component with a table for two pictures
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/vf_lut2.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	components := []string{"c0", "c1", "c2", "c3"}
	avfilter.Register(&avfilter.Descriptor{
		Name: "lut2", Description: "Compute and apply a lookup table from two video inputs.", Timeline: avfilter.InternalTimeline,
		Commands: avfilter.Only("c0", "c1", "c2", "c3"),
		Options:  append(append(components, "d"), avfilter.SyncOptionNames...),
		Inputs:   []avfilter.Pad{{Name: "srcx", Type: avutil.MediaVideo}, {Name: "srcy", Type: avutil.MediaVideo}}, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &pairTableInputs{pairTable: newPairTable(c, o), options: avfilter.ParseSyncOptions(o)}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "tlut2", Description: "Compute and apply a lookup table from two successive frames.", Options: components,
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &pairTableFrames{pairTable: newPairTable(c, o), frameWindow: frameWindow{size: 2}}, nil
		},
	})
}

// pairTable has a new value for each pair of values from two pictures. The two pictures can have different depths.
type pairTable struct {
	context      *avfilter.Context
	texts        [4]string // The expression for each plane.
	depth        int       // The depth of the output, or zero for the depth of the first picture.
	first        int       // The depth of the first picture.
	tables       [4][]uint16
	calculateRow func(dst, x, y []byte, table []uint16)
}

// newPairTable reads the options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newPairTable(c *avfilter.Context, o *avutil.Options) pairTable {
	p := pairTable{context: c, depth: o.Int("d", 0, 0, 16)}
	for i := range p.texts {
		p.texts[i] = o.String("c"+strconv.Itoa(i), "x")
	}
	return p
}

// Negotiate implements [avfilter.Negotiator].
func (p *pairTable) Negotiate() error {
	choose := func(accept func(depth int) bool) *avfilter.List[avutil.PixelFormat] {
		var formats []avutil.PixelFormat
		for _, format := range avfilter.PixelFormatsByName(blurFormats) {
			if accept(format.Descriptor().Component[0].Depth) && format.String() != "yuv440p10" {
				formats = append(formats, format)
			}
		}
		return avfilter.NewList(formats...)
	}
	// Tables for more than 12 bits are too large.
	inputs := choose(func(depth int) bool { return depth <= 12 })
	if p.depth == 0 {
		p.context.SetCommon(avfilter.Formats{PixelFormats: inputs})
		return nil
	}
	for _, in := range p.context.Inputs {
		in.To.PixelFormats = choose(func(depth int) bool { return depth <= 12 })
	}
	p.context.Outputs[0].From.PixelFormats = choose(func(depth int) bool { return depth == p.depth })
	return nil
}

// configure calculates the tables.
//
// Parameters:
//   - x, y: the inputs. They can be the same.
func (p *pairTable) configure(x, y *avfilter.Link) error {
	first, second := x.PixelFormat.Descriptor(), y.PixelFormat.Descriptor()
	p.first = first.Component[0].Depth
	depth := p.depth
	if depth == 0 {
		depth = p.first
	}
	p.calculateRow = pairRow(p.first, second.Component[0].Depth, depth)
	values := []float64{float64(x.Width), float64(x.Height), 0, 0, float64(p.first), float64(second.Component[0].Depth)}
	limit := uint16(1<<depth - 1)
	for plane := range first.Planes() {
		expression, err := eval.Parse(p.texts[plane], []string{"w", "h", "x", "y", "bdx", "bdy"})
		if err != nil {
			return err
		}
		table := make([]uint16, 1<<(p.first+second.Component[0].Depth))
		for i := range table {
			values[2], values[3] = float64(i&(1<<p.first-1)), float64(i>>p.first)
			v := expression.Eval(values)
			if math.IsNaN(v) {
				return fmt.Errorf("the result of %q for the values %v and %v is not a number", p.texts[plane], values[2], values[3])
			}
			table[i] = min(uint16(pixels.ToInt32(v)), limit)
		}
		p.tables[plane] = table
	}
	return nil
}

// pairRow returns the function that calculates a row.
//
// Parameters:
//   - x, y, out: the depths of the two pictures and of the output.
func pairRow(x, y, out int) func(dst, x, y []byte, table []uint16) {
	switch {
	case x <= 8 && y <= 8 && out <= 8:
		return lookUpPairs[uint8, uint8, uint8](x)
	case x <= 8 && y <= 8:
		return lookUpPairs[uint16, uint8, uint8](x)
	case x <= 8 && out <= 8:
		return lookUpPairs[uint8, uint8, uint16](x)
	case x <= 8:
		return lookUpPairs[uint16, uint8, uint16](x)
	case y <= 8 && out <= 8:
		return lookUpPairs[uint8, uint16, uint8](x)
	case y <= 8:
		return lookUpPairs[uint16, uint16, uint8](x)
	case out <= 8:
		return lookUpPairs[uint8, uint16, uint16](x)
	}
	return lookUpPairs[uint16, uint16, uint16](x)
}

// lookUpPairs returns a function that reads the new values from a table.
//
// Parameters:
//   - depth: the depth of the first picture.
func lookUpPairs[D, X, Y uint8 | uint16](depth int) func(dst, x, y []byte, table []uint16) {
	return func(dst, x, y []byte, table []uint16) {
		out, xs, ys := avutil.View[D](dst), avutil.View[X](x), avutil.View[Y](y)
		xs, ys = xs[:len(out)], ys[:len(out)]
		mask := len(table) - 1
		for i := range out {
			out[i] = D(table[(int(ys[i])<<depth|int(xs[i]))&mask])
		}
	}
}

// draw calculates the pixels of a picture.
//
// Parameters:
//   - out: receives the pixels.
//   - x, y: the two pictures.
func (p *pairTable) draw(out, x, y *avutil.Frame) {
	xs, ys := pixels.PlaneRows(x), pixels.PlaneRows(y)
	for plane, dst := range pixels.PlaneRows(out) {
		for row := range dst.Height {
			p.calculateRow(dst.Row(row), xs[plane].Row(row), ys[plane].Row(row), p.tables[plane])
		}
	}
}

// pairTableInputs changes the first input with the values of the second input.
type pairTableInputs struct {
	pairTable
	avfilter.Synchronizer
	options avfilter.SyncOptions
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *pairTableInputs) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(p.context); err != nil {
		return err
	}
	x, y := p.context.Inputs[0], p.context.Inputs[1]
	formats := [3]*avutil.PixelDescriptor{x.PixelFormat.Descriptor(), y.PixelFormat.Descriptor(), out.PixelFormat.Descriptor()}
	for _, d := range formats[1:] {
		if d.Planes() != formats[0].Planes() || d.ChromaShiftX != formats[0].ChromaShiftX || d.ChromaShiftY != formats[0].ChromaShiftY {
			return errors.New("the planes of the inputs and of the output have different sizes")
		}
	}
	if p.depth == 0 && x.PixelFormat != y.PixelFormat {
		return errors.New("the inputs have different pixel formats")
	}
	if err := p.configure(x, y); err != nil {
		return err
	}
	err := p.Start(p.context, p.options, p.makeFrame,
		avfilter.SyncInput{Level: 2, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity},
		avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionStop, After: avfilter.ExtensionInfinity})
	out.TimeBase = p.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (p *pairTableInputs) makeFrame() error {
	link := p.context.Outputs[0]
	pts := avutil.RescaleTime(p.PTS, p.TimeBase, link.TimeBase)
	if p.context.Disabled || p.Current(1) == nil {
		out := p.Take(0)
		out.PTS = pts
		return link.Push(out)
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(p.Current(0))
	out.PTS = pts
	p.draw(out, p.Current(0), p.Current(1))
	return link.Push(out)
}

// pairTableFrames changes each frame with the values of the frame before it.
type pairTableFrames struct {
	pairTable
	frameWindow
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (p *pairTableFrames) ConfigureInput(in *avfilter.Link) error { return p.configure(in, in) }

// FilterFrame implements [avfilter.FrameFilter].
func (p *pairTableFrames) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	link := p.context.Outputs[0]
	if !p.add(frame) {
		return nil
	}
	if p.context.Disabled {
		return link.Push(frame.Share())
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(frame)
	out.SideData = out.SideData.WithoutColor()
	p.draw(out, frame, p.frames[0])
	return link.Push(out)
}
