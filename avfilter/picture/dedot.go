// filter that removes the errors of a composite video signal
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/vf_dedot.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "dedot", Description: "Reduce cross-luminance and cross-color.", Options: []string{"m", "lt", "tl", "tc", "ct"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value float64) float32 { return float32(o.Float(name, value, 0, 1)) }
			return &dedot{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+pixels.YUVAlphaFormats16),
				mode:         avutil.Flags(o, "m", dedotLuma|dedotChroma, map[string]dedotMode{"dotcrawl": dedotLuma, "rainbows": dedotChroma}),
				lumaEdge:     number("lt", .079), lumaChange: number("tl", .079), chromaChange: number("tc", .058), chromaEdge: number("ct", .019),
			}, nil
		},
	})
}

// dedotMode tells which errors the filter removes. Each type of error has one bit.
type dedotMode int

const (
	dedotLuma   dedotMode = 1 << iota // Points that move along the edges of colors.
	dedotChroma                       // Colors in areas with fine details.
)

// dedot finds errors that change with a period of two frames, and replaces them with the mean value of two frames.
type dedot struct {
	pixels.FormatFilter
	mode                     dedotMode
	lumaEdge, lumaChange     float32 // The limits, as a part of the largest value.
	chromaChange, chromaEdge float32

	frames    [5]*avutil.Frame // The frame to change is in the middle. A frame is nil if it is not available.
	status    error            // It is not nil after the end of the input.
	remaining int              // The number of frames to send after the end of the input.
}

// Close implements [avfilter.Closer].
func (d *dedot) Close() {
	for i, frame := range d.frames {
		if frame != nil {
			frame.Release()
		}
		d.frames[i] = nil
	}
}

// Activate implements [avfilter.Activator].
func (d *dedot) Activate() error {
	c := d.Context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	for d.status == nil {
		frame := in.Next()
		if frame == nil {
			break
		}
		for i := 2; i < len(d.frames); i++ {
			if d.frames[i] == nil {
				d.frames[i] = frame.Share()
			}
		}
		frame.Release()
		if sent, err := d.advance(); sent || err != nil {
			return err
		}
	}
	if d.status == nil {
		status, pts := in.Status()
		if status == nil {
			return c.ForwardRequest()
		}
		d.status = status
		for _, frame := range d.frames[:2] {
			d.remaining += bit(frame != nil)
		}
		if d.remaining == 0 {
			out.Finish(status, pts)
			return nil
		}
	}
	if d.remaining == 0 {
		out.Finish(d.status, d.frames[2].PTS)
		return nil
	}
	c.SetReady()
	d.remaining--
	d.frames[4] = d.frames[3].Share()
	_, err := d.advance()
	return err
}

// advance sends the frame in the middle if all frames are available. Then it removes the first frame.
func (d *dedot) advance() (sent bool, err error) {
	if d.frames[0] != nil && d.frames[1] != nil {
		sent = true
		if out := d.frames[2].Share(); d.Context.Disabled {
			err = d.Context.Outputs[0].Push(out)
		} else {
			err = pixels.Edit(d.Context, out, d.correct)
		}
	}
	if d.frames[0] != nil {
		d.frames[0].Release()
	}
	copy(d.frames[:], d.frames[1:])
	d.frames[4] = nil
	return sent, err
}

// correct changes a frame.
//
// Parameters:
//   - out: a copy of the frame in the middle.
func (d *dedot) correct(out *avutil.Frame) {
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	limit := float32(int(1)<<depth - 1)
	luma := dedotLimits{int32(d.lumaChange * limit), int32(d.lumaEdge * limit)}
	chroma := dedotLimits{int32(d.chromaChange * limit), int32(d.chromaEdge * limit)}
	var planes [5][]pixels.RowSet
	for i, frame := range d.frames {
		planes[i] = pixels.PlaneRows(frame)
	}
	for plane, dst := range pixels.PlaneRows(out)[:3] {
		var frames [5]pixels.RowSet
		for i := range frames {
			frames[i] = planes[i][plane]
		}
		switch {
		case plane == 0 && d.mode&dedotLuma != 0 && depth > 8:
			removeDots[uint16](dst, frames, luma)
		case plane == 0 && d.mode&dedotLuma != 0:
			removeDots[uint8](dst, frames, luma)
		case plane > 0 && d.mode&dedotChroma != 0 && depth > 8:
			removeRainbows[uint16](dst, frames, chroma)
		case plane > 0 && d.mode&dedotChroma != 0:
			removeRainbows[uint8](dst, frames, chroma)
		}
	}
}

// dedotLimits are the limits for a plane.
type dedotLimits struct {
	change int32 // The largest difference between two frames with a distance of two frames.
	edge   int32 // The smallest size of an error.
}

// dedotRows has a row of each frame.
type dedotRows[T uint8 | uint16] [5][]T

// newDedotRows returns the rows.
//
// Parameters:
//   - frames: the plane of each frame.
//   - y: the index of the row.
func newDedotRows[T uint8 | uint16](frames [5]pixels.RowSet, y int) (rows dedotRows[T]) {
	for i := range rows {
		rows[i] = avutil.View[T](frames[i].Row(y))
	}
	return rows
}

// mean returns the mean value of a value and the most equal value in the two adjacent frames. The result ok is false if the value does not
// change with a period of two frames.
//
// Parameters:
//   - x: the position in the row.
//   - limit: the largest difference between two frames with a distance of two frames.
//   - smallest: the result is also false if a difference to an adjacent frame is not larger.
func (r *dedotRows[T]) mean(x int, limit, smallest int32) (v T, ok bool) {
	current, before, after := int32(r[2][x]), int32(r[1][x]), int32(r[3][x])
	if distance(current, int32(r[0][x])) > limit || distance(current, int32(r[4][x])) > limit || distance(before, after) > limit {
		return 0, false
	}
	first, second := distance(current, before), distance(current, after)
	if first <= smallest || second <= smallest {
		return 0, false
	}
	if first < second {
		after = before
	}
	return T((current + after + 1) >> 1), true
}

// removeDots corrects the luma.
//
// Parameters:
//   - dst: the plane to change.
//   - frames: the plane of each frame.
//   - limits: the limits.
func removeDots[T uint8 | uint16](dst pixels.RowSet, frames [5]pixels.RowSet, limits dedotLimits) {
	for y := 1; y < dst.Height-1; y++ {
		out, rows := avutil.View[T](dst.Row(y)), newDedotRows[T](frames, y)
		above, below := avutil.View[T](frames[2].Row(y-1)), avutil.View[T](frames[2].Row(y+1))
		row := rows[2]
		for x := 1; x < len(out)-1; x++ {
			double := 2 * int32(row[x])
			if distance(int32(above[x])+int32(below[x]), double) <= limits.edge && distance(int32(row[x-1])+int32(row[x+1]), double) <= limits.edge {
				continue
			}
			if v, ok := rows.mean(x, limits.change, -1); ok {
				out[x] = v
			}
		}
	}
}

// removeRainbows corrects a chroma plane.
//
// Parameters: refer to [removeDots].
func removeRainbows[T uint8 | uint16](dst pixels.RowSet, frames [5]pixels.RowSet, limits dedotLimits) {
	for y := range dst.Height {
		out, rows := avutil.View[T](dst.Row(y)), newDedotRows[T](frames, y)
		for x := range out {
			if v, ok := rows.mean(x, limits.change, limits.edge); ok {
				out[x] = v
			}
		}
	}
}
