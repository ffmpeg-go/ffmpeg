// the filters afftfilt and adrc, and the base for filters that change the spectrum of blocks
// Copyright (c) 2016 Paul B Mahol
// Copyright (c) 2022 Paul B Mahol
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

// Ported to Go from libavfilter/af_afftfilt.c and libavfilter/af_adrc.c in FFmpeg 9.1.

package sound

import (
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/eval"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "afftfilt", Description: "Apply arbitrary expressions to samples in frequency domain.",
		Options: []string{"real", "imag", "win_size", "win_func", "overlap"}, Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads,
		Timeline: avfilter.InternalTimeline, New: newSpectrumEquation,
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "adrc", Description: "Audio Spectral Dynamic Range Controller.", Options: []string{"transfer", "attack", "release", "channels"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline, New: newSpectrumDynamics,
	})
}

// overlapped is the base of a filter that changes long blocks of sound. Each block starts some samples after the previous one.
//
// A filter embeds it, and sets the sizes and the function process.
type overlapped struct {
	context   *avfilter.Context
	size, hop int         // The length of a block, and the number of samples between the starts of two blocks.
	window    []float32   // The factors for the samples of a block.
	inputs    [][]float32 // The block of each channel of the input.
	sums      [][]float32 // The sum of the results for each channel of the output. The first samples are ready.
	// process adds the results for the new blocks to the sums.
	process func(frame *avutil.Frame)
	// output writes the samples of a channel. If it is nil, the filter copies the sums.
	output func(channel int, samples []float32)
	// push sends the output for a frame. If it is nil, the filter sends a new frame with the sums.
	push func(frame *avutil.Frame) error
}

// setWindow calculates the window and the sizes. If the overlap is 1, the function uses the best value for the window.
//
// Parameters:
//   - shape: the window function.
//   - size: the length of a block.
//   - overlap: the part of a block that is also in the next block.
func (o *overlapped) setWindow(shape window.Function, size int, overlap float32) error {
	if overlap == 1 {
		overlap = shape.Overlap()
	}
	o.size, o.hop, o.window = size, int(float32(size)*(1-overlap)), window.New(shape, size)
	if o.hop == 0 {
		return fmt.Errorf("the overlap %g is too large for a window with %d samples", overlap, size)
	}
	return nil
}

// setQuarters selects a Hann window that depends on the sample rate. Each block starts a quarter after the previous one.
//
// Parameters:
//   - rate: the sample rate.
func (o *overlapped) setQuarters(rate int) {
	o.size = 256
	for limit := 50000; rate > limit && limit <= 100000; limit *= 2 {
		o.size *= 2
	}
	o.hop, o.window = o.size/4, make([]float32, o.size)
	for i := range o.window {
		o.window[i] = 0.5 * (1 - libm.Cos32(float32(2*math.Pi*float64(i)/float64(o.size))))
	}
}

// makeBlocks makes the empty blocks.
func (o *overlapped) makeBlocks() {
	blocks := func(channels int) [][]float32 {
		out := make([][]float32, channels)
		for i := range out {
			out[i] = make([]float32, o.size)
		}
		return out
	}
	o.inputs, o.sums = blocks(o.context.Inputs[0].Layout.Channels), blocks(o.context.Outputs[0].Layout.Channels)
}

// Negotiate implements [avfilter.Negotiator].
func (o *overlapped) Negotiate() error {
	o.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleFloatPlanar), Layouts: avfilter.AnyLayout(), Rates: avfilter.AnyRate()})
	return nil
}

// Activate implements [avfilter.Activator].
func (o *overlapped) Activate() error {
	c := o.context
	if c.StopIfClosed() {
		return nil
	}
	in, out := c.Inputs[0], c.Outputs[0]
	if frame := in.NextSamples(o.hop, o.hop); frame != nil {
		if o.push != nil {
			return o.push(frame)
		}
		return o.filterFrame(frame)
	}
	if status, pts := in.Status(); status != nil {
		out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
		return nil
	}
	return c.ForwardRequest()
}

