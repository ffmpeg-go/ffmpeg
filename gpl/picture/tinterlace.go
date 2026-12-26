// filters that make interlaced frames from two frames
// Copyright (c) 2017 Thomas Mundt <tmundt75@gmail.com>
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2010 Baptiste Coudurier
// Copyright (c) 2003 Michael Zucchi <notzed@ximian.com>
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

// Ported to Go from libavfilter/vf_tinterlace.c and libavfilter/tinterlace.h in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/captions"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// interlaceMode tells how the filter makes a frame.
type interlaceMode int

const (
	interlaceMerge            interlaceMode = iota // Put two frames in the fields of a frame with two times the height.
	interlaceDropEven                              // Remove each second frame, from the second one.
	interlaceDropOdd                               // Remove each second frame, from the first one.
	interlacePad                                   // Put a frame in one field of a frame with two times the height. The other field is black.
	interlaceInterleaveTop                         // Use the top field of one frame and the bottom field of the next one.
	interlaceInterleaveBottom                      // Use the bottom field of one frame and the top field of the next one.
	interlaceDouble                                // Put a new frame between two interlaced frames.
	interlaceMergeDouble                           // Merge each frame with the next one.
)

// interlaceFlags are options of the filter tinterlace.
type interlaceFlags int

const (
	interlaceLinear    interlaceFlags = 1 << iota // Make the rows smoother, to prevent flicker.
	interlaceComplex                              // As interlaceLinear, but keep more details.
	interlaceExactTime                            // Use a time base that has all times.
	interlaceBypass                               // Do not change interlaced frames.
)

func init() {
	register := func(name, description string, options []string, read func(t *interlacer, o *avutil.Options)) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: options, Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				t := &interlacer{FormatFilter: pixels.NewFormatFilter(c, "yuv410p yuv411p yuv420p yuv422p yuv440p yuv444p "+
					"yuv420p10 yuv422p10 yuv440p10 yuv444p10 yuv420p12 yuv422p12 yuv440p12 yuv444p12 yuva420p yuva422p yuva444p "+
					"yuva420p10 yuva422p10 yuva444p10 gray yuvj420p yuvj422p yuvj444p yuvj440p")}
				read(t, o)
				return t, nil
			},
		})
	}
	register("tinterlace", "Perform temporal field interlacing.", []string{"mode", "flags"}, func(t *interlacer, o *avutil.Options) {
		t.mode = avutil.Choice(o, "mode", interlaceMerge, map[string]interlaceMode{
			"merge": interlaceMerge, "drop_even": interlaceDropEven, "drop_odd": interlaceDropOdd, "pad": interlacePad,
			"interleave_top": interlaceInterleaveTop, "interleave_bottom": interlaceInterleaveBottom,
			"interlacex2": interlaceDouble, "mergex2": interlaceMergeDouble,
		})
		t.flags = avutil.Flags(o, "flags", 0, map[string]interlaceFlags{
			"low_pass_filter": interlaceLinear, "vlpf": interlaceLinear, "complex_filter": interlaceComplex, "cvlpf": interlaceComplex,
			"exact_tb": interlaceExactTime, "bypass_il": interlaceBypass,
		})
	})
	register("interlace", "Convert progressive video into interlaced.", []string{"scan", "lowpass"}, func(t *interlacer, o *avutil.Options) {
		t.mode = avutil.Choice(o, "scan", interlaceInterleaveTop, map[string]interlaceMode{
			"tff": interlaceInterleaveTop, "bff": interlaceInterleaveBottom, "0": interlaceInterleaveTop, "1": interlaceInterleaveBottom,
		})
		t.flags = interlaceBypass | avutil.Choice(o, "lowpass", interlaceLinear, map[string]interlaceFlags{
			"off": 0, "linear": interlaceLinear, "complex": interlaceComplex,
		})
	})
}

// interlacer makes a frame from the fields of two frames.
type interlacer struct {
	pixels.FormatFilter
	mode          interlaceMode
	flags         interlaceFlags
	timeBase      avutil.Rational // The time base of the calculated times.
	drawer        *draw.Drawer    // For the black field.
	current, next *avutil.Frame   // The two frames, or nil.
	captions      *captions.Queue
}

