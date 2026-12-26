// the filter headphone, which moves the channels of a sound to positions around the listener
// Copyright (c) 2013-2015 Andreas Fuchs, Wolfgang Hrauda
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

// Ported to Go from libavfilter/af_headphone.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "headphone", Description: "Apply headphone binaural spatialization with HRTFs in additional streams.",
		Options: []string{"map", "gain", "lfe", "type", "size", "hrir"}, Outputs: avfilter.AudioPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			b := &binaural{
				context: c, gain: single(o, "gain", 0, -20, 40), bassGain: single(o, "lfe", 0, -20, 40),
				transforms: o.NamedInt("type", 1, 0, 1, map[string]int{"time": 0, "freq": 1}) == 1, size: o.Int("size", 1024, 1024, 96000),
				joined: o.NamedInt("hrir", 0, 0, 1, map[string]int{"stereo": 0, "multich": 1}) == 1,
			}
			if err := b.readMap(o.String("map", "")); err != nil {
				return nil, err
			}
			inputs := len(b.positions)
			if b.joined {
				inputs = 1
			}
			b.sounds = make([]*avutil.Frame, inputs)
			c.SetInputs(append([]avfilter.Pad{{Name: "in0", Type: avutil.MediaAudio}}, avfilter.NumberedPads("hrir", avutil.MediaAudio, inputs)...))
			return b, nil
		},
	})
}

// binaural makes a stereo sound for headphones. For each channel of the input, two impulse responses contain the effect of the head on
// the sound from the position of the channel.
type binaural struct {
	context        *avfilter.Context
	positions      []avutil.Channel // The channel for each pair of impulse responses.
	joined         bool             // One input has all pairs of impulse responses.
	transforms     bool             // Calculate with transforms.
	size           int              // The number of samples in a frame.
	gain, bassGain float32          // The gains in dB.
	bassFactor     float32
	sounds         []*avutil.Frame // The impulse responses.
	engine         binauralEngine  // It is nil until the impulse responses are complete.
	channels       [][]float32     // The samples of each channel in a frame.
	ears           [2][]float32
}

// binauralEngine calculates the sound for the two ears.
type binauralEngine interface {
	// start starts a frame. The samples of the ears are zero.
	start(ears *[2][]float32)
	// add adds the sound of one channel.
	add(ears *[2][]float32, channel int, samples []float32)
	// finish completes the frame.
	finish(ears *[2][]float32)
}

// readMap reads the option map.
//
// Parameters:
//   - text: the names of the channels.
func (b *binaural) readMap(text string) error {
	for name := range strings.SplitSeq(text, "|") {
		if name == "" {
			continue
		}
		channel, err := avutil.ParseChannel(name)
		if err != nil || channel < 0 || channel >= 64 {
			b.context.Log("the channel name %q is not known", name)
		} else if slices.Contains(b.positions, channel) {
			b.context.Log("the channel %s occurs more than one time", name)
		} else {
			b.positions = append(b.positions, channel)
		}
	}
	if len(b.positions) == 0 {
		return errors.New("the option map must contain one or more channels")
	}
	return nil
}

// Negotiate implements [avfilter.Negotiator].
func (b *binaural) Negotiate() error {
	stereo := avfilter.NewList(avutil.Stereo)
	b.context.Inputs[0].To.Layouts = avfilter.AnyKnownLayout()
	b.context.Outputs[0].From.Layouts = stereo
	for _, in := range b.context.Inputs[1:] {
		if in.To.Layouts = stereo; b.joined {
			in.To.Layouts = avfilter.AnyLayout()
		}
	}
	b.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloat)})
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (b *binaural) ConfigureOutput(*avfilter.Link) error {
	channels := b.context.Inputs[0].Layout.Channels
	if len(b.positions) < channels {
		return fmt.Errorf("the option map must contain %d channels", channels)
	}
	if have := b.context.Inputs[1].Layout.Channels; b.joined && have < 2*channels {
		return fmt.Errorf("the input for the impulse responses must have %d channels, not %d", 2*channels, have)
	}
	b.channels = make([][]float32, channels)
	b.bassFactor = b.factor(b.bassGain)
	return nil
}

// factor converts a gain in dB to a factor. More channels in the input make the factor smaller.
//
// Parameters:
//   - extra: a gain that the function adds to the gain of the filter.
func (b *binaural) factor(extra float32) float32 {
	return libm.Exp32(float32(float64((b.gain-float32(3*len(b.channels))+extra)/20) * math.Ln10))
}

