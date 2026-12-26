// filters for the fields of interlaced pictures
// Copyright (c) 2002 Michael Niedermayer
// Copyright (c) 2003 Rich Felker
// Copyright (c) 2011 Mark Himsley
// Copyright (c) 2012 Stefano Sabatini
// Copyright (c) 2012 Rudolf Polzer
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

// Ported to Go from libavfilter/vf_field.c, libavfilter/vf_separatefields.c, libavfilter/vf_weave.c, libavfilter/vf_fieldorder.c, libavfilter/vf_il.c and libavfilter/vf_telecine.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
)

// firstFieldNames are the names of the values for the option "first_field".
var firstFieldNames = map[string]int{"top": 0, "t": 0, "bottom": 1, "b": 1}

func init() {
	register := func(name, description string, timeline avfilter.Timeline, options []string,
		create func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error)) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Timeline: timeline, Options: options,
			Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, New: create,
		})
	}
	register("field", "Extract a field from the input video.", avfilter.NoTimeline, []string{"type"},
		func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &oneField{context: c, bottom: o.NamedInt("type", 0, 0, 1, map[string]int{"top": 0, "bottom": 1}) == 1}, nil
		})
	register("separatefields", "Split input video frames into fields.", avfilter.NoTimeline, nil,
		func(c *avfilter.Context, _ *avutil.Options) (avfilter.Filter, error) {
			return &separateFields{context: c}, nil
		})
	for _, double := range []bool{false, true} {
		name, count := "weave", ""
		if double {
			name, count = "doubleweave", "double number of "
		}
		register(name, "Weave input video fields into "+count+"frames.", avfilter.NoTimeline, []string{"first_field"},
			func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				w := &weave{anyFormat: anyFormat{c, avutil.PixelPalette | avutil.PixelHardware}, double: double}
				w.bottomFirst = o.NamedInt("first_field", 0, 0, 1, firstFieldNames) == 1
				return w, nil
			})
	}
	register("fieldorder", "Set the field order.", avfilter.GenericTimeline, []string{"order"},
		func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &fieldOrder{context: c, topFirst: o.NamedInt("order", 1, 0, 1, map[string]int{"bff": 0, "tff": 1}) == 1}, nil
		})
	register("telecine", "Apply a telecine pattern.", avfilter.NoTimeline, []string{"first_field", "pattern"}, newTelecine)

	avfilter.Register(&avfilter.Descriptor{
		Name: "il", Description: "Deinterleave or interleave fields.", Timeline: avfilter.GenericTimeline,
		Options: []string{"luma_mode", "chroma_mode", "alpha_mode", "luma_swap", "chroma_swap", "alpha_swap"},
		Aliases: map[string]string{
			"l": "luma_mode", "c": "chroma_mode", "a": "alpha_mode", "ls": "luma_swap", "cs": "chroma_swap", "as": "alpha_swap",
		},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			f := &interleave{anyFormat: anyFormat{c, avutil.PixelPalette | avutil.PixelHardware}}
			for i, name := range []string{"luma", "chroma", "alpha"} {
				f.planes[i].mode = avutil.Choice(o, name+"_mode", interleaveNone, map[string]interleaveMode{
					"none": interleaveNone, "interleave": interleaveJoin, "i": interleaveJoin,
					"deinterleave": interleaveSplit, "d": interleaveSplit,
				})
				f.planes[i].swap = o.Bool(name+"_swap", false)
			}
			return f, nil
		},
	})
}

// anyFormat is the common part of the filters that support all pixel formats, but not the ones with some flags.
type anyFormat struct {
	context  *avfilter.Context
	excluded avutil.PixelFlags
}

// Negotiate implements [avfilter.Negotiator].
func (a *anyFormat) Negotiate() error {
	a.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Components > 0 && d.Flags&a.excluded == 0
	})})
	return nil
}

// rowSet is a number of rows in a plane. They can be all rows, or the rows of one field.
type rowSet struct {
	data          []byte
	stride        int // The number of bytes from one row to the next.
	width, height int // The number of bytes in a row, and the number of rows.
}

// planeRows returns the rows of each plane. The pixel format must not be a format of a device.
//
// Parameters:
//   - frame: the picture.
func planeRows(frame *avutil.Frame) []rowSet {
	d := frame.PixelFormat.Descriptor()
	widths, _ := avutil.ImageLinesizes(frame.PixelFormat, frame.Width)
	planes := make([]rowSet, d.Planes())
	for i := range planes {
		planes[i] = rowSet{frame.Data[i], frame.Linesize[i], widths[i], d.PlaneHeight(i, frame.Height)}
	}
	return planes
}

