// Filter that shows the properties of video frames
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

// Ported to Go from libavfilter/vf_showinfo.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"
	"math/bits"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/adler32"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "showinfo", Description: "Show textual information for each video frame.",
		Options: []string{"checksum", "udu_sei_as_ascii"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &information{context: c, checksum: o.Bool("checksum", true), characters: o.Bool("udu_sei_as_ascii", false)}, nil
		},
	})
}

// information shows the properties of each frame.
type information struct {
	context    *avfilter.Context
	checksum   bool // Calculate values from the pixels.
	characters bool // Show user data as characters.
}

// showLink shows the time base and the frame rate of a link.
//
// Parameters:
//   - l: the link.
//   - direction: "in" or "out".
func (f *information) showLink(l *avfilter.Link, direction string) error {
	f.context.Log("config %s time_base: %d/%d, frame_rate: %d/%d",
		direction, l.TimeBase.Num, l.TimeBase.Den, l.FrameRate.Num, l.FrameRate.Den)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (f *information) ConfigureInput(in *avfilter.Link) error { return f.showLink(in, "in") }

// ConfigureOutput implements [avfilter.OutputConfigurer]. The output has no time base yet, thus it shows only zeros, as in
// FFmpeg.
func (f *information) ConfigureOutput(out *avfilter.Link) error { return f.showLink(out, "out") }

// FilterFrame implements [avfilter.FrameFilter].
func (f *information) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	d := frame.PixelFormat.Descriptor()
	pts, field, key, picture := "NOPTS", "P", 0, "?"
	if frame.PTS != avutil.NoTimestamp {
		pts = fmt.Sprint(frame.PTS)
	}
	if frame.Interlaced {
		if field = "B"; frame.TopFieldFirst {
			field = "T"
		}
	}
	if frame.Key {
		key = 1
	}
	if frame.Picture != avutil.PictureUnknown {
		picture = string(rune(frame.Picture))
	}
	text := fmt.Sprintf("n:%4d pts:%7s pts_time:%-7s duration:%7d duration_time:%-7s fmt:%s cl:%s sar:%d/%d s:%dx%d i:%s iskey:%d type:%s ",
		in.FramesOut, pts, avfilter.TimeText(frame.PTS, in.TimeBase), frame.Duration, avfilter.TimeText(frame.Duration, in.TimeBase),
		frame.PixelFormat, frame.Color.Location, frame.SampleAspect.Num, frame.SampleAspect.Den, frame.Width, frame.Height,
		field, key, picture)
	if f.checksum && d.Flags&avutil.PixelHardware == 0 {
		text += describePixels(frame)
	}
	f.context.Log("%s", text)
	f.showSideData(in, frame)

	name := func(s string, known bool) string {
		if known {
			return s
		}
		return "unknown"
	}
	c := frame.Color
	f.context.Log("color_range:%s color_space:%s color_primaries:%s color_trc:%s",
		name(c.Range.String(), c.Range != avutil.RangeUnknown), name(c.Space.String(), c.Space != avutil.SpaceUnspecified),
		name(c.Primaries.String(), c.Primaries != avutil.PrimariesUnspecified),
		name(c.Transfer.String(), c.Transfer != avutil.TransferUnspecified))
	if d.HasAlpha() {
		f.context.Log("alpha_mode:%s", c.Alpha)
	}
	return f.context.Outputs[0].Push(frame)
}

// showSideData shows the additional information about a frame.
//
// Parameters:
//   - in: the input.
//   - frame: the frame.
func (f *information) showSideData(in *avfilter.Link, frame *avutil.Frame) {
	options := avutil.DescribeOptions{Rate: in.FrameRate, Characters: f.characters}
	for _, data := range frame.SideData {
		text := ""
		if d, ok := data.(avutil.FrameDescriber); ok {
			text = d.Describe(frame, options)
		}
		for line := range strings.SplitSeq("  side data - "+data.FrameDataName()+": "+text, "\n") {
			f.context.Log("%s", line)
		}
	}
}

// describePixels returns the checksums, the mean values and the standard deviations of the planes.
//
// Parameters:
//   - frame: the frame.
func describePixels(frame *avutil.Frame) string {
	d := frame.PixelFormat.Descriptor()
	deep, bigEndian := d.Component[0].Depth > 8, d.Flags&avutil.PixelBigEndian != 0
	var sums, means, deviations []string
	total := uint32(0)
	for _, plane := range pixels.PlaneRows(frame) {
		var checksum uint32
		var sum, squares int64
		for y := range plane.Height {
			row := plane.Row(y)
			checksum, total = adler32.Update(checksum, row), adler32.Update(total, row)
			var a, b int64
			if deep {
				a, b = sampleSums(avutil.View[uint16](row), bigEndian)
			} else {
				a, b = sampleSums(row, false)
			}
			sum, squares = sum+a, squares+b
		}
		count := plane.Width * plane.Height
		if deep {
			count = plane.Width / 2 * plane.Height
		}
		variance := (float64(squares) - float64(float64(sum)*float64(sum)/float64(count))) / float64(count)
		sums = append(sums, fmt.Sprintf("%08X", checksum))
		means = append(means, fmt.Sprint((sum+int64(count)/2)/int64(count)))
		deviations = append(deviations, avutil.Format("%3.1f", math.Sqrt(variance)))
	}
	return fmt.Sprintf("checksum:%08X plane_checksum:[%s] mean:[%s] stdev:[%s]",
		total, strings.Join(sums, " "), strings.Join(means, " "), strings.Join(deviations, " "))
}

// sampleSums returns the sum of the samples and the sum of their squares.
//
// Parameters:
//   - row: the samples.
//   - swap: the bytes of each sample are in the inverse order.
func sampleSums[T uint8 | uint16](row []T, swap bool) (sum, squares int64) {
	for _, v := range row {
		x := uint32(v)
		if swap {
			x = uint32(bits.ReverseBytes16(uint16(v)))
		}
		sum += int64(x)
		squares += int64(x * x)
	}
	return sum, squares
}
