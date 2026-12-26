// filter that puts several frames in one picture
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavfilter/vf_tile.c and libavfilter/vf_untile.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "tile", Description: "Tile several successive frames together.",
		Options: []string{"layout", "nb_frames", "margin", "padding", "color", "overlap", "init_padding"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads, New: newTile,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "untile", Description: "Untile a frame into a sequence of frames.", Options: []string{"layout"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			size := avfilter.OptionSize(o, "layout", [2]int{6, 5})
			return &untile{context: c, columns: size[0], rows: size[1]}, nil
		},
	})
}

// tile makes one picture from several frames of its input.
type tile struct {
	context       *avfilter.Context
	columns, rows int
	frames        int // The number of frames in one picture.
	margin        int
	padding       int
	overlap       int // The number of frames that are also in the next picture.
	skipped       int // The number of empty positions at the start of the first picture.
	rgba          [4]uint8
	drawer        *draw.Drawer
	color         draw.Color
	current       int           // The position for the next frame.
	out           *avutil.Frame // The picture that is not complete, or nil.
	previous      *avutil.Frame // The picture before it, if the pictures overlap.
}

// newTile makes the filter tile.
func newTile(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	size := avfilter.OptionSize(o, "layout", [2]int{6, 5})
	t := &tile{
		context: c, columns: size[0], rows: size[1], frames: o.Int("nb_frames", 0, 0, math.MaxInt32),
		margin: o.Int("margin", 0, 0, 1024), padding: o.Int("padding", 0, 0, 1024),
		overlap: o.Int("overlap", 0, 0, math.MaxInt32), skipped: o.Int("init_padding", 0, 0, math.MaxInt32),
		rgba: avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor),
	}
	count := t.columns * t.rows
	if t.frames > count || count > math.MaxInt32 {
		return nil, errors.New("the number of frames in one picture is too large")
	}
	if t.frames == 0 {
		t.frames = count
	}
	t.overlap = min(t.overlap, t.frames-1)
	if t.skipped < t.frames {
		t.current = t.skipped
	}
	return t, nil
}

