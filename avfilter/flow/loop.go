// filters that repeat frames
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/f_loop.c in FFmpeg 9.1.

package flow

import (
	"io"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	options := []string{"loop", "size", "start", "time"}
	avfilter.Register(&avfilter.Descriptor{
		Name: "loop", Description: "Loop video frames.", Options: options,
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, KeepsSamples: true,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &frameLoop{loop: newLoop(c, o, math.MaxInt16)}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "aloop", Description: "Loop audio samples.", Options: options,
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &sampleLoop{loop: newLoop(c, o, math.MaxInt32)}, nil
		},
	})
}

// loop has the state that is common for the frames and the samples.
type loop struct {
	context   *avfilter.Context
	remaining int // The number of repetitions. A negative number has no end.
	size      int // The number of frames or samples to repeat.
	start     int // The first frame or sample to repeat. A negative number selects the start with the time.
	time      int64
	current   int  // The next frame or sample to send.
	ended     bool // The input has no more frames.
	end       int64
}

// newLoop reads the options.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
//   - limit: the largest number of frames or samples to repeat.
func newLoop(c *avfilter.Context, o *avutil.Options, limit int) loop {
	return loop{
		context: c, remaining: o.Int("loop", 0, -1, math.MaxInt32), size: o.Int("size", 0, 0, limit),
		start: o.Int("start", 0, -1, math.MaxInt64), time: o.Duration("time", math.MaxInt64),
	}
}

// begins tells if a frame is after the start of the section to repeat.
//
// Parameters:
//   - counted: the start is a number, and the frame is after it.
//   - pts: the time of the frame.
func (l *loop) begins(counted bool, pts int64) bool {
	timed := l.time != math.MaxInt64 && pts >= avutil.RescaleTime(l.time, avutil.Microseconds, l.context.Inputs[0].TimeBase)
	return (l.start >= 0 && counted || timed) && l.size > 0 && l.remaining != 0
}

// next moves the position in the section.
//
// Parameters:
//   - count: the number of frames or samples that the filter sent.
//
// The result tells if this was the end of the section.
func (l *loop) next(count int) bool {
	l.current += count
	if l.current < l.size {
		return false
	}
	l.current = 0
	if l.remaining > 0 {
		l.remaining--
	}
	return true
}

// frameLoop is the filter for video.
type frameLoop struct {
	loop
	frames   []*avutil.Frame
	duration int64 // The duration of the frames in the section.
	offset   int64 // The time that the filter adds to the frames.
}

// AcceptsAllSizes tells the link that the size of the frames can change.
func (l *frameLoop) AcceptsAllSizes() {}

// Close implements [avfilter.Closer].
func (l *frameLoop) Close() {
	for _, frame := range l.frames {
		frame.Release()
	}
	l.frames = nil
}

