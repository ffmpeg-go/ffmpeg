// Loudness normalization according to EBU R 128
// Copyright (c) 2016 Kyle Swanson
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

// Ported to Go from libavfilter/af_loudnorm.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/ebur128"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "loudnorm", Description: "EBU R128 loudness normalization",
		Options: []string{"I", "LRA", "TP", "measured_I", "measured_LRA", "measured_TP", "measured_thresh", "offset",
			"linear", "dual_mono", "print_format", "stats_file"},
		Aliases: map[string]string{"i": "I", "lra": "LRA", "tp": "TP", "measured_i": "measured_I",
			"measured_lra": "measured_LRA", "measured_tp": "measured_TP"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.AudioPads, New: newLoudNorm,
	})
}

// loudNormStage tells which part of the sound comes next.
type loudNormStage int

const (
	loudNormFirst  loudNormStage = iota // The first 3 seconds.
	loudNormInner                       // A block of 100 ms.
	loudNormFinal                       // The sound that is in the memory at the end.
	loudNormLinear                      // All sound gets the same gain.
)

// steps is the number of gains that the filter keeps. There is one for each 100 ms.
const steps = 30

// loudNorm changes the gain slowly to get the specified loudness.
type loudNorm struct {
	context *avfilter.Context

	target    float64 // The specified loudness.
	spread    float64 // The specified loudness range.
	ceiling   float64 // The specified maximum, first in decibels and then as a factor.
	measured  float64 // The loudness that the user measured before.
	threshold float64 // The threshold that the user measured before.
	offset    float64 // An additional gain, first in decibels and then as a factor.
	dualMono  bool
	report    string // The format of the report, or "" for no report.
	file      string // The file for the report.

	stage         loudNormStage
	input, output *ebur128.Meter
	times         [steps]int64 // The times of the next output frames.

	channels    int
	history     []float64 // The last 3 seconds of the input.
	read, write int       // The positions in the history.
	gains       [steps]float64
	oldest      int     // The index of the oldest gain.
	gain        float64 // The newest gain.
	weights     [21]float64
	loud        bool // The output reached the specified loudness.
	limiter     truePeakLimiter
}

// newLoudNorm makes the filter.
func newLoudNorm(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	l := &loudNorm{
		context: c,
		target:  o.Float("I", -24, -70, -5), spread: o.Float("LRA", 7, 1, 50), ceiling: o.Float("TP", -2, -9, 0),
		measured: o.Float("measured_I", 0, -99, 0), threshold: o.Float("measured_thresh", -70, -99, 0),
		offset: o.Float("offset", 0, -99, 99), dualMono: o.Bool("dual_mono", false), file: o.String("stats_file", ""),
	}
	measuredSpread, measuredPeak := o.Float("measured_LRA", 0, 0, 99), o.Float("measured_TP", 99, -99, 99)
	l.report = avutil.Option(o, "print_format", "", func(text string) (string, error) {
		switch text {
		case "none", "0":
			return "", nil
		case "json", "1":
			return "json", nil
		case "summary", "2":
			return "summary", nil
		}
		return "", fmt.Errorf("%q is not a format for the report", text)
	})
	if l.file != "" && l.report == "" {
		return nil, errors.New("the option stats_file is not possible without the option print_format")
	}
	complete := measuredPeak != 99 && l.threshold != -70 && measuredSpread != 0 && l.measured != 0
	offset := l.target - l.measured
	if o.Bool("linear", true) && complete && measuredPeak+offset <= l.ceiling && measuredSpread <= l.spread {
		l.stage, l.offset = loudNormLinear, offset
	}
	return l, nil
}

