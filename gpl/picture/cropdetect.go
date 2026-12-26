// a filter that finds the black borders of a video
// Copyright (c) 2002 A'rpi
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

// Ported to Go from libavfilter/vf_cropdetect.c in FFmpeg 9.1.

package picture

import (
	"math"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "cropdetect", Description: "Auto-detect crop size.", Timeline: avfilter.GenericTimeline,
		Options: []string{"limit", "round", "reset", "skip", "max_outliers", "mode"}, Aliases: map[string]string{"reset_count": "reset"},
		Commands: avfilter.Only("limit"),
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &cropDetector{
				FormatFilter: pixels.NewFormatFilter(c, "yuv420p yuvj420p yuv422p yuvj422p yuv444p yuvj444p yuv411p gray yuv440p yuv410p "+
					"yuv420p9 yuv422p9 yuv444p9 yuv420p10 yuv422p10 yuv444p10 yuv420p12 yuv422p12 yuv444p12 yuv420p14 yuv422p14 yuv444p14 "+
					"yuv420p16 yuv422p16 yuv444p16 nv12 nv21 rgb24 bgr24 rgba bgra"),
				limit: float32(o.Float("limit", 24.0/255, 0, 65535)), unit: o.Int("round", 16, 0, math.MaxInt32),
				reset: o.Int("reset", 0, 0, math.MaxInt32), number: -o.Int("skip", 2, 0, math.MaxInt32),
				outliers: o.Int("max_outliers", 0, 0, math.MaxInt32),
			}
			avutil.Choice(o, "mode", 0, map[string]int{"black": 0}) // The decoders do not supply the motion vectors for "mvedges".
			if d.unit <= 1 {
				d.unit = 16
			}
			if d.unit%2 != 0 {
				d.unit *= 2 // The size of a picture with chroma must be even.
			}
			return d, nil
		},
	})
}

// cropDetector finds the rectangle that is not black. The rectangle only becomes larger, until the filter starts again.
type cropDetector struct {
	pixels.FormatFilter
	limit                    float32 // A line is black if its mean value is not larger. Below one, it is a part of the full range.
	unit                     int     // The width and the height of the result are multiples of this number.
	reset                    int     // The number of frames until the filter starts again, or zero.
	number                   int     // The number of frames from the start. It is negative for the frames to ignore.
	outliers                 int     // The number of brighter lines that a border can have.
	left, top, right, bottom int
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *cropDetector) ConfigureInput(in *avfilter.Link) error {
	d.clear(in.Width, in.Height)
	return nil
}

// clear makes the rectangle empty.
//
// Parameters:
//   - width, height: the size of the picture.
func (d *cropDetector) clear(width, height int) {
	d.left, d.top, d.right, d.bottom = width-1, height-1, 0, 0
}

// Succeed implements [avfilter.Successor]. After a new limit, the filter starts the search again if it has a reset interval.
func (d *cropDetector) Succeed(previous avfilter.Filter) {
	old := previous.(*cropDetector)
	d.left, d.top, d.right, d.bottom, d.number = old.left, old.top, old.right, old.bottom, old.number
	if d.limit != old.limit {
		d.number = d.reset
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *cropDetector) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if d.number++; d.number > 0 {
		if d.reset > 0 && d.number > d.reset {
			d.clear(frame.Width, frame.Height)
			d.number = 1
		}
		d.search(frame)
		d.report(in, frame)
	}
	return d.Context.Outputs[0].Push(frame)
}

// search makes the rectangle larger if the lines outside it are not black.
//
// Parameters:
//   - frame: the picture.
func (d *cropDetector) search(frame *avutil.Frame) {
	component := frame.PixelFormat.Descriptor().Component[0]
	limit := d.limit
	if limit < 1 {
		limit *= float32(int(1)<<component.Depth - 1)
	}
	black := int(math.RoundToEven(float64(limit)))
	step, stride := component.Step, frame.Linesize[0]
	mean := func(first, step, count int) int { return meanLine(frame.Data[0][first:], step, count, component) }
	row := func(y int) bool { return mean(y*stride, step, frame.Width) <= black }
	column := func(x int) bool { return mean(x*step, stride, frame.Height) <= black }
	d.top = d.border(0, d.top, 1, d.top, row)
	d.bottom = d.border(frame.Height-1, max(d.bottom, d.top), -1, d.bottom, row)
	d.left = d.border(0, d.left, 1, d.left, column)
	d.right = d.border(frame.Width-1, max(d.right, d.left), -1, d.right, column)
}

// border returns the first line that is not black.
//
// Parameters:
//   - from, to: the first line, and the line after the last one.
//   - step: the direction, which is 1 or -1.
//   - old: the result if all lines are black.
//   - black: tells if a line is black.
func (d *cropDetector) border(from, to, step, old int, black func(line int) bool) int {
	outliers := 0
	for line, last := from, from; line*step < to*step; line += step {
		if black(line) {
			last = line + step
		} else if outliers++; outliers > d.outliers {
			return last
		}
	}
	return old
}

// meanLine returns the mean value of a row or a column. For a packed RGB format, it uses the first three bytes of each pixel.
//
// Parameters:
//   - data: the plane, from the first pixel.
//   - step: the number of bytes from one pixel to the next.
//   - count: the number of pixels.
//   - component: the description of the first component.
func meanLine(data []byte, step, count int, component avutil.PixelComponent) int {
	sum := 0
	data = data[:(count-1)*step+component.Step]
	switch component.Step {
	case 1:
		for ; len(data) > step; data = data[step:] {
			sum += int(data[0])
		}
		sum += int(data[0])
	case 2:
		values := avutil.View[uint16](data)
		for i := 0; i < len(values); i += step / 2 {
			sum += int(values[i])
		}
	default:
		for i := 0; i < len(data); i += step {
			sum += int(data[i]) + int(data[i+1]) + int(data[i+2])
		}
		count *= 3
	}
	return sum / count
}

// fit makes a side of the rectangle a multiple of the unit. It keeps the middle.
//
// Parameters:
//   - first, last: the first and the last line.
func (d *cropDetector) fit(first, last int) (position, size int) {
	position = (first + 1) &^ 1
	size = last - position + 1
	extra := size % d.unit
	return position + (extra/2+1)&^1, size - extra
}

// report adds the result to the metadata of a frame and shows it.
//
// Parameters:
//   - in: the input.
//   - frame: the frame.
func (d *cropDetector) report(in *avfilter.Link, frame *avutil.Frame) {
	x, width := d.fit(d.left, d.right)
	y, height := d.fit(d.top, d.bottom)
	limit := strconv.FormatFloat(float64(d.limit), 'f', 6, 64)
	for _, item := range []struct {
		key   string
		value int
	}{{"x1", d.left}, {"x2", d.right}, {"y1", d.top}, {"y2", d.bottom}, {"w", width}, {"h", height}, {"x", x}, {"y", y}} {
		frame.Metadata.Set("lavfi.cropdetect."+item.key, strconv.Itoa(item.value))
	}
	frame.Metadata.Set("lavfi.cropdetect.limit", limit)
	pts, seconds := strconv.FormatInt(frame.PTS, 10), -1.0
	if frame.PTS != avutil.NoTimestamp {
		seconds = in.PTSSeconds(frame.PTS)
	}
	d.Context.Log("x1:%d x2:%d y1:%d y2:%d w:%d h:%d x:%d y:%d pts:%s t:%f limit:%s crop=%d:%d:%d:%d",
		d.left, d.right, d.top, d.bottom, width, height, x, y, pts, seconds, limit, width, height, x, y)
}
