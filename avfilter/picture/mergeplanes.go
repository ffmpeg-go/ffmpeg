// filter that makes a picture from the planes of several pictures
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_mergeplanes.c in FFmpeg 9.1.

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
		Name: "mergeplanes", Description: "Merge planes.", Outputs: avfilter.VideoPads,
		Options: []string{"mapping", "format", "map0s", "map0p", "map1s", "map1p", "map2s", "map2p", "map3s", "map3p"},
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			m := &planeMerger{context: c, format: avutil.Option(o, "format", avfilter.PixelFormatsByName("yuva444p")[0], avutil.ParsePixelFormat)}
			d := m.format.Descriptor()
			if d == nil || d.Flags&avutil.PixelPlanar == 0 || d.Components < 2 {
				return nil, errors.New("the output must have a planar format with more than one component")
			}
			// Each digit of the option is a number of an input or of a plane. The last digits are for the last plane.
			digits, inputs := o.Int("mapping", -1, -1, 0x33333333), 0
			m.sources = make([]planeSource, d.Planes())
			for i := range m.sources {
				s := planeSource{o.Int(fmt.Sprintf("map%ds", i), 0, 0, 3), o.Int(fmt.Sprintf("map%dp", i), 0, 0, 3)}
				if digits >= 0 {
					pair := digits >> (8 * (len(m.sources) - 1 - i))
					s = planeSource{pair >> 4 & 15, pair & 15}
				}
				if s.input > 3 || s.plane > 3 {
					return nil, errors.New("the option mapping has an incorrect number")
				}
				m.sources[i] = s
				inputs = max(inputs, s.input+1)
			}
			c.SetInputs(avfilter.NumberedPads("in", avutil.MediaVideo, inputs))
			return m, nil
		},
	})
}

// planeSource is the origin of a plane.
type planeSource struct{ input, plane int }

// planeMerger copies each plane from one of the inputs.
type planeMerger struct {
	avfilter.Synchronizer
	context *avfilter.Context
	format  avutil.PixelFormat
	sources []planeSource // One for each plane of the output.
}

// Negotiate implements [avfilter.Negotiator].
func (m *planeMerger) Negotiate() error {
	out := m.format.Descriptor()
	formats := avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Component[0].Depth == out.Component[0].Depth && d.Planes() == d.Components &&
			(d.Component[0].Depth <= 8 || (d.Flags^out.Flags)&avutil.PixelBigEndian == 0)
	})
	for _, in := range m.context.Inputs {
		in.To.PixelFormats = formats
	}
	m.context.Outputs[0].From.PixelFormats = avfilter.NewList(m.format)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (m *planeMerger) ConfigureOutput(*avfilter.Link) error {
	planeSize := func(d *avutil.PixelDescriptor, plane int, link *avfilter.Link) [2]int {
		if plane == 1 || plane == 2 {
			return [2]int{(link.Width + 1<<d.ChromaShiftX - 1) >> d.ChromaShiftX, (link.Height + 1<<d.ChromaShiftY - 1) >> d.ChromaShiftY}
		}
		return [2]int{link.Width, link.Height}
	}
	first, inputs := m.context.Inputs[0], make([]avfilter.SyncInput, len(m.context.Inputs))
	for i, in := range m.context.Inputs {
		inputs[i] = avfilter.SyncInput{Level: 1}
		if in.SampleAspect != first.SampleAspect {
			return fmt.Errorf("the input %d has the sample aspect ratio %v, but the input 0 has %v", i, in.SampleAspect, first.SampleAspect)
		}
	}
	d := m.format.Descriptor()
	for i, s := range m.sources {
		in := m.context.Inputs[s.input]
		source := in.PixelFormat.Descriptor()
		if s.plane >= source.Planes() {
			return fmt.Errorf("the input %d does not have the plane %d", s.input, s.plane)
		}
		if a, b := d.Component[i].Depth, source.Component[s.plane].Depth; a != b {
			return fmt.Errorf("the plane %d of the input %d has the depth %d, but the plane %d of the output has %d", s.plane, s.input, b, i, a)
		}
		if a, b := planeSize(d, i, first), planeSize(source, s.plane, in); a != b {
			return fmt.Errorf("the plane %d of the input %d has the size %v, but the plane %d of the output has %v", s.plane, s.input, b, i, a)
		}
	}
	return m.Start(m.context, avfilter.SyncOptions{RepeatLast: true}, m.makeFrame, inputs...)
}

// makeFrame sends one picture to the output.
func (m *planeMerger) makeFrame() error {
	link := m.context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.PTS = avutil.RescaleTime(m.PTS, m.TimeBase, link.TimeBase)
	for i, dst := range pixels.PlaneRows(out) {
		dst.CopyFrom(pixels.PlaneRows(m.Current(m.sources[i].input))[m.sources[i].plane])
	}
	return link.Push(out)
}