// Activate implements [avfilter.Activator].
func (b *binaural) Activate() error {
	c := b.context
	if c.StopIfClosed() {
		return nil
	}
	if b.engine == nil {
		for i, sound := range b.sounds {
			if sound == nil {
				var err error
				if b.sounds[i], err = completeSound(c.Inputs[1+i], 65536); err != nil || b.sounds[i] == nil {
					return err
				}
			}
		}
		if err := b.makeEngine(); err != nil {
			return err
		}
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if frame := in.NextSamples(b.size, b.size); frame != nil {
		return b.filterFrame(frame)
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return c.ForwardRequest()
}

// makeEngine prepares the calculation with the impulse responses.
func (b *binaural) makeEngine() error {
	length := 0
	for _, sound := range b.sounds {
		length = max(length, sound.Samples)
	}
	responses := make([][2][]float32, len(b.channels))
	factor, sorted := b.factor(0), slices.Sorted(slices.Values(b.positions))
	for i, position := range b.context.Inputs[0].Layout.List() {
		pair := slices.Index(b.positions, position)
		if pair < 0 {
			// As in FFmpeg, use the order of the channels if the map has a different name, such as BL and not SL.
			pair = slices.Index(b.positions, sorted[i])
		}
		sound := b.sounds[min(pair, len(b.sounds)-1)]
		if !b.joined {
			pair = 0
		}
		views, step := channelViews[float32](sound)
		if 2*pair+1 >= len(views) {
			return fmt.Errorf("there is no impulse response for the channel %s", position)
		}
		for ear := range responses[i] {
			responses[i][ear] = make([]float32, length)
			for j := range sound.Samples {
				responses[i][ear][j] = views[2*pair+ear][j*step] * factor
			}
		}
	}
	for _, sound := range b.sounds {
		sound.Release()
	}
	b.sounds = nil
	if !b.transforms {
		b.engine = newBinauralSums(responses)
		return nil
	}
	engine, err := newBinauralTransforms(responses, b.size)
	b.engine = engine
	return err
}

// Close implements [avfilter.Closer].
func (b *binaural) Close() {
	for _, sound := range b.sounds {
		if sound != nil {
			sound.Release()
		}
	}
}

// filterFrame filters a frame of the sound.
//
// Parameters:
//   - frame: the frame. It then belongs to the function.
func (b *binaural) filterFrame(frame *avutil.Frame) error {
	defer frame.Release()
	views, step := channelViews[float32](frame)
	for i, samples := range views {
		b.channels[i] = b.channels[i][:0]
		for j := range frame.Samples {
			b.channels[i] = append(b.channels[i], samples[j*step])
		}
	}
	for i := range b.ears {
		b.ears[i] = append(b.ears[i][:0], make([]float32, frame.Samples)...)
	}
	b.engine.start(&b.ears)
	for i, position := range frame.Layout.List() {
		if position != lowFrequencies {
			b.engine.add(&b.ears, i, b.channels[i])
			continue
		}
		for j, v := range b.channels[i] {
			v = float32(v * b.bassFactor)
			b.ears[0][j] += v
			b.ears[1][j] += v
		}
	}
	b.engine.finish(&b.ears)

	out := b.context.Outputs[0].NewAudioFrame(frame.Samples)
	out.PTS = frame.PTS
	samples, clipped := avutil.View[float32](out.Data[0]), 0
	for ear, values := range b.ears {
		for j, v := range values {
			samples[2*j+ear] = v
			if v > 1 || v < -1 {
				clipped++
			}
		}
	}
	if clipped > 0 {
		b.context.Log("%d of %d samples clipped. Please reduce gain.", clipped, 2*frame.Samples)
	}
	return b.context.Outputs[0].Push(out)
}

// lowFrequencies is the channel for low frequencies. It has no position.
const lowFrequencies avutil.Channel = 3

// binauralSums is a [binauralEngine] that calculates the sums of products.
type binauralSums struct {
	responses [][2][]float32 // The impulse responses for each channel and ear, with the last value first.
	samples   [][]float32    // The last samples of each channel, and then the samples of the frame.
}

// newBinauralSums makes the engine.
//
// Parameters:
//   - responses: the impulse responses. The function changes them.
func newBinauralSums(responses [][2][]float32) *binauralSums {
	s := &binauralSums{responses: responses, samples: make([][]float32, len(responses))}
	for i := range responses {
		slices.Reverse(responses[i][0])
		slices.Reverse(responses[i][1])
		s.samples[i] = make([]float32, len(responses[i][0])-1)
	}
	return s
}

// start implements [binauralEngine].
func (s *binauralSums) start(*[2][]float32) {}

// add implements [binauralEngine].
func (s *binauralSums) add(ears *[2][]float32, channel int, samples []float32) {
	all := append(s.samples[channel], samples...)
	for ear, response := range s.responses[channel] {
		addSlidingSums.Best(ears[ear], response, all)
	}
	s.samples[channel] = append(all[:0], all[len(samples):]...)
}

// finish implements [binauralEngine].
func (s *binauralSums) finish(*[2][]float32) {}

// addSlidingSums is the slow part of [binauralSums].
var addSlidingSums = kernel.New(addSlidingSumsPlain)

// addSlidingSumsPlain adds a sum of products to each output. The sum for the output i starts at the sample i.
//
// Parameters:
//   - out: the output.
//   - factors: the factors.
//   - samples: the samples. The length is the sum of the lengths of out and factors, minus 1.
func addSlidingSumsPlain(out, factors, samples []float32) {
	for i := range out {
		var sum float32
		for j, v := range samples[i:][:len(factors)] {
			sum += float32(factors[j] * v)
		}
		out[i] += sum
	}
}

// binauralTransforms is a [binauralEngine] that calculates with transforms. This is faster for long impulse responses.
type binauralTransforms struct {
	length           int                        // The length of an impulse response.
	responses        [][2][]tx.Complex[float32] // The spectra of the impulse responses.
	forward, inverse *tx.Transform[float32]
	samples          []tx.Complex[float32]
	spectrum         []tx.Complex[float32]
	sums             [2][]tx.Complex[float32] // The spectra of the output.
	rest             [2][]float32             // The part of the results that belongs to the next frames.
}

// newBinauralTransforms makes the engine.
//
// Parameters:
//   - responses: the impulse responses.
//   - size: the maximum number of samples in a frame.
func newBinauralTransforms(responses [][2][]float32, size int) (b *binauralTransforms, err error) {
	length := len(responses[0][0])
	n := 1 << bits.Len(uint(length+size))
	b = &binauralTransforms{
		length: length, responses: make([][2][]tx.Complex[float32], len(responses)), samples: make([]tx.Complex[float32], n),
		spectrum: make([]tx.Complex[float32], n),
	}
	if b.forward, err = tx.New[float32](tx.FFT, n, false, 1, 0); err != nil {
		return nil, err
	}
	if b.inverse, err = tx.New[float32](tx.FFT, n, true, 1, 0); err != nil {
		return nil, err
	}
	for ear := range b.sums {
		b.sums[ear], b.rest[ear] = make([]tx.Complex[float32], n), make([]float32, length)
		for i := range responses {
			b.responses[i][ear] = make([]tx.Complex[float32], n)
			b.transform(b.responses[i][ear], responses[i][ear])
		}
	}
	return b, nil
}

// transform calculates the spectrum of a sound.
//
// Parameters:
//   - out: receives the spectrum.
//   - samples: the sound.
func (b *binauralTransforms) transform(out []tx.Complex[float32], samples []float32) {
	clear(b.samples)
	for i, v := range samples {
		b.samples[i].Re = v
	}
	b.forward.Complex(out, b.samples, 1)
}

// start implements [binauralEngine].
func (b *binauralTransforms) start(ears *[2][]float32) {
	for ear, rest := range b.rest {
		n := copy(ears[ear], rest)
		clear(rest[copy(rest, rest[n:]):])
		clear(b.sums[ear])
	}
}

// add implements [binauralEngine].
func (b *binauralTransforms) add(_ *[2][]float32, channel int, samples []float32) {
	b.transform(b.spectrum, samples)
	for ear, sum := range b.sums {
		tx.AddProducts(sum, b.spectrum, b.responses[channel][ear])
	}
}

// finish implements [binauralEngine].
func (b *binauralTransforms) finish(ears *[2][]float32) {
	scale := 1 / float32(len(b.samples))
	for ear, sum := range b.sums {
		b.inverse.Complex(b.samples, sum, 1)
		for i := range ears[ear] {
			ears[ear][i] += float32(b.samples[i].Re * scale)
		}
		for i, v := range b.samples[len(ears[ear]):][:b.length-1] {
			b.rest[ear][i] += float32(v.Re * scale)
		}
	}
}
