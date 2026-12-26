// change of the frame rate with mixed frames
// Copyright (c) 2012 Mark Himsley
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

// Ported to Go from libavfilter/vf_framerate.c in FFmpeg 9.1.

package picture

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "framerate", Description: "Upsamples or downsamples progressive source between specified frame rates.",
		Options: []string{"fps", "interp_start", "interp_end", "scene", "flags"}, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			flags := map[string]int{"scene_change_detect": 1, "scd": 1}
			return &rateMixer{
				FormatFilter: pixels.NewFormatFilter(c, "yuv410p yuv411p yuvj411p yuv420p yuvj420p yuv422p yuvj422p yuv440p yuvj440p yuv444p yuvj444p "+
					"yuv420p9 yuv420p10 yuv420p12 yuv422p9 yuv422p10 yuv422p12 yuv444p9 yuv444p10 yuv444p12"),
				rate:  avutil.Option(o, "fps", avutil.Rational{Num: 50, Den: 1}, avutil.ParseFrameRate),
				first: int64(o.Int("interp_start", 15, 0, 255)), last: int64(o.Int("interp_end", 240, 0, 255)),
				limit: o.Float("scene", 8.2, 0, 100), detects: avutil.Flags(o, "flags", 1, flags)&1 != 0, start: avutil.NoTimestamp,
			}, nil
		},
	})
}

