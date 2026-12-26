// filters that change the properties of the frames
// Copyright (c) 2012 Stefano Sabatini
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

// Ported to Go from libavfilter/vf_setparams.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	for _, v := range []struct {
		name, description string
		options           []string
		field             string // The name of the option for the fields.
	}{
		{"setparams", "Force field, or color property for the output video frame.", []string{
			"field_mode", "range", "color_primaries", "color_trc", "colorspace", "chroma_location", "alpha_mode",
		}, "field_mode"},
		{"setrange", "Force color range for the output video frame.", []string{"range"}, ""},
		{"setfield", "Force field for the output video frame.", []string{"mode"}, "mode"},
	} {
		avfilter.Register(&avfilter.Descriptor{
			Name: v.name, Description: v.description, Options: v.options,
			Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				s := &setProperties{
					context: c,
					colorRange: property(o, "range", map[string]avutil.ColorRange{
						"unspecified": 0, "limited": avutil.RangeLimited, "mpeg": avutil.RangeLimited, "full": avutil.RangeFull, "jpeg": avutil.RangeFull,
					}, avutil.ParseColorRange),
					primaries: property(o, "color_primaries", map[string]avutil.ColorPrimaries{
						"jedec-p22": avutil.PrimariesEBU3213,
					}, avutil.ParseColorPrimaries),
					transfer: property(o, "color_trc", nil, avutil.ParseColorTransfer),
					space:    property(o, "colorspace", nil, avutil.ParseColorSpace),
					location: property(o, "chroma_location", map[string]avutil.ChromaLocation{"unknown": 0}, avutil.ParseChromaLocation),
					alpha: property(o, "alpha_mode", map[string]avutil.AlphaMode{
						"unspecified": 0, "unknown": 0,
					}, avutil.ParseAlphaMode),
				}
				if s.field = fieldKeep; v.field != "" {
					s.field = avutil.Choice(o, v.field, fieldKeep, map[string]fieldMode{
						"auto": fieldKeep, "bff": fieldBottomFirst, "tff": fieldTopFirst, "prog": fieldProgressive,
					})
				}
				return s, nil
			},
		})
	}
}

// property reads an option for a color property. The result is nil if the property must not change.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
//   - names: more names for the values.
//   - parse: reads the usual names of the values.
func property[T ~int](o *avutil.Options, name string, names map[string]T, parse func(s string) (T, error)) *T {
	return avutil.Option(o, name, nil, func(s string) (*T, error) {
		if s == "auto" || s == "-1" {
			return nil, nil
		}
		if v, ok := names[s]; ok {
			return &v, nil
		}
		v, err := parse(s)
		return &v, err
	})
}

// fieldMode is the order of the fields in a frame.
type fieldMode int

const (
	fieldKeep fieldMode = iota - 1 // Do not change the order.
	fieldBottomFirst
	fieldTopFirst
	fieldProgressive // The frame has no fields.
)

// setProperties changes the properties of the frames, but not the pixels. A property that is nil does not change.
type setProperties struct {
	context    *avfilter.Context
	field      fieldMode
	colorRange *avutil.ColorRange
	primaries  *avutil.ColorPrimaries
	transfer   *avutil.ColorTransfer
	space      *avutil.ColorSpace
	location   *avutil.ChromaLocation
	alpha      *avutil.AlphaMode
}

// Negotiate implements [avfilter.Negotiator].
func (s *setProperties) Negotiate() error {
	out := &s.context.Outputs[0].From
	force(&out.Spaces, s.space)
	force(&out.Ranges, s.colorRange)
	force(&out.Locations, s.location)
	force(&out.Alphas, s.alpha)
	return nil
}

// force makes a list with only one value.
//
// Parameters:
//   - list: receives the list.
//   - v: the value. If it is nil, the function does nothing.
func force[T comparable](list **avfilter.List[T], v *T) {
	if v != nil {
		*list = avfilter.NewList(*v)
	}
}

// change replaces a value.
//
// Parameters:
//   - dst: receives the value.
//   - v: the value. If it is nil, the function does nothing.
func change[T any](dst, v *T) {
	if v != nil {
		*dst = *v
	}
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (s *setProperties) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (s *setProperties) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	switch s.field {
	case fieldProgressive:
		frame.Interlaced = false
	case fieldTopFirst, fieldBottomFirst:
		frame.Interlaced, frame.TopFieldFirst = true, s.field == fieldTopFirst
	}
	c := &frame.Color
	change(&c.Range, s.colorRange)
	change(&c.Primaries, s.primaries)
	change(&c.Transfer, s.transfer)
	change(&c.Space, s.space)
	change(&c.Location, s.location)
	change(&c.Alpha, s.alpha)
	return s.context.Outputs[0].Push(frame)
}
