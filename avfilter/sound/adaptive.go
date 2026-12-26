// The filters anlms, anlmf and arls, which learn the relation between two sounds.
// Copyright (c) 2019-2023 Paul B Mahol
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

// Ported to Go from libavfilter/af_anlms.c, libavfilter/anlms_template.c, libavfilter/af_arls.c and libavfilter/arls_template.c in FFmpeg 9.1.

package sound

import (
	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	pads := []avfilter.Pad{{Name: "input", Type: avutil.MediaAudio}, {Name: "desired", Type: avutil.MediaAudio}}
	register := func(name, description string, options []string, make func(o *avutil.Options, a *adaptiveFilter)) {
		avfilter.Register(&avfilter.Descriptor{
			Name: name, Description: description, Options: append(options, "out_mode", "precision"),
			Inputs: pads, Outputs: avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
			New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
				a := &adaptiveFilter{
					pairedInputs: pairedInputs{context: c, formats: precisionFormats(o)},
					output: o.NamedInt("out_mode", adaptiveOutput, 0, adaptiveError, map[string]int{
						"i": adaptiveInput, "d": adaptiveDesired, "o": adaptiveOutput, "n": adaptiveNoise, "e": adaptiveError,
					}),
				}
				a.combine = a.process
				make(o, a)
				return a, nil
			},
		})
	}
	// meanSquares prepares the filters anlms and anlmf.
	meanSquares := func(fourth bool) func(o *avutil.Options, a *adaptiveFilter) {
		return func(o *avutil.Options, a *adaptiveFilter) {
			m := &meanSquares{
				order: o.Int("order", 256, 1, 32767), speed: single(o, "mu", 0.75, 0, 2), least: single(o, "eps", 1, 0, 1),
				leakage: single(o, "leakage", 0, 0, 1), fourth: fourth,
			}
			a.single, a.double = runAdaptive(newMeanSquares[float32](m)), runAdaptive(newMeanSquares[float64](m))
			if !fourth {
				a.formats = realFormats[:1]
			}
		}
	}
	register("anlms", "Apply Normalized Least-Mean-Squares algorithm to first audio stream.", []string{"order", "mu", "eps", "leakage"}, meanSquares(false))
	register("anlmf", "Apply Normalized Least-Mean-Fourth algorithm to first audio stream.", []string{"order", "mu", "eps", "leakage"}, meanSquares(true))
	register("aap", "Apply Affine Projection algorithm to first audio stream.", []string{"order", "projection", "mu", "delta"}, func(o *avutil.Options, a *adaptiveFilter) {
		order, length := o.Int("order", 16, 1, 32767), o.Int("projection", 2, 1, 256)
		speed, start := single(o, "mu", 0.0001, 0, 1), single(o, "delta", 0.001, 0, 1)
		a.single, a.double = runAdaptive(newAffineProjection[float32](order, length, speed, start)), runAdaptive(newAffineProjection[float64](order, length, speed, start))
	})
	register("arls", "Apply Recursive Least Squares algorithm to first audio stream.", []string{"order", "lambda", "delta"}, func(o *avutil.Options, a *adaptiveFilter) {
		order, memory, start := o.Int("order", 16, 1, 32767), single(o, "lambda", 1, 0, 1), single(o, "delta", 2, 0, 32767)
		a.single, a.double = runAdaptive(newLeastSquares[float32](order, memory, start)), runAdaptive(newLeastSquares[float64](order, memory, start))
	})
}

// single returns the value of an option with single precision.
//
// Parameters:
//   - o: the options.
//   - name: the name of the option.
//   - value: the default value.
//   - low, high: the limits.
func single(o *avutil.Options, name string, value, low, high float64) float32 {
	return float32(o.Float(name, value, low, high))
}

// These are the values of the option out_mode.
const (
	adaptiveInput = iota
	adaptiveDesired
	adaptiveOutput // The difference between the second sound and the prediction.
	adaptiveNoise  // The difference between the first sound and the prediction.
	adaptiveError  // The prediction.
)

