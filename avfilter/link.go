// connections between filters
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/avfilter.c, libavfilter/avfilter.h and libavfilter/framequeue.c in FFmpeg 9.1.

package avfilter

import (
	"errors"
	"fmt"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// linkState tells if the properties of a link are ready.
type linkState int

const (
	linkNew linkState = iota
	linkStarted
	linkReady
)

// Properties describes the frames of a link.
type Properties struct {
	Type     avutil.MediaType
	TimeBase avutil.Rational

	// These properties are for video.
	PixelFormat   avutil.PixelFormat
	Width, Height int
	SampleAspect  avutil.Rational
	FrameRate     avutil.Rational // Zero if the rate is not known or not constant.
	Color         avutil.Color    // The colors, without the primaries and the transfer function.

	// Pool is the origin of the frames if they are in the memory of a device. If the pixel format is not the format of
	// the pool, the frames are mapped frames of the pool.
	Pool *avutil.SurfacePool

	// These properties are for audio.
	SampleFormat avutil.SampleFormat
	SampleRate   int
	Layout       avutil.ChannelLayout

	// SideData is the information from the first frame that a filter needs for its configuration.
	SideData avutil.FrameDataList
}

// Link is a connection between two filters. It has a queue of frames.
//
// The status of a link is nil while frames can come. Then it is io.EOF or a different error. The source sets
// the status at its end of the link. The destination gets it after all frames in the queue.
type Link struct {
	// Properties are ready when the graph calls the configuration functions of the filters.
	Properties
	Src, Dst *Context

	// MinSamples and MaxSamples are the permitted sizes of the audio frames that the destination gets. Zero
	// permits all sizes.
	MinSamples, MaxSamples int

	// These are the numbers of frames that came into the link and that left it.
	FramesIn, FramesOut int64

	// These are the numbers of audio samples that came into the link and that left it.
	SamplesIn, SamplesOut int64

	// From has the formats that the source supports, and To has the formats that the destination supports. They
	// are only for the negotiation.
	From, To Formats

	output, input int // The index of the pads.
	state         linkState
	picked        bool // True if the formats are final.

	queue      []*avutil.Frame
	samples    int   // The number of samples in the queue.
	partial    bool  // The first frame in the queue is the remaining part of a longer frame.
	currentPTS int64 // The time of the last frame that left the queue.

	wanted    bool // The destination needs a frame.
	blocked   bool // The source could not make a frame. A new request has no effect until an input changes.
	statusIn  error
	statusPTS int64
	statusOut error
}

// frameSource returns the first input of the filter before the link, or nil.
func (l *Link) frameSource() *Link {
	if len(l.Src.Inputs) == 0 {
		return nil
	}
	return l.Src.Inputs[0]
}

// configure sets the properties of the link. Each property that the source does not set comes from its first
// input.
func (l *Link) configure() error {
	src, in := l.Src, l.frameSource()
	if in != nil {
		l.SideData = in.SideData // The filter can remove information from it.
	}
	if c, ok := src.filter.(OutputConfigurer); ok {
		if err := c.ConfigureOutput(l); err != nil {
			return fmt.Errorf("configuration of the output of filter %s: %w", src.Name, err)
		}
	} else if len(src.Inputs) != 1 {
		return fmt.Errorf("filter %s does not configure its outputs", src.Name)
	}
	if l.TimeBase == (avutil.Rational{}) && in != nil {
		l.TimeBase = in.TimeBase
	}
	if l.Type == avutil.MediaAudio {
		if l.TimeBase == (avutil.Rational{}) {
			l.TimeBase = avutil.Rational{Num: 1, Den: l.SampleRate}
		}
	} else if err := l.configureVideo(in); err != nil {
		return err
	}
	if c, ok := l.Dst.filter.(InputConfigurer); ok {
		if err := c.ConfigureInput(l); err != nil {
			return fmt.Errorf("configuration of the input of filter %s: %w", l.Dst.Name, err)
		}
	}
	return nil
}

// configureVideo sets the properties of a video link that are not ready.
//
// Parameters:
//   - in: the first input of the source, or nil.
func (l *Link) configureVideo(in *Link) error {
	if in != nil && in.Type == avutil.MediaVideo {
		if l.SampleAspect == (avutil.Rational{}) {
			l.SampleAspect = in.SampleAspect
		}
		if l.FrameRate == (avutil.Rational{}) {
			l.FrameRate = in.FrameRate
		}
		if l.Width == 0 {
			l.Width = in.Width
		}
		if l.Height == 0 {
			l.Height = in.Height
		}
		if !l.Src.Type.Hardware && l.PixelFormat == in.PixelFormat && l.Width == in.Width && l.Height == in.Height {
			l.Pool = in.Pool
		}
	}
	if l.TimeBase == (avutil.Rational{}) {
		l.TimeBase = avutil.Microseconds
	}
	if l.SampleAspect == (avutil.Rational{}) && in == nil {
		l.SampleAspect = avutil.Rational{Num: 1, Den: 1}
	}
	if err := avutil.CheckImageSize(l.Width, l.Height); err != nil {
		return fmt.Errorf("output of filter %s: %w", l.Src.Name, err)
	}
	return nil
}

// Step is the activation of a filter with one input and one output that has no queue of its own.
//
// Parameters:
//   - process: changes a frame. The result is the frame to send. If it is nil, the function continues with the next
//     frame.
//   - end: converts the time of the end of the input to the time base of the output. It can be nil.
func (c *Context) Step(process func(frame *avutil.Frame) (*avutil.Frame, error), end func(pts int64) int64) error {
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	for frame := in.nextSized(); frame != nil; frame = in.nextSized() {
		result, err := process(frame)
		if err != nil {
			return err
		}
		if result != nil {
			return out.Push(result)
		}
		if out.Closed() {
			return nil
		}
	}
	if status, pts := in.Status(); status != nil {
		if end != nil {
			pts = end(pts)
		}
		out.Finish(status, pts)
		return nil
	}
	return c.ForwardRequest()
}

// StopIfClosed closes the inputs of a filter if its outputs get no more frames. The result tells if this occurred. Then the
// filter has no more work.
func (c *Context) StopIfClosed() bool {
	if slices.ContainsFunc(c.Outputs, func(out *Link) bool { return !out.Closed() }) {
		return false
	}
	for _, in := range c.Inputs {
		in.CloseWith(c.Outputs[0].statusIn)
	}
	return true
}

// ForwardRequest asks the inputs for frames if an output needs a frame. The error is [ErrNotReady] if no output needs
// a frame.
func (c *Context) ForwardRequest() error {
	if !slices.ContainsFunc(c.Outputs, (*Link).Wanted) {
		return ErrNotReady
	}
	for _, in := range c.Inputs {
		in.Request()
	}
	return nil
}

// Distribute is the activation of a filter with one input that sends each frame to all outputs.
//
// Parameters:
//   - convert: returns the frame for an output. The input frame stays with the function. If convert is nil, the outputs
//     get copies that share the samples.
func (c *Context) Distribute(convert func(output int, frame *avutil.Frame) (*avutil.Frame, error)) error {
	return c.fanOut(func(frame *avutil.Frame) (sent bool, err error) {
		defer frame.Release()
		for i, out := range c.Outputs {
			if out.Closed() {
				continue
			}
			var converted *avutil.Frame
			if convert == nil {
				converted = frame.Share()
			} else if converted, err = convert(i, frame); err != nil {
				return true, err
			}
			if err := out.Push(converted); err != nil {
				return true, err
			}
		}
		return true, nil
	})
}

// Route is the activation of a filter with one input that sends each frame to only one output.
//
// Parameters:
//   - choose: returns the index of the output. If it is negative, the function removes the frame.
func (c *Context) Route(choose func(frame *avutil.Frame) (output int, err error)) error {
	return c.fanOut(func(frame *avutil.Frame) (sent bool, err error) {
		output, err := choose(frame)
		if err != nil || output < 0 || c.Outputs[output].Closed() {
			frame.Release()
			return false, err
		}
		return true, c.Outputs[output].Push(frame)
	})
}

// fanOut is the activation of a filter with one input and several outputs.
//
// Parameters:
//   - send: sends a frame to the outputs. If the result is false, the function continues with the next frame.
func (c *Context) fanOut(send func(frame *avutil.Frame) (sent bool, err error)) error {
	if c.StopIfClosed() {
		return nil
	}
	in := c.Inputs[0]
	for frame := in.nextSized(); frame != nil; frame = in.nextSized() {
		if sent, err := send(frame); sent || err != nil {
			return err
		}
	}
	if status, pts := in.Status(); status != nil {
		for _, out := range c.Outputs {
			out.Finish(status, pts)
		}
		return nil
	}
	return c.ForwardRequest()
}

// FrameSupplier is a filter that can supply the memory for the frames of its input. Thus the filter before it can write
// directly to the memory of a device.
type FrameSupplier interface {
	// SupplyFrame returns a frame for the input. The result is nil if the usual memory is correct.
	SupplyFrame(in *Link) (*avutil.Frame, error)
}

// NewVideoFrame returns a frame with the pixel format, the size and the properties of the link.
func (l *Link) NewVideoFrame() (f *avutil.Frame, err error) {
	if s, ok := l.Dst.filter.(FrameSupplier); ok {
		f, err = s.SupplyFrame(l)
	}
	if f == nil && err == nil {
		if l.Pool != nil && l.Pool.Format == l.PixelFormat {
			f, err = l.Pool.NewFrame()
		} else {
			f = &avutil.Frame{PixelFormat: l.PixelFormat, Width: l.Width, Height: l.Height}
			err = f.AllocateImage()
		}
	}
	if err != nil {
		return nil, err
	}
	f.Width, f.Height, f.SampleAspect, f.Color, f.PTS = l.Width, l.Height, l.SampleAspect, l.Color, avutil.NoTimestamp
	return f, nil
}

// NewAudioFrame returns a frame with the audio format of the link.
//
// Parameters:
//   - samples: the number of samples in each channel.
func (l *Link) NewAudioFrame(samples int) *avutil.Frame {
	f := &avutil.Frame{
		SampleFormat: l.SampleFormat, SampleRate: l.SampleRate, Layout: l.Layout, Samples: samples,
		PTS: avutil.NoTimestamp,
	}
	f.AllocateAudio()
	return f
}

// Push sends a frame to the destination. The source calls it. The frame then belongs to the link.
func (l *Link) Push(frame *avutil.Frame) error {
	if l.Type == avutil.MediaVideo {
		_, flexible := l.Dst.filter.(interface{ AcceptsAllSizes() })
		if (frame.PixelFormat != l.PixelFormat || frame.Width != l.Width || frame.Height != l.Height) && !flexible {
			frame.Release()
			return errors.New("the size or the format of the frames changed")
		}
	} else {
		if frame.SampleFormat != l.SampleFormat || frame.Layout != l.Layout || frame.SampleRate != l.SampleRate {
			err := fmt.Errorf("the format of the audio changed from %s, %s, %d Hz to %s, %s, %d Hz",
				l.SampleFormat, l.Layout, l.SampleRate, frame.SampleFormat, frame.Layout, frame.SampleRate)
			frame.Release()
			return err
		}
		frame.Duration = avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: frame.SampleRate}, l.TimeBase)
	}
	l.blocked, l.wanted = false, false
	l.FramesIn++
	l.SamplesIn += int64(frame.Samples)
	l.queue = append(l.queue, frame)
	l.samples += frame.Samples
	l.Dst.unblock()
	l.Dst.setReady(300)
	return nil
}