// row returns the bytes of a row.
//
// Parameters:
//   - y: the index of the row.
func (r rowSet) row(y int) []byte { return r.data[y*r.stride:][:r.width] }

// field returns the rows of one field.
//
// Parameters:
//   - bottom: selects the field that starts in the second row.
func (r rowSet) field(bottom bool) rowSet {
	field := rowSet{r.data, 2 * r.stride, r.width, (r.height + 1) / 2}
	if bottom {
		field.height = r.height / 2
		field.data = r.data[min(r.stride, len(r.data)):]
	}
	return field
}

// copyFrom copies rows. If the numbers of rows are different, it copies the smaller number.
//
// Parameters:
//   - src: the source. Its rows have the same width.
func (r rowSet) copyFrom(src rowSet) {
	for y := range min(r.height, src.height) {
		copy(r.row(y), src.row(y))
	}
}

// keepField changes a frame to one of its fields. It does not copy the pixels.
//
// Parameters:
//   - frame: the frame.
//   - bottom: selects the field that starts in the second row.
//   - height: the number of rows of the field.
func keepField(frame *avutil.Frame, bottom bool, height int) {
	frame.Data = append([][]byte(nil), frame.Data...)
	for i := range frame.PixelFormat.Descriptor().Planes() {
		if bottom {
			frame.Data[i] = frame.Data[i][frame.Linesize[i]:]
		}
		frame.Linesize[i] *= 2
	}
	frame.Height, frame.Interlaced = height, false
}

// oneField keeps only one field of each frame.
type oneField struct {
	context *avfilter.Context
	bottom  bool
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *oneField) ConfigureOutput(out *avfilter.Link) error {
	in := f.context.Inputs[0]
	if out.Height = (in.Height + 1) / 2; f.bottom {
		out.Height = in.Height / 2
		d := in.PixelFormat.Descriptor()
		if d.PlaneHeight(1, out.Height) > d.PlaneHeight(1, in.Height)/2 {
			return fmt.Errorf("the chroma planes for the height %d have no complete bottom field", in.Height)
		}
	}
	if out.Height == 0 {
		return fmt.Errorf("the height %d is too small", in.Height)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *oneField) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	out := f.context.Outputs[0]
	keepField(frame, f.bottom, out.Height)
	return out.Push(frame)
}

// separateFields sends the two fields of each frame as two frames. The time of the second field is in the middle between
// two frames, thus the filter needs the next frame before it can send this field.
type separateFields struct {
	context *avfilter.Context
	second  *avutil.Frame // The frame whose second field is not sent.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (s *separateFields) ConfigureOutput(out *avfilter.Link) error {
	in := s.context.Inputs[0]
	if in.Height&1 != 0 || in.PixelFormat.Descriptor().PlaneHeight(1, in.Height)&1 != 0 {
		return fmt.Errorf("the number of rows in each plane must be even, and the height is %d", in.Height)
	}
	out.Height = in.Height / 2
	out.TimeBase = avutil.Rational{Num: in.TimeBase.Num, Den: 2 * in.TimeBase.Den}
	out.FrameRate = avutil.Rational{Num: 2 * in.FrameRate.Num, Den: in.FrameRate.Den}
	return nil
}

// Activate implements [avfilter.Activator].
func (s *separateFields) Activate() error {
	if s.context.StopIfClosed() {
		return nil
	}
	in, out := s.context.Inputs[0], s.context.Outputs[0]
	if frame := in.Next(); frame != nil {
		if err := s.sendSecond(frame.PTS); err != nil {
			frame.Release()
			return err
		}
		s.second = frame.Share()
		keepField(frame, !frame.TopFieldFirst, out.Height)
		if frame.PTS != avutil.NoTimestamp {
			frame.PTS *= 2
		}
		return out.Push(frame)
	}
	if status, pts := in.Status(); status != nil {
		if s.second != nil && s.second.PTS != avutil.NoTimestamp && pts != avutil.NoTimestamp {
			end := s.second.PTS + pts
			if err := s.sendSecond(pts); err != nil {
				return err
			}
			pts = end
		}
		out.Finish(status, pts)
		return nil
	}
	return s.context.ForwardRequest()
}

// sendSecond sends the second field of the previous frame, if there is one.
//
// Parameters:
//   - next: the time of the next frame.
func (s *separateFields) sendSecond(next int64) error {
	frame := s.second
	if frame == nil {
		return nil
	}
	s.second = nil
	keepField(frame, frame.TopFieldFirst, s.context.Outputs[0].Height)
	if frame.PTS != avutil.NoTimestamp && next != avutil.NoTimestamp {
		frame.PTS += next // The time base of the output has two times the resolution.
	} else {
		frame.PTS = avutil.NoTimestamp
	}
	return s.context.Outputs[0].Push(frame)
}

