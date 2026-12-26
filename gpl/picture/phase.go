// a filter that moves one field by one frame
// Copyright (c) 2004 Ville Saari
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

// Ported to Go from libavfilter/vf_phase.c and libavfilter/phase_template.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// phaseMode tells which field of the previous frame belongs to the current frame.
type phaseMode int

const (
	phaseProgressive       phaseMode = iota // Do not change the frame.
	phaseTop                                // The top field of the current frame belongs to the bottom field of the previous one.
	phaseBottom                             // The bottom field of the current frame belongs to the top field of the previous one.
	phaseAnalyzeTop                         // Use phaseProgressive or phaseTop.
	phaseAnalyzeBottom                      // Use phaseProgressive or phaseBottom.
	phaseAnalyzeInterlaced                  // Use phaseTop or phaseBottom.
	phaseAnalyzeAll                         // Use one of the three modes.
	phaseAuto                               // Use the properties of the frame.
	phaseAutoAnalyze                        // Use the properties of the frame to select a mode that analyzes.
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "phase", Description: "Phase shift fields.", Timeline: avfilter.InternalTimeline, Options: []string{"mode"}, Commands: avfilter.AllOptions,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &phase{
				FormatFilter: pixels.NewFormatFilter(c, pixels.GrayFormats+pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+
					pixels.YUVAlphaFormats16+"gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrap gbrap10 gbrap12 gbrap16"),
				mode: avutil.Choice(o, "mode", phaseAutoAnalyze, map[string]phaseMode{
					"p": phaseProgressive, "t": phaseTop, "b": phaseBottom, "T": phaseAnalyzeTop, "B": phaseAnalyzeBottom,
					"u": phaseAnalyzeInterlaced, "U": phaseAnalyzeAll, "a": phaseAuto, "A": phaseAutoAnalyze,
				}),
			}, nil
		},
	})
}

// phase replaces one field of a frame with the field of the previous frame, if the two fields of the frame are from different
// pictures.
type phase struct {
	pixels.FormatFilter
	mode     phaseMode
	previous *avutil.Frame
}

// Close implements [avfilter.Closer].
func (p *phase) Close() {
	if p.previous != nil {
		p.previous.Release()
		p.previous = nil
	}
}

// Succeed implements [avfilter.Successor].
func (p *phase) Succeed(previous avfilter.Filter) { p.previous = previous.(*phase).previous }

// FilterFrame implements [avfilter.FrameFilter].
func (p *phase) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	previous := p.previous
	p.previous = frame.Share()
	if previous == nil {
		return p.Context.Outputs[0].Push(frame)
	}
	defer previous.Release()
	mode := phaseProgressive
	if !p.Context.Disabled {
		mode = p.analyze(previous, frame)
	}
	if mode == phaseProgressive {
		return p.Context.Outputs[0].Push(frame)
	}
	return pixels.Edit(p.Context, frame, func(frame *avutil.Frame) {
		source := pixels.PlaneRows(previous)
		for i, rows := range pixels.PlaneRows(frame) {
			bottom := mode == phaseTop
			rows.Field(bottom).CopyFrom(source[i].Field(bottom))
		}
	})
}

// analyze returns the mode for a frame, which is one of the first three modes.
//
// Parameters:
//   - previous, frame: the two frames.
func (p *phase) analyze(previous, frame *avutil.Frame) phaseMode {
	mode := p.mode
	if mode == phaseAuto || mode == phaseAutoAnalyze {
		selected := [3]phaseMode{phaseProgressive, phaseTop, phaseBottom}
		if mode == phaseAutoAnalyze {
			selected = [3]phaseMode{phaseAnalyzeAll, phaseAnalyzeTop, phaseAnalyzeBottom}
		}
		switch {
		case !frame.Interlaced:
			mode = selected[0]
		case frame.TopFieldFirst:
			mode = selected[1]
		default:
			mode = selected[2]
		}
	}
	if mode <= phaseBottom {
		return mode
	}
	differences := measureFields[uint8]
	if frame.PixelFormat.Descriptor().Component[0].Depth > 8 {
		differences = measureFields[uint16]
	}
	progressive, top, bottom := differences(previous, frame, mode)
	switch {
	case bottom < progressive && bottom < top:
		return phaseBottom
	case top < progressive && top < bottom:
		return phaseTop
	}
	return phaseProgressive
}

// measureFields returns the mean difference of the two fields for each of the first three modes. If the mode does not permit one of
// them, its result is a large number.
//
// Parameters:
//   - previous, frame: the two frames.
//   - mode: a mode that analyzes.
func measureFields[T uint8 | uint16](previous, frame *avutil.Frame, mode phaseMode) (progressive, top, bottom float64) {
	width, height := frame.Width, frame.Height
	// These are the permitted modes.
	permitted := [3]bool{
		phaseProgressive: mode != phaseAnalyzeInterlaced, phaseTop: mode != phaseAnalyzeBottom, phaseBottom: mode != phaseAnalyzeTop,
	}
	var sums [3]int
	for y := 1; y < height-2; y++ {
		row := func(f *avutil.Frame, y int) []T { return pixels.PlaneRow[T](f, 0, y, width) }
		// These are the frames of the first field and of the second field, if the first field has the row y.
		pairs := [3][2]*avutil.Frame{phaseProgressive: {frame, frame}, phaseTop: {previous, frame}, phaseBottom: {frame, previous}}
		if y&1 == 0 {
			pairs[phaseTop], pairs[phaseBottom] = pairs[phaseBottom], pairs[phaseTop]
		}
		for i, pair := range pairs {
			if permitted[i] {
				sums[i] += fieldDifference(row(pair[0], y), row(pair[0], y+2), row(pair[1], y-1), row(pair[1], y+1))
			}
		}
	}
	unit := float64(int(1) << (frame.PixelFormat.Descriptor().Component[0].Depth - 8))
	scale := float64(1 / float64(width*(height-3)) * (1 / (25 * unit * unit)))
	result := [3]float64{65536, 65536, 65536}
	for i, sum := range sums {
		if permitted[i] {
			result[i] = float64(float64(sum) * scale)
		}
	}
	return result[phaseProgressive], result[phaseTop], result[phaseBottom]
}

// fieldDifference calculates the two fields at a position between two rows, and it returns the sum of the squared differences. This
// position is a quarter of a row below a row in the first field, and a quarter of a row above a row in the second field.
//
// Parameters:
//   - near, far: the rows of the first field.
//   - farOther, nearOther: the rows of the second field.
func fieldDifference[T uint8 | uint16](near, far, farOther, nearOther []T) int {
	far, farOther, nearOther = far[:len(near)], farOther[:len(near)], nearOther[:len(near)]
	sum := 0
	for x, v := range near {
		d := 4*(int(v)-int(nearOther[x])) + int(far[x]) - int(farOther[x])
		sum += d * d
	}
	return sum
}
