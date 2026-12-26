// a filter that applies the additional fields of MPEG video
// Copyright (c) 2003 Tobias Diedrich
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

// Ported to Go from libavfilter/vf_repeatfields.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "repeatfields", Description: "Hard repeat fields based on MPEG repeat field flag.",
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &fieldRepeater{FormatFilter: pixels.NewFormatFilter(c, "gray yuv410p yuv411p yuv420p yuv422p yuv444p")}, nil
		},
	})
}

// fieldRepeater makes more frames from the frames with additional fields. After an additional field, each output frame has the top field
// of a frame and the bottom field of the next frame, until the next additional field.
type fieldRepeater struct {
	pixels.FormatFilter
	mixed   bool          // The fields of the output come from two frames.
	partial *avutil.Frame // The frame that has the top field for the next output.
}

// Close implements [avfilter.Closer].
func (r *fieldRepeater) Close() {
	if r.partial != nil {
		r.partial.Release()
		r.partial = nil
	}
}

// copyField copies a field of a frame to the partial frame.
//
// Parameters:
//   - frame: the source.
//   - bottom: selects the bottom field.
func (r *fieldRepeater) copyField(frame *avutil.Frame, bottom bool) error {
	if err := r.partial.MakeWritable(); err != nil {
		return err
	}
	source := pixels.PlaneRows(frame)
	for i, rows := range pixels.PlaneRows(r.partial) {
		rows.Field(bottom).CopyFrom(source[i].Field(bottom))
	}
	return nil
}

// start puts the top field of a frame in the partial frame.
//
// Parameters:
//   - frame: the source.
//   - fields: the time from the start of the source to the start of the new frame, in fields.
func (r *fieldRepeater) start(frame *avutil.Frame, fields int64) error {
	// FFmpeg knows the time only for one frame rate.
	field := avutil.Rational{Num: 1001, Den: 60000}
	out := r.Context.Outputs[0]
	r.partial.PTS = avutil.NoTimestamp
	if out.FrameRate == (avutil.Rational{Num: 30000, Den: 1001}) && out.TimeBase.Compare(field) <= 0 && frame.PTS != avutil.NoTimestamp {
		r.partial.PTS = frame.PTS + avutil.RescaleTime(fields, field, out.TimeBase)
	}
	return r.copyField(frame, false)
}

// FilterFrame implements [avfilter.FrameFilter].
func (r *fieldRepeater) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out := r.Context.Outputs[0]
	if r.partial == nil {
		r.partial = frame.Share()
		r.partial.PTS = avutil.NoTimestamp
	}
	if r.mixed == frame.TopFieldFirst {
		state := map[bool]int{true: 1}
		r.Context.Log("Unexpected field flags: state=%d top_field_first=%d repeat_first_field=%d",
			state[r.mixed], state[frame.TopFieldFirst], frame.ExtraFields)
		r.mixed = !r.mixed
	}
	if !r.mixed {
		if frame.ExtraFields != 0 {
			if err := r.start(frame, 2); err != nil {
				return err
			}
			r.mixed = true
		}
		return out.Push(frame.Share())
	}
	if err := r.copyField(frame, true); err != nil {
		return err
	}
	if err := out.Push(r.partial.Share()); err != nil {
		return err
	}
	if frame.ExtraFields != 0 {
		r.mixed = false
		return out.Push(frame.Share())
	}
	return r.start(frame, 1)
}
