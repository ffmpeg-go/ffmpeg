// Filter that changes the speed without a change of the pitch
// Copyright (c) 2012 Pavel Koshevoy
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

// Ported to Go from libavfilter/af_atempo.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "atempo", Description: "Adjust audio tempo.", Options: []string{"tempo"},
		Commands: avfilter.AllOptions,
		Inputs:   avfilter.AudioPads, Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &tempo{context: c, factor: o.Float("tempo", 1, 0.5, 100), start: avutil.NoTimestamp}, nil
		},
	})
}

// tempoState is the next step of the filter atempo.
type tempoState int

const (
	tempoLoad   tempoState = iota // Get the samples of a fragment.
	tempoAlign                    // Find the best position of the fragment.
	tempoReload                   // Get the samples at the new position.
	tempoOutput                   // Mix the fragment with the last one.
)

// fragment is a part of the input. Two fragments that are next to each other overlap by one half in the output.
type fragment struct {
	input, output int64 // The position of the first sample in the input and in the output.
	data          []byte
	samples       int       // The number of samples in data.
	mono          []float32 // One channel, with zeros after the samples.
	spectrum      []float32 // The transform of mono.
}

// tempo cuts the input into fragments. It puts them closer together or farther apart, and moves each one a small distance
// to the position where it agrees best with the last fragment.
type tempo struct {
	context *avfilter.Context
	factor  float64
	format  avutil.SampleFormat
	stride  int // The number of bytes of one sample in all channels.
	window  int // The number of samples in a fragment.
	hann    []float32

	history  []byte // The last samples of the input, with a maximum of 3 windows.
	loaded   int64  // The number of input samples that the filter read.
	produced int64  // The number of output samples that the filter made.

	fragments [2]fragment
	count     int // The number of fragments before the present one.
	state     tempoState
	// origin has the positions from which the filter calculates the drift.
	origin struct{ input, output int64 }

	forward, inverse *tx.Transform[float32]
	product          []float32 // The spectrum of the correlation.
	correlation      []float32

	result *avutil.Frame // The next output frame.
	space  []byte        // The part of the result that has no samples yet.
	start  int64         // The time of the first frame.
	sent   int64         // The number of samples in the frames that the filter sent.
}

// Negotiate implements [avfilter.Negotiator].
func (t *tempo) Negotiate() error {
	t.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(
		avutil.SampleU8, avutil.SampleS16, avutil.SampleS32, avutil.SampleFloat, avutil.SampleDouble)})
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (t *tempo) ConfigureInput(in *avfilter.Link) (err error) {
	if in.SampleRate < 48 {
		return errors.New("the sample rate is too low")
	}
	t.format, t.stride = in.SampleFormat, in.SampleFormat.Size()*in.Layout.Channels
	t.window = 1 << bits.Len(uint(in.SampleRate/24-1)) // A power of two, with a length of approximately 1/24 second or more.
	if t.forward, err = tx.New[float32](tx.RDFT, 2*t.window, false, 1, 0); err != nil {
		return err
	}
	if t.inverse, err = tx.New[float32](tx.RDFT, 2*t.window, true, 1, 0); err != nil {
		return err
	}
	size := 2 * (t.window + 1)
	t.product, t.correlation = make([]float32, size), make([]float32, size)
	for i := range t.fragments {
		t.fragments[i] = fragment{
			data: make([]byte, t.window*t.stride), mono: make([]float32, size), spectrum: make([]float32, size),
		}
	}
	// The first half of the first fragment is before the start. Thus it needs no fade.
	t.fragments[0].input, t.fragments[0].output = -int64(t.window/2), -int64(t.window/2)
	t.hann = make([]float32, t.window)
	for i := range t.hann {
		t.hann[i] = float32(0.5 * (1 - math.Cos(2*math.Pi*(float64(i)/float64(t.window-1)))))
	}
	return nil
}

// present returns the fragment that the filter works on.
func (t *tempo) present() *fragment { return &t.fragments[t.count%2] }

// last returns the fragment before the present one.
func (t *tempo) last() *fragment { return &t.fragments[(t.count+1)%2] }

// read moves samples of the input to the history.
//
// Parameters:
//   - src: the samples. The result is the rest of them.
//   - end: the position in the input at which the function stops.
func (t *tempo) read(src []byte, end int64) []byte {
	n := min(int64(len(src)/t.stride), max(end-t.loaded, 0))
	size, limit := int(n)*t.stride, 3*t.window*t.stride
	t.history = append(t.history, src[:size]...)
	if len(t.history) > 4*limit {
		t.history = t.history[:copy(t.history, t.history[len(t.history)-limit:])]
	}
	t.loaded += n
	return src[size:]
}

