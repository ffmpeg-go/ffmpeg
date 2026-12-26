// format filters
// Copyright (c) 2007 Bobby Bingham
// Copyright (c) 2011 Mina Nagy Zaki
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

// Ported to Go from libavfilter/vf_format.c and libavfilter/af_aformat.c in FFmpeg 9.1.

package flow

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	video := []string{"pix_fmts", "color_spaces", "color_ranges", "alpha_modes", "chroma_locations"}
	avfilter.Register(&avfilter.Descriptor{
		Name: "format", Description: "Convert the input video to one of the specified pixel formats.",
		Options: video, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return newFormat(c, o, false), nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name:        "noformat",
		Description: "Force libavfilter not to use any of the specified pixel formats for the input to the next filter.",
		Options:     video, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return newFormat(c, o, true), nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "aformat", Description: "Convert the input audio to one of the specified formats.",
		Options: []string{"sample_fmts", "sample_rates", "channel_layouts"},
		Aliases: map[string]string{"f": "sample_fmts", "r": "sample_rates", "cl": "channel_layouts"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			rate := func(s string) (int, error) {
				r := avutil.NewOptions(map[string]string{"rate": s})
				return r.Int("rate", 0, 1, 1<<31-1), r.Err()
			}
			return &format{context: c, formats: avfilter.Formats{
				SampleFormats: choose(avutil.List(o, "sample_fmts", "|", avutil.ParseSampleFormat), nil, false),
				Rates:         choose(avutil.List(o, "sample_rates", "|", rate), nil, false),
				Layouts:       choose(avutil.List(o, "channel_layouts", "|", avutil.ParseLayout), nil, false),
			}}, nil
		},
	})
}

// format permits only some formats. The graph adds the conversion filters.
type format struct {
	pass
	context *avfilter.Context
	formats avfilter.Formats
}

// Negotiate implements [avfilter.Negotiator].
func (f *format) Negotiate() error {
	f.context.SetCommon(f.formats)
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (f *format) AcceptsAllSizes() {}

// newFormat makes the filters format and noformat.
//
// Parameters:
//   - exclude: true if the filter permits all formats except the given formats.
func newFormat(c *avfilter.Context, o *avutil.Options, exclude bool) *format {
	locations := avutil.List(o, "chroma_locations", "|", avutil.ParseChromaLocation)
	if exclude && locations != nil {
		locations = append(locations, avutil.ChromaUnspecified)
	}
	return &format{context: c, formats: avfilter.Formats{
		PixelFormats: choose(avutil.List(o, "pix_fmts", "|", avutil.ParsePixelFormat), avfilter.AnyPixelFormat(nil), exclude),
		Spaces:       choose(avutil.List(o, "color_spaces", "|", avutil.ParseColorSpace), avfilter.AnySpace(), exclude),
		Ranges:       choose(avutil.List(o, "color_ranges", "|", avutil.ParseColorRange), avfilter.AnyRange(), exclude),
		Alphas:       choose(avutil.List(o, "alpha_modes", "|", avutil.ParseAlphaMode), avfilter.AnyAlpha(), exclude),
		Locations:    choose(locations, avfilter.AnyLocation(), exclude),
	}}
}

// choose returns the list of the permitted values. It is nil if the user gave no values.
//
// Parameters:
//   - given: the values from the user.
//   - all: all values. They are necessary only if exclude is true.
//   - exclude: true if the filter permits all values except the given values.
func choose[T comparable](given []T, all *avfilter.List[T], exclude bool) *avfilter.List[T] {
	switch {
	case given == nil:
		return nil
	case exclude:
		return avfilter.NewList(slices.DeleteFunc(slices.Clone(all.Values()), func(v T) bool { return slices.Contains(given, v) })...)
	}
	return avfilter.NewList(given...)
}
