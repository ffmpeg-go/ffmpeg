// Filter that shows the properties of audio frames
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavfilter/af_ashowinfo.c in FFmpeg 9.1.

package sound

import (
	"fmt"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/adler32"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "ashowinfo", Description: "Show textual information for each audio frame.",
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, KeepsSamples: true,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) { return &information{c}, nil },
	})
}

// information shows the properties of each frame.
type information struct{ context *avfilter.Context }

// FilterFrame implements [avfilter.FrameFilter].
func (f *information) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	_, step := frame.SampleFormat.Planes(frame.Layout.Channels)
	size := frame.Samples * step * frame.SampleFormat.Size()
	total := uint32(0)
	sums := make([]string, len(frame.Data))
	for i, plane := range frame.Data {
		total = adler32.Update(total, plane[:size])
		sums[i] = fmt.Sprintf("%08X", adler32.Update(0, plane[:size]))
	}
	pts := "NOPTS"
	if frame.PTS != avutil.NoTimestamp {
		pts = fmt.Sprint(frame.PTS)
	}
	f.context.Log("n:%d pts:%s pts_time:%s fmt:%s channels:%d chlayout:%s rate:%d nb_samples:%d checksum:%08X plane_checksums: [ %s ]",
		in.FramesOut, pts, avfilter.TimeText(frame.PTS, in.TimeBase), frame.SampleFormat, frame.Layout.Channels, frame.Layout,
		frame.SampleRate, frame.Samples, total, strings.Join(sums, " "))
	for _, data := range frame.SideData {
		if d, ok := data.(avutil.FrameDescriber); ok {
			for line := range strings.SplitSeq("  side data - "+d.Describe(frame, avutil.DescribeOptions{}), "\n") {
				f.context.Log("%s", line)
			}
		}
	}
	return f.context.Outputs[0].Push(frame)
}
