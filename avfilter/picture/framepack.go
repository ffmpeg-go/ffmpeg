// filter that puts the left and the right picture of a stereoscopic video in one video
// Copyright (c) 2013 Vittorio Giovara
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

// Ported to Go from libavfilter/vf_framepack.c in FFmpeg 9.1.

package picture

import (
	"fmt"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "framepack", Description: "Generate a frame packed stereoscopic video.", Options: []string{"format"},
		Inputs:  []avfilter.Pad{{Name: "left", Type: avutil.MediaVideo}, {Name: "right", Type: avutil.MediaVideo}},
		Outputs: []avfilter.Pad{{Name: "packed", Type: avutil.MediaVideo}},
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			// The numbers are the types of stereoscopic video in FFmpeg.
			packing := avutil.Choice(o, "format", packSideBySide, map[string]framePacking{
				"sbs": packSideBySide, "tab": packTopBottom, "frameseq": packSequence, "lines": packRows, "columns": packColumns,
				"1": packSideBySide, "2": packTopBottom, "3": packSequence, "6": packRows, "7": packColumns,
			})
			return &framePacker{FormatFilter: pixels.NewFormatFilter(c, blurFormats), packing: packing}, nil
		},
	})
}

// framePacking tells how two pictures become one video.
type framePacking int

const (
	packSideBySide framePacking = iota // The right picture is at the right side of the left one.
	packTopBottom                      // The right picture is below the left one.
	packSequence                       // The pictures are successive frames.
	packRows                           // The pictures have alternate rows.
	packColumns                        // The pictures have alternate columns.
)

// framePacker puts the frames of two videos in one video.
type framePacker struct {
	pixels.FormatFilter
	packing framePacking
	views   [2]*avutil.Frame // The next pair of pictures. A picture is nil until it is available.
}

// Close implements [avfilter.Closer].
func (p *framePacker) Close() {
	for i, view := range p.views {
		if view != nil {
			view.Release()
		}
		p.views[i] = nil
	}
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *framePacker) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(p.Context); err != nil {
		return err
	}
	left, right := p.Context.Inputs[0], p.Context.Inputs[1]
	if left.TimeBase.Compare(right.TimeBase) != 0 || left.FrameRate.Compare(right.FrameRate) != 0 {
		return fmt.Errorf("the time bases %v and %v, or the frame rates %v and %v, are different", left.TimeBase, right.TimeBase, left.FrameRate, right.FrameRate)
	}
	out.Width, out.Height, out.TimeBase, out.FrameRate = left.Width, left.Height, left.TimeBase, left.FrameRate
	switch p.packing {
	case packSequence:
		out.TimeBase.Den *= 2
		out.FrameRate.Num *= 2
	case packColumns, packSideBySide:
		out.Width *= 2
	default:
		out.Height *= 2
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (p *framePacker) Activate() error {
	c := p.Context
	if c.StopIfClosed() {
		return nil
	}
	for i, in := range c.Inputs {
		if p.views[i] == nil {
			p.views[i] = in.Next()
		}
	}
	if p.views[0] != nil && p.views[1] != nil {
		defer p.Close()
		return p.send()
	}
	out := c.Outputs[0]
	for _, in := range c.Inputs {
		if status, pts := in.Status(); status != nil {
			out.Finish(status, pts)
			return nil
		}
	}
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	for i, in := range c.Inputs {
		if p.views[i] == nil {
			in.Request()
			return nil
		}
	}
	return nil
}

// send sends the pair of pictures.
func (p *framePacker) send() error {
	link := p.Context.Outputs[0]
	if p.packing == packSequence {
		period := avutil.RescaleTime(1, link.FrameRate.Inverse(), link.TimeBase)
		pts := p.views[0].PTS
		for i, view := range p.views {
			frame := view.Share()
			if pts != avutil.NoTimestamp {
				frame.PTS, frame.Duration = pts*2+int64(i)*period, period
			}
			if err := link.Push(frame); err != nil {
				return err
			}
		}
		return nil
	}
	out, err := link.NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(p.views[0])
	left, right := pixels.PlaneRows(p.views[0]), pixels.PlaneRows(p.views[1])
	for plane, dst := range pixels.PlaneRows(out) {
		p.packPlane(dst, [2]pixels.RowSet{left[plane], right[plane]}, plane)
	}
	return link.Push(out)
}

// packPlane makes a plane of the output.
//
// Parameters:
//   - dst: receives the plane.
//   - views: the plane of the left picture and of the right picture.
//   - plane: the index of the plane.
func (p *framePacker) packPlane(dst pixels.RowSet, views [2]pixels.RowSet, plane int) {
	d := p.Context.Outputs[0].PixelFormat.Descriptor()
	switch p.packing {
	case packSideBySide:
		// If the width is odd, the first column of the right picture replaces the last one of the left picture.
		for y := range dst.Height {
			row := dst.Row(y)
			copy(row, views[0].Row(y))
			copy(row[len(row)/2/d.Component[0].Step*d.Component[0].Step:], views[1].Row(y))
		}
	case packTopBottom:
		for i, view := range views {
			for y := range view.Height {
				copy(dst.Row(i*(dst.Height/2)+y), view.Row(y))
			}
		}
	case packRows:
		for i, view := range views {
			for y := range min(view.Height, (dst.Height+1-i)/2) {
				copy(dst.Row(2*y+i), view.Row(y))
			}
		}
	case packColumns:
		// Each chroma value belongs to a left pixel and a right pixel if the format has fewer chroma values.
		mixed := (plane == 1 || plane == 2) && d.ChromaShiftX+d.ChromaShiftY > 0
		for y := range dst.Height {
			if d.Component[0].Depth > 8 {
				packPixels(avutil.View[uint16](dst.Row(y)), avutil.View[uint16](views[0].Row(y)), avutil.View[uint16](views[1].Row(y)), mixed)
			} else {
				packPixels(dst.Row(y), views[0].Row(y), views[1].Row(y), mixed)
			}
		}
	}
}

// packPixels makes a row with alternate pixels of two rows.
//
// Parameters:
//   - dst: receives the row.
//   - left, right: the rows. If dst has fewer values than the two rows, the function does not use the last ones.
//   - mixed: true to use the mean value of the two rows for each pixel.
func packPixels[T uint8 | uint16](dst, left, right []T, mixed bool) {
	for x := range dst {
		a, b := left[x/2], right[x/2]
		switch {
		case mixed:
			dst[x] = T((uint32(a) + uint32(b)) / 2)
		case x&1 == 0:
			dst[x] = a
		default:
			dst[x] = b
		}
	}
}
