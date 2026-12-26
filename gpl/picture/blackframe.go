// a filter that finds black frames
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2006 Ivo van Poorten
// Copyright (c) 2006 Julian Hall
// Copyright (c) 2002-2003 Brian J. Murrell
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from libavfilter/vf_blackframe.c in FFmpeg 9.1.

package picture

import (
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "blackframe", Description: "Detect frames that are (almost) black.",
		Options: []string{"amount", "threshold"}, Aliases: map[string]string{"thresh": "threshold"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &blackFinder{
				FormatFilter: pixels.NewFormatFilter(c, "yuv410p yuv420p gray nv12 nv21 yuv444p yuv422p yuv411p"),
				amount:       o.Int("amount", 98, 0, 100), threshold: uint8(o.Int("threshold", 32, 0, 255)),
			}, nil
		},
	})
}

// blackFinder shows the frames that are almost black.
type blackFinder struct {
	pixels.FormatFilter
	amount    int   // The necessary percentage of black pixels.
	threshold uint8 // A pixel is black if its luma is smaller.
	number    int   // The number of the current frame.
	lastKey   int   // The number of the last key frame.
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *blackFinder) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	count := 0
	for y := range frame.Height {
		for _, v := range pixels.PlaneRow[uint8](frame, 0, y, frame.Width) {
			if v < b.threshold {
				count++
			}
		}
	}
	if frame.Key {
		b.lastKey = b.number
	}
	if percentage := count * 100 / (frame.Width * frame.Height); percentage >= b.amount {
		seconds := -1.0
		if frame.PTS != avutil.NoTimestamp {
			seconds = in.PTSSeconds(frame.PTS)
		}
		b.Context.Log("frame:%d pblack:%d pts:%d t:%f type:%s last_keyframe:%d", b.number, percentage, frame.PTS, seconds, frame.Picture, b.lastKey)
		frame.Metadata.Set("lavfi.blackframe.pblack", strconv.Itoa(percentage))
	}
	b.number++
	return b.Context.Outputs[0].Push(frame)
}
