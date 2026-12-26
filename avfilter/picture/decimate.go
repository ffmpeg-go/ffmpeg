// filter that removes the most similar frame of each group
// Copyright (c) 2012 Fredrik Mellbin
// Copyright (c) 2013 Clément Bœsch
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

// Ported to Go from libavfilter/vf_decimate.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "decimate", Description: "Decimate frames (post field matching filter).",
		Options: []string{"cycle", "dupthresh", "scthresh", "blockx", "blocky", "ppsrc", "chroma", "mixed"},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &decimator{
				FormatFilter: pixels.NewFormatFilter(c, pixels.YUVFormats8+"yuvj411p "+pixels.YUVFormats16+pixels.YUVAlphaFormats16+pixels.GrayFormats),
				size:         o.Int("cycle", 5, 2, 25), duplicate: o.Float("dupthresh", 1.1, 0, 100), scene: o.Float("scthresh", 15, 0, 100),
				blockWidth: o.Int("blockx", 32, 4, 512), blockHeight: o.Int("blocky", 32, 4, 512),
				chroma: o.Bool("chroma", true), mixed: o.Bool("mixed", false), start: avutil.NoTimestamp,
			}
			pads := []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}}
			if o.Bool("ppsrc", false) {
				pads = append(pads, avfilter.Pad{Name: "clean_src", Type: avutil.MediaVideo})
			}
			c.SetInputs(pads)
			d.waiting = make([]*avutil.Frame, len(pads))
			if d.blockWidth&(d.blockWidth-1) != 0 || d.blockHeight&(d.blockHeight-1) != 0 {
				return nil, errors.New("the options blockx and blocky must be powers of two")
			}
			return d, nil
		},
	})
}

// decimated is a frame in the current group.
type decimated struct {
	frame *avutil.Frame // The frame to send.
	pts   int64         // The time of the frame that the filter examines.
	block int64         // The largest difference between a block of the frame and the same block of the frame before it.
	total int64         // The difference between the frames.
}

// decimator removes one frame from each group of frames. This is the frame with the smallest difference to the frame before it.
type decimator struct {
	pixels.FormatFilter
	size                       int     // The number of frames in a group.
	duplicate, scene           float64 // The thresholds in percent for equal frames and for a new scene.
	duplicateLimit, sceneLimit int64   // The same thresholds as differences.
	blockWidth, blockHeight    int
	chroma                     bool // Include the chroma planes in the differences.
	mixed                      bool // Do not remove a frame if no frame is almost equal to the frame before it.

	waiting               []*avutil.Frame // The next frame of each input. If there is a second input, its frames go to the output.
	previous              *avutil.Frame
	group                 []decimated
	fullBase, reducedBase avutil.Rational // The durations of a frame without and with the reduction.
	start, next           int64           // The time of the first frame, and the time of the next frame.
	started               bool            // The field next is ready.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *decimator) ConfigureOutput(out *avfilter.Link) error {
	in, last := d.Context.Inputs[0], d.Context.Inputs[len(d.Context.Inputs)-1]
	format := in.PixelFormat.Descriptor()
	if d.chroma && (d.blockWidth/2>>format.ChromaShiftX == 0 || d.blockHeight/2>>format.ChromaShiftY == 0) {
		return errors.New("a block must have a minimum of one chroma value")
	}
	if in.FrameRate.Num == 0 || in.FrameRate.Den == 0 {
		return errors.New("the input must have a constant frame rate")
	}
	limit := int64(1)<<format.Component[0].Depth - 1
	d.sceneLimit = int64(float64(limit*int64(in.Width)*int64(in.Height)) * d.scene / 100)
	d.duplicateLimit = int64(float64(limit*int64(d.blockWidth)*int64(d.blockHeight)) * d.duplicate / 100)
	d.fullBase = in.FrameRate.Inverse()
	d.reducedBase = d.fullBase.Mul(avutil.Rational{Num: d.size, Den: d.size - 1})
	if d.mixed {
		a, b := d.fullBase, d.reducedBase
		out.TimeBase, out.FrameRate = avutil.Microseconds, avutil.Rational{}
		if den := int64(a.Den) / avutil.GCD(int64(a.Den), int64(b.Den)) * int64(b.Den); den < int64(avutil.Microseconds.Den/2) {
			out.TimeBase = avutil.Rational{Num: int(avutil.GCD(int64(a.Num), int64(b.Num))), Den: int(den)}
		}
	} else {
		out.TimeBase, out.FrameRate = d.reducedBase, d.reducedBase.Inverse()
	}
	out.Width, out.Height = last.Width, last.Height
	return nil
}

// Close implements [avfilter.Closer].
func (d *decimator) Close() {
	for _, g := range d.group {
		if g.frame != nil {
			g.frame.Release()
		}
	}
	for i, frame := range d.waiting {
		if frame != nil {
			frame.Release()
			d.waiting[i] = nil
		}
	}
	if d.previous != nil {
		d.previous.Release()
	}
	d.group, d.previous = nil, nil
}