// Negotiate implements [avfilter.Negotiator]. The high sample rate is for the measurement of the peaks between samples.
func (l *loudNorm) Negotiate() error {
	formats := avfilter.Formats{SampleFormats: avfilter.NewList(avutil.SampleDouble)}
	if l.stage != loudNormLinear {
		formats.Rates = avfilter.NewList(192000)
	}
	l.context.SetCommon(formats)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (l *loudNorm) ConfigureInput(in *avfilter.Link) error {
	l.channels = in.Layout.Channels
	l.input = ebur128.New(l.channels, in.SampleRate, l.dualMono)
	l.output = ebur128.New(l.channels, in.SampleRate, l.dualMono)
	l.offset, l.ceiling = decibels(l.offset), decibels(l.ceiling)
	if l.stage == loudNormLinear {
		return nil
	}
	in.MinSamples = evenLength(in.SampleRate, 3000)
	in.MaxSamples = in.MinSamples
	l.history = make([]float64, in.MinSamples*l.channels)
	l.limiter = truePeakLimiter{
		channels: l.channels, ceiling: l.ceiling, first: true,
		buffer:   make([]float64, evenLength(in.SampleRate, 210)*l.channels),
		previous: make([]float64, l.channels),
		attack:   evenLength(in.SampleRate, 10), release: evenLength(in.SampleRate, 100),
	}
	l.oldest = 1

	// The weights are a normal distribution with a standard deviation of 3.5 steps.
	total := 0.
	for i := range l.weights {
		x := float64(i - len(l.weights)/2)
		l.weights[i] = float64(1 / float64(3.5*math.Sqrt(2*math.Pi)) * libm.Exp(-(x * x / 24.5)))
		total += l.weights[i]
	}
	for i := range l.weights {
		l.weights[i] *= 1 / total
	}
	return nil
}

// decibels converts a number of decibels to a factor.
//
// Parameters:
//   - value: the number of decibels.
func decibels(value float64) float64 { return libm.Pow(10, value/20) }

// evenLength returns the number of samples for a time. The result is even.
//
// Parameters:
//   - rate: the sample rate.
//   - milliseconds: the time.
func evenLength(rate, milliseconds int) int {
	length := int(math.Round(float64(rate) * (float64(milliseconds) / 1000)))
	return length + length%2
}

// smoothGain returns the weighted mean of the gains around a step.
//
// Parameters:
//   - step: the number of steps after the oldest one.
func (l *loudNorm) smoothGain(step int) float64 {
	first := (l.oldest+step)%steps - 10
	if first <= 0 {
		first += steps
	}
	sum := 0.
	for i, weight := range l.weights {
		sum += float64(l.gains[(first+i)%steps] * weight)
	}
	return sum
}

// Activate implements [avfilter.Activator].
func (l *loudNorm) Activate() error {
	in, out := l.context.Inputs[0], l.context.Outputs[0]
	if status, _ := in.Status(); status != nil && l.stage == loudNormInner && !out.Closed() {
		l.stage = loudNormFinal
		frame, err := l.process(l.remaining())
		if err != nil {
			return err
		}
		return out.Push(frame)
	}
	return l.context.Step(l.add, nil)
}

// add processes an input frame.
//
// Parameters:
//   - frame: the frame.
func (l *loudNorm) add(frame *avutil.Frame) (*avutil.Frame, error) {
	in := l.context.Inputs[0]
	switch l.stage {
	case loudNormFirst:
		block := evenLength(in.SampleRate, 100)
		in.MinSamples, in.MaxSamples = block, block
		for i := range l.times {
			l.times[i] = frame.PTS + int64(i*block)
		}
	case loudNormLinear:
		l.times[0] = frame.PTS
	default:
		l.times[steps-1] = frame.PTS
	}
	return l.process(frame)
}

// normalizeShort selects a constant gain for a sound that is shorter than 3 seconds.
func (l *loudNorm) normalizeShort() {
	l.offset = decibels(l.target - l.input.Global())
	if loudest := l.input.Peak(); !(float64(loudest*l.offset) < l.ceiling) {
		l.offset = l.ceiling / loudest
	}
	l.stage = loudNormLinear
}

// process changes the gain of a frame.
//
// Parameters:
//   - frame: the frame.
func (l *loudNorm) process(frame *avutil.Frame) (*avutil.Frame, error) {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return nil, err
	}
	frame.PTS = l.times[0]
	copy(l.times[:], l.times[1:])
	samples := avutil.View[float64](frame.Data[0])
	l.input.Add(samples)
	if l.stage == loudNormFirst && len(samples) < len(l.history) {
		l.normalizeShort()
	}
	stage := l.stage
	switch stage {
	case loudNormFirst:
		samples = l.start(samples)
		frame.Trim(0, len(samples)/l.channels, l.context.Inputs[0].TimeBase)
		l.stage = loudNormInner
	case loudNormInner:
		l.block(samples)
	case loudNormFinal:
		l.finish(samples)
	case loudNormLinear:
		for i := range samples {
			samples[i] *= l.offset
		}
	}
	l.output.Add(samples)
	if stage == loudNormInner {
		l.adjust()
	}
	return frame, nil
}

// start processes the first 3 seconds. It returns the first block of the output, which is in the same memory.
//
// Parameters:
//   - samples: the samples.
func (l *loudNorm) start(samples []float64) []float64 {
	copy(l.history, samples)
	loudness := l.input.ShortTerm()
	l.loud = loudness >= l.threshold
	reference := l.measured
	if l.loud {
		reference = loudness
	}
	change := l.target - reference
	if loudness <= ebur128.Silence {
		change = 0
	}
	l.gain = decibels(change)
	for i := range l.gains {
		l.gains[i] = l.gain
	}
	for i := range l.limiter.buffer {
		l.limiter.buffer[i] = float64(l.history[i]*l.gain) * l.offset
	}
	l.read = len(l.limiter.buffer)
	block := samples[:evenLength(l.context.Inputs[0].SampleRate, 100)*l.channels]
	l.limiter.process(block)
	return block
}