// pairedInputs is the part of a filter that reads the same number of samples from two inputs.
type pairedInputs struct {
	context *avfilter.Context
	formats []avutil.SampleFormat
	combine func(first, second *avutil.Frame) error // Receives the frames and must release them.
}

// Negotiate implements [avfilter.Negotiator].
func (p *pairedInputs) Negotiate() error {
	p.context.SetCommon(avfilter.Formats{SampleFormats: avfilter.NewList(p.formats...)})
	return nil
}

// Activate implements [avfilter.Activator].
func (p *pairedInputs) Activate() error {
	c := p.context
	if c.StopIfClosed() {
		return nil
	}
	first, second, out := c.Inputs[0], c.Inputs[1], c.Outputs[0]
	if samples := min(first.QueuedSamples(), second.QueuedSamples()); samples > 0 {
		return p.combine(first.NextSamples(samples, samples), second.NextSamples(samples, samples))
	}
	for _, in := range c.Inputs {
		if status, pts := in.Status(); status != nil {
			out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
			return nil
		}
	}
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	for _, in := range c.Inputs {
		if in.QueuedSamples() == 0 {
			in.Request()
			break
		}
	}
	return nil
}

// adaptiveFilter predicts the second sound from the last samples of the first sound.
type adaptiveFilter struct {
	pairedInputs
	output         int
	single, double func(a *adaptiveFilter, channels int) func(first, second *avutil.Frame)
	run            func(first, second *avutil.Frame) // Writes the output into the first frame.
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (a *adaptiveFilter) ConfigureOutput(out *avfilter.Link) error {
	if out.SampleFormat == avutil.SampleDoublePlanar {
		a.run = a.double(a, out.Layout.Channels)
	} else {
		a.run = a.single(a, out.Layout.Channels)
	}
	return nil
}

// process filters the frames. It sends the result with the properties of the first one.
//
// Parameters:
//   - first, second: the frames.
func (a *adaptiveFilter) process(first, second *avutil.Frame) error {
	defer second.Release()
	if err := first.MakeWritable(); err != nil {
		first.Release()
		return err
	}
	a.run(first, second)
	return a.context.Outputs[0].Push(first)
}

// predictor learns the coefficients of a filter that calculates one sound from a different one.
type predictor[F real] interface {
	// predict returns the prediction for the next sample, and then corrects the coefficients.
	predict(x, desired F) F
}

// runAdaptive returns the function that prepares the filter for an output.
//
// Parameters:
//   - create: makes the predictor for a channel.
func runAdaptive[F real](create func() predictor[F]) func(a *adaptiveFilter, channels int) func(first, second *avutil.Frame) {
	return func(a *adaptiveFilter, channels int) func(first, second *avutil.Frame) {
		predictors := make([]predictor[F], channels)
		for i := range predictors {
			predictors[i] = create()
		}
		return func(first, second *avutil.Frame) {
			desired, _ := channelViews[F](second)
			eachChannel(first, func(c int, samples []F, _ int) {
				for i, x := range samples {
					y, d := predictors[c].predict(x, desired[c][i]), desired[c][i]
					switch {
					case a.context.Disabled || a.output == adaptiveInput:
						y = x
					case a.output == adaptiveDesired:
						y = d
					case a.output == adaptiveOutput:
						y = d - y
					case a.output == adaptiveNoise:
						y = x - y
					}
					samples[i] = y
				}
			})
		}
	}
}

// history has the last samples of a channel and the coefficients for them. It contains each value two times. Thus the values are
// always available as one slice, without a copy after each sample.
type history[F real] struct {
	samples, coefficients []F
	order, position       int
}

// newHistory makes a history.
//
// Parameters:
//   - order: the number of coefficients.
//   - start: the position of the first sample.
func newHistory[F real](order, start int) history[F] {
	size := 2 * ((order + 15) &^ 15)
	return history[F]{samples: make([]F, size), coefficients: make([]F, size), order: order, position: start}
}

// add adds a sample. It returns the last samples, with the newest one first.
//
// Parameters:
//   - x: the sample.
//
// The second result contains the coefficients in the order that agrees with the start of the list samples.
func (h *history[F]) add(x F) (recent, turned []F) {
	h.samples[h.position], h.samples[h.position+h.order] = x, x
	recent, turned = h.samples[h.position:][:h.order], h.coefficients[h.order-h.position:][:h.order]
	if h.position--; h.position < 0 {
		h.position = h.order - 1
	}
	return recent, turned
}

// meanSquares has the options of the filters anlms and anlmf.
type meanSquares struct {
	order                 int
	speed, least, leakage float32
	fourth                bool // Decrease the power of four of the error, not the square.
}

// normalized is the algorithm "normalized least mean squares".
type normalized[F real] struct {
	history[F]
	speed, least, keep F
	fourth             bool
}

// newMeanSquares returns a function that makes a predictor.
//
// Parameters:
//   - m: the options.
func newMeanSquares[F real](m *meanSquares) func() predictor[F] {
	return func() predictor[F] {
		return &normalized[F]{history: newHistory[F](m.order, 0), speed: F(m.speed), least: F(m.least), keep: 1 - F(m.leakage), fourth: m.fourth}
	}
}

// predict implements [predictor].
func (n *normalized[F]) predict(x, desired F) F {
	recent, turned := n.add(x)
	// FFmpeg calculates the energy of a multiple of 16 values. Thus it can include some samples two times.
	values := n.samples[:len(n.samples)/2]
	var result, energy F
	for i, c := range turned {
		v := values[i]
		result += F(v * c)
		energy += F(v * v)
	}
	for _, v := range values[len(turned):] {
		energy += F(v * v)
	}
	missing := desired - result
	step := F(n.speed*missing) / (n.least + energy)
	if n.fourth {
		step *= F(missing * missing)
	}
	coefficients := n.coefficients[:n.order]
	recent = recent[:len(coefficients)]
	for i, c := range coefficients {
		coefficients[i] = F(c*n.keep) + F(recent[i]*step)
	}
	copy(n.coefficients[n.order:], coefficients)
	return result
}

// leastSquares is the algorithm "recursive least squares".
type leastSquares[F real] struct {
	history[F]
	memory      F
	covariance  []F // A symmetric matrix with the inverse of the relations between the samples.
	gain, scale []F
}

// newLeastSquares returns a function that makes a predictor.
//
// Parameters:
//   - order: the number of coefficients.
//   - memory: the weight of the old samples.
//   - start: the first value of the matrix.
func newLeastSquares[F real](order int, memory, start float32) func() predictor[F] {
	return func() predictor[F] {
		l := &leastSquares[F]{
			history: newHistory[F](order, order-1), memory: F(memory), covariance: make([]F, order*order), gain: make([]F, order), scale: make([]F, order),
		}
		for i := range order {
			l.covariance[i*order+i] = F(start)
		}
		return l
	}
}

// predict implements [predictor].
func (l *leastSquares[F]) predict(x, desired F) F {
	recent, turned := l.add(x)
	var result F
	for i, c := range turned {
		result += F(l.samples[i] * c)
	}
	missing := desired - result

	// The matrix is symmetric, thus a product with its columns is the same as a product with its rows.
	gain, scale := l.gain, l.scale
	clear(gain)
	for i, v := range recent {
		for k, p := range l.covariance[i*l.order:][:len(gain)] {
			gain[k] += F(p * v)
		}
	}
	total := l.memory
	for i, v := range recent {
		total += F(gain[i] * v)
	}
	total = 1 / total
	for i, g := range gain {
		scale[i] = F(g * total)
		c := l.coefficients[i] + F(scale[i]*missing)
		l.coefficients[i], l.coefficients[i+l.order] = c, c
	}
	for i, g := range gain {
		row, s := l.covariance[i*l.order:][:len(gain)], scale[i]
		for k, p := range row {
			row[k] = F((p - F((F(s*gain[k])+F(scale[k]*g))*0.5)) * l.memory)
		}
	}
	return result
}