// Activate implements [avfilter.Activator].
func (d *decimator) Activate() error {
	c := d.Context
	if c.StopIfClosed() {
		return nil
	}
	complete := true
	for i, in := range c.Inputs {
		if d.waiting[i] == nil {
			d.waiting[i] = in.Next()
		}
		complete = complete && d.waiting[i] != nil
	}
	if complete {
		c.SetReady()
		return d.add()
	}
	for i, in := range c.Inputs {
		if status, _ := in.Status(); status != nil && d.waiting[i] == nil {
			err := d.send(-1)
			c.Outputs[0].Finish(status, d.next)
			return err
		}
	}
	if !c.Outputs[0].Wanted() {
		return avfilter.ErrNotReady
	}
	for i, in := range c.Inputs {
		if d.waiting[i] == nil {
			in.Request()
		}
	}
	return nil
}

// add puts the waiting frames in the group. If the group is full, the function sends its frames.
func (d *decimator) add() error {
	main, last := d.waiting[0], len(d.waiting)-1
	g := decimated{pts: main.PTS, block: math.MaxInt64, total: math.MaxInt64}
	if d.previous != nil {
		g.block, g.total = d.compare(d.previous, main)
		d.previous.Release()
	}
	d.previous = main.Share()
	g.frame = d.waiting[last]
	if last > 0 {
		main.Release()
	}
	clear(d.waiting)
	d.group = append(d.group, g)
	if len(d.group) < d.size {
		return nil
	}
	lowest, scene := 0, -1
	for i, g := range d.group {
		if g.total > d.sceneLimit {
			scene = i
		}
		if g.block < d.group[lowest].block {
			lowest = i
		}
	}
	if d.group[lowest].block >= d.duplicateLimit {
		if d.mixed {
			lowest = -1
		} else if scene >= 0 {
			lowest = scene
		}
	}
	return d.send(lowest)
}

// send sends the frames of the group.
//
// Parameters:
//   - removed: the index of the frame that the function removes. If it is negative, the function sends all frames.
func (d *decimator) send(removed int) error {
	out := d.Context.Outputs[0]
	duration := int64(1)
	if d.mixed {
		base := d.reducedBase
		if removed < 0 {
			base = d.fullBase
		}
		duration = int64(base.Mul(out.TimeBase.Inverse()).Num)
	}
	group := d.group
	d.group = d.group[:0]
	for i, g := range group {
		if i == removed {
			g.frame.Release()
			continue
		}
		if !d.started {
			d.started = true
			if d.next = 0; g.pts != avutil.NoTimestamp {
				d.next = avutil.RescaleTime(g.pts, d.Context.Inputs[0].TimeBase, out.TimeBase)
			}
		}
		g.frame.PTS, g.frame.Duration = d.next, duration
		d.next += duration
		if err := out.Push(g.frame); err != nil {
			return err
		}
	}
	return nil
}

// compare calculates the differences between two frames. The blocks overlap: each one has four parts, and each part is in several
// blocks.
//
// Parameters:
//   - a, b: the frames.
//
// Results:
//   - block: the largest difference between two blocks.
//   - total: the difference between the frames.
func (d *decimator) compare(a, b *avutil.Frame) (block, total int64) {
	format := a.PixelFormat.Descriptor()
	depth, planes := format.Component[0].Depth, 1
	if d.chroma && format.Planes() > 2 {
		planes = 3
	}
	size := 1
	if depth > 8 {
		size = 2
	}
	columns, rows := (a.Width+d.blockWidth/2-1)/(d.blockWidth/2), (a.Height+d.blockHeight/2-1)/(d.blockHeight/2)
	parts := make([]int64, columns*rows)
	rowsA, rowsB := pixels.PlaneRows(a), pixels.PlaneRows(b)
	for plane := range planes {
		width, height := d.blockWidth/2*size, d.blockHeight/2
		if plane > 0 {
			width, height = width>>format.ChromaShiftX, height>>format.ChromaShiftY
		}
		for y := range rowsA[plane].Height {
			rowA, rowB := rowsA[plane].Row(y), rowsB[plane].Row(y)
			sums := parts[y/height*columns:][:columns]
			for i := 0; len(rowA) > 0; i++ {
				n := min(width, len(rowA))
				sums[i] += int64(pixels.SumDifferences(rowA[:n], rowB[:n], depth))
				rowA, rowB = rowA[n:], rowB[n:]
			}
		}
	}
	block = -1
	for i, v := range parts {
		total += v
		if i%columns < columns-1 && i/columns < rows-1 {
			block = max(block, v+parts[i+1]+parts[i+columns]+parts[i+columns+1])
		}
	}
	return block, total
}
