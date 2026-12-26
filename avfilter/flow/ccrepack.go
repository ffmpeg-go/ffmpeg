// filter that distributes closed captions
// Copyright (c) 2023 LTN Global Communications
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

// Ported to Go from libavfilter/vf_ccrepack.c in FFmpeg 9.1.

package flow

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/captions"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "ccrepack", Description: "Repack CEA-708 closed caption metadata", Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &captionPacker{context: c}, nil
		},
	})
}

// captionPacker puts the quantity of captions that agrees with the frame rate into each frame.
type captionPacker struct {
	context  *avfilter.Context
	captions *captions.Queue
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *captionPacker) ConfigureOutput(*avfilter.Link) error {
	p.captions = captions.NewQueue(p.context.Inputs[0].FrameRate)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (p *captionPacker) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	p.captions.Take(frame)
	p.captions.Give(frame)
	return p.context.Outputs[0].Push(frame)
}
