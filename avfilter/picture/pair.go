// The common part of filters that change a video with a second video of a different size.
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/vf_convolve.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// pairFilter changes the planes of a video with the planes of a second video, which can have a different size.
type pairFilter struct {
	pixels.FormatFilter
	avfilter.Synchronizer
	pairMethod
	options avfilter.SyncOptions
	planes  int     // The planes to change. Each plane has one bit.
	first   bool    // The filter uses only the first frame of the second video.
	loaded  [4]bool // The method has a plane of the second video.
}

// pairMethod is the part of a pairFilter that calculates the result.
type pairMethod interface {
	// start examines the sizes and prepares the method.
	//
	// Parameters:
	//   - main, second: the inputs.
	start(main, second *avfilter.Link) error
	// loadSecond reads a plane of the second video.
	//
	// Parameters:
	//   - plane: the index of the plane.
	//   - src: the plane.
	loadSecond(plane int, src pixels.RowSet)
	// change calculates a plane of the output.
	//
	// Parameters:
	//   - plane: the index of the plane.
	//   - dst: the plane of the output. It has the values of the input.
	//   - src: the plane of the first video.
	change(plane int, dst, src pixels.RowSet)
}

// newPairFilter makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - formats: the names of the pixel formats.
//   - second: the name of the option that selects the frames of the second video.
//   - method: calculates the result.
func newPairFilter(c *avfilter.Context, o *avutil.Options, formats, second string, method pairMethod) *pairFilter {
	return &pairFilter{
		FormatFilter: pixels.NewFormatFilter(c, formats), options: avfilter.ParseSyncOptions(o), pairMethod: method,
		planes: o.Int("planes", 7, 0, 15), first: o.NamedInt(second, 1, 0, 1, map[string]int{"first": 0, "all": 1}) == 0,
	}
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *pairFilter) ConfigureOutput(out *avfilter.Link) error {
	if err := p.start(p.Context.Inputs[0], p.Context.Inputs[1]); err != nil {
		return err
	}
	err := p.StartPair(p.Context, p.options, p.makeFrame)
	out.TimeBase = p.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (p *pairFilter) makeFrame() error {
	main, second := p.TakePair()
	if second == nil {
		return p.Context.Outputs[0].Push(main)
	}
	seconds := pixels.PlaneRows(second)
	return pixels.Draw(p.Context, main, func(out *avutil.Frame) {
		sources := pixels.PlaneRows(main)
		for plane, dst := range pixels.PlaneRows(out) {
			dst.CopyFrom(sources[plane])
			if p.planes>>plane&1 == 0 {
				continue
			}
			if !p.first || !p.loaded[plane] {
				p.loadSecond(plane, seconds[plane])
				p.loaded[plane] = true
			}
			p.change(plane, dst, sources[plane])
		}
	})
}
