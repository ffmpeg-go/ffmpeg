// common parts of filters that change samples in place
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

// Ported to Go from libavfilter/generate_wave_table.c in FFmpeg 9.1.

package sound

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// processor changes the samples of frames.
type processor interface {
	// configure prepares the processor for the properties of the input.
	configure(in *avfilter.Link) error
	// process changes a frame. If the timeline disables the filter, the function updates its state only.
	process(frame *avutil.Frame, disabled bool)
}

// heir is a processor that continues with the state of a different one after a command.
type heir interface {
	// inherit takes the state.
	//
	// Parameters:
	//   - previous: a processor with the same type.
	inherit(previous any)
}

// effect is a filter with one input and one output that have the same number of samples.
type effect struct {
	context *avfilter.Context
	kind    *effectKind
	formats []avutil.SampleFormat
	processor
}

// effectKind describes a filter with the type [effect].
type effectKind struct {
	name, description string
	options           []string
	aliases           map[string]string        // Other names of the options.
	commands          func(option string) bool // Refer to [avfilter.Descriptor].
	timeline          avfilter.Timeline
	formats           []avutil.SampleFormat
	selectFormats     func(o *avutil.Options) []avutil.SampleFormat // Replaces formats if it is not nil.
	stereo            bool                                          // The filter accepts stereo sound only.
	rate              int                                           // The filter accepts this sample rate only. The value 0 permits all rates.
	make              func(o *avutil.Options) (processor, error)
	wrap              func(e *effect) avfilter.Filter // Makes a filter with a different schedule. It can be nil.
}

// registerEffects adds filters to the list of filters.
//
// Parameters:
//   - kinds: the filters.
func registerEffects(kinds ...effectKind) {
	for _, kind := range kinds {
		avfilter.Register(&avfilter.Descriptor{
			Name: kind.name, Description: kind.description, Options: kind.options, Aliases: kind.aliases, Commands: kind.commands,
			Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: kind.timeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				p, err := kind.make(o)
				if err != nil {
					return nil, err
				}
				e := &effect{context: c, kind: &kind, formats: kind.formats, processor: p}
				if kind.selectFormats != nil {
					e.formats = kind.selectFormats(o)
				}
				if kind.wrap != nil {
					return kind.wrap(e), nil
				}
				return e, nil
			},
		})
	}
}

// Negotiate implements [avfilter.Negotiator].
func (e *effect) Negotiate() error {
	formats := avfilter.Formats{SampleFormats: avfilter.NewList(e.formats...)}
	if e.kind.stereo {
		formats.Layouts = avfilter.NewList(avutil.Stereo)
	}
	if e.kind.rate > 0 {
		formats.Rates = avfilter.NewList(e.kind.rate)
	}
	e.context.SetCommon(formats)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (e *effect) ConfigureInput(in *avfilter.Link) error { return e.configure(in) }

// part returns the effect of a filter that embeds it.
func (e *effect) part() *effect { return e }

// Succeed implements [avfilter.Successor].
func (e *effect) Succeed(previous avfilter.Filter) {
	if h, ok := e.processor.(heir); ok {
		h.inherit(previous.(interface{ part() *effect }).part().processor)
	}
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *effect) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	e.process(frame, e.context.Disabled)
	return e.context.Outputs[0].Push(frame)
}

// tailEffect is an [effect] that continues for some time after the end of the input.
type tailEffect struct {
	*effect
	tail
}