// Finish sets the status at the source end of the link. The source calls it when there are no more frames.
//
// Parameters:
//   - status: io.EOF or a different error.
//   - pts: the time of the end, in the time base of the link.
func (l *Link) Finish(status error, pts int64) {
	if l.statusIn != nil {
		return
	}
	l.statusIn, l.statusPTS = status, pts
	l.wanted, l.blocked = false, false
	l.Dst.unblock()
	l.Dst.setReady(200)
}

// Closed tells if the link gets no more frames. The source uses it.
func (l *Link) Closed() bool { return l.statusIn != nil }

// Wanted tells if the destination needs a frame.
func (l *Link) Wanted() bool { return l.wanted }

// setStatusOut sets the status at the destination end of the link.
//
// Parameters:
//   - status: the new status.
//   - pts: the time of the end, or avutil.NoTimestamp.
func (l *Link) setStatusOut(status error, pts int64) {
	l.statusOut = status
	l.setCurrentPTS(pts)
	l.Dst.unblock()
	l.Src.setReady(200)
}

// setCurrentPTS changes the time of the link.
//
// Parameters:
//   - pts: the time, or avutil.NoTimestamp for no change.
func (l *Link) setCurrentPTS(pts int64) {
	if pts != avutil.NoTimestamp {
		l.currentPTS = pts
	}
}

