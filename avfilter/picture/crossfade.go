// transition from one video to a different video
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

// Ported to Go from libavfilter/vf_xfade.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"io"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
)

func init() {
	names := map[string]int{"custom": -1}
	for i, name := range transitionNames {
		names[name] = i
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: "xfade", Description: "Cross fade one video with another video.",
		Options: []string{"transition", "duration", "offset", "expr"},
		Inputs:  []avfilter.Pad{{Name: "main", Type: avutil.MediaVideo}, {Name: "xfade", Type: avutil.MediaVideo}},
		Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			x := &crossfade{context: c, duration: o.Duration("duration", 1000000), offset: o.Duration("offset", 0)}
			if x.duration < 0 || x.duration > 60000000 {
				return nil, errors.New("the duration must be from 0 to 60 seconds")
			}
			index, text := o.NamedInt("transition", 0, -1, len(transitionNames)-1, names), o.String("expr", "")
			if index >= 0 {
				x.transition = transitionNames[index]
				return x, nil
			}
			if text == "" {
				return nil, errors.New("the custom transition needs the option expr")
			}
			var err error
			x.expression, err = eval.Parse(text, customVariables, customFunctions()...)
			return x, err
		},
	})
}

// crossfade sends the first video, then a transition, and then the second video.
type crossfade struct {
	context          *avfilter.Context
	transition       string
	expression       *eval.Expression // The custom transition, or nil.
	duration, offset int64            // The options, in microseconds.
	scene            scene
	paint            func(s *scene)

	// These times have the time base of the inputs.
	start  int64 // The start of the transition.
	length int64 // The duration of the transition.
	shift  int64 // The filter adds this to the times of the second video.

	firstEnded bool // The filter sends only the second video.
}

// Negotiate implements [avfilter.Negotiator].
func (x *crossfade) Negotiate() error {
	x.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(
		"yuva444p yuvj444p yuv444p gbrp gbrap gray yuva444p9 gbrp9 yuv444p10 yuva444p10 gbrp10 gbrap10 gray10 " +
			"yuv444p12 yuva444p12 gbrp12 gbrap12 gray12 yuv444p14 gbrp14 yuv444p16 yuva444p16 gbrp16 gbrap16 gray16")...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (x *crossfade) ConfigureOutput(out *avfilter.Link) error {
	first, second := x.context.Inputs[0], x.context.Inputs[1]
	switch {
	case first.Width != second.Width || first.Height != second.Height:
		return errors.New("the inputs must have the same size")
	case first.TimeBase != second.TimeBase:
		return errors.New("the inputs must have the same time base")
	case first.FrameRate.Num == 0 || first.FrameRate.Den == 0:
		return errors.New("the inputs must have a constant frame rate")
	case first.FrameRate != second.FrameRate:
		return errors.New("the inputs must have the same frame rate")
	}
	x.start, x.shift = avutil.NoTimestamp, avutil.NoTimestamp
	x.length = max(avutil.RescaleTime(x.duration, avutil.Microseconds, first.TimeBase), 1)
	x.scene = newScene(first)
	x.scene.expression = x.expression
	if first.PixelFormat.Descriptor().Component[0].Depth > 8 {
		x.paint = findTransition[uint16](x.transition)
	} else {
		x.paint = findTransition[uint8](x.transition)
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (x *crossfade) Activate() error {
	if x.context.StopIfClosed() {
		return nil
	}
	if x.firstEnded {
		return x.forward()
	}
	first, second, out := x.context.Inputs[0], x.context.Inputs[1], x.context.Outputs[0]
	if next := first.Peek(0); next != nil {
		pts := next.PTS
		if x.start == avutil.NoTimestamp {
			x.start = pts + avutil.RescaleTime(x.offset, avutil.Microseconds, first.TimeBase)
		}
		if pts < x.start {
			return out.Push(first.Next())
		}
		if second.Queued() > 0 {
			return x.mix(pts)
		}
		if status, _ := second.Status(); status != nil {
			out.Finish(status, pts)
			return nil
		}
		if out.Wanted() {
			second.Request()
			return nil
		}
	}
	if status, _ := first.Status(); status != nil {
		x.firstEnded = true
		return x.forward()
	}
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	first.Request()
	return nil
}

// mix makes one picture of the transition.
//
// Parameters:
//   - pts: the time of the first video.
func (x *crossfade) mix(pts int64) error {
	first, second, out := x.context.Inputs[0], x.context.Inputs[1], x.context.Outputs[0]
	a, b := first.Next(), second.Next()
	defer a.Release()
	defer b.Release()
	if x.shift == avutil.NoTimestamp {
		x.shift = pts - b.PTS
	}
	if pts-x.start > x.length {
		x.firstEnded = true
		first.CloseWith(io.EOF)
	}
	frame, err := out.NewVideoFrame()
	if err != nil {
		return err
	}
	frame.CopyProperties(a)
	x.scene.progress = min(max(1-float32(pts-x.start)/float32(x.length), 0), 1)
	x.scene.pictures[firstPicture], x.scene.pictures[secondPicture], x.scene.out = a, b, frame
	x.paint(&x.scene)
	return out.Push(frame)
}

// forward sends the frames of the second video.
func (x *crossfade) forward() error {
	in, out := x.context.Inputs[1], x.context.Outputs[0]
	if frame := in.Next(); frame != nil {
		if x.shift == avutil.NoTimestamp {
			x.shift = -frame.PTS
		}
		frame.PTS += x.shift
		return out.Push(frame)
	}
	if status, pts := in.Status(); status != nil {
		if x.shift == avutil.NoTimestamp {
			x.shift = -pts
		}
		out.Finish(status, pts+x.shift)
		return nil
	}
	return x.context.ForwardRequest()
}