// Negotiate implements [avfilter.Negotiator].
func (t *tile) Negotiate() error {
	t.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(draw.Supported)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (t *tile) ConfigureOutput(out *avfilter.Link) (err error) {
	in := t.context.Inputs[0]
	out.Width = t.columns*in.Width + (t.columns-1)*t.padding + 2*t.margin
	out.Height = t.rows*in.Height + (t.rows-1)*t.padding + 2*t.margin
	if max(out.Width, out.Height) > math.MaxInt32 {
		return errors.New("the size of the output is too large")
	}
	out.FrameRate = in.FrameRate.Mul(avutil.Rational{Num: 1, Den: t.frames - t.overlap})
	if t.drawer, err = draw.New(in.PixelFormat, in.Color); err != nil {
		return err
	}
	t.color = t.drawer.Color(t.rgba)
	return nil
}

// Close implements [avfilter.Closer].
func (t *tile) Close() {
	for _, frame := range []*avutil.Frame{t.out, t.previous} {
		if frame != nil {
			frame.Release()
		}
	}
	t.out, t.previous = nil, nil
}

// position returns the pixel at the top left of a small picture.
//
// Parameters:
//   - index: the number of the small picture.
func (t *tile) position(index int) (x, y int) {
	in := t.context.Inputs[0]
	return t.margin + (in.Width+t.padding)*(index%t.columns), t.margin + (in.Height+t.padding)*(index/t.columns)
}

// start makes a picture without frames.
//
// Parameters:
//   - first: the first frame of the picture. The picture gets its time.
func (t *tile) start(first *avutil.Frame) (err error) {
	in, out := t.context.Inputs[0], t.context.Outputs[0]
	if t.out, err = out.NewVideoFrame(); err != nil {
		return err
	}
	t.out.CopyProperties(first)
	if t.margin != 0 || t.padding != 0 || t.skipped != 0 {
		t.drawer.Fill(t.out, &t.color, 0, 0, out.Width, out.Height)
	}
	t.skipped = 0
	if t.previous != nil {
		for i := range t.overlap {
			x, y := t.position(i)
			fromX, fromY := t.position(t.frames - t.overlap + i)
			t.drawer.Copy(t.out, t.previous, x, y, fromX, fromY, in.Width, in.Height)
		}
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *tile) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	if t.out == nil {
		if err := t.start(frame); err != nil {
			return err
		}
	}
	x, y := t.position(t.current)
	t.drawer.Copy(t.out, frame, x, y, 0, 0, in.Width, in.Height)
	if t.current++; t.current == t.frames {
		return t.finish()
	}
	return nil
}

// finish fills the empty positions and sends the picture.
func (t *tile) finish() error {
	in := t.context.Inputs[0]
	for ; t.current < t.frames; t.current++ {
		x, y := t.position(t.current)
		t.drawer.Fill(t.out, &t.color, x, y, in.Width, in.Height)
	}
	t.current = t.overlap
	out := t.out
	t.out = nil
	if t.overlap > 0 {
		if t.previous != nil {
			t.previous.Release()
		}
		t.previous = out.Share()
	}
	return t.context.Outputs[0].Push(out)
}

// RequestFrame implements [avfilter.Requester].
func (t *tile) RequestFrame(*avfilter.Link) error {
	err := t.context.Inputs[0].RequestFrame()
	if err == io.EOF && t.out != nil {
		return t.finish()
	}
	return err
}

// untile makes several frames from the parts of one picture.
type untile struct {
	context       *avfilter.Context
	columns, rows int
	interval      int64 // The time between two frames of the output.
}

// Negotiate implements [avfilter.Negotiator].
func (u *untile) Negotiate() error {
	u.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(func(d *avutil.PixelDescriptor) bool {
		// It is not possible to divide a packed format with a lower chroma resolution.
		return d.Components > 0 && d.Flags&(avutil.PixelHardware|avutil.PixelBitstream) == 0 &&
			(d.Flags&avutil.PixelPlanar != 0 || d.ChromaShiftX == 0 && d.ChromaShiftY == 0)
	})})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (u *untile) ConfigureOutput(out *avfilter.Link) error {
	in := u.context.Inputs[0]
	d := in.PixelFormat.Descriptor()
	if in.Width%(u.columns<<d.ChromaShiftX) != 0 || in.Height%(u.rows<<d.ChromaShiftY) != 0 {
		return fmt.Errorf("it is not possible to divide the size %dx%d into %dx%d equal parts", in.Width, in.Height, u.columns, u.rows)
	}
	out.Width, out.Height = in.Width/u.columns, in.Height/u.rows
	count := u.columns * u.rows
	out.FrameRate = in.FrameRate.Mul(avutil.Rational{Num: count, Den: 1})
	frame := in.TimeBase.Mul(avutil.Rational{Num: 1, Den: count})
	if out.FrameRate.Num != 0 {
		frame = out.FrameRate.Inverse()
	}
	// The new time base must be able to show the times of the input and of the output.
	a, b := in.TimeBase, frame
	out.TimeBase = avutil.Microseconds
	if den := int64(a.Den) / avutil.GCD(int64(a.Den), int64(b.Den)) * int64(b.Den); den < int64(avutil.Microseconds.Den/2) {
		out.TimeBase = avutil.Rational{Num: int(avutil.GCD(int64(a.Num), int64(b.Num))), Den: int(den)}
	}
	u.interval = avutil.RescaleTime(1, frame, out.TimeBase)
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (u *untile) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	out := u.context.Outputs[0]
	pts := avutil.RescaleTime(frame.PTS, in.TimeBase, out.TimeBase)
	for i := range u.columns * u.rows {
		part := frame.Share()
		x, y := i%u.columns*out.Width, i/u.columns*out.Height
		part.Crop = avutil.Crop{Left: x, Top: y, Right: in.Width - x - out.Width, Bottom: in.Height - y - out.Height}
		part.ApplyCrop(true)
		part.PTS = pts
		pts += u.interval
		if err := out.Push(part); err != nil {
			return err
		}
	}
	return nil
}
