// pictures with a column from each frame
// Copyright (c) 2014 Vittorio Giovara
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

// Ported to Go from libavfilter/vf_tiltandshift.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "tiltandshift", Description: "Generate a tilt-and-shift'd video.", Options: []string{"tilt", "start", "end", "hold", "pad"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			paddings := map[string]shiftPadding{"none": shiftNone, "frame": shiftFrame, "black": shiftBlack}
			return &tiltAndShift{
				FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuv422p yuv444p yuv410p yuvj420p yuvj422p yuvj444p yuvj440p"),
				tilt:         o.Int("tilt", 1, 0, 1) == 1, start: avutil.Choice(o, "start", shiftNone, paddings), end: avutil.Choice(o, "end", shiftNone, paddings),
				hold: o.Int("hold", 0, 0, math.MaxInt32), pad: o.Int("pad", 0, 0, math.MaxInt32),
			}, nil
		},
	})
}

// shiftPadding tells what replaces the columns before the first frame or after the last frame.
type shiftPadding int

const (
	shiftNone shiftPadding = iota
	shiftFrame
	shiftBlack
)

// tiltAndShift makes each picture from many frames. The first column comes from the oldest frame, and each subsequent column comes from
// the next frame.
type tiltAndShift struct {
	pixels.FormatFilter
	tilt       bool // The column in the source is the same as in the result. If false, it is always the first column.
	start, end shiftPadding
	hold       int // The number of columns that come from the oldest frame.
	pad        int // The number of columns at the end that need no frame.
	frames     []*avutil.Frame
}

// shiftColumn is the source of a column.
type shiftColumn struct {
	frame *avutil.Frame // If it is nil, the column is black.
	x     int
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (t *tiltAndShift) ConfigureInput(in *avfilter.Link) error {
	if t.start != shiftNone && t.hold == 0 {
		t.hold = in.Width
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *tiltAndShift) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	t.frames = append(t.frames, frame)
	if len(t.frames) < in.Width-t.pad {
		return nil
	}
	return t.send()
}

// RequestFrame implements [avfilter.Requester]. After the last frame, the filter sends a picture for each remaining frame.
func (t *tiltAndShift) RequestFrame(*avfilter.Link) error {
	err := t.Context.Inputs[0].RequestFrame()
	if err != io.EOF || len(t.frames) == 0 {
		return err
	}
	for len(t.frames) > 0 {
		if err := t.send(); err != nil {
			return err
		}
	}
	return nil
}

// columns selects the source of each column.
//
// Parameters:
//   - width: the number of columns.
func (t *tiltAndShift) columns(width int) []shiftColumn {
	columns := make([]shiftColumn, 0, max(width, len(t.frames)))
	if t.start == shiftBlack {
		columns = columns[:max(min(t.hold, width), 0)]
	}
	index := 0
	last := t.frames[0]
	for x := len(columns); x < len(t.frames); x++ {
		last = t.frames[index]
		column := shiftColumn{frame: last}
		if t.tilt {
			column.x = x
		}
		columns = append(columns, column)
		if t.hold <= x {
			index++
		}
	}
	if t.end != shiftFrame {
		last = nil
	}
	for x := len(columns); x < width; x++ {
		columns = append(columns, shiftColumn{last, x})
	}
	return columns[:width]
}

// send makes a picture. Then it removes the oldest frame.
func (t *tiltAndShift) send() error {
	link := t.Context.Outputs[0]
	columns := t.columns(link.Width)
	head := t.frames[0]
	t.frames = t.frames[1:]
	t.hold--
	format := link.PixelFormat.Descriptor()
	black := [3]uint8{16, 128, 128}
	if link.Color.Range == avutil.RangeFull {
		black[0] = 0
	}
	return pixels.Draw(t.Context, head, func(out *avutil.Frame) {
		for i, plane := range pixels.PlaneRows(out) {
			shift := 0
			if i > 0 {
				shift = format.ChromaShiftX
			}
			for x := range plane.Width {
				// If several columns have the same chroma value, the last one supplies it.
				column := columns[min(x<<shift|(1<<shift-1), link.Width-1)]
				if column.frame == nil {
					for y := range plane.Height {
						plane.Data[y*plane.Stride+x] = black[i]
					}
					continue
				}
				data, stride := column.frame.Data[i][column.x>>shift:], column.frame.Linesize[i]
				for y := range plane.Height {
					plane.Data[y*plane.Stride+x] = data[y*stride]
				}
			}
		}
	})
}

// Close implements [avfilter.Closer].
func (t *tiltAndShift) Close() {
	for _, frame := range t.frames {
		frame.Release()
	}
	t.frames = nil
}