// receive puts new samples at the end of the blocks of the input.
//
// Parameters:
//   - frame: the samples.
func (o *overlapped) receive(frame *avutil.Frame) {
	eachChannel(frame, func(c int, samples []float32, _ int) {
		block := o.inputs[c]
		start := copy(block, block[o.hop:])
		clear(block[start+copy(block[start:], samples):])
	})
}

// filterFrame calculates the output for a frame.
//
// Parameters:
//   - frame: the frame. It then belongs to the function.
func (o *overlapped) filterFrame(frame *avutil.Frame) error {
	defer frame.Release()
	o.receive(frame)
	for _, sum := range o.sums {
		clear(sum[copy(sum, sum[o.hop:]):])
	}
	o.process(frame)
	out := o.context.Outputs[0].NewAudioFrame(frame.Samples)
	out.CopyProperties(frame)
	eachChannel(out, func(c int, samples []float32, _ int) {
		if o.output != nil {
			o.output(c, samples)
		} else {
			copy(samples, o.sums[c])
		}
	})
	return o.context.Outputs[0].Push(out)
}

// addWindowed adds the products of a block and the window to a sum.
//
// Parameters:
//   - sum: the sum.
//   - block: the block.
//   - gain: a factor for each product.
func (o *overlapped) addWindowed(sum, block []float32, gain float32) {
	for i, v := range block[:len(o.window)] {
		sum[i] += float32(v * o.window[i] * gain)
	}
}

// applyWindow writes the products of a block and the window.
//
// Parameters:
//   - out: the products.
//   - block: the block.
func (o *overlapped) applyWindow(out, block []float32) {
	for i, v := range block {
		out[i] = v * o.window[i]
	}
}

// newTransforms makes a transform and its inverse.
//
// Parameters:
//   - kind: the kind of the transforms.
//   - size: the number of samples.
//   - scale: a factor for the results of the first transform.
func newTransforms(kind tx.Kind, size int, scale float64) (forward, inverse *tx.Transform[float32], err error) {
	if forward, err = tx.New[float32](kind, size, false, scale, 0); err == nil {
		inverse, err = tx.New[float32](kind, size, true, 1, 0)
	}
	return forward, inverse, err
}

// The constants of the expressions for afftfilt. The order must be the same as in spectrumNames.
const (
	spectrumRate = iota
	spectrumBin
	spectrumBins
	spectrumChannel
	spectrumChannels
	spectrumTime
	spectrumReal
	spectrumImaginary
)

var spectrumNames = strings.Fields("sr b nb ch chs pts re im")

// spectrumEquation is the filter afftfilt. Two expressions give each number of the new spectrum.
type spectrumEquation struct {
	overlapped
	texts            [2]string
	parts            [2][]*eval.Expression // The expressions for the real parts and for the imaginary parts of each channel.
	values           []float64
	forward, inverse *tx.Transform[float32]
	spectra          [][]tx.Complex[float32]
	block, result    []tx.Complex[float32]
	gain             float32
}

