// filter that makes a static background transparent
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

// Ported to Go from libavfilter/vf_backgroundkey.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "backgroundkey", Description: "Turns a static background into transparency.",
		Options: []string{"threshold", "similarity", "blend"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &backgroundKey{
				FormatFilter: pixels.NewFormatFilter(c, keyFormats+"gbrap gbrap10 gbrap12 gbrap16"),
				threshold:    float32(o.Float("threshold", 0.08, 0, 1)), similarity: float32(o.Float("similarity", 0.1, 0, 1)),
				blend: float32(o.Float("blend", 0, 0, 1)),
			}, nil
		},
	})
}

// backgroundKey makes the pixels transparent that are similar to the background. The background is the first frame, or the
// first frame after a large change.
type backgroundKey struct {
	pixels.FormatFilter
	threshold         float32 // The mean difference that makes a frame the new background.
	similarity, blend float32
	background        *avutil.Frame
}

// Close implements [avfilter.Closer].
func (k *backgroundKey) Close() { k.keep(nil) }

// keep replaces the background.
//
// Parameters:
//   - frame: the new background, or nil.
func (k *backgroundKey) keep(frame *avutil.Frame) {
	if k.background != nil {
		k.background.Release()
	}
	k.background = frame
}

// FilterFrame implements [avfilter.FrameFilter].
func (k *backgroundKey) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if k.background == nil {
		k.keep(frame.Share())
	}
	return pixels.Edit(k.Context, frame, func(frame *avutil.Frame) {
		d := frame.PixelFormat.Descriptor()
		limit := 1<<d.Component[0].Depth - 1
		values := int64(in.Width*in.Height + 2*(in.Width>>d.ChromaShiftX)*(in.Height>>d.ChromaShiftY))
		var sum int64
		if limit > 255 {
			sum = compareBackground[uint16](k, frame, limit)
		} else {
			sum = compareBackground[uint8](k, frame, limit)
		}
		if float32(values*int64(limit))*k.threshold < float32(sum) {
			k.keep(frame.Share())
		}
	})
}

// compareBackground calculates the alpha of a frame. It returns the sum of the differences between the frame and the
// background.
//
// Parameters:
//   - k: the filter.
//   - frame: the frame.
//   - limit: the largest value.
func compareBackground[T uint8 | uint16](k *backgroundKey, frame *avutil.Frame, limit int) (sum int64) {
	d := frame.PixelFormat.Descriptor()
	similar := int(float32(3*limit) * k.similarity)
	columns, _ := pixels.PlaneSize(frame, 1)
	for y := range frame.Height {
		row := y >> d.ChromaShiftY
		a, b := pixels.PlaneRow[T](frame, 0, y, frame.Width), pixels.PlaneRow[T](k.background, 0, y, frame.Width)
		ua, ub := pixels.PlaneRow[T](frame, 1, row, columns), pixels.PlaneRow[T](k.background, 1, row, columns)
		va, vb := pixels.PlaneRow[T](frame, 2, row, columns), pixels.PlaneRow[T](k.background, 2, row, columns)
		alphas := pixels.PlaneRow[T](frame, 3, y, frame.Width)
		for x := range alphas {
			column := x >> d.ChromaShiftX
			difference := distance(int(a[x]), int(b[x])) + distance(int(ua[column]), int(ub[column])) + distance(int(va[column]), int(vb[column]))
			sum += int64(difference)
			switch {
			case k.blend > 0:
				alphas[x] = T(float32(limit) - min(max(float32(similar-difference)/k.blend, 0), float32(limit)))
			case difference > similar:
				alphas[x] = T(limit)
			default:
				alphas[x] = 0
			}
		}
	}
	return sum
}
