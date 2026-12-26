// filter that moves each value by a distance from two other pictures
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/vf_displace.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "displace", Description: "Displace pixels.", Options: []string{"edge"}, Timeline: avfilter.InternalTimeline,
		Commands: avfilter.AllOptions,
		Inputs: []avfilter.Pad{
			{Name: "source", Type: avutil.MediaVideo}, {Name: "xmap", Type: avutil.MediaVideo}, {Name: "ymap", Type: avutil.MediaVideo},
		},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &displacer{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p rgb24 bgr24 argb abgr rgba bgra 0rgb 0bgr rgb0 bgr0 gbrp gbrap gray"),
				outside: avutil.Choice(o, "edge", outsideSmear, map[string]outsideMode{
					"blank": outsideBlank, "smear": outsideSmear, "wrap": outsideWrap, "mirror": outsideMirror,
				}),
			}, nil
		},
	})
}

// outsideMode selects the value for a position outside the picture.
type outsideMode int

const (
	outsideBlank  outsideMode = iota // Black.
	outsideSmear                     // The nearest value.
	outsideWrap                      // The value at the other side.
	outsideMirror                    // A reflection.
)

// position returns the position of the value in the picture, or -1 for black.
//
// Parameters:
//   - v: the position. It can be outside the picture.
//   - size: the width or the height of the picture.
func (m outsideMode) position(v, size int) int {
	if v >= 0 && v < size {
		return v
	}
	switch m {
	case outsideSmear:
		return min(max(v, 0), size-1)
	case outsideWrap:
		return (v%size + size) % size
	case outsideMirror:
		if v < 0 {
			return -v % size
		}
		return size - v%size - 1
	}
	return -1
}

// displacer reads each value from a different position. The two other inputs have the distances. The value 128 is no distance.
type displacer struct {
	pixels.FormatFilter
	avfilter.Synchronizer
	outside outsideMode
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *displacer) ConfigureOutput(out *avfilter.Link) error {
	if err := checkSizes(d.Context); err != nil {
		return err
	}
	distances := avfilter.SyncInput{Level: 1, Before: avfilter.ExtensionNone, After: avfilter.ExtensionInfinity}
	err := d.Start(d.Context, avfilter.SyncOptions{RepeatLast: true}, d.makeFrame, avfilter.SyncInput{Level: 2}, distances, distances)
	out.TimeBase = d.TimeBase
	return err
}

// makeFrame sends one picture to the output.
func (d *displacer) makeFrame() error {
	in := d.Take(0)
	in.PTS = avutil.RescaleTime(d.PTS, d.TimeBase, d.Context.Outputs[0].TimeBase)
	across, down := d.Current(1), d.Current(2)
	if d.Context.Disabled || across == nil || down == nil {
		return d.Context.Outputs[0].Push(in)
	}
	return pixels.Draw(d.Context, in, func(out *avutil.Frame) {
		format := in.PixelFormat.Descriptor()
		sources, acrossRows, downRows := pixels.PlaneRows(in), pixels.PlaneRows(across), pixels.PlaneRows(down)
		for plane, dst := range pixels.PlaneRows(out) {
			blank := uint8(0)
			if format.Flags&avutil.PixelRGB == 0 {
				blank = [4]uint8{16, 128, 128, 0}[plane]
			}
			d.displace(dst, sources[plane], acrossRows[plane], downRows[plane], format.PixelSteps()[plane], blank)
		}
	})
}

// displace moves the values of a plane.
//
// Parameters:
//   - dst: receives the plane.
//   - src: the plane.
//   - across, down: the distances.
//   - step: the number of bytes in a pixel. Each byte has its own distance.
//   - blank: the black value.
func (d *displacer) displace(dst, src, across, down pixels.RowSet, step int, blank uint8) {
	// The tables have the source position for each sum of a position and a distance.
	columns, rows := make([]int32, dst.Width/step+255), make([][]uint8, dst.Height+255)
	for i := range columns {
		columns[i] = int32(d.outside.position(i-128, dst.Width/step) * step)
	}
	for i := range rows {
		if y := d.outside.position(i-128, dst.Height); y >= 0 {
			rows[i] = src.Row(y)
		}
	}
	for y := range dst.Height {
		row, acrossRow, downRow := dst.Row(y), across.Row(y), down.Row(y)
		for x := 0; x < len(row); x += step {
			for i := range step {
				column, source := columns[x/step+int(acrossRow[x+i])], rows[y+int(downRow[x+i])]
				if column < 0 || source == nil {
					row[x+i] = blank
				} else {
					row[x+i] = source[int(column)+i]
				}
			}
		}
	}
}
