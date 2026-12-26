// filter that finds interlaced video
// Copyright (c) 2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavfilter/vf_idet.c and libavfilter/vf_idetdsp.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "idet", Description: "Interlace detect Filter.",
		Options: []string{"intl_thres", "prog_thres", "rep_thres", "half_life", "analyze_interlaced_flag"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value float64) float32 { return float32(o.Float(name, value, -1, math.MaxFloat32)) }
			f := &fieldDetector{
				FormatFilter:       pixels.NewFormatFilter(c, pixels.YUVFormats8+pixels.YUVFormats16+"gray gray16"),
				interlaceThreshold: number("intl_thres", 1.04), progressiveThreshold: number("prog_thres", 1.5), repeatThreshold: number("rep_thres", 3),
				decay: countUnit, last: undetermined, remaining: o.Int("analyze_interlaced_flag", 0, 0, math.MaxInt32),
			}
			f.checksFlag = f.remaining > 0
			for i := range f.history {
				f.history[i] = undetermined
			}
			if half := float32(o.Float("half_life", 0, -1, math.MaxInt32)); half > 0 {
				f.decay = int64(math.RoundToEven(countUnit * libm.Exp2(-1/float64(half))))
			}
			return f, nil
		},
	})
}

// countUnit is the number 1 in the counters that become smaller with time.
const countUnit = 1 << 20

// frameKind tells how a frame was recorded.
type frameKind int

const (
	topFirst frameKind = iota
	bottomFirst
	progressive
	undetermined
)

// These are the names of the kinds in the metadata and in the messages.
var (
	kindNames  = [...]string{"tff", "bff", "progressive", "undetermined"}
	kindLabels = [...]string{"TFF", "BFF", "Progressive", "Undetermined"}
)

// repeatNames are the names of the fields that a frame can repeat.
var repeatNames = [...]string{"neither", "top", "bottom"}

// frameCounter counts the frames of each kind.
type frameCounter struct {
	total  [4]int64
	recent [4]int64 // The older frames have a smaller importance.
}

// add counts a frame.
//
// Parameters:
//   - kind: the kind of the frame.
//   - decay: the factor for the frames before this one.
func (c *frameCounter) add(kind int, decay int64) {
	for i, v := range c.recent {
		c.recent[i] = (v*decay + countUnit/2) / countUnit
	}
	c.total[kind]++
	c.recent[kind] += countUnit
}

// note puts the counters in the metadata of a frame.
//
// Parameters:
//   - frame: the frame.
//   - group: the name of the counter.
//   - current: the kind of the current frame.
//   - names: the names of the kinds.
func (c *frameCounter) note(frame *avutil.Frame, group string, current int, names []string) {
	frame.Metadata.Set("lavfi.idet."+group+".current_frame", names[current])
	for i, name := range names {
		v := (c.recent[i]*100 + countUnit/2) / countUnit
		frame.Metadata.Set("lavfi.idet."+group+"."+name, fmt.Sprintf("%d.%02d", v/100, v%100))
	}
}

// fieldDetector compares the fields of successive frames. The result is in the metadata and in the properties of the frames.
type fieldDetector struct {
	pixels.FormatFilter
	interlaceThreshold, progressiveThreshold, repeatThreshold float32
	decay                                                     int64

	previous, current, next *avutil.Frame
	history                 [4]frameKind // The kinds of the last frames, with the newest one first.
	last                    frameKind    // The kind that several frames have.
	repeats, single, multi  frameCounter
	ended                   bool

	// The filter can also find out if the property of the input frames is correct.
	checksFlag bool
	remaining  int // The number of frames to examine. After the frames, the filter only corrects the property.
	accuracy   int // If it is negative, the property is not correct.
	checked    bool
}

// Close implements [avfilter.Closer]. It shows the number of frames of each kind.
func (f *fieldDetector) Close() {
	show := func(title string, c *frameCounter, labels []string) {
		for i, label := range labels {
			title += fmt.Sprintf(" %s:%6d", label, c.total[i])
		}
		f.Context.Log("%s", title)
	}
	show("Repeated Fields:", &f.repeats, []string{"Neither", "Top", "Bottom"})
	show("Single frame detection:", &f.single, kindLabels[:])
	show("Multi frame detection:", &f.multi, kindLabels[:])
	for _, frame := range []**avutil.Frame{&f.previous, &f.current, &f.next} {
		if *frame != nil {
			(*frame).Release()
			*frame = nil
		}
	}
}