// Close tells the source that the destination needs no more frames. The destination calls it.
func (l *Link) Close() { l.CloseWith(io.EOF) }

// CloseWith is [Link.Close] with a different status.
func (l *Link) CloseWith(status error) {
	if l.statusOut != nil {
		return
	}
	l.wanted, l.blocked = false, false
	l.setStatusOut(status, avutil.NoTimestamp)
	for _, frame := range l.queue {
		frame.Release()
	}
	l.queue, l.samples = nil, 0
	if l.statusIn == nil {
		l.statusIn = status
	}
}

// Request asks the source for a frame. The destination calls it from its function Activate.
func (l *Link) Request() {
	l.wanted = true
	l.Src.setReady(100)
}

// RequestFrame asks the source for a frame. A filter calls it from its function RequestFrame.
//
// The error is the status of the link. If the queue has frames, the function does nothing.
func (l *Link) RequestFrame() error {
	if l.statusOut != nil {
		return l.statusOut
	}
	if l.statusIn == nil {
		l.Request()
		return nil
	}
	if len(l.queue) == 0 {
		l.setStatusOut(l.statusIn, l.statusPTS)
	}
	return l.statusOut
}

// requestFromFilter asks the source filter to make a frame.
func (l *Link) requestFromFilter() error {
	l.blocked = true // A new frame changes this.
	err := errors.New("the filter cannot make a frame")
	if r, ok := l.Src.filter.(Requester); ok {
		err = r.RequestFrame(l)
	} else if in := l.frameSource(); in != nil {
		err = in.RequestFrame()
	}
	if err != nil && err != ErrAgain && err != l.statusIn {
		l.Finish(err, l.guessEnd(err))
	}
	if err == io.EOF {
		return nil
	}
	return err
}

