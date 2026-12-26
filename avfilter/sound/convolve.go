// the filter afir, which applies an impulse response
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

// Ported to Go from libavfilter/af_afir.c and libavfilter/afir_template.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "afir", Description: "Apply Finite Impulse Response filter with supplied coefficients in additional stream(s).",
		Options: []string{
			"dry", "wet", "length", "gtype", "irnorm", "irlink", "irgain", "irfmt", "maxir", "response", "channel", "size", "rate", "minp", "maxp",
			"nbirs", "ir", "precision", "irload",
		},
		Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			// FFmpeg accepts the options gtype, response, channel, size and rate, but they have no effect.
			f := &impulseFilter{
				context: c, dry: single(o, "dry", 1, 0, 10), wet: single(o, "wet", 1, 0, 10), length: single(o, "length", 1, 0, 1),
				norm: single(o, "irnorm", 1, -1, 2), gain: single(o, "irgain", 1, 0, 1), linked: o.Bool("irlink", true),
				mono:    o.NamedInt("irfmt", 1, 0, 1, map[string]int{"mono": 0, "input": 1}) == 0,
				seconds: single(o, "maxir", 30, 0.1, 60), formats: precisionFormats(o),
				onlySelected: o.NamedInt("irload", 0, 0, 1, map[string]int{"init": 0, "access": 1}) == 1,
			}
			f.least = powerBelow(o.Int("minp", 8192, 1, 65536))
			f.most = max(powerBelow(o.Int("maxp", 8192, 8, 65536)), f.least)
			responses := o.Int("nbirs", 1, 1, 32)
			f.selected = min(o.Int("ir", 0, 0, 31), responses-1)
			c.SetInputs(append([]avfilter.Pad{{Name: "main", Type: avutil.MediaAudio}}, avfilter.NumberedPads("ir", avutil.MediaAudio, responses)...))
			return f, nil
		},
	})
}

// powerBelow returns the largest power of two that is not larger than a number.
//
// Parameters:
//   - n: the number. It must be larger than 0.
func powerBelow(n int) int { return 1 << (bits.Len(uint(n)) - 1) }

// impulseFilter applies an impulse response, which is the sound of a different input, to a sound.
type impulseFilter struct {
	context      *avfilter.Context
	formats      []avutil.SampleFormat
	dry, wet     float32  // The factors for the input and the output.
	length       float32  // The part of the impulse response that has an effect.
	norm         float32  // The norm for the automatic gain. A negative number stops the automatic gain.
	gain         float32  // The factor for the impulse response.
	linked       bool     // Use the same automatic gain for all channels.
	mono         bool     // The impulse responses have one channel.
	seconds      float32  // The maximum duration of an impulse response.
	least, most  int      // The limits for the size of a partition.
	selected     int      // The index of the impulse response.
	onlySelected bool     // Read the selected impulse response only.
	received     [32]bool // The impulse responses that are complete.
	loaded       bool
	stopped      bool // The timeline disabled the filter for the last frame.
	response     convolver
}

// convolver applies an impulse response to a sound.
type convolver interface {
	// load reads the impulse response. If it has one channel, all channels of the sound use it.
	load(f *impulseFilter, response *avutil.Frame) error
	// filter calculates the output for a frame.
	filter(out, in *avutil.Frame, mode convolutionMode)
}

// convolutionMode tells how the timeline changes the output.
type convolutionMode int

const (
	convolutionOn    convolutionMode = iota
	convolutionOff                   // Copy the input.
	convolutionStart                 // Change from the input to the filtered sound in each block.
	convolutionStop                  // Change from the filtered sound to the input in each block.
)

