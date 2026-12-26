// The filter addroi.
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

// Ported to Go from libavfilter/vf_addroi.c in FFmpeg 9.1.

package flow

import (
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "addroi", Description: "Add region of interest to frame.", Options: []string{"x", "y", "w", "h", "qoffset", "clear"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			a := &regionAdder{context: c, clear: o.Bool("clear", false)}
			a.region.Offset = avutil.FromFloat(o.Float("qoffset", -0.1, -1, 1), math.MaxInt32)
			for i, name := range regionNames {
				var err error
				if a.expressions[i], err = eval.Parse(o.String(name, "0"), []string{"iw", "ih"}); err != nil {
					return nil, fmt.Errorf("option %s: %w", name, err)
				}
			}
			return a, nil
		},
	})
}

// regionNames are the options with the position and the size of the region.
var regionNames = [4]string{"x", "y", "w", "h"}

// regionAdder adds a region with a different quality to each frame.
type regionAdder struct {
	context     *avfilter.Context
	expressions [4]*eval.Expression
	region      avutil.RegionOfInterest
	clear       bool // Remove the regions that the frame has.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (a *regionAdder) ConfigureInput(in *avfilter.Link) error {
	size := [2]int{in.Width, in.Height}
	var values [4]int
	for i, e := range a.expressions {
		limit := size[i%2]
		if i >= 2 {
			limit -= values[i-2]
		}
		v := e.Eval([]float64{float64(in.Width), float64(in.Height)})
		if limited := min(max(v, 0), float64(limit)); limited != v {
			a.context.Log("the value %.6g for the option %s is outside of the picture. The filter uses %.6g", v, regionNames[i], limited)
			v = limited
		}
		values[i] = int(v)
	}
	r := &a.region
	r.Left, r.Top, r.Right, r.Bottom = values[0], values[1], values[0]+values[2], values[1]+values[3]
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (a *regionAdder) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	regions := &avutil.RegionsOfInterest{}
	if old, found := avutil.FindFrameData[*avutil.RegionsOfInterest](frame.SideData); found && !a.clear {
		regions.Regions = slices.Clone(old.Regions)
	}
	regions.Regions = append(regions.Regions, a.region)
	frame.SideData = avutil.SetFrameData(frame.SideData, regions)
	return a.context.Outputs[0].Push(frame)
}
