// audio resampling
// Copyright (C) 2011-2013 Michael Niedermayer (michaelni@gmx.at)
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

// Ported to Go from libswresample/swresample.c and libavfilter/af_aresample.c in FFmpeg 9.1.

package swresample

import (
	"errors"
	"fmt"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Format describes the audio on one side of a [Context].
type Format struct {
	Sample avutil.SampleFormat
	Rate   int
	Layout avutil.ChannelLayout
}

// Context changes the sample rate, the channels and the sample format of audio frames.
type Context struct {
	out, in  Format
	timeBase avutil.Rational // The time base of the input.
	options  Options
	engine   engine

	// These times are in units of 1/(output rate * input rate) seconds.
	firstPTS int64
	nextPTS  int64
	drop     int // The number of output samples to remove.
}

// engine is the part of a [Context] that changes the samples.
type engine interface {
	// push adds the samples of a frame.
	push(src *avutil.Frame)
	// finish tells the engine that there is no more input. The engine then gives its last samples.
	finish()
	// pull makes a frame from as many samples as possible.
	pull(dst *avutil.Frame)
	// delay returns the length of the samples that are in the engine. The parameter base is the number of
	// units in a second.
	delay(base int64) int64
	// stretch changes the speed. Refer to [filter.stretch]. The error is errNoFilter if the engine has no
	// resampling filter.
	stretch(samples, distance int) error
}

// errNoFilter shows that an engine cannot change the speed.
var errNoFilter = errors.New("the engine has no resampling filter")

// New makes a context.
//
// Parameters:
//   - out, in: the formats of the new frames and of the input.
//   - timeBase: the time base of the input frames. The time base of the new frames is 1/out.Rate.
//   - options: the options.
func New(out, in Format, timeBase avutil.Rational, options Options) (*Context, error) {
	c := &Context{out: out, in: in, timeBase: timeBase, options: options, firstPTS: avutil.NoTimestamp}
	for _, f := range []*Format{&c.out, &c.in} {
		if f.Sample.String() == "none" || f.Rate <= 0 || f.Layout.Channels <= 0 || f.Layout.Channels > maxChannels {
			return nil, fmt.Errorf("audio with sample format %s, %d Hz and %s: %w", f.Sample, f.Rate, f.Layout, avutil.ErrUnsupported)
		}
		if f.Layout.Mask == 0 {
			f.Layout = avutil.DefaultLayout(f.Layout.Channels)
		}
	}
	o := &c.options
	if o.FirstPTS != avutil.NoTimestamp {
		if o.Async == 0 && o.MinCompensation >= math.MaxFloat32/2 {
			o.Async = 1
		}
		c.firstPTS = o.FirstPTS * int64(c.out.Rate)
		c.nextPTS = c.firstPTS
	}
	if o.Async != 0 {
		if o.MinCompensation >= math.MaxFloat32/2 {
			o.MinCompensation = 0.001
		}
		if o.Async > 1.0001 {
			o.MaxSoftCompensation = float32(float64(o.Async) / float64(c.in.Rate))
		}
	}
	return c, c.start()
}

// start makes the engine.
func (c *Context) start() error {
	o := &c.options
	matrix, err := c.matrix()
	if err != nil {
		return err
	}
	resample := c.out.Rate != c.in.Rate || o.ForceResample
	internal := o.InternalFormat.Packed()
	if internal == avutil.SampleNone {
		internal = c.internalFormat(matrix != nil && !onlyCopies(matrix), resample)
	}
	if o.DitherMethod > DitherTriangularHighPass && o.DitherMethod <= noiseShaping || o.DitherMethod > DitherHighShibata {
		return fmt.Errorf("dither method %d: %w", o.DitherMethod, avutil.ErrUnsupported)
	}
	dither := o.DitherMethod != DitherNone && ditherScale(c.out.Sample.Packed(), internal, o) != 0
	if !resample && matrix == nil && !dither {
		converter, err := NewConverter(c.out.Sample, c.in.Sample)
		if err != nil {
			return err
		}
		planes, _ := c.in.Sample.Planes(c.in.Layout.Channels)
		c.engine = &direct{converter: converter, format: c.in, queue: newQueue[byte](planes)}
		return nil
	}
	switch internal {
	case avutil.SampleS16:
		c.engine, err = newPipeline(&int16Arithmetic, c, matrix, resample)
	case avutil.SampleS32:
		c.engine, err = newPipeline(&int32Arithmetic, c, matrix, resample)
	case avutil.SampleFloat:
		c.engine, err = newPipeline(&float32Arithmetic, c, matrix, resample)
	case avutil.SampleDouble:
		c.engine, err = newPipeline(&float64Arithmetic, c, matrix, resample)
	default:
		err = fmt.Errorf("internal sample format %s: %w", internal, avutil.ErrUnsupported)
	}
	return err
}

// matrix returns the gain for each output and input channel. It is nil if the channels do not change.
func (c *Context) matrix() ([][]float64, error) {
	o := &c.options
	if o.Matrix != nil {
		if len(o.Matrix) != c.out.Layout.Channels {
			return nil, errors.New("the matrix does not agree with the output channels")
		}
		for _, row := range o.Matrix {
			if len(row) != c.in.Layout.Channels {
				return nil, errors.New("the matrix does not agree with the input channels")
			}
		}
		return o.Matrix, nil
	}
	if c.out.Layout == c.in.Layout && o.Volume == 1 {
		return nil, nil
	}
	maximum := float64(math.MaxInt32)
	isInteger := func(f avutil.SampleFormat) bool {
		return f != avutil.SampleNone && f.Packed() < avutil.SampleFloat
	}
	if o.MaxValue > 0 {
		maximum = float64(o.MaxValue)
	} else if isInteger(c.out.Sample) || isInteger(o.InternalFormat) {
		maximum = 1
	}
	return buildMatrix(c.out.Layout, c.in.Layout, maximum, o)
}

// internalFormat selects the format for the calculations.
//
// Parameters:
//   - mixing: true if an output channel has more than one input channel, or a gain that is not 1.
//   - resample: true if the resampling filter is necessary.
func (c *Context) internalFormat(mixing, resample bool) avutil.SampleFormat {
	in, out := c.in.Sample, c.out.Sample
	switch {
	case in.Size() <= 2 && out.Size() <= 2 && c.in.Rate == c.out.Rate,
		in.Size()+out.Size() <= 3,
		in.Size() <= 2 && !mixing && !resample:
		return avutil.SampleS16
	case in.Packed() == avutil.SampleS32 && out.Packed() == avutil.SampleS32 && !mixing && !resample:
		return avutil.SampleS32
	case in.Size() <= 4:
		return avutil.SampleFloat
	default:
		return avutil.SampleDouble
	}
}

// Convert converts one frame.
//
// Parameters:
//   - dst: the new frame. Its old contents are lost. It has no samples if more input is necessary.
//   - src: the input, or nil at the end of the input.
func (c *Context) Convert(dst, src *avutil.Frame) error {
	dst.Release()
	pts := c.nextPTS
	if src != nil {
		if src.SampleFormat != c.in.Sample || src.SampleRate != c.in.Rate || src.Layout.Channels != c.in.Layout.Channels {
			return fmt.Errorf("change of the audio format: %w", avutil.ErrUnsupported)
		}
		if pts = avutil.NoTimestamp; src.PTS != avutil.NoTimestamp {
			units := int64(c.timeBase.Num) * int64(c.out.Rate) * int64(c.in.Rate)
			var err error
			if pts, err = c.synchronize(avutil.Rescale(src.PTS, units, int64(c.timeBase.Den), avutil.RoundNearest)); err != nil {
				return err
			}
		}
		c.engine.push(src)
	} else {
		c.engine.finish()
	}
	dst.SampleFormat, dst.SampleRate, dst.Layout = c.out.Sample, c.out.Rate, c.out.Layout
	c.engine.pull(dst)

	timeBase := avutil.Rational{Num: 1, Den: c.out.Rate}
	if c.drop > 0 {
		n := min(c.drop, dst.Samples)
		c.drop -= n
		if n > 0 {
			dst.Trim(n, dst.Samples-n, timeBase)
		}
	}
	c.nextPTS += int64(dst.Samples) * int64(c.in.Rate)
	dst.PTS, dst.Duration = pts, int64(dst.Samples)
	if pts != avutil.NoTimestamp {
		dst.PTS = avutil.Rescale(pts, 1, int64(c.in.Rate), avutil.RoundNearest)
	}
	return nil
}

// synchronize compares the timestamp of the input with the number of samples. If the options permit it, the
// function then adds or removes samples.
//
// Parameters:
//   - pts: the timestamp of the next input frame, in the units of nextPTS.
//
// The result is the timestamp of the next output frame.
func (c *Context) synchronize(pts int64) (int64, error) {
	o := &c.options
	if c.firstPTS == avutil.NoTimestamp {
		c.firstPTS, c.nextPTS = pts, pts
	}
	inRate, outRate := int64(c.in.Rate), int64(c.out.Rate)
	pts -= c.engine.delay(inRate * outRate)
	if o.MinCompensation >= math.MaxFloat32 {
		c.nextPTS = pts
		return pts, nil
	}
	delta := pts - c.nextPTS + int64(c.drop)*inRate
	seconds := float64(delta) / float64(inRate*outRate)
	next := c.nextPTS
	switch {
	case math.Abs(seconds) <= float64(o.MinCompensation):
	case c.nextPTS == c.firstPTS || math.Abs(seconds) > float64(o.MinHardCompensation):
		if delta > 0 {
			c.addSilence(int(delta / outRate))
		} else {
			c.drop += int(-delta / inRate)
		}
	case o.CompensationDuration != 0 && o.MaxSoftCompensation != 0:
		distance := int(float32(c.out.Rate) * o.CompensationDuration)
		maximum := float64(o.MaxSoftCompensation)
		if maximum < 0 {
			maximum /= float64(-c.in.Rate)
		}
		samples := int(min(max(float32(seconds), float32(-maximum)), float32(maximum)) * float32(distance))
		err := c.engine.stretch(samples, distance)
		if errors.Is(err, errNoFilter) {
			o.ForceResample = true
			if err = c.start(); err == nil {
				err = c.engine.stretch(samples, distance)
			}
			if o.FirstPTS == avutil.NoTimestamp {
				c.firstPTS = avutil.NoTimestamp
			}
		}
		if err != nil {
			return 0, err
		}
	}
	return next, nil
}

// addSilence gives silent samples to the engine.
//
// Parameters:
//   - count: the number of input samples in each channel.
func (c *Context) addSilence(count int) {
	const step = 16384
	for ; count > 0; count -= step {
		f := avutil.Frame{SampleFormat: c.in.Sample, Layout: c.in.Layout, Samples: min(count, step)}
		f.AllocateAudio()
		silence := byte(0)
		if c.in.Sample.Size() == 1 {
			silence = 0x80
		}
		for _, plane := range f.Data {
			for i := range plane {
				plane[i] = silence
			}
		}
		c.engine.push(&f)
		f.Release()
	}
}

// samplesDelay returns the length of some samples.
//
// Parameters:
//   - count: the number of samples.
//   - rate: the sample rate.
//   - base: the number of units in a second.
func samplesDelay(count, rate int, base int64) int64 {
	return (int64(count)*base + int64(rate>>1)) / int64(rate)
}

// direct is an engine that changes only the sample format.
type direct struct {
	converter *Converter
	format    Format // The format of the input.
	queue     *queue[byte]
}

func (d *direct) push(src *avutil.Frame) {
	for p, plane := range d.queue.extend(len(src.Data[0])) {
		copy(plane, src.Data[p])
	}
}

func (d *direct) finish() {}

func (d *direct) pull(dst *avutil.Frame) {
	_, step := d.format.Sample.Planes(d.format.Layout.Channels)
	size := d.queue.count()
	src := avutil.Frame{
		SampleFormat: d.format.Sample, SampleRate: d.format.Rate, Layout: d.format.Layout,
		Samples: size / (step * d.format.Sample.Size()),
	}
	for p := range d.queue.data {
		src.Data = append(src.Data, d.queue.channel(p))
	}
	// The formats always agree, so there is no error.
	_ = d.converter.Convert(dst, &src)
	d.queue.discard(size)
}

func (d *direct) delay(base int64) int64 {
	_, step := d.format.Sample.Planes(d.format.Layout.Channels)
	return samplesDelay(d.queue.count()/(step*d.format.Sample.Size()), d.format.Rate, base)
}

func (d *direct) stretch(int, int) error { return errNoFilter }

// pipeline is an engine that can do all changes. T is the type of the samples for the calculations.
//
// The order is: conversion to T, mixing, resampling, dither and conversion to the output format. Mixing goes
// after resampling if this causes fewer channels to resample.
type pipeline[T sample] struct {
	inRate   int
	toT      conversion
	fromT    conversion
	mixer    *channelMixer[T] // These three can be nil.
	filter   *filter[T]
	ditherer *ditherer[T]
	mixFirst bool
	finished bool

	queue                       *queue[T]
	converted, resampled, mixed planes[T]
}

// newPipeline makes a pipeline.
//
// Parameters:
//   - a: the operations for the samples.
//   - c: the context with the formats and the options.
//   - matrix: the gain for each output and input channel, or nil.
//   - resample: true if the resampling filter is necessary.
func newPipeline[T sample](a *arithmetic[T], c *Context, matrix [][]float64, resample bool) (engine, error) {
	inputs, outputs := c.in.Layout.Channels, c.out.Layout.Channels
	p := &pipeline[T]{
		inRate:    c.in.Rate,
		toT:       conversions[formatPair{a.format, c.in.Sample.Packed()}].Best,
		fromT:     conversions[formatPair{c.out.Sample.Packed(), a.format}].Best,
		converted: make(planes[T], inputs), mixed: make(planes[T], outputs),
	}
	var err error
	if resample {
		if p.filter, err = newFilter(a, c.out.Rate, c.in.Rate, &c.options); err != nil {
			return nil, err
		}
	}
	if p.ditherer, err = newDitherer(a, c.out.Sample, c.out.Rate, outputs, &c.options); err != nil {
		return nil, err
	}
	middle := inputs
	if matrix != nil {
		p.mixer = newChannelMixer(a, c.out.Layout, c.in.Layout, matrix)
		if p.ditherer != nil {
			p.ditherer.clip = p.mixer.clip
		}
		p.mixFirst = !(float64(outputs/inputs-1) < float64(float32(c.out.Rate)/float32(c.in.Rate))-1)
		if p.mixFirst {
			middle = outputs
		}
	}
	p.queue, p.resampled = newQueue[T](middle), make(planes[T], middle)
	return p, nil
}

func (p *pipeline[T]) push(src *avutil.Frame) {
	target := p.queue.extend(src.Samples)
	converted := target
	if p.mixFirst {
		converted = p.converted.resize(src.Samples)
	}
	for c := range converted {
		in, step := channel(src, c)
		p.toT(avutil.Bytes(converted[c]), in, 1, step)
	}
	if p.mixFirst {
		p.mixer.apply(target, converted)
	}
}

func (p *pipeline[T]) finish() {
	if p.filter != nil && !p.finished {
		p.queue.mirrorEnd((min(p.queue.count(), p.filter.length) + 1) / 2)
	}
	p.finished = true
}

func (p *pipeline[T]) pull(dst *avutil.Frame) {
	samples := p.resampled
	if p.filter != nil {
		samples.reset()
		p.filter.run(samples, p.queue)
	} else {
		for c := range samples {
			samples[c] = p.queue.channel(c)
		}
		p.queue.discard(p.queue.count())
	}
	count := len(samples[0])
	if p.mixer != nil && !p.mixFirst {
		mixed := p.mixed.resize(count)
		p.mixer.apply(mixed, samples)
		samples = mixed
	}
	if p.ditherer != nil && count > 0 {
		p.ditherer.apply(samples, samples)
	}
	dst.Samples = count
	dst.AllocateAudio()
	for c := range samples {
		out, step := channel(dst, c)
		p.fromT(out, avutil.Bytes(samples[c]), step, 1)
	}
}

func (p *pipeline[T]) delay(base int64) int64 {
	if p.filter == nil {
		return samplesDelay(p.queue.count(), p.inRate, base)
	}
	return p.filter.delay(p.queue.count(), p.inRate, base)
}

func (p *pipeline[T]) stretch(samples, distance int) error {
	if p.filter == nil {
		return errNoFilter
	}
	return p.filter.stretch(samples, distance)
}