// Activate implements [avfilter.Activator].
func (l *frameLoop) Activate() error {
	c := l.context
	if c.StopIfClosed() {
		l.Close()
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	complete := l.size > 0 && l.remaining != 0 && len(l.frames) >= l.size
	if !l.ended && !complete {
		if frame := in.Next(); frame != nil {
			return l.filter(in, out, frame)
		}
	}
	if !l.ended {
		if status, pts := in.Status(); status != nil {
			l.ended, l.end, l.size = true, pts, len(l.frames)
		}
	}
	switch {
	case l.ended && (l.remaining == 0 || l.size == 0):
		out.Finish(io.EOF, l.end+l.offset)
		l.Close()
		return nil
	case l.ended || complete:
		return l.repeat(out)
	}
	return c.ForwardRequest()
}

// filter sends a frame of the input to the output, and keeps it if it is in the section.
//
// Parameters:
//   - in, out: the links.
//   - frame: the frame.
func (l *frameLoop) filter(in, out *avfilter.Link, frame *avutil.Frame) error {
	if !l.begins(in.FramesOut >= int64(l.start), frame.PTS) {
		frame.PTS = shift(frame.PTS, l.offset-l.duration)
		return out.Push(frame)
	}
	l.frames = append(l.frames, frame.Share())
	if frame.Duration != 0 {
		l.duration += frame.Duration
	} else {
		l.duration += avutil.RescaleTime(1, out.FrameRate.Inverse(), out.TimeBase)
	}
	l.offset = l.duration
	return out.Push(frame)
}

// repeat sends the next frame of the section.
//
// Parameters:
//   - out: the output.
func (l *frameLoop) repeat(out *avfilter.Link) error {
	frame := l.frames[l.current].Share()
	frame.PTS = shift(frame.PTS, l.offset)
	if l.next(1) {
		l.offset += l.duration
		if l.remaining == 0 {
			l.Close()
		}
	}
	return out.Push(frame)
}

// shift adds a duration to a time that can be unknown.
//
// Parameters:
//   - pts: the time, or avutil.NoTimestamp.
//   - duration: the duration.
func shift(pts, duration int64) int64 {
	if pts == avutil.NoTimestamp {
		return pts
	}
	return pts + duration
}

// samples is a queue of audio samples.
type samples struct {
	planes [][]byte
	count  int
	size   int // The number of bytes of one sample in one plane.
}

// add copies the samples of a frame to the queue.
//
// Parameters:
//   - frame: the frame.
//   - first, end: the samples.
func (s *samples) add(frame *avutil.Frame, first, end int) {
	if s.planes == nil {
		_, step := frame.SampleFormat.Planes(frame.Layout.Channels)
		s.planes, s.size = make([][]byte, len(frame.Data)), step*frame.SampleFormat.Size()
	}
	if first >= end {
		return
	}
	for p, data := range frame.Data {
		s.planes[p] = append(s.planes[p], data[first*s.size:end*s.size]...)
	}
	s.count += end - first
}

// frame returns a new frame with samples of the queue.
//
// Parameters:
//   - out: the link for the frame.
//   - first, count: the samples.
func (s *samples) frame(out *avfilter.Link, first, count int) *avutil.Frame {
	frame := out.NewAudioFrame(count)
	for p, data := range frame.Data {
		copy(data[:count*s.size], s.planes[p][first*s.size:])
	}
	return frame
}

// loopPacket is the largest number of samples in a frame that the filter aloop makes.
const loopPacket = 1024

// sampleLoop is the filter for audio.
type sampleLoop struct {
	loop
	section   samples
	left      samples // The samples of the last frame that are after the section.
	collected int     // The number of samples in the section.
	ignored   int     // The number of samples before the section.
	consumed  int     // The number of samples from the input.
	pts       int64
}

// Activate implements [avfilter.Activator].
func (l *sampleLoop) Activate() error {
	c := l.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	for {
		if frame := l.repeat(out); frame != nil {
			return out.Push(frame)
		}
		if frame := in.Next(); frame != nil {
			l.filter(in, frame)
			return out.Push(frame)
		}
		status, pts := in.Status()
		if status == nil {
			return c.ForwardRequest()
		}
		if status != io.EOF || l.ended {
			out.Finish(status, pts)
			return nil
		}
		l.ended, l.size = true, l.collected // The section is shorter than the user expected.
	}
}

// send gives a time to samples and moves the time.
//
// Parameters:
//   - frame: the samples.
func (l *sampleLoop) send(frame *avutil.Frame) *avutil.Frame {
	frame.PTS = l.pts
	l.advance(frame.Samples)
	return frame
}

// advance moves the time.
//
// Parameters:
//   - count: the number of samples.
func (l *sampleLoop) advance(count int) {
	out := l.context.Outputs[0]
	l.pts += avutil.RescaleTime(int64(count), avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
}

// repeat returns the next samples of the section, or the samples after it. The result is nil if the filter needs input.
//
// Parameters:
//   - out: the output.
func (l *sampleLoop) repeat(out *avfilter.Link) *avutil.Frame {
	if l.remaining == 0 {
		if l.left.count == 0 {
			return nil
		}
		frame := l.left.frame(out, 0, l.left.count)
		l.left = samples{}
		return l.send(frame)
	}
	if l.size <= 0 || l.collected < l.size {
		return nil
	}
	frame := l.send(l.section.frame(out, l.current, min(loopPacket, l.collected-l.current)))
	l.next(frame.Samples)
	return frame
}

// filter changes the time of a frame, and keeps the samples that are in the section.
//
// Parameters:
//   - in: the input.
//   - frame: the frame. The function removes the samples that are after the section.
func (l *sampleLoop) filter(in *avfilter.Link, frame *avutil.Frame) {
	l.consumed += frame.Samples
	if !l.begins(l.ignored+frame.Samples > l.start, frame.PTS) {
		l.ignored += frame.Samples
		l.send(frame)
		return
	}
	count := min(frame.Samples, l.size-l.collected)
	if l.start < 0 {
		l.start = l.consumed - count
	}
	first := 0
	if l.collected == 0 {
		first = max(0, l.start-l.ignored)
		l.pts = frame.PTS
		l.advance(l.start - l.ignored)
	}
	l.section.add(frame, first, count)
	l.collected += count - first
	if l.collected == l.size && frame.Samples > count {
		l.left.add(frame, count, frame.Samples)
	}
	l.advance(count)
	frame.Trim(0, count, in.TimeBase)
}