// newSpectrumEquation makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newSpectrumEquation(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &spectrumEquation{texts: [2]string{o.String("real", "re"), o.String("imag", "im")}, values: make([]float64, len(spectrumNames))}
	s.context, s.process = c, s.change
	size, overlap := o.Int("win_size", 4096, 16, 131072), single(o, "overlap", 0.75, 0, 1)
	shape := window.Function(o.NamedInt("win_func", int(window.Hann), 0, int(window.Kaiser), window.Names))
	if err := s.setWindow(shape, size, overlap); err != nil {
		return nil, err
	}
	root := mathOf[float32]().sqrt
	for i, v := range s.window {
		s.window[i] = root(v / float32(size))
	}
	s.gain = root(1 - float32(float32(1)*overlap))
	if overlap == 1 {
		s.gain = root(1 - shape.Overlap())
	}
	return s, nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *spectrumEquation) ConfigureInput(in *avfilter.Link) (err error) {
	// at returns a function that gives a part of a number of a spectrum.
	at := func(name string, part func(z tx.Complex[float32]) float32) eval.Function {
		return eval.Function{Name: name, Parameters: 2, Call: func(_ any, x, channel float64) float64 {
			return float64(part(s.spectra[int(limited(channel, 0, float64(len(s.spectra)-1)))][int(limited(x, 0, float64(s.size/2)))]))
		}}
	}
	functions := []eval.Function{
		at("real", func(z tx.Complex[float32]) float32 { return z.Re }), at("imag", func(z tx.Complex[float32]) float32 { return z.Im }),
	}
	for i, text := range s.texts {
		texts := strings.FieldsFunc(text, func(r rune) bool { return r == '|' })
		if len(texts) == 0 {
			texts = []string{"1"}
		}
		s.parts[i] = make([]*eval.Expression, in.Layout.Channels)
		for c := range s.parts[i] {
			if s.parts[i][c], err = eval.Parse(texts[min(c, len(texts)-1)], spectrumNames, functions...); err != nil {
				return err
			}
		}
	}
	s.values[spectrumRate], s.values[spectrumBins], s.values[spectrumChannels] = float64(in.SampleRate), float64(s.size/2), float64(in.Layout.Channels)
	s.spectra, s.block, s.result = make([][]tx.Complex[float32], in.Layout.Channels), make([]tx.Complex[float32], s.size), make([]tx.Complex[float32], s.size)
	for i := range s.spectra {
		s.spectra[i] = make([]tx.Complex[float32], s.size)
	}
	s.makeBlocks()
	s.forward, s.inverse, err = newTransforms(tx.FFT, s.size, 1)
	return err
}

// change calculates the spectra, changes them, and adds the new sound to the sums.
//
// Parameters:
//   - frame: the new samples.
func (s *spectrumEquation) change(frame *avutil.Frame) {
	for c, input := range s.inputs {
		for i, v := range input {
			s.block[i] = tx.Complex[float32]{Re: v * s.window[i]}
		}
		s.forward.Complex(s.spectra[c], s.block, 1)
	}
	s.values[spectrumTime] = float64(frame.PTS)
	for c, sum := range s.sums {
		spectrum := s.spectra[c]
		if !s.context.Disabled {
			spectrum = s.block
			s.evaluate(spectrum, c)
		}
		s.inverse.Complex(s.result, spectrum, 1)
		for i, v := range s.result {
			sum[i] += float32(v.Re * s.window[i] * s.gain)
		}
	}
}

// evaluate calculates a new spectrum with the expressions.
//
// Parameters:
//   - out: the new spectrum.
//   - channel: the index of the channel.
func (s *spectrumEquation) evaluate(out []tx.Complex[float32], channel int) {
	s.values[spectrumChannel] = float64(channel)
	re, im, half := s.parts[0][channel], s.parts[1][channel], s.size/2
	for i, v := range s.spectra[channel][:half+1] {
		s.values[spectrumBin], s.values[spectrumReal], s.values[spectrumImaginary] = float64(i), float64(v.Re), float64(v.Im)
		out[i] = tx.Complex[float32]{Re: float32(re.Eval(s.values)), Im: float32(im.Eval(s.values))}
	}
	for i := half + 1; i < s.size; i++ {
		out[i] = tx.Complex[float32]{Re: out[s.size-i].Re, Im: -out[s.size-i].Im}
	}
}

// The constants of the expression for adrc. The order must be the same as in dynamicsNames.
const (
	dynamicsChannel = iota
	dynamicsSample
	dynamicsChannels
	dynamicsTime
	dynamicsRate
	dynamicsPower
	dynamicsFrequency
)

var dynamicsNames = strings.Fields("ch sn nb_channels t sr p f")

// spectrumDynamics is the filter adrc. An expression gives the new power for each frequency.
type spectrumDynamics struct {
	overlapped
	text             string
	transfer         *eval.Expression
	values           []float64
	attack, release  float64 // The times in milliseconds.
	smooth           [2]float32
	names            string // The names of the channels.
	selected         []bool
	forward, inverse *tx.Transform[float32]
	block            []float32
	spectrum         []tx.Complex[float32]
	gains            [][]float32 // The present gains in dB, for each channel and frequency.
}