// block puts samples in the history, and replaces them by older samples with the correct gain.
//
// Parameters:
//   - samples: the samples.
func (l *loudNorm) block(samples []float64) {
	gain, next := l.smoothGain(10), l.smoothGain(11)
	count := len(samples) / l.channels
	position := l.limiter.position
	for n := range count {
		factor := gain + float64(float64(n)/float64(count)*(next-gain))
		copy(l.history[l.write:][:l.channels], samples[n*l.channels:])
		target := l.limiter.buffer[position:][:l.channels]
		for c, x := range l.history[l.read:][:l.channels] {
			target[c] = float64(x*factor) * l.offset
		}
		position = l.limiter.after(position, 1)
		l.write = (l.write + l.channels) % len(l.history)
		l.read = (l.read + l.channels) % len(l.history)
	}
	// The position moves by a full block also if the last block is short.
	l.limiter.position = l.limiter.after(l.limiter.position, evenLength(l.context.Inputs[0].SampleRate, 100))
	l.limiter.process(samples)
}

// adjust calculates the next gain from the loudness of the input.
func (l *loudNorm) adjust() {
	global, loudness := l.input.Global(), l.input.ShortTerm()
	if !l.loud {
		if loudness > l.threshold {
			l.gain *= 1.0058
		}
		l.loud = l.output.ShortTerm() >= l.target
	}
	if l.loud && loudness >= l.input.Threshold() && loudness > ebur128.Silence {
		// The difference from the mean loudness stays, but it is not more than half of the specified range.
		difference := max(-l.spread/2, min(l.spread/2, loudness-global))
		l.gain = decibels(difference + (l.target - loudness))
	}
	l.gains[l.oldest] = l.gain
	l.oldest = (l.oldest + 1) % steps
}

// remaining returns a frame with the sound that is in the memory at the end.
func (l *loudNorm) remaining() *avutil.Frame {
	rate := l.context.Inputs[0].SampleRate
	block := evenLength(rate, 100) * l.channels
	frame := l.context.Outputs[0].NewAudioFrame((len(l.history) - block) / l.channels)
	samples := avutil.View[float64](frame.Data[0])
	first := (l.read - len(l.limiter.buffer) + block + len(l.history)) % len(l.history)
	copy(samples[copy(samples, l.history[first:]):], l.history)
	return frame
}

// finish processes the sound that is in the memory at the end.
//
// Parameters:
//   - samples: the samples.
func (l *loudNorm) finish(samples []float64) {
	gain := l.smoothGain(10)
	block := evenLength(l.context.Inputs[0].SampleRate, 100) * l.channels
	// next returns the next sample with its gain, or 0 at the end.
	source := samples
	next := func() float64 {
		if len(source) == 0 {
			return 0
		}
		x := source[0]
		source = source[1:]
		return float64(x*gain) * l.offset
	}
	for i := range l.limiter.buffer {
		l.limiter.buffer[i] = next()
	}
	l.limiter.position = 0
	for ; len(samples) >= block; samples = samples[block:] {
		l.limiter.process(samples[:block])
		for i := range block {
			l.limiter.buffer[(l.limiter.position+i)%len(l.limiter.buffer)] = next()
		}
		l.limiter.position = (l.limiter.position + block) % len(l.limiter.buffer)
	}
}

// Close implements [avfilter.Closer]. It writes the report.
func (l *loudNorm) Close() {
	if l.input == nil || l.report == "" {
		return
	}
	kind := "Dynamic"
	if l.stage == loudNormLinear {
		kind = "Linear"
	}
	format := reportSummary
	if l.report == "json" {
		format, kind = reportJSON, strings.ToLower(kind)
	}
	values := []any{}
	for _, meter := range []*ebur128.Meter{l.input, l.output} {
		values = append(values, meter.Global(), 20*libm.Log10(meter.Peak()), meter.Range(), meter.Threshold())
	}
	values = append(values, kind, l.target-l.output.Global())
	text := strings.NewReplacer("Inf", "inf", "NaN", "nan").Replace(fmt.Sprintf(format, values...))
	l.context.Log("\n%s", strings.TrimSuffix(text, "\n"))
	var err error
	if l.file == "-" {
		_, err = os.Stdout.WriteString(text)
	} else if l.file != "" {
		err = os.WriteFile(l.file, []byte(text), 0o666)
	}
	if err != nil {
		l.context.Log("the report was not written: %v", err)
	}
}

// These are the formats of the report.
const (
	reportJSON = `{
	"input_i" : "%.2f",
	"input_tp" : "%.2f",
	"input_lra" : "%.2f",
	"input_thresh" : "%.2f",
	"output_i" : "%.2f",
	"output_tp" : "%+.2f",
	"output_lra" : "%.2f",
	"output_thresh" : "%.2f",
	"normalization_type" : "%s",
	"target_offset" : "%.2f"
}
`
	reportSummary = `Input Integrated:   %+6.1f LUFS
Input True Peak:    %+6.1f dBTP
Input LRA:          %6.1f LU
Input Threshold:    %+6.1f LUFS

Output Integrated:  %+6.1f LUFS
Output True Peak:   %+6.1f dBTP
Output LRA:         %6.1f LU
Output Threshold:   %+6.1f LUFS

Normalization Type:   %s
Target Offset:      %+6.1f LU
`
)
