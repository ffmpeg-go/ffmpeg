// filter that adds frames before and after a video
// Copyright (c) 2018 Paul B Mahol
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

// Ported to Go from libavfilter/vf_tpad.c in FFmpeg 9.1.

package picture

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "tpad", Description: "Temporarily pad video frames.",
		Options: []string{"start", "stop", "start_mode", "stop_mode", "start_duration", "stop_duration", "color"},
		Inputs:  avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			modes := map[string]int{"add": 0, "clone": 1}
			return &timePad{
				context:    c,
				start:      extraFrames{int64(o.Int("start", 0, 0, math.MaxInt32)), o.Duration("start_duration", 0), avutil.Choice(o, "start_mode", 0, modes) == 1},
				stop:       extraFrames{int64(o.Int("stop", 0, -1, math.MaxInt32)), o.Duration("stop_duration", 0), avutil.Choice(o, "stop_mode", 0, modes) == 1},
				colorValue: avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor),
			}, nil
		},
	})
}

// extraFrames describes the frames at one end of the video.
type extraFrames struct {
	count    int64 // The number of frames. A negative number has no end.
	duration int64 // In microseconds. If it is not zero, it replaces the number of frames.
	clone    bool  // Use the frame of the video that is the nearest. If it is false, the frames have only one color.
}

// colored tells if there are frames with only one color.
func (e *extraFrames) colored() bool { return !e.clone && (e.count != 0 || e.duration != 0) }

// timePad adds frames at the start and at the end of the video.
type timePad struct {
	context     *avfilter.Context
	start, stop extraFrames
	colorValue  [4]uint8
	drawer      *draw.Drawer
	color       draw.Color
	pts         int64 // The time of the next extra frame. Before the end, it is the delay of the input.
	ended       bool
	last        *avutil.Frame // The last frame of the input, if the filter must repeat it.
}

// Negotiate implements [avfilter.Negotiator].
func (t *timePad) Negotiate() error {
	if t.start.colored() || t.stop.colored() {
		t.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(draw.Supported)})
	}
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (t *timePad) ConfigureInput(in *avfilter.Link) (err error) {
	if t.start.colored() || t.stop.colored() {
		if t.drawer, err = draw.New(in.PixelFormat, in.Color); err != nil {
			return err
		}
		t.color = t.drawer.Color(t.colorValue)
	}
	for _, e := range []*extraFrames{&t.start, &t.stop} {
		if e.duration != 0 {
			e.count = avutil.RescaleTime(e.duration, in.FrameRate, avutil.Microseconds.Inverse())
		}
	}
	return nil
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (t *timePad) AcceptsAllSizes() {}

// Close implements [avfilter.Closer].
func (t *timePad) Close() {
	if t.last != nil {
		t.last.Release()
	}
	t.last = nil
}

// send makes an extra frame and sends it.
//
// Parameters:
//   - e: the description of the frames.
//   - source: the frame to use again, if necessary.
func (t *timePad) send(e *extraFrames, source *avutil.Frame) error {
	out := t.context.Outputs[0]
	var frame *avutil.Frame
	if e.clone {
		frame = source.Share()
	} else {
		var err error
		if frame, err = out.NewVideoFrame(); err != nil {
			return err
		}
		t.drawer.Fill(frame, &t.color, 0, 0, frame.Width, frame.Height)
	}
	frame.PTS, frame.Duration = t.pts, avutil.RescaleTime(1, out.FrameRate.Inverse(), out.TimeBase)
	t.pts += frame.Duration
	if e.count > 0 {
		e.count--
	}
	return out.Push(frame)
}

// Activate implements [avfilter.Activator].
func (t *timePad) Activate() error {
	c := t.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if !t.ended {
		if status, pts := in.Status(); status != nil {
			if status != io.EOF || t.stop.count == 0 && t.start.count == 0 {
				// FFmpeg does not add the delay to the time of the end.
				out.Finish(status, pts)
				return nil
			}
			t.ended = true
			t.pts += pts
		}
	}
	if t.start.count > 0 {
		switch {
		case t.start.clone && t.ended:
			out.Finish(io.EOF, 0) // The input has no frame to repeat.
			return nil
		case t.start.clone && in.Queued() > 0 || !t.start.clone && out.Wanted():
			return t.send(&t.start, in.Peek(0))
		}
		return c.ForwardRequest()
	}
	if !t.ended {
		frame := in.Next()
		if frame == nil {
			return c.ForwardRequest()
		}
		if t.stop.clone && t.stop.count != 0 {
			t.Close()
			t.last = frame.Share()
		}
		if frame.PTS != avutil.NoTimestamp {
			frame.PTS += t.pts
		}
		return out.Push(frame)
	}
	if t.stop.count == 0 || t.stop.clone && t.last == nil {
		out.Finish(io.EOF, t.pts)
		return nil
	}
	return t.send(&t.stop, t.last)
}