// newSpectrumDynamics makes the filter.
//
// Parameters:
//   - c: the filter.
//   - o: the options.
func newSpectrumDynamics(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	s := &spectrumDynamics{
		text: o.String("transfer", "p"), attack: o.Float("attack", 50, 1, 1000), release: o.Float("release", 100, 5, 2000),
		values: make([]float64, len(dynamicsNames)), names: o.String("channels", "all"),
	}
	s.context, s.process, s.output = c, s.change, s.write
	var err error
	s.transfer, err = eval.Parse(s.text, dynamicsNames)
	return s, err
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *spectrumDynamics) ConfigureInput(in *avfilter.Link) (err error) {
	if s.selected, err = selectChannels(s.names, in.Layout); err != nil {
		return err
	}
	s.setQuarters(in.SampleRate)
	s.makeBlocks()
	for i, time := range []float64{s.attack, s.release} {
		s.smooth[i] = libm.Exp32(float32(-1 / (time * float64(in.SampleRate) / 1000)))
	}
	s.values[dynamicsRate], s.values[dynamicsChannels] = float64(in.SampleRate), float64(in.Layout.Channels)
	s.block, s.spectrum, s.gains = make([]float32, s.size), make([]tx.Complex[float32], s.size/2+1), make([][]float32, in.Layout.Channels)
	for i := range s.gains {
		s.gains[i] = make([]float32, len(s.spectrum))
	}
	s.forward, s.inverse, err = newTransforms(tx.RDFT, s.size, float64(1/float32(s.size)))
	return err
}

// change changes the volume of each frequency.
//
// Parameters:
//   - frame: the new samples.
func (s *spectrumDynamics) change(*avutil.Frame) {
	in := s.context.Inputs[0]
	s.values[dynamicsSample] = float64(s.context.Outputs[0].SamplesOut)
	s.values[dynamicsTime] = s.values[dynamicsSample] / float64(in.SampleRate)
	step := float32(in.SampleRate) * 0.5 / float32(len(s.spectrum))
	for c, input := range s.inputs {
		s.applyWindow(s.block, input)
		s.forward.Real(tx.FromComplex(s.spectrum), s.block, 1)
		if s.selected[c] {
			s.values[dynamicsChannel] = float64(c)
			s.applyGains(s.gains[c], step)
		}
		s.inverse.Real(s.block, tx.FromComplex(s.spectrum), 1)
		s.addWindowed(s.sums[c], s.block, 1)
	}
}

// applyGains calculates the gains for a channel and changes the spectrum.
//
// Parameters:
//   - gains: the gains in dB from the previous block.
//   - step: the distance in Hz between two frequencies.
func (s *spectrumDynamics) applyGains(gains []float32, step float32) {
	for i, v := range s.spectrum {
		power := 10 * libm.Log1032(float32(v.Re*v.Re)+float32(v.Im*v.Im))
		if !(absolute(power) >= 0x1p-126 && absolute(power) <= math.MaxFloat32) {
			power = -351
		}
		s.values[dynamicsPower], s.values[dynamicsFrequency] = float64(power), float64(float32(i)*step)
		target, old := float32(s.transfer.Eval(s.values))-power, gains[i]
		switch {
		case target > old:
			gains[i] = float32(s.smooth[0]*old) + float32((1-s.smooth[0])*target)
		case target <= old:
			gains[i] = float32(s.smooth[1]*old) + float32((1-s.smooth[1])*target)
		default:
			gains[i] = 0
		}
		s.spectrum[i] = scaled(v, mathOf[float32]().sqrt(libm.Exp1032(gains[i]/10)))
	}
}

// write writes the samples of a channel.
//
// Parameters:
//   - channel: the index of the channel.
//   - samples: the samples.
func (s *spectrumDynamics) write(channel int, samples []float32) {
	if s.context.Disabled {
		copy(samples, s.inputs[channel])
		return
	}
	// The sum of the squares of 4 Hann windows is 1.5.
	for i := range samples {
		samples[i] = s.sums[channel][i] / 1.5
	}
}
