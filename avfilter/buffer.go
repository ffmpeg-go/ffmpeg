// sources and sinks for the frames of a program
// Copyright (c) 2008 Vitor Sessak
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

// Ported to Go from libavfilter/buffersrc.c and libavfilter/buffersink.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"fmt"
	"io"

	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	video := []string{"width", "video_size", "height", "pix_fmt", "sar", "time_base", "frame_rate", "colorspace", "range",
		"alpha_mode", "chroma_location"}
	audio := []string{"time_base", "sample_rate", "sample_fmt", "channel_layout", "channels"}
	Register(&Descriptor{
		Name: "buffer", Description: "Buffer video frames, and make them accessible to the filterchain.",
		Options: video, Aliases: map[string]string{"pixel_aspect": "sar"}, Outputs: VideoPads, New: newVideoSource,
	})
	Register(&Descriptor{
		Name: "abuffer", Description: "Buffer audio frames, and make them accessible to the filterchain.",
		Options: audio, Outputs: AudioPads, New: newAudioSource,
	})
	newSink := func(c *Context, _ *avutil.Options) (Filter, error) { return &Sink{context: c}, nil }
	Register(&Descriptor{
		Name: "buffersink", Description: "Buffer video frames, and make them available to the end of the filter graph.",
		Inputs: VideoPads, New: newSink,
	})
	Register(&Descriptor{
		Name: "abuffersink", Description: "Buffer audio frames, and make them available to the end of the filter graph.",
		Inputs: AudioPads, New: newSink,
	})
}

// Source sends the frames of a program into a graph.
type Source struct {
	context    *Context
	properties Properties
	closed     bool
	lastPTS    int64
	requests   int
}

// AddSource puts a source for the frames of the program in the graph.
//
// Parameters:
//   - name: the name of the filter in messages.
//   - p: the properties of the frames.
func (g *Graph) AddSource(name string, p Properties) (*Source, error) {
	kind := "buffer"
	if p.Type == avutil.MediaAudio {
		kind = "abuffer"
	}
	c, err := g.addFilter(filters.Get(kind), name, func(c *Context) (Filter, error) { return newSource(c, p) })
	if err != nil {
		return nil, err
	}
	return c.filter.(*Source), nil
}

// newSource makes a source.
//
// Parameters:
//   - c: the context.
//   - p: the properties of the frames.
func newSource(c *Context, p Properties) (*Source, error) {
	if p.Type == avutil.MediaAudio {
		if p.SampleFormat == avutil.SampleNone || p.SampleRate <= 0 || p.Layout.Channels <= 0 {
			return nil, errors.New("the sample format, the sample rate or the channel layout is missing")
		}
		if p.TimeBase.Num == 0 {
			p.TimeBase = avutil.Rational{Num: 1, Den: p.SampleRate}
		}
	} else {
		if p.PixelFormat == avutil.PixelNone || p.Width <= 0 || p.Height <= 0 {
			return nil, errors.New("the pixel format or the size is missing")
		}
		if p.TimeBase.Num <= 0 || p.TimeBase.Den <= 0 {
			return nil, fmt.Errorf("the time base %s is not valid", p.TimeBase)
		}
	}
	p.Pool.Retain()
	return &Source{context: c, properties: p}, nil
}

// newVideoSource reads the options of the filter buffer.
func newVideoSource(c *Context, o *avutil.Options) (Filter, error) {
	p := Properties{Type: avutil.MediaVideo}
	size := OptionSize(o, "video_size", [2]int{})
	p.Width, p.Height = o.Int("width", size[0], 0, 1<<31-1), o.Int("height", size[1], 0, 1<<31-1)
	p.PixelFormat = avutil.Option(o, "pix_fmt", avutil.PixelNone, avutil.ParsePixelFormat)
	p.SampleAspect = avutil.Option(o, "sar", avutil.Rational{}, ParseFraction)
	p.TimeBase = avutil.Option(o, "time_base", avutil.Rational{}, ParseFraction)
	p.FrameRate = avutil.Option(o, "frame_rate", avutil.Rational{}, ParseFraction)
	p.Color.Space = avutil.Option(o, "colorspace", avutil.SpaceUnspecified, avutil.ParseColorSpace)
	p.Color.Range = avutil.Option(o, "range", avutil.RangeUnknown, avutil.ParseColorRange)
	p.Color.Alpha = avutil.Option(o, "alpha_mode", avutil.AlphaUnspecified, avutil.ParseAlphaMode)
	p.Color.Location = avutil.Option(o, "chroma_location", avutil.ChromaUnspecified, avutil.ParseChromaLocation)
	return newSource(c, p)
}

