// filters that find black parts and still parts of a video
// Copyright (c) 2012 Stefano Sabatini
// Copyright (c) 2018 Marton Balint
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

// Ported to Go from libavfilter/vf_blackdetect.c and libavfilter/vf_freezedetect.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "blackdetect", Description: "Detect video intervals that are (almost) black.",
		Options: []string{"black_min_duration", "picture_black_ratio_th", "pixel_black_th", "alpha"},
		Aliases: map[string]string{"d": "black_min_duration", "pic_th": "picture_black_ratio_th", "pix_th": "pixel_black_th"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			b := &blackDetector{
				FormatFilter: pixels.NewFormatFilter(c, "gray yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p nv12 nv21 yuvj411p yuvj420p yuvj422p "+
					"yuvj444p yuvj440p yuva420p yuva422p yuva444p gray10 gray12 gray14 gray16 "+pixels.YUVFormats16+pixels.YUVAlphaFormats16),
				seconds:   o.Float("black_min_duration", 2, 0, math.MaxFloat64),
				ratio:     o.Float("picture_black_ratio_th", .98, 0, 1),
				threshold: o.Float("pixel_black_th", .1, 0, 1),
			}
			if o.Bool("alpha", false) {
				b.plane = 3
				b.Formats = "yuva420p yuva422p yuva444p " + pixels.YUVAlphaFormats16
			}
			return b, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "freezedetect", Description: "Detects frozen video input.", Options: []string{"noise", "duration"},
		Aliases: map[string]string{"n": "noise", "d": "duration"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &freezeDetector{
				FormatFilter: pixels.NewFormatFilter(c, blurFormats+" yuyv422 rgb24 bgr24 uyvy422 nv12 nv21 argb rgba abgr bgra ya8 nv16 yvyu422"),
				noise:        o.Float("noise", .001, 0, 1), duration: o.Duration("duration", 2_000_000),
			}, nil
		},
	})
}

// blackDetector finds the parts of a video that are black.
type blackDetector struct {
	pixels.FormatFilter
	seconds   float64 // The smallest duration.
	ratio     float64 // The necessary part of black pixels.
	threshold float64 // The largest value of a black pixel, as a part of the full range.
	plane     int     // The plane to examine: luma or alpha.
	started   bool    // The frame before this one is black.
	start     int64   // The time of the first black frame.
	last      int64   // The time of the last frame.
}

// FilterFrame implements [avfilter.FrameFilter].
func (b *blackDetector) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	d := frame.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	unit := 1 << (depth - 8)
	threshold := int(float64(16*unit) + float64(b.threshold*(235-16)*float64(unit)))
	if frame.Color.Range == avutil.RangeFull || d.ForcedFullRange() || b.plane == 3 {
		threshold = int(b.threshold * float64(int(1)<<depth-1))
	}
	count := 0
	for y := range frame.Height {
		if depth > 8 {
			count += countDark(pixels.PlaneRow[uint16](frame, b.plane, y, frame.Width), uint16(threshold))
		} else {
			count += countDark(pixels.PlaneRow[uint8](frame, b.plane, y, frame.Width), uint8(threshold))
		}
	}
	black := float64(count)/float64(frame.Width*frame.Height) >= b.ratio
	switch {
	case black && !b.started:
		b.start = frame.PTS
		frame.Metadata.Set("lavfi.black_start", avfilter.TimeText(b.start, in.TimeBase))
	case !black && b.started:
		b.report(frame.PTS)
		frame.Metadata.Set("lavfi.black_end", avfilter.TimeText(frame.PTS, in.TimeBase))
	}
	b.started, b.last = black, frame.PTS
	return b.Context.Outputs[0].Push(frame)
}

// countDark returns the number of values that are not larger than a threshold.
//
// Parameters:
//   - row: the values.
//   - threshold: the threshold.
func countDark[T uint8 | uint16](row []T, threshold T) (count int) {
	for _, v := range row {
		if v <= threshold {
			count++
		}
	}
	return count
}

// report shows a black part if it is sufficiently long.
//
// Parameters:
//   - end: the time of its end.
func (b *blackDetector) report(end int64) {
	base := b.Context.Inputs[0].TimeBase
	if end-b.start >= int64(b.seconds/base.Float()) {
		b.Context.Log("black_start:%s black_end:%s black_duration:%s",
			avfilter.TimeText(b.start, base), avfilter.TimeText(end, base), avfilter.TimeText(end-b.start, base))
	}
}

// Close implements [avfilter.Closer].
func (b *blackDetector) Close() {
	if b.started {
		b.started = false
		b.report(b.last)
	}
}

// freezeDetector finds the parts of a video that do not move.
type freezeDetector struct {
	pixels.FormatFilter
	noise    float64 // The largest difference between two frames that are equal.
	duration int64   // The smallest duration in microseconds.

	reference *avutil.Frame // The first frame of the part, or nil.
	age       int64         // The number of frames after the reference.
	frozen    bool          // The program already got the message about the start.
}

// Close implements [avfilter.Closer].
func (f *freezeDetector) Close() {
	if f.reference != nil {
		f.reference.Release()
		f.reference = nil
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *freezeDetector) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	f.age++
	still := false
	if last := f.reference; last != nil {
		duration := int64(0)
		switch {
		case last.PTS != avutil.NoTimestamp && frame.PTS != avutil.NoTimestamp && frame.PTS >= last.PTS:
			duration = avutil.RescaleTime(frame.PTS-last.PTS, in.TimeBase, avutil.Microseconds)
		case in.FrameRate.Num > 0:
			duration = avutil.RescaleTime(f.age, in.FrameRate.Inverse(), avutil.Microseconds)
		}
		still = f.equal(last, frame)
		if duration >= f.duration {
			if !f.frozen {
				f.report(frame, "freeze_start", last.PTS, in.TimeBase)
			}
			if !still {
				f.report(frame, "freeze_duration", duration, avutil.Microseconds)
				f.report(frame, "freeze_end", frame.PTS, in.TimeBase)
			}
			f.frozen = still
		}
	}
	if !still {
		f.Close()
		f.reference, f.age = frame.Share(), 0
	}
	return f.Context.Outputs[0].Push(frame)
}

// equal tells if two frames are almost equal.
//
// Parameters:
//   - a, b: the frames.
func (f *freezeDetector) equal(a, b *avutil.Frame) bool {
	depth := a.PixelFormat.Descriptor().Component[0].Depth
	sum, count := uint64(0), 0
	others := pixels.PlaneRows(b)
	for i, rows := range pixels.PlaneRows(a) {
		for y := range rows.Height {
			sum += pixels.SumDifferences(rows.Row(y), others[i].Row(y), depth)
		}
		count += rows.Width / ((depth + 7) / 8) * rows.Height
	}
	return float64(sum)/float64(count)/float64(int(1)<<depth) <= f.noise
}

// report shows a time and puts it in the metadata of the frame.
//
// Parameters:
//   - frame: the frame.
//   - name: the name of the time.
//   - pts, base: the time and its time base.
func (f *freezeDetector) report(frame *avutil.Frame, name string, pts int64, base avutil.Rational) {
	name, text := "lavfi.freezedetect."+name, avfilter.TimeText(pts, base)
	f.Context.Log("%s: %s", name, text)
	frame.Metadata.Set(name, text)
}