// load copies samples from the history to the present fragment, and calculates its spectrum. Samples that are too old
// become zeros.
func (t *tempo) load() {
	f := t.present()
	f.samples = int(max(0, min(int64(t.window), t.loaded-f.input)))
	history := t.history[max(0, len(t.history)-3*t.window*t.stride):]
	start := t.loaded - int64(len(history)/t.stride)
	missing := int(min(max(start-f.input, 0), int64(f.samples)))
	if missing < f.samples {
		clear(f.data[:missing*t.stride])
		copy(f.data[missing*t.stride:f.samples*t.stride], history[int(f.input+int64(missing)-start)*t.stride:])
	}

	clear(f.mono)
	samples, channels := f.data[:f.samples*t.stride], t.stride/t.format.Size()
	switch t.format {
	case avutil.SampleU8:
		loudest(f.mono, samples, channels, math.MaxInt8)
	case avutil.SampleS16:
		loudest(f.mono, avutil.View[int16](samples), channels, math.MaxInt16)
	case avutil.SampleS32:
		loudest(f.mono, avutil.View[int32](samples), channels, math.MaxInt32)
	case avutil.SampleFloat:
		loudest(f.mono, avutil.View[float32](samples), channels, 1)
	case avutil.SampleDouble:
		loudest(f.mono, avutil.View[float64](samples), channels, 1)
	}
	t.forward.Real(f.spectrum, f.mono, 1)
}

// packedSample is a sample type of the packed formats that FFmpeg supports in its older filters.
type packedSample interface {
	uint8 | int16 | int32 | float32 | float64
}

// loudest writes the sample of the channel with the largest absolute value.
//
// Parameters:
//   - dst: the output.
//   - src: the samples of all channels.
//   - channels: the number of channels.
//   - limit: larger absolute values are equal to this value.
func loudest[T packedSample](dst []float32, src []T, channels int, limit float32) {
	for i := range len(src) / channels {
		all := src[i*channels:][:channels]
		best := float32(all[0])
		level := min(limit, magnitude(best))
		for _, sample := range all[1:] {
			if v := float32(sample); level < min(limit, magnitude(v)) {
				best, level = v, min(limit, magnitude(v))
			}
		}
		dst[i] = best
	}
}

// advance starts the next fragment.
func (t *tempo) advance() {
	t.count++
	f, last := t.present(), t.last()
	f.input = last.input + int64(t.factor*float64(t.window/2))
	f.output = last.output + int64(t.window/2)
	f.samples = 0
}

// align moves the present fragment to the position where it agrees best with the last one. The result tells if the
// position changed.
func (t *tempo) align() bool {
	f, last := t.present(), t.last()
	half := t.window / 2
	drift := int(float64(float64(last.output-t.origin.output+int64(half))*t.factor) - float64(last.input-t.origin.input+int64(half)))

	// Calculate the correlation as a product of the spectrums.
	a, b, c := tx.ToComplex(last.spectrum), tx.ToComplex(f.spectrum), tx.ToComplex(t.product)
	for i := range c {
		c[i].Re = float32(a[i].Re*b[i].Re) + float32(a[i].Im*b[i].Im)
		c[i].Im = float32(a[i].Im*b[i].Re) - float32(a[i].Re*b[i].Im)
	}
	t.inverse.Real(t.correlation, t.product, 1)

	first := min(max(-drift, 0), t.window)
	end := max(min(t.window-drift, t.window-t.window/16), 0)
	correction, best := -drift, float32(-math.MaxFloat32)
	for i := first; i < end; i++ {
		// The factors prefer a position in the middle that decreases the drift.
		v := t.correlation[i] * float32(float32(float32(drift+i)*float32(i-first))*float32(end-i))
		if v > best {
			best, correction = v, i-half
		}
	}
	f.input -= int64(correction)
	if correction != 0 {
		f.samples = 0
	}
	return correction != 0
}

// overlap mixes the end of the last fragment with the start of the present one. The result tells if the two parts are
// complete in the output.
func (t *tempo) overlap() bool {
	f, last := t.present(), t.last()
	start := max(t.produced, f.output)
	end := min(last.output+int64(last.samples), f.output+int64(f.samples))
	a, b := int(start-last.output), int(start-f.output)
	n := min(int(end-start), len(t.space)/t.stride)
	if n > 0 {
		dst, left, right := t.space[:n*t.stride], last.data[a*t.stride:], f.data[b*t.stride:]
		keep := int(min(max(-f.input, 0), int64(n))) // The fragment starts before the input.
		fadeOut, fadeIn := t.hann[a:], t.hann[b:]
		switch t.format {
		case avutil.SampleU8:
			mixFragments(dst, left, right, fadeOut, fadeIn, n, keep)
		case avutil.SampleS16:
			mixFragments(avutil.View[int16](dst), avutil.View[int16](left), avutil.View[int16](right), fadeOut, fadeIn, n, keep)
		case avutil.SampleS32:
			mixFragments(avutil.View[int32](dst), avutil.View[int32](left), avutil.View[int32](right), fadeOut, fadeIn, n, keep)
		case avutil.SampleFloat:
			mixFragments(avutil.View[float32](dst), avutil.View[float32](left), avutil.View[float32](right), fadeOut, fadeIn, n, keep)
		case avutil.SampleDouble:
			mixFragments(avutil.View[float64](dst), avutil.View[float64](left), avutil.View[float64](right), fadeOut, fadeIn, n, keep)
		}
		t.space = t.space[len(dst):]
		t.produced += int64(n)
	}
	return t.produced == end
}