// Negotiate implements [avfilter.Negotiator].
func (f *impulseFilter) Negotiate() error {
	if f.mono {
		for _, in := range f.context.Inputs[1:] {
			in.To.Layouts = avfilter.NewList(avutil.DefaultLayout(1))
		}
	}
	f.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(f.formats...)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (f *impulseFilter) ConfigureOutput(out *avfilter.Link) error {
	if out.SampleFormat == avutil.SampleDoublePlanar {
		f.response = newPartitions[float64](f, out.Layout.Channels)
	} else {
		f.response = newPartitions[float32](f, out.Layout.Channels)
	}
	return nil
}

// Activate implements [avfilter.Activator].
func (f *impulseFilter) Activate() error {
	c := f.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if !f.loaded {
		if ready, err := f.loadResponse(); !ready || err != nil {
			return err
		}
	}
	size := max(f.least, in.QueuedSamples()/f.least*f.least)
	if frame := in.NextSamples(size, size); frame != nil {
		return f.filterFrame(frame)
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return c.ForwardRequest()
}

// loadResponse reads the impulse responses when they are complete. If they are not, the function asks for more samples and returns false.
func (f *impulseFilter) loadResponse() (ready bool, err error) {
	out := f.context.Outputs[0]
	for i, in := range f.context.Inputs[1:] {
		if f.onlySelected && i != f.selected {
			continue
		}
		if f.received[i] {
			continue
		}
		response, err := completeSound(in, int(f.seconds*float32(out.SampleRate)))
		if response == nil || err != nil {
			return false, err
		}
		if f.received[i] = true; i == f.selected {
			err = f.response.load(f, response)
		}
		if response.Release(); err != nil {
			return false, err
		}
	}
	f.loaded = true
	return true, nil
}

// completeSound reads all samples of an input. If the input has not reached its end, the function asks for more samples and returns nil.
//
// Parameters:
//   - in: the input.
//   - limit: the maximum number of samples.
func completeSound(in *avfilter.Link, limit int) (*avutil.Frame, error) {
	samples := in.QueuedSamples()
	if samples > limit {
		return nil, fmt.Errorf("the impulse response is longer than %d samples", limit)
	}
	// This request for one more sample gives a frame only at the end of the input.
	if frame := in.NextSamples(samples+1, samples+1); frame != nil {
		return frame, nil
	}
	if status, _ := in.Status(); status != nil {
		return nil, errors.New("the impulse response has no samples")
	}
	in.Request()
	return nil, nil
}

// filterFrame filters a frame of the sound.
//
// Parameters:
//   - frame: the frame. It then belongs to the function.
func (f *impulseFilter) filterFrame(frame *avutil.Frame) error {
	defer frame.Release()
	out := f.context.Outputs[0].NewAudioFrame(frame.Samples)
	out.CopyProperties(frame)
	mode := convolutionOn
	switch disabled := f.context.Disabled; {
	case disabled && f.stopped:
		mode = convolutionOff
	case disabled:
		mode = convolutionStop
	case f.stopped:
		mode = convolutionStart
	}
	f.stopped = f.context.Disabled
	f.response.filter(out, frame, mode)
	return f.context.Outputs[0].Push(out)
}

// partitions is a [convolver] that divides the impulse response into parts. Short parts give a short delay, and long parts need less
// time. Refer to "Efficient convolution without input/output delay" by W. G. Gardner.
type partitions[F real] struct {
	block    int // The number of samples in a step.
	dry, wet F
	groups   []partitionGroup[F]
	channels [][]groupState[F]
	faded    []F // The filtered sound for a step that changes from or to the input.
	samples  []F // A part of the sound before or after a transform.
	sum      []tx.Complex[F]
}

// partitionGroup is a list of parts of the impulse response with the same size.
type partitionGroup[F real] struct {
	size, count      int
	offset           int              // The position of the first part in the impulse response.
	whole            *tx.Transform[F] // The transform for the impulse response, without a scale.
	forward, inverse *tx.Transform[F]
}

// groupState has the state of a channel for a [partitionGroup].
type groupState[F real] struct {
	coefficients [][]tx.Complex[F] // The spectra of the parts of the impulse response.
	spectra      [][]tx.Complex[F] // A ring with the spectra of the last blocks of the sound.
	next         int               // The index of the oldest spectrum, which the next spectrum replaces.
	input        []F               // The last samples of the sound. They are the delay for the offset of the group.
	output       []F               // The result for the last block.
	rest         []F               // The second half of the last result, which is a part of the next result.
	position     int               // The number of samples of the output that the filter used.
}

// newPartitions makes the convolver.
//
// Parameters:
//   - f: the filter.
//   - channels: the number of channels.
func newPartitions[F real](f *impulseFilter, channels int) *partitions[F] {
	return &partitions[F]{
		block: f.least, dry: F(f.dry), wet: F(f.wet), channels: make([][]groupState[F], channels), faded: make([]F, f.least),
		samples: make([]F, 2*f.most), sum: make([]tx.Complex[F], f.most+1),
	}
}

// load implements [convolver].
func (p *partitions[F]) load(f *impulseFilter, response *avutil.Frame) error {
	if err := p.divide(f, response.Samples); err != nil {
		return err
	}
	views, _ := channelViews[F](response)
	gains, least := make([]F, len(p.channels)), F(math.Inf(1))
	for i := range gains {
		gains[i] = responseGain(views[min(i, len(views)-1)], F(f.norm))
		// A gain that is not a number has no effect here.
		if gains[i] < least {
			least = gains[i]
		}
	}
	for i, gain := range gains {
		if f.linked {
			gain = least
		}
		if x := float64(gain); math.IsNaN(x) || math.IsInf(x, 0) {
			gain = 1
		}
		gain *= F(f.gain)
		samples := make([]F, response.Samples)
		copy(samples[:int(max(1, f.length*float32(len(samples))))], views[min(i, len(views)-1)])
		for j := range samples {
			samples[j] *= gain
		}
		p.prepare(i, samples)
	}
	return nil
}

// responseGain returns the factor that gives a norm of 1 to an impulse response.
//
// Parameters:
//   - samples: the impulse response.
//   - norm: the exponent of the norm. The value 0 selects the sum of the samples. A negative value gives the factor 1.
func responseGain[F real](samples []F, norm F) F {
	if norm < 0 {
		return 1
	}
	var sum F
	if norm == 0 {
		for _, v := range samples {
			sum += v
		}
		return 1 / sum
	}
	pow := mathOf[F]().pow
	for _, v := range samples {
		sum += pow(F(math.Abs(float64(v))), norm)
	}
	return 1 / pow(sum, 1/norm)
}

// divide selects the sizes of the parts of the impulse response. There are two parts of the smallest size, one part of each larger size,
// and many parts of the largest size.
//
// Parameters:
//   - f: the filter.
//   - samples: the length of the impulse response.
func (p *partitions[F]) divide(f *impulseFilter, samples int) (err error) {
	limit := 2
	for offset, size := 0, f.least; offset < samples; size = min(2*size, f.most) {
		count := (samples - offset + size - 1) / size
		if size < f.most {
			count = min(count, limit)
		}
		// A pair of transforms divides by the length. Each transform has one half of this scale.
		group, scale := partitionGroup[F]{size: size, count: count, offset: offset}, 1/float64(mathOf[F]().sqrt(2*F(size)))
		if group.whole, err = tx.New[F](tx.RDFT, 2*size, false, 1, 0); err != nil {
			// FFmpeg has the same limit.
			return fmt.Errorf("the filter does not support partitions with %d samples: %w", size, err)
		}
		if group.forward, err = tx.New[F](tx.RDFT, 2*size, false, scale, 0); err != nil {
			return err
		}
		if group.inverse, err = tx.New[F](tx.RDFT, 2*size, true, scale, 0); err != nil {
			return err
		}
		p.groups = append(p.groups, group)
		offset += count * size
		limit = 1
	}
	return nil
}

// prepare calculates the spectra of the parts for a channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - response: the impulse response.
func (p *partitions[F]) prepare(channel int, response []F) {
	for i := range p.groups {
		g := &p.groups[i]
		state := groupState[F]{
			coefficients: make([][]tx.Complex[F], g.count), spectra: make([][]tx.Complex[F], g.count),
			input: make([]F, g.offset+p.block), output: make([]F, g.size), rest: make([]F, g.size),
		}
		samples := make([]F, 2*g.size)
		for j := range g.count {
			clear(samples[copy(samples[:g.size], response[min(g.offset+j*g.size, len(response)):]):])
			spectrum := make([]F, 2*(g.size+1))
			g.whole.Real(spectrum, samples, 1)
			state.coefficients[j], state.spectra[j] = tx.ToComplex(spectrum), make([]tx.Complex[F], g.size+1)
		}
		p.channels[channel] = append(p.channels[channel], state)
	}
}

// filter implements [convolver].
func (p *partitions[F]) filter(out, in *avutil.Frame, mode convolutionMode) {
	sources, _ := channelViews[F](in)
	eachChannel(out, func(c int, samples []F, _ int) {
		source := sources[c][:len(samples)]
		if mode == convolutionOff {
			copy(samples, source)
			return
		}
		for i := 0; i < len(samples); i += p.block {
			end := min(i+p.block, len(samples))
			x, y := source[i:end], samples[i:end]
			if mode == convolutionOn {
				p.filterBlock(p.channels[c], y, x)
				continue
			}
			filtered := p.faded[:len(x)]
			p.filterBlock(p.channels[c], filtered, x)
			from, to := x, filtered
			if mode == convolutionStop {
				from, to = to, from
			}
			for j := range y {
				position := F(j+1) / F(p.block)
				y[j] = F((1-position)*from[j]) + F(position*to[j])
			}
		}
	})
}

// filterBlock calculates the output for one step.
//
// Parameters:
//   - states: the states of the channel.
//   - out: receives the result.
//   - in: the samples of the sound. Only the last block can be shorter than a step.
func (p *partitions[F]) filterBlock(states []groupState[F], out, in []F) {
	clear(out)
	for i := range states {
		g, state := &p.groups[i], &states[i]
		last := state.input[g.offset:]
		for j, v := range in {
			last[j] = v * p.dry
		}
		if state.position += p.block; state.position >= g.size {
			state.position = 0
			p.convolve(g, state)
		}
		copy(state.input, state.input[p.block:])
		for j, v := range state.output[state.position:][:len(out)] {
			out[j] += v
		}
	}
	if p.wet != 1 {
		for i := range out {
			out[i] *= p.wet
		}
	}
}

// convolve calculates the output of a group for the first samples of its input.
//
// Parameters:
//   - g: the group.
//   - state: the state of the channel.
func (p *partitions[F]) convolve(g *partitionGroup[F], state *groupState[F]) {
	samples, sum := p.samples[:2*g.size], p.sum[:g.size+1]
	clear(samples[copy(samples, state.input[:g.size]):])
	g.forward.Real(tx.FromComplex(state.spectra[state.next]), samples, 1)
	clear(sum)
	for i, coefficients := range state.coefficients {
		tx.AddProducts(sum, state.spectra[(state.next-i+g.count)%g.count], coefficients)
	}
	state.next = (state.next + 1) % g.count
	g.inverse.Real(samples, tx.FromComplex(sum), 1)
	for i, v := range samples[:g.size] {
		state.output[i] = state.rest[i] + v
	}
	copy(state.rest, samples[g.size:])
}
