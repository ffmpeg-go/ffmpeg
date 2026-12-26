// filters that find new scenes and changes of the frame rate
// Copyright (c) 2011 Stefano Sabatini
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

// Ported to Go from libavfilter/f_select.c, libavfilter/vf_scdet.c and libavfilter/vf_vfrdet.c in FFmpeg 9.1.

package flow

import (
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "scdet", Description: "Detect video scene change", Options: []string{"threshold", "sc_pass"},
		Aliases: map[string]string{"t": "threshold", "s": "sc_pass"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &sceneReporter{context: c, threshold: o.Float("threshold", 10, 0, 100), selects: o.Bool("sc_pass", false)}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "vfrdet", Description: "Variable frame rate detect filter.", Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &rateDetector{context: c, last: avutil.NoTimestamp, period: avutil.NoTimestamp}, nil
		},
	})
}

// sceneDetector compares each frame with the previous frame.
type sceneDetector struct {
	previous   *avutil.Frame
	difference float64 // The mean difference between the two frames before.
}

// Close releases the frame.
func (s *sceneDetector) Close() {
	if s.previous != nil {
		s.previous.Release()
	}
	s.previous = nil
}

// compare returns the mean difference between a frame and the previous frame, and the change of this difference. It keeps the frame. The
// result ok is false if there is no previous frame with the same size.
//
// Parameters:
//   - frame: the frame.
//   - scale: the factor for the mean difference.
//   - unit: the difference of two values that gives the result scale.
func (s *sceneDetector) compare(frame *avutil.Frame, scale float64, unit int) (mean, change float64, ok bool) {
	d := frame.PixelFormat.Descriptor()
	if last := s.previous; last != nil && last.Width == frame.Width && last.Height == frame.Height {
		first := d.Component[0]
		sum, count := uint64(0), 0
		others := pixels.PlaneRows(last)
		for i, rows := range pixels.PlaneRows(frame) {
			if i > 0 && d.Flags&avutil.PixelRGB == 0 {
				break // Only luma is important.
			}
			for y := range rows.Height {
				sum += pixels.SumDifferences(others[i].Row(y), rows.Row(y), first.Depth)
			}
			count += rows.Width / ((first.Depth + 7) / 8) * rows.Height
		}
		mean = float64(sum) * scale / float64(count) / float64(unit)
		change = math.Abs(mean - s.difference)
		s.difference, ok = mean, true
	}
	s.Close()
	s.previous = frame.Share()
	return mean, change, ok
}

// score returns a number from 0 to 1. A large number shows that the frame starts a new scene.
//
// Parameters:
//   - frame: the frame.
func (s *sceneDetector) score(frame *avutil.Frame) float64 {
	mean, change, _ := s.compare(frame, 1, 1<<(frame.PixelFormat.Descriptor().Component[0].Depth-8))
	return float64(min(max(float32(min(mean, change)/100), 0), 1))
}

// sceneReporter puts the difference between the frames in their metadata.
type sceneReporter struct {
	context   *avfilter.Context
	detector  sceneDetector
	threshold float64 // The smallest score of a new scene. The unit is percent.
	selects   bool    // The filter sends only the first frame of each scene.
}

// Negotiate implements [avfilter.Negotiator].
func (s *sceneReporter) Negotiate() error {
	s.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName("rgb24 bgr24 argb rgba abgr bgra rgb48 bgr48 " +
		"rgba64 bgra64 gbrp gbrp9 gbrp10 gbrp12 gbrp14 gbrp16 gbrap gbrap10 gbrap12 gbrap14 gbrap16 gbrp10msb gbrp12msb " + pixels.GrayFormats +
		"ya8 ya16 " + pixels.YUVFormats8 + "yuvj411p " + pixels.YUVFormats16 + pixels.YUVAlphaFormats16 + "yuv444p10msb yuv444p12msb nv12 nv21 nv16 nv24 " +
		"nv42 nv20 p010 p210 p410 p012 p212 p412 p016 p216 p416")...)})
	return nil
}

// Close implements [avfilter.Closer].
func (s *sceneReporter) Close() { s.detector.Close() }

// FilterFrame implements [avfilter.FrameFilter].
func (s *sceneReporter) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	luma := frame.PixelFormat.Descriptor().Component[0]
	mean, change, _ := s.detector.compare(frame, 100, 1<<(luma.Depth+luma.Shift))
	score := float64(float32(min(mean, change, 100)))
	frame.Metadata.Set("lavfi.scd.mafd", fmt.Sprintf("%.3f", s.detector.difference))
	frame.Metadata.Set("lavfi.scd.score", fmt.Sprintf("%.3f", score))
	found := score >= s.threshold
	if found {
		time := avfilter.TimeText(frame.PTS, in.TimeBase)
		s.context.Log("lavfi.scd.score: %.3f, lavfi.scd.time: %s", score, time)
		frame.Metadata.Set("lavfi.scd.time", time)
	}
	if s.selects && !found {
		frame.Release()
		return nil
	}
	return s.context.Outputs[0].Push(frame)
}

// rateDetector counts the frames whose period is different from the period before.
type rateDetector struct {
	context           *avfilter.Context
	last, period      int64 // The time of the last frame, and the time between the last two frames.
	shortest, longest int64
	sum               int64 // The sum of the new periods.
	changes, equal    int64
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (r *rateDetector) AcceptsAllSizes() {}

// FilterFrame implements [avfilter.FrameFilter].
func (r *rateDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if r.last != avutil.NoTimestamp {
		period := frame.PTS - r.last
		if r.period == avutil.NoTimestamp {
			r.period, r.shortest, r.longest = period, period, period
		}
		if period == r.period {
			r.equal++
		} else {
			r.changes++
			r.sum += period
			r.period, r.shortest, r.longest = period, min(r.shortest, period), max(r.longest, period)
		}
	}
	r.last = frame.PTS
	return r.context.Outputs[0].Push(frame)
}

// Close implements [avfilter.Closer]. It shows the result.
func (r *rateDetector) Close() {
	part := float32(r.changes) / float32(r.changes+r.equal)
	text := fmt.Sprintf("VFR:%f (%d/%d)", part, r.changes, r.equal)
	if r.changes+r.equal == 0 {
		text = "VFR:-nan (0/0)"
	}
	if r.changes > 0 {
		text += fmt.Sprintf(" min: %d max: %d avg: %d", r.shortest, r.longest, r.sum/r.changes)
	}
	r.context.Log("%s", text)
}