// doublesHeight tells if the output has two times the height of the input.
func (t *interlacer) doublesHeight() bool {
	return t.mode == interlaceMerge || t.mode == interlacePad || t.mode == interlaceMergeDouble
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *interlacer) ConfigureOutput(out *avfilter.Link) (err error) {
	in := t.Context.Inputs[0]
	t.timeBase = in.TimeBase
	double, half := avutil.Rational{Num: 2, Den: 1}, avutil.Rational{Num: 1, Den: 2}
	if t.doublesHeight() {
		out.Height = 2 * in.Height
		out.SampleAspect = in.SampleAspect.Mul(double)
	}
	switch t.mode {
	case interlacePad:
		if t.drawer, err = draw.New(in.PixelFormat, in.Color); err != nil {
			return err
		}
	case interlaceDouble:
		t.timeBase.Den *= 2
		out.FrameRate, out.TimeBase = in.FrameRate.Mul(double), in.TimeBase.Mul(half)
	case interlaceMergeDouble:
		out.FrameRate = in.FrameRate
	default:
		out.FrameRate, out.TimeBase = in.FrameRate.Mul(half), in.TimeBase.Mul(double)
	}
	t.captions = captions.NewQueue(out.FrameRate)
	// FFmpeg uses the time base of the frame rate only for some usual rates.
	switch out.TimeBase {
	case avutil.Rational{Num: 1, Den: 25}, avutil.Rational{Num: 1, Den: 30}, avutil.Rational{Num: 1001, Den: 30000}:
		if t.flags&interlaceExactTime == 0 {
			return nil
		}
	}
	out.TimeBase = t.timeBase
	return nil
}

// Close implements [avfilter.Closer].
func (t *interlacer) Close() {
	for _, frame := range []*avutil.Frame{t.current, t.next} {
		if frame != nil {
			frame.Release()
		}
	}
	t.current, t.next = nil, nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *interlacer) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	t.captions.Take(frame)
	if t.current != nil {
		t.current.Release()
	}
	t.current, t.next = t.next, frame
	if t.current == nil {
		return nil
	}
	link := t.Context.Outputs[0]
	switch t.mode {
	case interlaceMergeDouble:
		// The first frame of a pair is alternately in the top field and in the bottom field.
		return t.merge(in.FramesOut&1 == 0)
	case interlaceMerge:
		return t.endPair(t.merge(false))
	case interlaceDropEven, interlaceDropOdd:
		out := t.current
		if t.mode == interlaceDropOdd {
			out = t.next
		}
		return t.endPair(t.send(out.Share()))
	case interlacePad:
		return t.pad(link.FramesIn&1 != 0)
	case interlaceDouble:
		return t.double()
	}
	if t.flags&interlaceBypass != 0 && t.current.Interlaced {
		t.Context.Log("video is already interlaced, adjusting framerate only")
		out := t.current.Share()
		out.PTS /= 2
		t.captions.Give(out)
		return link.Push(out)
	}
	top := t.mode == interlaceInterleaveTop
	return t.endPair(t.interleave(t.current, t.current, t.next, top))
}

// endPair removes the second frame, so that the next pair starts with a new frame.
//
// Parameters:
//   - err: the result of the function that sent the frame.
func (t *interlacer) endPair(err error) error {
	t.next.Release()
	t.next = nil
	return err
}

// send converts the time of a frame and sends it.
//
// Parameters:
//   - out: the frame.
func (t *interlacer) send(out *avutil.Frame) error {
	link := t.Context.Outputs[0]
	if out.PTS != avutil.NoTimestamp {
		out.PTS = avutil.RescaleTime(out.PTS, t.timeBase, link.TimeBase)
	}
	if link.FrameRate.Num > 0 {
		out.Duration = avutil.RescaleTime(1, link.FrameRate.Inverse(), link.TimeBase)
	}
	t.captions.Give(out)
	return link.Push(out)
}

// newFrame returns a frame without pixels.
//
// Parameters:
//   - source: supplies the properties of the frame.
func (t *interlacer) newFrame(source *avutil.Frame) (*avutil.Frame, error) {
	out, err := t.Context.Outputs[0].NewVideoFrame()
	if err != nil {
		return nil, err
	}
	out.CopyProperties(source)
	if t.doublesHeight() {
		out.SampleAspect = source.SampleAspect.Mul(avutil.Rational{Num: 2, Den: 1})
	}
	return out, nil
}

// copyToField copies all rows of a frame to one field of a frame with two times the height.
//
// Parameters:
//   - out: the destination.
//   - frame: the source.
//   - bottom: selects the bottom field.
func copyToField(out, frame *avutil.Frame, bottom bool) {
	source := pixels.PlaneRows(frame)
	for i, rows := range pixels.PlaneRows(out) {
		rows.Field(bottom).CopyFrom(source[i])
	}
}

// merge puts the two frames in the fields of a new frame and sends it.
//
// Parameters:
//   - bottom: puts the first frame in the bottom field.
func (t *interlacer) merge(bottom bool) error {
	out, err := t.newFrame(t.current)
	if err != nil {
		return err
	}
	out.Interlaced, out.TopFieldFirst = true, true
	copyToField(out, t.current, bottom)
	copyToField(out, t.next, !bottom)
	return t.send(out)
}

// pad puts the first frame in a field of a new frame and sends it. The other field is black.
//
// Parameters:
//   - bottom: puts the frame in the bottom field.
func (t *interlacer) pad(bottom bool) error {
	out, err := t.newFrame(t.current)
	if err != nil {
		return err
	}
	black := t.drawer.Color([4]uint8{3: 16})
	t.drawer.Fill(out, &black, 0, 0, out.Width, out.Height)
	copyToField(out, t.current, bottom)
	return t.send(out)
}