// guessEnd returns the time of the end for a filter that did not give it.
//
// Parameters:
//   - status: the status of the inputs that are at their end.
func (l *Link) guessEnd(status error) int64 {
	end := int64(math.MaxInt64)
	for _, in := range l.Src.Inputs {
		if in.statusOut == status && in.currentPTS != avutil.NoTimestamp {
			end = min(end, avutil.RescaleTime(in.currentPTS, in.TimeBase, l.TimeBase))
		}
	}
	if end == math.MaxInt64 {
		return avutil.NoTimestamp
	}
	return end
}

// CurrentTime returns the time of the last frame that left the queue, in microseconds. Without a time, the result is
// [avutil.NoTimestamp].
func (l *Link) CurrentTime() int64 {
	return avutil.RescaleTime(l.currentPTS, l.TimeBase, avutil.Microseconds)
}

// ready tells if the queue has a complete frame for the destination.
func (l *Link) ready() bool {
	return len(l.queue) > 0 && (l.samples >= l.MinSamples || l.statusIn != nil)
}

// Queued returns the number of frames in the queue.
func (l *Link) Queued() int { return len(l.queue) }

// QueuedSamples returns the number of audio samples in the queue.
func (l *Link) QueuedSamples() int { return l.samples }

// Peek returns a frame in the queue and keeps it there. The result is nil if the queue is too short.
//
// Parameters:
//   - index: the position in the queue.
func (l *Link) Peek(index int) *avutil.Frame {
	if index >= len(l.queue) {
		return nil
	}
	return l.queue[index]
}

// Next removes the first frame from the queue. The result is nil if the queue is empty. The frame then belongs
// to the caller.
func (l *Link) Next() *avutil.Frame {
	if len(l.queue) == 0 {
		return nil
	}
	frame := l.queue[0]
	l.queue = slices.Delete(l.queue, 0, 1)
	l.samples -= frame.Samples
	l.partial = false
	l.consume(frame)
	return frame
}

// NextSamples removes audio samples from the queue. The result is nil if the queue has too few samples and more
// can come.
//
// Parameters:
//   - least, most: the permitted numbers of samples. The last frame can be shorter.
func (l *Link) NextSamples(least, most int) *avutil.Frame {
	if len(l.queue) == 0 || l.samples < least && l.statusIn == nil {
		return nil
	}
	least = min(least, l.samples)
	if first := l.queue[0]; !l.partial && first.Samples >= least && first.Samples <= most {
		return l.Next()
	}
	// Use full frames if possible.
	count := 0
	for _, frame := range l.queue {
		if count+frame.Samples > most {
			if count < least {
				count = most
			}
			break
		}
		count += frame.Samples
	}
	joined := l.NewAudioFrame(count)
	joined.CopyProperties(l.queue[0])
	joined.Duration = avutil.RescaleTime(int64(count), avutil.Rational{Num: 1, Den: l.SampleRate}, l.TimeBase)
	_, step := l.SampleFormat.Planes(l.Layout.Channels)
	size := step * l.SampleFormat.Size()
	for done := 0; done < count; {
		frame := l.queue[0]
		n := min(frame.Samples, count-done)
		l.partial = n < frame.Samples
		for p := range joined.Data {
			copy(joined.Data[p][done*size:], frame.Data[p][:n*size])
		}
		done += n
		l.samples -= n
		if !l.partial {
			frame.Release()
			l.queue = slices.Delete(l.queue, 0, 1)
		} else {
			frame.Trim(n, frame.Samples-n, l.TimeBase)
		}
	}
	l.consume(joined)
	return joined
}