// newAudioSource reads the options of the filter abuffer.
func newAudioSource(c *Context, o *avutil.Options) (Filter, error) {
	p := Properties{Type: avutil.MediaAudio}
	p.TimeBase = avutil.Option(o, "time_base", avutil.Rational{}, ParseFraction)
	p.SampleRate = o.Int("sample_rate", 0, 0, 1<<31-1)
	p.SampleFormat = avutil.Option(o, "sample_fmt", avutil.SampleNone, avutil.ParseSampleFormat)
	channels := o.Int("channels", 0, 0, 1<<31-1)
	p.Layout = avutil.Option(o, "channel_layout", avutil.ChannelLayout{Channels: channels}, avutil.ParseLayout)
	if channels != 0 && channels != p.Layout.Channels {
		return nil, fmt.Errorf("the layout %s does not have %d channels", p.Layout, channels)
	}
	return newSource(c, p)
}

// Negotiate implements [Negotiator].
func (s *Source) Negotiate() error {
	p := &s.properties
	if p.Type == avutil.MediaAudio {
		s.context.SetCommon(Formats{SampleFormats: NewList(p.SampleFormat), Rates: NewList(p.SampleRate), Layouts: NewList(p.Layout)})
		return nil
	}
	f := Formats{PixelFormats: NewList(p.PixelFormat)}
	d := p.PixelFormat.Descriptor()
	if d.IsYUV() && d.Flags&avutil.PixelHardware == 0 {
		f.Spaces = NewList(p.Color.Space)
		switch {
		case d.ForcedFullRange():
			f.Ranges = NewList(avutil.RangeFull)
		case p.Color.Range == avutil.RangeUnknown:
			// The graph can use frames with an unknown range as frames with the limited range.
			f.Ranges = NewList(avutil.RangeUnknown, avutil.RangeLimited)
		default:
			f.Ranges = NewList(p.Color.Range)
		}
	}
	if d.HasAlpha() {
		f.Alphas = NewList(p.Color.Alpha)
		if p.Color.Alpha == avutil.AlphaUnspecified {
			f.Alphas = NewList(avutil.AlphaUnspecified, avutil.AlphaStraight)
		}
	}
	if (d.ChromaShiftX != 0 || d.ChromaShiftY != 0) && p.Color.Location != avutil.ChromaUnspecified {
		f.Locations = NewList(p.Color.Location)
	}
	s.context.SetCommon(f)
	return nil
}

// ConfigureOutput implements [OutputConfigurer].
func (s *Source) ConfigureOutput(out *Link) error {
	p := &s.properties
	out.TimeBase, out.FrameRate, out.SampleAspect = p.TimeBase, p.FrameRate, p.SampleAspect
	out.Width, out.Height, out.Pool, out.SideData = p.Width, p.Height, p.Pool, p.SideData
	p.Layout = out.Layout
	return nil
}

// Activate implements [Activator].
func (s *Source) Activate() error {
	out := s.context.Outputs[0]
	switch {
	case !s.closed && out.Closed():
		s.closed = true
		return nil
	case s.closed:
		out.Finish(io.EOF, s.lastPTS)
		return nil
	}
	s.requests++
	return errSourceEmpty
}

// Write sends a frame into the graph. The frame then belongs to the graph.
//
// Parameters:
//   - frame: the frame. Its times are in the time base of the source.
//
// The error is io.EOF if the graph needs no more frames.
func (s *Source) Write(frame *avutil.Frame) error {
	s.requests = 0
	if s.Closed() {
		frame.Release()
		return io.EOF
	}
	s.lastPTS = frame.PTS + frame.Duration
	out := s.context.Outputs[0]
	if out.Type == avutil.MediaAudio && frame.Layout.Mask == 0 && frame.Layout.Channels == s.properties.Layout.Channels {
		frame.Layout = s.properties.Layout
	}
	// The properties of the link replace properties that are not known.
	setIfZero(&frame.Color.Space, out.Color.Space)
	setIfZero(&frame.Color.Range, out.Color.Range)
	setIfZero(&frame.Color.Alpha, out.Color.Alpha)
	setIfZero(&frame.Color.Location, out.Color.Location)
	return out.Push(frame)
}

// setIfZero changes a variable that has its zero value.
func setIfZero[T comparable](dst *T, v T) {
	var zero T
	if *dst == zero {
		*dst = v
	}
}

// Finish tells the graph that no more frames come.
//
// Parameters:
//   - pts: the time of the end, in the time base of the source. If it is avutil.NoTimestamp, the end of the last frame
//     is the end.
func (s *Source) Finish(pts int64) {
	if pts == avutil.NoTimestamp {
		pts = s.lastPTS
	}
	s.closed = true
	s.context.Outputs[0].Finish(io.EOF, pts)
}