// correct changes the property of a frame that is marked as interlaced, if this property is usually wrong.
//
// Parameters:
//   - frame: the frame.
func (f *fieldDetector) correct(frame *avutil.Frame) {
	if f.accuracy < 0 {
		frame.Interlaced = false
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (f *fieldDetector) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	out := f.Context.Outputs[0]
	if f.checksFlag && !frame.Interlaced && f.next == nil {
		return out.Push(frame)
	}
	if f.checked {
		f.correct(frame)
		return out.Push(frame)
	}
	if f.previous != nil {
		f.previous.Release()
	}
	f.previous, f.current, f.next = f.current, f.next, frame
	if f.current == nil {
		f.current = frame.Share()
	}
	if f.previous == nil {
		return nil
	}
	if !f.checksFlag {
		f.examine()
		return out.Push(f.current.Share())
	}
	if f.current.Interlaced {
		f.current.Interlaced = false
		f.examine()
		switch f.last {
		case progressive:
			f.accuracy--
			f.remaining--
		case topFirst, bottomFirst:
			f.accuracy++
			f.remaining--
		}
		if f.remaining == 1 {
			if err := out.Push(f.current.Share()); err != nil {
				return err
			}
			f.correct(f.next)
			f.checked = true
			f.Context.Log("Final flag accuracy %d", f.accuracy)
			return out.Push(f.next.Share())
		}
	}
	return out.Push(f.current.Share())
}

// RequestFrame implements [avfilter.Requester].
func (f *fieldDetector) RequestFrame(*avfilter.Link) error {
	if f.ended {
		return io.EOF
	}
	in := f.Context.Inputs[0]
	err := in.RequestFrame()
	if err == io.EOF && f.current != nil && !f.checked {
		f.ended = true
		return f.FilterFrame(in, f.next.Share())
	}
	return err
}

// examine finds the kind of the current frame.
func (f *fieldDetector) examine() {
	// If the parity of a field is wrong, its rows are not similar to the rows of the other field that was recorded at the same time.
	// The arrays have an element for each field: the difference between the field and the other field in a different frame, and the
	// difference between the field and the same field of the previous frame.
	var other, same [2]int64
	inside := int64(0) // The difference between the two fields of the current frame.
	compare := secondByteDifferences.Best
	if f.current.PixelFormat.Descriptor().Component[0].Depth > 8 {
		compare = secondWordDifferences.Best
	}
	previous, next := pixels.PlaneRows(f.previous), pixels.PlaneRows(f.next)
	for plane, current := range pixels.PlaneRows(f.current) {
		for y := 2; y < current.Height-2; y++ {
			above, row, below := current.Row(y-1), current.Row(y), current.Row(y+1)
			before := previous[plane].Row(y)
			other[y&1] += compare(above, before, below)
			other[y&1^1] += compare(above, next[plane].Row(y), below)
			inside += compare(above, row, below)
			same[y&1^1] += compare(row, before, row)
		}
	}

	larger := func(a int64, threshold float32, b int64) bool { return float32(a) > threshold*float32(b) }
	kind := undetermined
	switch {
	case larger(other[0], f.interlaceThreshold, other[1]):
		kind = topFirst
	case larger(other[1], f.interlaceThreshold, other[0]):
		kind = bottomFirst
	case larger(other[1], f.progressiveThreshold, inside):
		kind = progressive
	}
	repeated := 0
	switch {
	case larger(same[0], f.repeatThreshold, same[1]):
		repeated = 1
	case larger(same[1], f.repeatThreshold, same[0]):
		repeated = 2
	}
	f.updateLast(kind)
	switch f.last {
	case topFirst, bottomFirst:
		f.current.Interlaced, f.current.TopFieldFirst = true, f.last == topFirst
	case progressive:
		f.current.Interlaced = false
	}
	f.repeats.add(repeated, f.decay)
	f.single.add(int(kind), f.decay)
	f.multi.add(int(f.last), f.decay)
	f.repeats.note(f.current, "repeated", repeated, repeatNames[:])
	f.single.note(f.current, "single", int(kind), kindNames[:])
	f.multi.note(f.current, "multiple", int(f.last), kindNames[:])
}

// updateLast changes the kind of the video if the last frames have the same kind.
//
// Parameters:
//   - kind: the kind of the current frame.
func (f *fieldDetector) updateLast(kind frameKind) {
	copy(f.history[1:], f.history[:])
	f.history[0] = kind
	best, count := undetermined, 0
	for _, kind := range f.history {
		if kind == undetermined {
			continue
		}
		if best == undetermined {
			best = kind
		}
		if kind != best {
			count = 0
			break
		}
		count++
	}
	if count > 2 || count > 0 && f.last == undetermined {
		f.last = best
	}
}

// These are the versions of [secondDifferences] for values with 8 bits and with more bits.
var (
	secondByteDifferences = kernel.New(secondDifferences[uint8])
	secondWordDifferences = kernel.New(secondDifferences[uint16])
)

// secondDifferences adds the differences between a row and the mean value of two other rows. The unit is one half of a value.
//
// Parameters:
//   - above, below: the two rows.
//   - row: the row between them.
func secondDifferences[T uint8 | uint16](above, row, below []byte) int64 {
	a, b := avutil.View[T](above), avutil.View[T](below)
	sum := 0
	for x, v := range avutil.View[T](row) {
		difference := int(a[x]) + int(b[x]) - 2*int(v)
		sum += max(difference, -difference)
	}
	return int64(sum)
}