// Close implements [avfilter.Closer].
func (s *separateFields) Close() {
	if s.second != nil {
		s.second.Release()
		s.second = nil
	}
}

// weave makes one frame from two fields. Each frame of the input is a field.
type weave struct {
	anyFormat
	bottomFirst bool
	double      bool // Also make a frame from the second field of a frame and the first field of the next frame.
	previous    *avutil.Frame
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (w *weave) ConfigureOutput(out *avfilter.Link) error {
	in := w.context.Inputs[0]
	out.Height = 2 * in.Height
	if !w.double {
		out.TimeBase = avutil.Rational{Num: 2 * in.TimeBase.Num, Den: in.TimeBase.Den}
		out.FrameRate = avutil.Rational{Num: in.FrameRate.Num, Den: 2 * in.FrameRate.Den}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (w *weave) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if w.previous == nil {
		w.previous = frame
		return nil
	}
	link := w.context.Outputs[0]
	out, err := link.NewVideoFrame()
	if err != nil {
		frame.Release()
		return err
	}
	out.CopyProperties(frame)
	out.Interlaced, out.TopFieldFirst = true, !w.bottomFirst

	// In each second frame of doubleweave, the new field is the first field of the source.
	bottom := !w.bottomFirst
	if w.double && in.FramesOut&1 == 0 {
		bottom = !bottom
	}
	current, previous := planeRows(frame), planeRows(w.previous)
	for i, plane := range planeRows(out) {
		plane.field(bottom).copyFrom(current[i])
		plane.field(!bottom).copyFrom(previous[i])
	}
	if w.double {
		out.PTS = w.previous.PTS
		w.previous.Release()
		w.previous = frame
	} else {
		if out.PTS != avutil.NoTimestamp {
			out.PTS /= 2
		}
		frame.Release()
		w.Close()
	}
	return link.Push(out)
}

// Close implements [avfilter.Closer].
func (w *weave) Close() {
	if w.previous != nil {
		w.previous.Release()
		w.previous = nil
	}
}

// fieldOrder changes the order of the fields in interlaced frames. It moves the picture by one row, thus each row goes to
// the other field.
type fieldOrder struct {
	context  *avfilter.Context
	topFirst bool
}

// Negotiate implements [avfilter.Negotiator]. The motion of one row is not possible if the chroma has fewer rows.
func (f *fieldOrder) Negotiate() error {
	const excluded = avutil.PixelHardware | avutil.PixelPalette | avutil.PixelBitstream
	f.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		return d.Components > 0 && d.Flags&excluded == 0 && d.ChromaShiftY == 0
	})})
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *fieldOrder) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if !frame.Interlaced || frame.TopFieldFirst == f.topFirst {
		return f.context.Outputs[0].Push(frame)
	}
	return edit(f.context, frame, func(frame *avutil.Frame) {
		frame.TopFieldFirst = f.topFirst
		last := frame.Height - 1
		if last < 2 {
			return
		}
		for _, plane := range planeRows(frame) {
			// The empty row gets a copy of the nearest row of its field.
			if f.topFirst {
				for y := range last {
					copy(plane.row(y), plane.row(y+1))
				}
				copy(plane.row(last), plane.row(last-2))
			} else {
				for y := last; y > 0; y-- {
					copy(plane.row(y), plane.row(y-1))
				}
				copy(plane.row(0), plane.row(2))
			}
		}
	})
}

// interleaveMode is a change of the order of the rows.
type interleaveMode int

const (
	interleaveNone  interleaveMode = iota
	interleaveJoin                 // Put the rows of the top half and of the bottom half alternately.
	interleaveSplit                // Put the first field in the top half, and the second field in the bottom half.
)

// interleave changes the order of the rows, to put the fields together or to separate them.
type interleave struct {
	anyFormat
	planes [3]interleaving // For luma, chroma and alpha.
}

// interleaving is the change of the order of the rows in one plane.
type interleaving struct {
	mode interleaveMode
	swap bool // Exchange the two fields.
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *interleave) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	alpha := in.PixelFormat.Descriptor().HasAlpha()
	src := planeRows(frame)
	return replacePicture(f.context, frame, func(out *avutil.Frame) {
		for i, dst := range planeRows(out) {
			change := &f.planes[min(i, 1)]
			if alpha && i == len(src)-1 { // A packed format with alpha has only this plane.
				change = &f.planes[2]
			}
			change.apply(dst, src[i])
		}
	})
}