// consume updates the link after a frame left the queue.
//
// Parameters:
//   - frame: the frame.
func (l *Link) consume(frame *avutil.Frame) {
	l.setCurrentPTS(frame.PTS)
	if l.input == 0 {
		l.Dst.Disabled = !l.enabled(frame)
	}
	l.FramesOut++
	l.SamplesOut += int64(frame.Samples)
}

// Status returns the status at the destination end of the link. It is nil while the queue has frames. The time
// is the time of the end, or of the last frame.
func (l *Link) Status() (status error, pts int64) {
	if len(l.queue) == 0 && l.statusOut == nil && l.statusIn != nil {
		l.statusOut = l.statusIn
		l.setCurrentPTS(l.statusPTS)
	}
	if len(l.queue) > 0 {
		return nil, l.currentPTS
	}
	return l.statusOut, l.currentPTS
}

// nextSized removes the next frame from the queue. The frame has a permitted size. The result is nil if the queue is
// too short.
func (l *Link) nextSized() *avutil.Frame {
	if l.MinSamples > 0 {
		return l.NextSamples(l.MinSamples, l.MaxSamples)
	}
	return l.Next()
}

// filterNext gives the next frame in the queue to the destination filter.
func (l *Link) filterNext() error {
	frame := l.nextSized()
	if frame == nil {
		return ErrNotReady
	}
	l.Dst.unblock()
	// A filter that counts the frames gets the number of the frames before this one.
	l.FramesOut--
	defer func() { l.FramesOut++ }()
	l.Dst.Disabled = !l.enabled(frame)
	f, ok := l.Dst.filter.(FrameFilter)
	var err error
	if !ok || l.Dst.Disabled && l.Dst.Type.Timeline == GenericTimeline {
		err = l.Dst.Outputs[0].Push(frame)
	} else {
		err = f.FilterFrame(l, frame)
	}
	if err != nil && err != l.statusOut {
		if l.statusOut == nil {
			l.setStatusOut(err, avutil.NoTimestamp)
		}
	} else {
		l.Dst.setReady(300) // The queue can have more frames.
	}
	return err
}

// PTSSeconds converts a time of the link to seconds. The result is not a number if the time is not known.
func (l *Link) PTSSeconds(pts int64) float64 {
	if pts == avutil.NoTimestamp {
		return math.NaN()
	}
	return float64(pts) * (float64(l.TimeBase.Num) / float64(l.TimeBase.Den))
}

// TimeText returns the text of a time in seconds. It has a minimum of six digits after the first digit that is not zero, but no zeros at the
// end.
//
// Parameters:
//   - pts: the time.
//   - base: the time base.
func TimeText(pts int64, base avutil.Rational) string {
	if pts == avutil.NoTimestamp {
		return "NOPTS"
	}
	value := float64(base.Num) / float64(base.Den) * float64(pts)
	digits := 6
	if size := math.Abs(value); size > 0 && size < 1 {
		digits = 5 - int(math.Floor(libm.Log10(size)))
	}
	return strings.TrimSuffix(strings.TrimRight(strconv.FormatFloat(value, 'f', digits, 64), "0"), ".")
}

// timeline is the expression of the option enable.
type timeline struct{ expression *eval.Expression }

// newTimeline reads the option enable.
//
// Parameters:
//   - text: the expression.
func newTimeline(text string) (*timeline, error) {
	e, err := eval.Parse(text, []string{"t", "n", "w", "h"})
	return &timeline{e}, err
}

// enabled tells if the destination filter is on for a frame.
//
// Parameters:
//   - frame: the frame.
func (l *Link) enabled(frame *avutil.Frame) bool {
	if l.Dst.enable == nil {
		return true
	}
	v := l.Dst.enable.expression.Eval([]float64{
		l.PTSSeconds(frame.PTS), float64(l.FramesOut), float64(l.Width), float64(l.Height),
	})
	return math.Abs(v) >= 0.5
}