// Closed tells if the graph needs no more frames.
func (s *Source) Closed() bool {
	s.closed = s.closed || s.context.Outputs[0].Closed()
	return s.closed
}

// Close implements [Closer].
func (s *Source) Close() {
	s.properties.Pool.Release()
	s.properties.Pool = nil
}

// Context returns the filter in the graph.
func (s *Source) Context() *Context { return s.context }

// Requests returns the number of requests for a frame since the last frame.
func (s *Source) Requests() int { return s.requests }

// Sink gives the frames at the end of a graph to the program.
type Sink struct {
	context *Context
	formats Formats
	pending *avutil.Frame // A frame that the program did not get yet.
}

// AddSink puts a sink in the graph.
//
// Parameters:
//   - name: the name of the filter in messages.
//   - t: the type of the frames.
//   - f: the formats that the program can use. A nil list permits all values.
func (g *Graph) AddSink(name string, t avutil.MediaType, f Formats) (*Sink, error) {
	kind := "buffersink"
	if t == avutil.MediaAudio {
		kind = "abuffersink"
	}
	c, err := g.addFilter(filters.Get(kind), name, func(c *Context) (Filter, error) { return &Sink{context: c, formats: f}, nil })
	if err != nil {
		return nil, err
	}
	return c.filter.(*Sink), nil
}

// Negotiate implements [Negotiator].
func (s *Sink) Negotiate() error {
	s.context.SetCommon(s.formats)
	return nil
}

// Activate implements [Activator]. The frame stays in the queue until the program reads it.
func (s *Sink) Activate() error { return nil }

// AcceptsAllSizes tells the link that the size of the frames can change.
func (s *Sink) AcceptsAllSizes() {}

// Close implements [Closer].
func (s *Sink) Close() {
	if s.pending != nil {
		s.pending.Release()
	}
	s.pending = nil
}

// Context returns the filter in the graph.
func (s *Sink) Context() *Context { return s.context }

// Properties describes the frames. They are ready after [Graph.Configure].
func (s *Sink) Properties() Properties { return s.context.Inputs[0].Properties }

// SetFrameSize sets the number of samples in each audio frame. Only the last frame can be shorter.
//
// Parameters:
//   - samples: the number of samples, or zero for all sizes.
func (s *Sink) SetFrameSize(samples int) {
	in := s.context.Inputs[0]
	in.MinSamples, in.MaxSamples = samples, samples
}

// Poll returns the next frame without work in the graph. The error is [ErrAgain] if there is no frame. The error is
// io.EOF if no more frames come.
func (s *Sink) Poll() (*avutil.Frame, error) {
	if frame := s.pending; frame != nil {
		s.pending = nil
		return frame, nil
	}
	in := s.context.Inputs[0]
	if frame := in.nextSized(); frame != nil {
		return frame, nil
	}
	if status, _ := in.Status(); status != nil {
		return nil, status
	}
	return nil, ErrAgain
}

// Read runs the graph until a frame comes, and returns the frame.
//
// The error is [ErrAgain] if a source needs a frame. It is io.EOF if no more frames come.
func (s *Sink) Read() (*avutil.Frame, error) {
	in, empty := s.context.Inputs[0], false
	for {
		if frame, err := s.Poll(); err != ErrAgain {
			return frame, err
		}
		if !in.wanted {
			in.Request()
			continue
		}
		switch err := s.context.Graph.runOnce(); {
		case err == errSourceEmpty:
			empty = true
		case err == ErrAgain && empty:
			return nil, err
		case err == ErrAgain:
			in.Request()
		case err != nil:
			return nil, err
		}
	}
}

// fill runs the graph until the sink has a frame.
func (s *Sink) fill() error {
	frame, err := s.Read()
	s.pending = frame
	return err
}

// ParseFraction reads a fraction. The numerator can be zero.
//
// Parameters:
//   - s: the text, such as "1/25" or "0".
func ParseFraction(s string) (avutil.Rational, error) {
	if s == "0" || len(s) > 1 && s[:2] == "0/" {
		return avutil.Rational{Den: 1}, nil
	}
	return avutil.ParseRational(s)
}

// OptionSize reads an option that is the size of an image.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
//   - value: the default width and height.
func OptionSize(o *avutil.Options, name string, value [2]int) [2]int {
	return avutil.Option(o, name, value, func(s string) ([2]int, error) {
		w, h, err := avutil.ParseImageSize(s)
		return [2]int{w, h}, err
	})
}
