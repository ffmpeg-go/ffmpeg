// filters for headphones
// Copyright (c) 2011 Mina Nagy Zaki
// Copyright (c) 2000 Edward Beingessner And Sundry Contributors.
// Copyright (c) 2017 Paul B Mahol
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

// Ported to Go from libavfilter/af_earwax.c and libavfilter/af_crossfeed.c in FFmpeg 9.1.

//
// The filter earwax: This source code is freely redistributable and may be used for any purpose.
// This copyright notice must be maintained.  Edward Beingessner And Sundry
// Contributors are not responsible for the consequences of using this
// software.

package sound

import (
	"io"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerEffects(
		effectKind{
			name: "earwax", description: "Widen the stereo image.", formats: []avutil.SampleFormat{avutil.SampleS16Planar},
			stereo: true, rate: 44100, make: func(*avutil.Options) (processor, error) { return &earwax{}, nil },
		},
		effectKind{
			name: "crossfeed", description: "Apply headphone crossfeed filter.",
			commands: avfilter.Except("block_size"),
			options:  []string{"strength", "range", "slope", "level_in", "level_out", "block_size"},
			timeline: avfilter.InternalTimeline, formats: []avutil.SampleFormat{avutil.SampleDouble}, stereo: true,
			make: func(o *avutil.Options) (processor, error) {
				return stereoEffect[float64]{&crossfeed{
					strength: o.Float("strength", 0.2, 0, 1), width: o.Float("range", 0.5, 0, 1), slope: o.Float("slope", 0.5, 0.01, 1),
					levelIn: o.Float("level_in", 0.9, 0, 1), levelOut: o.Float("level_out", 1, 0, 1), block: o.Int("block_size", 0, 0, 32768),
				}}, nil
			},
			wrap: func(e *effect) avfilter.Filter {
				if c := e.processor.(stereoEffect[float64]).pairProcessor.(*crossfeed); c.block > 0 {
					return &blockCrossfeed{effect: e, crossfeed: c}
				}
				return e
			},
		},
	)
}

// earwaxSize is the number of samples that have an effect on a sample.
const earwaxSize = 32

// earwaxNear and earwaxFar are the filters for a sound at 30 degrees, for the near ear and for the far ear.
var (
	earwaxNear = [earwaxSize]int16{
		-6, -11, -5, 3, 5, 0, 1, 3, -1, -3, -5, 1, -7, -29, -3, 4, 7, 23, 0, -6, -5, -18, 7, -10, 22, -2, 9, -12, -6, -11, -5, 0,
	}
	earwaxFar = [earwaxSize]int16{
		4, 4, -1, 3, -2, -5, 9, 6, -4, -5, -2, -7, 6, 30, 12, -11, -3, -20, 2, 1, -14, 15, 6, 15, -14, -7, -4, 6, 6, 0, 0, 4,
	}
)

// earwax moves the sound of headphones to the front of the listener.
type earwax struct {
	last [2][]int16 // The last samples of each channel, and then the samples of the frame.
}

// configure implements [processor].
func (e *earwax) configure(*avfilter.Link) error {
	for i := range e.last {
		e.last[i] = make([]int16, earwaxSize)
	}
	return nil
}

// process implements [processor].
func (e *earwax) process(frame *avutil.Frame, _ bool) {
	for c := range e.last {
		kept := copy(e.last[c], e.last[c][len(e.last[c])-earwaxSize:])
		e.last[c] = append(e.last[c][:kept], avutil.View[int16](frame.Data[c])[:frame.Samples]...)
	}
	for c := range e.last {
		earwaxRow.Best(avutil.View[int16](frame.Data[c])[:frame.Samples], e.last[c], e.last[1-c])
	}
}

// earwaxRow is the slow part of the filter earwax.
var earwaxRow = kernel.New(earwaxRowPlain)

// earwaxRowPlain calculates the samples for one ear.
//
// Parameters:
//   - out: receives the samples.
//   - near, far: the samples of the two channels. They have earwaxSize more samples than the output.
func earwaxRowPlain(out, near, far []int16) {
	for i := range out {
		first, second := int32(0), int32(0)
		for j, v := range near[i:][:earwaxSize] {
			first += int32(v) * int32(earwaxNear[j])
			second += int32(far[i+j]) * int32(earwaxFar[j])
		}
		out[i] = int16(saturate16(saturate16(first>>7) + saturate16(second>>7)))
	}
}

// saturate16 limits a value to 16 bits.
//
// Parameters:
//   - v: the value.
func saturate16(v int32) int32 { return min(max(v, math.MinInt16), math.MaxInt16) }

// crossfeed decreases the difference between the channels at high frequencies.
type crossfeed struct {
	strength, width, slope float64
	levelIn, levelOut      float64
	block                  int // The number of samples in a block. The value 0 disables the blocks.
	filter                 biquadCoefficients
	state                  biquadState
}