// mixFragments mixes two fragments.
//
// Parameters:
//   - dst: the output.
//   - a, b: the fragments.
//   - fadeOut, fadeIn: the volume of each fragment.
//   - count: the number of samples in each channel.
//   - keep: the number of samples at the start that are only from the first fragment.
func mixFragments[T packedSample](dst, a, b []T, fadeOut, fadeIn []float32, count, keep int) {
	channels := len(dst) / count
	copy(dst[:keep*channels], a)
	for i := keep; i < count; i++ {
		out, in := fadeOut[i], fadeIn[i]
		for c := i * channels; c < (i+1)*channels; c++ {
			dst[c] = T(float32(float32(a[c])*out) + float32(float32(b[c])*in))
		}
	}
}

// process reads samples and writes to the output frame until one of them is complete.
//
// Parameters:
//   - src: the samples. The result is the rest of them.
func (t *tempo) process(src []byte) []byte {
	for {
		switch t.state {
		case tempoLoad, tempoReload:
			end := t.present().input + int64(t.window)
			if src = t.read(src, end); t.loaded < end {
				return src
			}
			t.load()
			switch {
			case t.state == tempoReload:
				t.state = tempoOutput
			case t.count == 0:
				t.advance() // The alignment needs two fragments.
			default:
				t.state = tempoAlign
			}
		case tempoAlign:
			if t.state = tempoOutput; t.align() {
				t.state = tempoReload
			}
		case tempoOutput:
			if !t.overlap() {
				return src
			}
			t.advance()
			t.state = tempoLoad
		}
	}
}

// flush writes the samples after the end of the input. The result tells if no more samples come.
func (t *tempo) flush() bool {
	f := t.present()
	end := func() int64 { return f.input + int64(f.samples) }
	if t.count == 0 || t.loaded == end() && t.produced == f.output+int64(f.samples) {
		return true
	}
	if end() < t.loaded {
		t.load()
		if t.align() {
			t.load()
		}
	}
	middle := f.output + int64(min(t.window/2, f.samples))
	for t.produced < middle {
		if !t.overlap() {
			return false
		}
	}
	if end() < t.loaded {
		t.advance()
		return false
	}
	// The second half of the last fragment does not overlap.
	start := max(t.produced, middle)
	n := copy(t.space, f.data[int(start-f.output)*t.stride:f.samples*t.stride])
	t.space = t.space[n:]
	t.produced += int64(n / t.stride)
	return t.produced == f.output+int64(f.samples)
}

// prepare makes the output frame if there is none.
//
// Parameters:
//   - samples: the number of samples.
func (t *tempo) prepare(samples int) {
	if t.result == nil {
		t.result = t.context.Outputs[0].NewAudioFrame(samples)
		t.space = t.result.Data[0][:samples*t.stride]
	}
}

// push sends the output frame. The part without samples is not in the frame.
func (t *tempo) push() error {
	out, frame := t.context.Outputs[0], t.result
	t.result = nil
	samples := frame.Samples - len(t.space)/t.stride
	if samples == 0 {
		frame.Release()
		return nil
	}
	frame.Trim(0, samples, avutil.Rational{})
	frame.PTS = t.start + avutil.RescaleTime(t.sent, avutil.Rational{Num: 1, Den: out.SampleRate}, out.TimeBase)
	t.sent += int64(frame.Samples)
	return out.Push(frame)
}

// Succeed implements [avfilter.Successor].
func (t *tempo) Succeed(previous avfilter.Filter) {
	factor := t.factor
	*t = *previous.(*tempo)
	t.factor = factor
	last, half := t.last(), int64(t.window/2)
	t.origin.input, t.origin.output = last.input+half, last.output+half
}

// FilterFrame implements [avfilter.FrameFilter].
func (t *tempo) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	defer frame.Release()
	if t.start == avutil.NoTimestamp {
		t.start = avutil.RescaleTime(frame.PTS, in.TimeBase, t.context.Outputs[0].TimeBase)
	}
	samples := max(1, int(0.5+float64(frame.Samples)/t.factor))
	for src := frame.Data[0][:frame.Samples*t.stride]; len(src) > 0; {
		if t.result == nil {
			t.prepare(samples)
			t.result.CopyProperties(frame)
		}
		if src = t.process(src); len(t.space) == 0 {
			if err := t.push(); err != nil {
				return err
			}
		}
	}
	return nil
}

// RequestFrame implements [avfilter.Requester].
func (t *tempo) RequestFrame(*avfilter.Link) error {
	err := t.context.Inputs[0].RequestFrame()
	if err != io.EOF {
		return err
	}
	for complete := false; !complete; {
		t.prepare(3 * t.window)
		complete = t.flush()
		if err := t.push(); err != nil {
			return err
		}
	}
	return io.EOF
}