// rateMixer changes the frame rate. It mixes the two nearest frames of the input, but not if a new scene starts between them.
type rateMixer struct {
	pixels.FormatFilter
	rate        avutil.Rational
	first, last int64   // The filter mixes the frames for the times between these limits. The distance between two frames is 256.
	limit       float64 // The smallest score of a new scene.
	detects     bool

	old, next       *avutil.Frame // The frames before and after the output, or nil.
	oldPTS, nextPTS int64         // In the time base of the output.
	start           int64         // The time of the first output frame.
	count           int64         // The number of output frames since start.
	score           float64       // The score for the frames old and next, or a negative number.
	scene           sceneMeter
	ended           bool
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (r *rateMixer) ConfigureOutput(out *avfilter.Link) error {
	// The time base must be sufficiently small for the two frame rates.
	base := r.Context.Inputs[0].TimeBase
	num, den := int64(base.Num), int64(base.Den)
	out.TimeBase, _ = avutil.Reduce(avutil.GCD(num*int64(r.rate.Num), den*int64(r.rate.Den)), den*int64(r.rate.Num), math.MaxInt32)
	out.FrameRate = r.rate
	return nil
}

// Close implements [avfilter.Closer].
func (r *rateMixer) Close() {
	for _, frame := range []*avutil.Frame{r.old, r.next} {
		if frame != nil {
			frame.Release()
		}
	}
	r.old, r.next = nil, nil
}

// Activate implements [avfilter.Activator].
func (r *rateMixer) Activate() error {
	c := r.Context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	for {
		if frame, err := r.output(); err != nil {
			return err
		} else if frame != nil {
			return out.Push(frame)
		}
		if frame := in.Next(); frame != nil {
			r.input(frame, avutil.RescaleTime(frame.PTS, in.TimeBase, out.TimeBase))
			continue
		}
		status, pts := in.Status()
		if status == nil {
			return c.ForwardRequest()
		}
		if r.ended {
			out.Finish(status, pts)
			return nil
		}
		r.ended = true
	}
}

// input adds a frame. It removes a frame that has no time or the time of the frame before.
//
// Parameters:
//   - frame: the frame.
//   - pts: its time in the time base of the output.
func (r *rateMixer) input(frame *avutil.Frame, pts int64) {
	if frame.PTS == avutil.NoTimestamp || r.next != nil && pts == r.nextPTS {
		frame.Release()
		return
	}
	if r.old != nil {
		r.old.Release()
	}
	r.old, r.oldPTS = r.next, r.nextPTS
	r.next, r.nextPTS, r.score = frame, pts, -1
	if pts < r.oldPTS { // The time starts again.
		r.start, r.count = pts, 0
		if r.old != nil {
			r.old.Release()
			r.old = nil
		}
	}
	if r.start == avutil.NoTimestamp {
		r.start = pts
	}
}

// output returns the next frame. The result is nil if the filter needs more input.
func (r *rateMixer) output() (frame *avutil.Frame, err error) {
	if r.next == nil || r.old == nil && !r.ended {
		return nil, nil
	}
	pts := r.start + avutil.RescaleTime(r.count, r.rate.Inverse(), r.Context.Outputs[0].TimeBase)
	if pts >= r.nextPTS && !r.ended {
		return nil, nil
	}
	if r.old == nil {
		frame, r.next = r.next, nil
	} else {
		distance := r.nextPTS - r.oldPTS
		if r.ended && pts >= r.nextPTS+distance {
			return nil, nil
		}
		if frame, err = r.mix(pts-r.oldPTS, distance); err != nil {
			return nil, err
		}
	}
	frame.PTS = pts
	r.count++
	return frame, nil
}

// mix returns the frame for a time between the two frames.
//
// Parameters:
//   - time: the time after the old frame.
//   - distance: the time between the two frames.
func (r *rateMixer) mix(time, distance int64) (*avutil.Frame, error) {
	depth := r.next.PixelFormat.Descriptor().Component[0].Depth
	whole := int64(1 << 7)
	if depth > 8 {
		whole = 1 << 15
	}
	part := avutil.Rescale(time, whole, distance, avutil.RoundNearest)
	position := avutil.Rescale(time, 256, distance, avutil.RoundNearest)
	switch {
	case part >= whole || position > r.last:
		return r.next.Share(), nil
	case part <= 0 || position < r.first:
		return r.old.Share(), nil
	case r.newScene(depth):
		if part > whole/2 {
			return r.next.Share(), nil
		}
		return r.old.Share(), nil
	}
	out, err := r.Context.Outputs[0].NewVideoFrame()
	if err != nil {
		return nil, err
	}
	out.CopyProperties(r.old)
	a, b := pixels.PlaneRows(r.old), pixels.PlaneRows(r.next)
	for plane, dst := range pixels.PlaneRows(out) {
		for y := range dst.Height {
			if depth > 8 {
				mixWordRows.Best(avutil.View[uint16](dst.Row(y)), avutil.View[uint16](a[plane].Row(y)), avutil.View[uint16](b[plane].Row(y)), uint32(part))
			} else {
				mixByteRows.Best(dst.Row(y), a[plane].Row(y), b[plane].Row(y), uint32(part))
			}
		}
	}
	return out, nil
}

// newScene tells if a new scene starts between the two frames.
//
// Parameters:
//   - depth: the number of bits in a value.
func (r *rateMixer) newScene(depth int) bool {
	if !r.detects {
		return 0 >= r.limit
	}
	if r.score < 0 {
		r.score = 0
		if r.old.Width == r.next.Width && r.old.Height == r.next.Height {
			r.score = r.scene.score(pixels.PlaneRows(r.old)[0], pixels.PlaneRows(r.next)[0], depth)
		}
	}
	return r.score >= r.limit
}

// sceneMeter compares each frame with the previous frame to find a new scene.
type sceneMeter struct {
	difference float64 // The mean difference between the two frames before.
}

// score returns a number from 0 to 100. A large number shows that a new scene starts.
//
// Parameters:
//   - a, b: the first planes of the two frames. Their sizes must be equal.
//   - depth: the number of bits in a value.
func (s *sceneMeter) score(a, b pixels.RowSet, depth int) float64 {
	sum := uint64(0)
	for y := range a.Height {
		sum += pixels.SumDifferences(a.Row(y), b.Row(y), depth)
	}
	mean := float64(sum) * 100 / float64(a.Width/((depth+7)/8)*a.Height) / float64(int(1)<<depth)
	change := math.Abs(mean - s.difference)
	s.difference = mean
	return float64(float32(min(mean, change, 100)))
}

// The functions that mix two rows have versions with vectors.
var (
	mixByteRows = kernel.New(mixTwoRows[uint8])
	mixWordRows = kernel.New(mixTwoRows[uint16])
)

// mixTwoRows mixes two rows.
//
// Parameters:
//   - dst: receives the result.
//   - a, b: the rows.
//   - part: the quantity of b. A row that contains only b has the quantity 128 for bytes, and 32768 for values with 16 bits.
func mixTwoRows[T uint8 | uint16](dst, a, b []T, part uint32) {
	shift := 7
	if ^T(0) > 255 {
		shift = 15
	}
	other, half := uint32(1)<<shift-part, uint32(1)<<(shift-1)
	a, b = a[:len(dst)], b[:len(dst)]
	for x := range dst {
		dst[x] = T((uint32(a[x])*other + uint32(b[x])*part + half) >> shift)
	}
}