// double sends the first frame, and then a frame with the second field of the first frame and the first field of the next frame.
func (t *interlacer) double() error {
	out := t.current.Share()
	out.Interlaced = true
	if out.PTS != avutil.NoTimestamp {
		out.PTS = avutil.RescaleTime(2*out.PTS, t.timeBase, t.Context.Outputs[0].TimeBase)
	}
	t.captions.Give(out)
	if err := t.Context.Outputs[0].Push(out); err != nil {
		return err
	}
	return t.interleave(t.next, t.current, t.next, !t.next.TopFieldFirst)
}

// interleave makes a frame from a field of the first frame and the other field of the second frame, and it sends the frame.
//
// Parameters:
//   - source: supplies the properties of the frame.
//   - first, second: the two frames.
//   - top: takes the top field from the first frame. The top field is then also the first one.
func (t *interlacer) interleave(source, first, second *avutil.Frame, top bool) error {
	out, err := t.newFrame(source)
	if err != nil {
		return err
	}
	out.Interlaced, out.TopFieldFirst = true, top
	if t.mode == interlaceDouble && out.PTS != avutil.NoTimestamp {
		out.PTS = avutil.NoTimestamp
		if first.PTS != avutil.NoTimestamp {
			out.PTS = first.PTS + second.PTS
		}
	}
	firstRows, secondRows := pixels.PlaneRows(first), pixels.PlaneRows(second)
	depth := out.PixelFormat.Descriptor().Component[0].Depth
	for i, rows := range pixels.PlaneRows(out) {
		for _, field := range []struct {
			bottom bool
			source pixels.RowSet
		}{{!top, firstRows[i]}, {top, secondRows[i]}} {
			switch {
			case t.mode == interlaceDouble || t.flags&(interlaceLinear|interlaceComplex) == 0:
				rows.Field(field.bottom).CopyFrom(field.source.Field(field.bottom))
			case depth > 8:
				smoothField[uint16](rows, field.source, field.bottom, t.flags&interlaceComplex != 0, depth)
			default:
				smoothField[uint8](rows, field.source, field.bottom, t.flags&interlaceComplex != 0, depth)
			}
		}
	}
	return t.send(out)
}

// smoothField copies a field and mixes each row with the rows near it.
//
// Parameters:
//   - dst, src: the planes.
//   - bottom: selects the bottom field.
//   - complex: uses four rows near each row, and not two.
//   - depth: the number of bits in a value.
func smoothField[T uint8 | uint16](dst, src pixels.RowSet, bottom, complex bool, depth int) {
	first, margin := 0, 1
	if bottom {
		first = 1
	}
	if complex {
		margin = 2
	}
	row := func(y int) []T { return avutil.View[T](src.Row(min(max(y, 0), src.Height-1))) }
	count := dst.Field(bottom).Height
	for i := range count {
		y := first + 2*i
		up, down := 1, 1
		// At the top and at the bottom, the filter uses the same row again.
		if i < margin {
			up = 0
		} else if i >= count-margin {
			down = 0
		}
		out := avutil.View[T](dst.Row(y))
		if complex {
			mixFiveRows(out, row(y-2*up), row(y-up), row(y), row(y+down), row(y+2*down), 1<<depth-1)
		} else {
			mixThreeRows(out, row(y-up), row(y), row(y+down))
		}
	}
}

// mixThreeRows calculates a half of the middle row plus a quarter of each other row.
//
// Parameters:
//   - dst: receives the values.
//   - above, row, below: the rows.
func mixThreeRows[T uint8 | uint16](dst, above, row, below []T) {
	above, row, below = above[:len(dst)], row[:len(dst)], below[:len(dst)]
	for x := range dst {
		dst[x] = T((1 + 2*uint32(row[x]) + uint32(above[x]) + uint32(below[x])) >> 2)
	}
}

// mixFiveRows makes a row smoother and keeps its edges. If the row is brighter than the mean value of the adjacent rows, the result is
// not brighter than the row, and the opposite.
//
// Parameters:
//   - dst: receives the values.
//   - above2, above, row, below, below2: the rows.
//   - limit: the largest value.
func mixFiveRows[T uint8 | uint16](dst, above2, above, row, below, below2 []T, limit int32) {
	above2, above, row, below, below2 = above2[:len(dst)], above[:len(dst)], row[:len(dst)], below[:len(dst)], below2[:len(dst)]
	for x := range dst {
		v, near := int32(row[x]), int32(above[x])+int32(below[x])
		mixed := min(max((4+2*(3*v+near)-int32(above2[x])-int32(below2[x]))>>3, 0), limit)
		if near > 2*v {
			mixed = max(mixed, v)
		} else {
			mixed = min(mixed, v)
		}
		dst[x] = T(mixed)
	}
}