// withTail makes a tailEffect.
//
// Parameters:
//   - e: the effect. Its processor must have the function remaining, which returns the number of samples after the end of the input.
func withTail(e *effect) avfilter.Filter {
	return &tailEffect{effect: e, tail: tail{context: e.context, next: avutil.NoTimestamp}}
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (t *tailEffect) ConfigureInput(in *avfilter.Link) error {
	err := t.effect.ConfigureInput(in)
	t.length = t.processor.(interface{ remaining() int64 }).remaining()
	return err
}

// Activate implements [avfilter.Activator].
func (t *tailEffect) Activate() error {
	if t.effect.context.StopIfClosed() {
		return nil
	}
	return t.activate(func(frame *avutil.Frame) error {
		t.next = frame.PTS
		t.advance(frame.Samples)
		return t.FilterFrame(nil, frame)
	})
}

// blockEffect is an [effect] that gets the same number of samples in each frame. Only the last frame can be shorter.
type blockEffect struct{ *effect }

// withBlocks makes a blockEffect.
//
// Parameters:
//   - e: the effect. Its processor must have the function block, which returns the number of samples.
func withBlocks(e *effect) avfilter.Filter { return blockEffect{e} }

// Activate implements [avfilter.Activator].
func (b blockEffect) Activate() error {
	c := b.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	size := b.processor.(interface{ block() int }).block()
	if frame := in.NextSamples(size, size); frame != nil {
		return b.FilterFrame(in, frame)
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return c.ForwardRequest()
}

// eachChannel calls a function for the samples of each channel.
//
// Parameters:
//   - frame: the frame.
//   - f: receives the index of the channel, a slice that starts at its first sample, and the distance between two samples.
func eachChannel[T int16 | int32 | float32 | float64](frame *avutil.Frame, f func(c int, samples []T, step int)) {
	views, step := channelViews[T](frame)
	for c, samples := range views {
		f(c, samples, step)
	}
}

// pairProcessor changes the samples of a stereo sound.
type pairProcessor[T float32 | float64] interface {
	configure(in *avfilter.Link) error
	// pair returns the new samples for the two channels. The filter calls it one time for each pair of samples.
	pair(left, right T) (T, T)
}

// stereoEffect is a [processor] for packed stereo sound.
type stereoEffect[T float32 | float64] struct{ pairProcessor[T] }

// process implements [processor].
func (s stereoEffect[T]) process(frame *avutil.Frame, disabled bool) {
	samples := avutil.View[T](frame.Data[0])
	for i := 0; i+1 < len(samples); i += 2 {
		if left, right := s.pair(samples[i], samples[i+1]); !disabled {
			samples[i], samples[i+1] = left, right
		}
	}
}

// inherit implements [heir].
func (s stereoEffect[T]) inherit(previous any) {
	if h, ok := s.pairProcessor.(heir); ok {
		h.inherit(previous.(stereoEffect[T]).pairProcessor)
	}
}

// waveShape is the shape of a slow wave that controls an effect.
type waveShape int

const (
	waveSine waveShape = iota
	waveTriangle
)

// waveShapeNames has the names that the options of filters accept.
var waveShapeNames = map[string]waveShape{
	"sinusoidal": waveSine, "s": waveSine, "triangular": waveTriangle, "t": waveTriangle,
}

// waveTable returns one period of a wave.
//
// Parameters:
//   - shape: the shape.
//   - size: the number of values.
//   - low, high: the limits of the values.
//   - phase: the position in the wave for the first value, in radians.
func waveTable(shape waveShape, size int, low, high, phase float64) []float64 {
	table := make([]float64, size)
	start := int(float64(phase/math.Pi/2*float64(size)) + 0.5)
	for i := range table {
		point := (i + start) % size
		var v float64
		if shape == waveSine {
			v = (libm.Sin(float64(point)/float64(size)*2*math.Pi) + 1) / 2
		} else {
			switch v = float64(point) * 2 / float64(size); 4 * point / size {
			case 0:
				v += 0.5
			case 1, 2:
				v = 1.5 - v
			case 3:
				v -= 1.5
			}
		}
		table[i] = float64(v*(high-low)) + low
	}
	return table
}

// roundTable rounds values that are not negative to the nearest integers.
//
// Parameters:
//   - values: the values.
func roundTable(values []float64) []int {
	out := make([]int, len(values))
	for i, v := range values {
		out[i] = int(v + 0.5)
	}
	return out
}

// position is a position between two samples.
type position struct {
	whole int
	part  float64
}

// splitTable converts numbers to positions.
//
// Parameters:
//   - values: the numbers. They must not be negative.
//   - scale: a factor for the numbers.
func splitTable(values []float64, scale float64) []position {
	out := make([]position, len(values))
	for i, v := range values {
		whole, part := math.Modf(float64(scale * v))
		out[i] = position{int(whole), part}
	}
	return out
}

// wrap returns the position in a ring. The position must be smaller than two times the size.
//
// Parameters:
//   - i: the position.
//   - size: the size of the ring.
func wrap(i, size int) int {
	if i >= size {
		return i - size
	}
	return i
}
