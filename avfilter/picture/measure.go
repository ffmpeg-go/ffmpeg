// filters that measure each picture
// Copyright (c) 2005 Robert Edele <yartrebo@earthlink.net>
// Copyright (c) 2012 Stefano Sabatini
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

// Ported to Go from libavfilter/bbox.c, libavfilter/vf_bbox.c and libavfilter/vf_entropy.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "bbox", Description: "Compute bounding box for each frame.", Options: []string{"min_val"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &boundingBox{
				pixels.NewFormatFilter(c, pixels.GrayFormats+pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+pixels.YUVAlphaFormats16),
				o.Int("min_val", 16, 0, math.MaxUint16),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "entropy", Description: "Measure video frames entropy.", Options: []string{"mode"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &entropy{
				FormatFilter: pixels.NewFormatFilter(c, "yuv444p yuv422p yuv420p yuv411p yuv440p yuvj422p yuvj444p yuvj420p yuvj411p yuvj440p "+
					"gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 "+pixels.YUVFormats16+pixels.GrayFormats),
				differences: o.NamedInt("mode", 0, 0, 1, map[string]int{"normal": 0, "diff": 1}) == 1,
			}, nil
		},
	})
}

// boundingBox finds the smallest rectangle that contains all bright pixels.
type boundingBox struct {
	pixels.FormatFilter
	threshold int // A pixel is bright if its luma is larger.
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *boundingBox) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	left, right, top, bottom := frame.Width, -1, frame.Height, -1
	for y := range frame.Height {
		var first, last int
		if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
			first, last = brightSpan(pixels.PlaneRow[uint16](frame, 0, y, frame.Width), b.threshold)
		} else {
			first, last = brightSpan(pixels.PlaneRow[uint8](frame, 0, y, frame.Width), b.threshold)
		}
		if last >= 0 {
			left, right, top, bottom = min(left, first), max(right, last), min(top, y), y
		}
	}
	pts := "NOPTS"
	if frame.PTS != avutil.NoTimestamp {
		pts = strconv.FormatInt(frame.PTS, 10)
	}
	text := fmt.Sprintf("n:%d pts:%s pts_time:%s", in.FramesOut, pts, avfilter.TimeText(frame.PTS, in.TimeBase))
	if right >= 0 {
		width, height := right-left+1, bottom-top+1
		for _, v := range []struct {
			name  string
			value int
		}{{"x1", left}, {"x2", right}, {"y1", top}, {"y2", bottom}, {"w", width}, {"h", height}} {
			frame.Metadata.Set("lavfi.bbox."+v.name, strconv.Itoa(v.value))
			text += fmt.Sprintf(" %s:%d", v.name, v.value)
		}
		text += fmt.Sprintf(" crop=%d:%d:%d:%d drawbox=%[3]d:%[4]d:%[1]d:%[2]d", width, height, left, top)
	}
	b.Context.Log("%s", text)
	return b.Context.Outputs[0].Push(frame)
}

// brightSpan returns the index of the first and of the last value that is larger than a threshold. The index last is -1 if there is no such
// value.
//
// Parameters:
//   - row: the values.
//   - threshold: the threshold.
func brightSpan[T uint8 | uint16](row []T, threshold int) (first, last int) {
	last = len(row) - 1
	for last >= 0 && int(row[last]) <= threshold {
		last--
	}
	for first < last && int(row[first]) <= threshold {
		first++
	}
	return first, last
}

// entropy measures how much information the values of a picture have.
type entropy struct {
	pixels.FormatFilter
	differences bool // The filter uses the differences between the numbers of pixels with successive values.
	counts      []int32
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *entropy) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	d := frame.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	if e.counts == nil {
		e.counts = make([]int32, 1<<depth)
	}
	letters, mode := "YUV", "normal"
	if d.Flags&avutil.PixelRGB != 0 {
		letters = "BRG" // FFmpeg has these names for the planes green, blue and red.
	}
	if e.differences {
		mode = "diff"
	}
	for plane := range d.Planes() {
		clear(e.counts)
		width, height := pixels.PlaneSize(frame, plane)
		for y := range height {
			if depth > 8 {
				countValues(e.counts, pixels.PlaneRow[uint16](frame, plane, y, width))
			} else {
				countValues(e.counts, pixels.PlaneRow[uint8](frame, plane, y, width))
			}
		}
		sum, total := float32(0), float32(width*height)
		for i, count := range e.counts {
			if e.differences {
				if i == 0 {
					continue
				}
				count = max(count-e.counts[i-1], e.counts[i-1]-count)
			}
			if count != 0 {
				part := float64(float32(count) / total)
				sum = float32(float64(sum) + float64(-libm.Log2(part)*part))
			}
		}
		suffix := mode + "." + letters[plane:plane+1]
		frame.Metadata.Set("lavfi.entropy.entropy."+suffix, fmt.Sprintf("%f", sum))
		frame.Metadata.Set("lavfi.entropy.normalized_entropy."+suffix, fmt.Sprintf("%f", float64(sum)/float64(depth)))
	}
	return e.Context.Outputs[0].Push(frame)
}