// apply changes one plane. If the number of rows is odd, the last row stays in its position.
//
// Parameters:
//   - dst: receives the rows.
//   - src: the rows. They must not use the same memory as dst.
func (i *interleaving) apply(dst, src rowSet) {
	half := src.height / 2
	// The parts are the two halves or the two fields.
	parts := func(r rowSet, halves, swap bool) (first, second rowSet) {
		r.height = 2 * half
		if first, second = r.field(swap), r.field(!swap); halves {
			first, second = r, r
			first.height, second.height = half, half
			second.data = r.data[min(half*r.stride, len(r.data)):]
		}
		return first, second
	}
	first, second := parts(dst, i.mode == interleaveSplit, i.mode == interleaveJoin && i.swap)
	firstSource, secondSource := parts(src, i.mode == interleaveJoin, i.mode != interleaveJoin && i.swap)
	first.copyFrom(firstSource)
	second.copyFrom(secondSource)
}

// telecine shows each frame for a number of fields, for example to change film with 24 frames in each second to video with 60
// fields in each second.
type telecine struct {
	anyFormat
	pattern     string // The numbers of fields.
	position    int    // The position in the pattern.
	bottomFirst bool
	stretch     avutil.Rational // The factor for the duration of a frame.
	unit        avutil.Rational // The duration of a frame of the output, in the time base of the output.
	start       int64
	waiting     *avutil.Frame // The frame that has only one field in the output, or nil.
}

// newTelecine makes the filter telecine.
func newTelecine(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	t := &telecine{
		anyFormat: anyFormat{c, avutil.PixelBitstream | avutil.PixelHardware | avutil.PixelPalette},
		pattern:   o.String("pattern", "23"), bottomFirst: o.NamedInt("first_field", 0, 0, 1, firstFieldNames) == 1,
		start: avutil.NoTimestamp,
	}
	if strings.Trim(t.pattern, "0") == "" || strings.Trim(t.pattern, "0123456789") != "" {
		return nil, errors.New("the pattern must have only digits, and at least one of them must not be zero")
	}
	for _, digit := range t.pattern {
		t.stretch.Num += 2
		t.stretch.Den += int(digit - '0')
	}
	return t, nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *telecine) ConfigureOutput(out *avfilter.Link) error {
	in := t.context.Inputs[0]
	if in.FrameRate.Num == 0 || in.FrameRate.Den == 0 {
		return errors.New("the input needs a constant frame rate")
	}
	out.FrameRate = in.FrameRate.Mul(t.stretch.Inverse())
	out.TimeBase = in.TimeBase.Mul(t.stretch)
	t.unit = out.FrameRate.Mul(out.TimeBase).Inverse()
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *telecine) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	if t.start == avutil.NoTimestamp {
		t.start = frame.PTS
	}
	fields := int(t.pattern[t.position] - '0')
	t.position = (t.position + 1) % len(t.pattern)
	if fields == 0 {
		return nil
	}
	if t.waiting != nil {
		if err := t.combine(frame); err != nil {
			return err
		}
		fields--
	}
	for ; fields >= 2; fields -= 2 {
		if err := t.send(frame.Share()); err != nil {
			return err
		}
	}
	if fields == 1 {
		t.waiting = frame.Share()
	}
	return nil
}

// combine sends a frame with the first field of the waiting frame and the second field of the next frame.
//
// Parameters:
//   - next: the next frame.
func (t *telecine) combine(next *avutil.Frame) error {
	defer t.Close()
	out, err := t.context.Outputs[0].NewVideoFrame()
	if err != nil {
		return err
	}
	out.CopyProperties(next)
	out.Interlaced, out.TopFieldFirst = true, !t.bottomFirst
	first, second := planeRows(t.waiting), planeRows(next)
	for i, plane := range planeRows(out) {
		plane.field(t.bottomFirst).copyFrom(first[i].field(t.bottomFirst))
		plane.field(!t.bottomFirst).copyFrom(second[i].field(!t.bottomFirst))
	}
	return t.send(out)
}

// send gives a frame its time and sends it.
//
// Parameters:
//   - frame: the frame.
func (t *telecine) send(frame *avutil.Frame) error {
	out := t.context.Outputs[0]
	frame.PTS = avutil.Rescale(out.FramesIn, int64(t.unit.Num), int64(t.unit.Den), avutil.RoundNearest)
	if t.start != avutil.NoTimestamp {
		frame.PTS += t.start
	}
	return out.Push(frame)
}

// Close implements [avfilter.Closer].
func (t *telecine) Close() {
	if t.waiting != nil {
		t.waiting.Release()
		t.waiting = nil
	}
}