// configure implements [pairProcessor]. It calculates a filter with a shelf.
func (c *crossfeed) configure(in *avfilter.Link) error {
	gain := libm.Exp10(c.strength * -30 / 40)
	angle := 2 * math.Pi * (1 - c.width) * 2100 / float64(in.SampleRate)
	alpha := libm.Sin(angle) / 2 * math.Sqrt(float64((gain+1/gain)*(1/c.slope-1))+2)
	cosine, side := libm.Cos(angle), float64(2*math.Sqrt(gain)*alpha)
	c.filter.a = [3]float64{
		(gain + 1) + float64((gain-1)*cosine) + side, -2 * ((gain - 1) + float64((gain+1)*cosine)), (gain + 1) + float64((gain-1)*cosine) - side,
	}
	c.filter.b = [3]float64{
		gain * ((gain + 1) - float64((gain-1)*cosine) + side), 2 * gain * ((gain - 1) - float64((gain+1)*cosine)),
		gain * ((gain + 1) - float64((gain-1)*cosine) - side),
	}
	for i := range 3 {
		c.filter.b[i] /= c.filter.a[0]
	}
	c.filter.a[1] /= c.filter.a[0]
	c.filter.a[2] /= c.filter.a[0]
	return nil
}

// split returns the middle signal and the side signal.
//
// Parameters:
//   - left, right: the samples.
func (c *crossfeed) split(left, right float64) (middle, side float64) {
	return float64((left + right) * c.levelIn * 0.5), float64((left - right) * c.levelIn * 0.5)
}

// join returns the samples of the two channels.
//
// Parameters:
//   - middle, side: the signals.
func (c *crossfeed) join(middle, side float64) (left, right float64) {
	return (middle + side) * c.levelOut, (middle - side) * c.levelOut
}

// inherit implements [heir].
func (c *crossfeed) inherit(previous any) {
	c.state = previous.(*crossfeed).state
}

// pair implements [pairProcessor].
func (c *crossfeed) pair(left, right float64) (float64, float64) {
	middle, side := c.split(left, right)
	a, b := &c.filter.a, &c.filter.b
	result := float64(side*b[0]) + c.state[0]
	c.state[0] = float64(b[1]*side) + c.state[1] - float64(a[1]*result)
	c.state[1] = float64(b[2]*side) - float64(a[2]*result)
	return c.join(middle, result)
}

// blockCrossfeed is a version of [crossfeed] that does not change the phase. It applies the filter to blocks in the two directions.
type blockCrossfeed struct {
	*effect
	crossfeed *crossfeed
	held      *avutil.Frame // The filter needs the next block before it can send this block.
	disabled  bool          // The timeline disables the filter for the held block.
	side      []float64     // The side signal of the held block and of the next block.
	filtered  []float64     // The filtered side signal of these blocks.
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (b *blockCrossfeed) ConfigureInput(in *avfilter.Link) error {
	b.side, b.filtered = make([]float64, 2*b.crossfeed.block), make([]float64, 2*b.crossfeed.block)
	return b.effect.ConfigureInput(in)
}

// Succeed implements [avfilter.Successor].
func (b *blockCrossfeed) Succeed(previous avfilter.Filter) {
	old := previous.(*blockCrossfeed)
	b.effect.Succeed(old)
	b.held, b.disabled, b.side, b.filtered = old.held, old.disabled, old.side, old.filtered
}

// Close implements [avfilter.Closer].
func (b *blockCrossfeed) Close() {
	if b.held != nil {
		b.held.Release()
	}
}

// Activate implements [avfilter.Activator].
func (b *blockCrossfeed) Activate() error {
	c := b.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if frame := in.NextSamples(b.crossfeed.block, b.crossfeed.block); frame != nil {
		c.SetReady() // The queue can have more samples.
		return b.exchange(frame)
	}
	if status, pts := in.Status(); status != nil {
		var err error
		if status == io.EOF {
			err = b.exchange(nil)
		}
		out.Finish(status, pts)
		return err
	}
	return c.ForwardRequest()
}

// exchange sends the held block and holds the next block.
//
// Parameters:
//   - next: the next block. It is nil after the end of the input.
func (b *blockCrossfeed) exchange(next *avutil.Frame) error {
	size := b.crossfeed.block
	if next != nil {
		copy(b.side, b.side[size:])
		clear(b.side[size:])
		samples := avutil.View[float64](next.Data[0])
		for i := range next.Samples {
			_, b.side[size+i] = b.crossfeed.split(samples[2*i], samples[2*i+1])
		}
		b.filterSide()
	} else {
		copy(b.filtered, b.filtered[size:]) // The last filter operation included the last block.
	}
	held, disabled := b.held, b.disabled
	b.held, b.disabled = next, b.context.Disabled
	if held == nil {
		return nil
	}
	if !disabled {
		if err := held.MakeWritable(); err != nil {
			held.Release()
			return err
		}
		samples := avutil.View[float64](held.Data[0])
		for i := range held.Samples {
			middle, _ := b.crossfeed.split(samples[2*i], samples[2*i+1])
			samples[2*i], samples[2*i+1] = b.crossfeed.join(middle, b.filtered[i])
		}
	}
	return b.context.Outputs[0].Push(held)
}

// filterSide filters the side signal of the held block and of the next block.
func (b *blockCrossfeed) filterSide() {
	size, filter, result := b.crossfeed.block, &b.crossfeed.filter, b.filtered
	transposedForm2(filter.a, filter.b, (*[4]float64)(&b.crossfeed.state), b.side[:size], result[:size])
	state := b.crossfeed.state // The next call filters the second block again.
	transposedForm2(filter.a, filter.b, (*[4]float64)(&state), b.side[size:], result[size:])
	slices.Reverse(result)
	state = biquadState{}
	transposedForm2(filter.a, filter.b, (*[4]float64)(&state), result, result)
	slices.Reverse(result)
}
