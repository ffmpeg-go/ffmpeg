// the filter anequalizer, an equalizer with bands of the order 4
// Copyright (c) 2001-2010 Krzysztof Foltman, Markus Schmidt, Thor Harald Johansen and others
// Copyright (c) 2015 Paul B Mahol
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

// Ported to Go from libavfilter/af_anequalizer.c in FFmpeg 9.1.

package sound

import (
	"errors"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "anequalizer", Description: "Apply high-order audio parametric multi band equalizer.",
		Options: []string{"params", "curves", "size", "mgain", "fscale", "colors"},
		Inputs:  avfilter.AudioPads, Timeline: avfilter.InternalTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &multiBandEqualizer{
				responseOutput: newResponseOutput(c, o, o.Bool("curves", false), "out0", "out1"),
				parameters:     o.String("params", ""), gainRange: o.Float("mgain", 60, -900, 900),
				logarithmic: o.NamedInt("fscale", 1, 0, 1, map[string]int{"lin": 0, "log": 1}) == 1,
				colors:      o.String("colors", "red|green|blue|yellow|orange|lime|pink|magenta|brown"),
			}, nil
		},
	})
}

// multiBandEqualizer changes the gain of frequency bands. Each band has its own filter, which changes one channel.
type multiBandEqualizer struct {
	responseOutput
	parameters  string
	gainRange   float64 // The gain at the top of the picture in dB.
	logarithmic bool
	colors      string
	bands       []equalizerBand
}

// equalizerBand is the filter for a band. It has the order 4, with two sections.
type equalizerBand struct {
	channel  int
	gain     float64 // The gain in dB.
	ignored  bool
	sections [2]bandSection
}

// bandSection is a recursive filter with the order 4.
type bandSection struct {
	zeros, poles [5]float64
	in, out      [4]float64 // The last samples.
}

// Negotiate implements [avfilter.Negotiator].
func (e *multiBandEqualizer) Negotiate() error {
	e.negotiate(avutil.SampleDoublePlanar, avutil.PixelFormatRGBA)
	return nil
}

// ConfigureInput implements [avfilter.InputConfigurer]. It reads the parameters of the bands.
func (e *multiBandEqualizer) ConfigureInput(in *avfilter.Link) error {
	for text := range strings.SplitSeq(e.parameters, "|") {
		if text == "" {
			continue
		}
		var band equalizerBand
		var frequency, width float64
		var kind int
		if cscan.Scan(text, "c%d f=%f w=%f g=%f t=%d", &band.channel, &frequency, &width, &band.gain, &kind) < 4 {
			return errors.New("a band must have the form \"c0 f=1000 w=100 g=6 t=0\"")
		}
		band.ignored = frequency < 0 || frequency > float64(in.SampleRate)/2 || band.channel < 0 || band.channel >= in.Layout.Channels
		if band.gain != 0 {
			radians := func(hertz float64) float64 { return 2 * math.Pi * hertz / float64(in.SampleRate) }
			design := bandDesigns[min(max(kind, 0), len(bandDesigns)-1)]
			band.design(design, radians(frequency), radians(width))
		}
		e.bands = append(e.bands, band)
	}
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (e *multiBandEqualizer) ConfigureOutput(out *avfilter.Link) error {
	if out.Type != avutil.MediaVideo {
		return nil
	}
	if err := e.configure(out); err != nil {
		return err
	}
	colors := strings.FieldsFunc(e.colors, func(r rune) bool { return r == ' ' || r == '|' })
	for channel := range e.context.Inputs[0].Layout.Channels {
		color := [4]uint8{255, 255, 255, 255}
		if channel < len(colors) {
			if parsed, err := avutil.ParseColor(colors[channel]); err == nil {
				color = parsed
			}
		}
		e.drawCurve(channel, color)
	}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (e *multiBandEqualizer) FilterFrame(in *avfilter.Link, frame *avutil.Frame) error {
	if err := frame.MakeWritable(); err != nil {
		frame.Release()
		return err
	}
	if !e.context.Disabled {
		channels, _ := channelViews[float64](frame)
		for i := range e.bands {
			if band := &e.bands[i]; band.gain != 0 && !band.ignored {
				band.filter(channels[band.channel])
			}
		}
	}
	if e.shown {
		// As in FFmpeg, the picture has the time of the end of the sound.
		end := frame.PTS + avutil.RescaleTime(int64(frame.Samples), avutil.Rational{Num: 1, Den: in.SampleRate}, e.context.Outputs[0].TimeBase)
		if err := e.send(end); err != nil {
			frame.Release()
			return err
		}
	}
	return e.context.Outputs[0].Push(frame)
}

// filter changes the samples of a channel.
//
// Parameters:
//   - samples: the samples.
func (b *equalizerBand) filter(samples []float64) {
	for s := range b.sections {
		section := &b.sections[s]
		zeros, poles, in, last := &section.zeros, &section.poles, section.in, section.out
		for i, x := range samples {
			y := float64(zeros[0] * x)
			y += float64(zeros[1]*in[0]) - float64(last[0]*poles[1])
			y += float64(zeros[2]*in[1]) - float64(last[1]*poles[2])
			y += float64(zeros[3]*in[2]) - float64(last[2]*poles[3])
			y += float64(zeros[4]*in[3]) - float64(last[3]*poles[4])
			in[0], in[1], in[2], in[3] = x, in[0], in[1], in[2]
			last[0], last[1], last[2], last[3] = y, last[0], last[1], last[2]
			samples[i] = y
		}
		section.in, section.out = in, last
	}
}

// bandShape has the values that a method of design gives for one section of a filter. The sum of high, low and middle gives the
// coefficients of a section.
type bandShape struct {
	high   float64
	low    [2]float64 // The two parts of this value. Two parts give the same rounding errors as in FFmpeg.
	middle float64
}

// coefficients returns the coefficients for a shape.
//
// Parameters:
//   - divisor: the value that divides all coefficients.
//   - center: the cosine of the center frequency.
func (s bandShape) coefficients(divisor, center float64) (c [5]float64) {
	high, low, middle := s.high, s.low[0]+s.low[1], s.middle
	c[0] = (high + 2*middle + s.low[0] + s.low[1]) / divisor
	last := (high - 2*middle + s.low[0] + s.low[1]) / divisor
	if center == 1 || center == -1 {
		c[1], c[2] = 2*center*(high-low)/divisor, last
		return c
	}
	c[1] = -4 * center * (low + middle) / divisor
	c[2] = 2 * (float64(low*(1+float64(2*center*center))) - high) / divisor
	c[3] = -4 * center * (low - middle) / divisor
	c[4] = last
	return c
}

// bandDesign is a method that calculates the coefficients for a band.
type bandDesign struct {
	// edge returns the gain at the edge of the band in dB.
	edge func(gain float64) float64
	// prepare returns a function that gives the shapes for the zeros and the poles of a section.
	//
	// The parameters are the gain, the ratio of the gain at the center to the gain at the edge, the gain at the edge, and the tangent
	// of the half width. The function gets the cosine and the sine of the angle of the section.
	prepare func(gain, ratio, edge, width float64) func(cos, sin float64) (zeros, poles bandShape)
}

// bandDesigns has the methods for the values of the parameter t.
var bandDesigns = [3]bandDesign{
	{edgeGain(0.5, func(gain float64) float64 { return gain - math.Copysign(3, gain) }), butterworthShape},
	{edgeGain(0.9, func(gain float64) float64 { return gain - math.Copysign(1, gain) }), chebyshevShape},
	{edgeGain(0.3, func(gain float64) float64 { return math.Copysign(3, gain) }), inverseChebyshevShape},
}

// edgeGain returns the function [bandDesign.edge].
//
// Parameters:
//   - factor: the factor for a gain between -6 dB and 6 dB.
//   - large: the function for the other gains.
func edgeGain(factor float64, large func(gain float64) float64) func(float64) float64 {
	return func(gain float64) float64 {
		if gain > -6 && gain < 6 {
			return gain * factor
		}
		return large(gain)
	}
}

// design calculates the coefficients of the sections.
//
// Parameters:
//   - d: the method.
//   - center, width: the frequency at the center and the width, in radians for each sample.
func (b *equalizerBand) design(d bandDesign, center, width float64) {
	gain, edge := libm.Exp10(b.gain/20), libm.Exp10(d.edge(b.gain)/20)
	ratio := math.Sqrt((float64(gain*gain) - float64(edge*edge)) / (float64(edge*edge) - 1))
	shapes, cosine := d.prepare(gain, ratio, edge, libm.Tan(width/2)), libm.Cos(center)
	for i := range b.sections {
		angle := math.Pi * ((2*float64(i+1) - 1) / 4) / 2
		zeros, poles := shapes(libm.Cos(angle), libm.Sin(angle))
		divisor := poles.high + 2*poles.middle + poles.low[0] + poles.low[1]
		b.sections[i].zeros, b.sections[i].poles = zeros.coefficients(divisor, cosine), poles.coefficients(divisor, cosine)
		b.sections[i].poles[0] = 1
	}
}

// butterworthShape is the function [bandDesign.prepare] for a band with a smooth gain.
func butterworthShape(gain, ratio, _, width float64) func(cos, sin float64) (zeros, poles bandShape) {
	g, beta := libm.Pow(gain, 0.25), float64(libm.Pow(ratio, -0.25)*width)
	return func(_, sin float64) (zeros, poles bandShape) {
		zeros = bandShape{high: g * g * beta * beta, low: [2]float64{1}, middle: g * sin * beta}
		return zeros, bandShape{high: beta * beta, low: [2]float64{1}, middle: sin * beta}
	}
}

// chebyshevShape is the function [bandDesign.prepare] for a band that has waves in the band.
func chebyshevShape(gain, ratio, edge, width float64) func(cos, sin float64) (zeros, poles bandShape) {
	root := math.Sqrt(1 + 1/float64(ratio*ratio))
	alpha := libm.Pow(1/ratio+root, 0.25)
	beta := libm.Pow(gain/ratio+float64(edge*root), 0.25)
	a, b := 0.5*(alpha-1/alpha), 0.5*(beta-1/beta)
	return func(cos, sin float64) (zeros, poles bandShape) {
		shape := func(v float64) bandShape {
			return bandShape{high: (float64(v*v) + float64(cos*cos)) * width * width, low: [2]float64{1}, middle: v * sin * width}
		}
		return shape(b), shape(a)
	}
}

// inverseChebyshevShape is the function [bandDesign.prepare] for a band that has waves outside the band.
func inverseChebyshevShape(gain, ratio, edge, width float64) func(cos, sin float64) (zeros, poles bandShape) {
	root := math.Sqrt(1 + float64(ratio*ratio))
	g := libm.Pow(gain, 0.25)
	inner, outer := libm.Pow(ratio+root, 0.25), libm.Pow(ratio+float64(edge*root), 0.25)
	a, b := (inner-1/inner)/2, (outer-g*g/outer)/2
	return func(cos, sin float64) (zeros, poles bandShape) {
		zeros = bandShape{high: g * g * width * width, low: [2]float64{b * b, g * g * cos * cos}, middle: g * b * sin * width}
		return zeros, bandShape{high: width * width, low: [2]float64{a * a, cos * cos}, middle: a * sin * width}
	}
}

// drawCurve draws the gain of a channel for each frequency.
//
// Parameters:
//   - channel: the index of the channel.
//   - color: the color.
func (e *multiBandEqualizer) drawCurve(channel int, color [4]uint8) {
	previous, last := -1, float64(e.width-1)
	for x := range e.width {
		position := float64(x)
		if e.logarithmic {
			position = libm.Pow(last, position/float64(e.width))
		}
		angle := math.Pi * position / last
		re, im, gain := libm.Cos(angle), -libm.Sin(angle), 1.0
		for i := range e.bands {
			if band := &e.bands[i]; band.channel == channel && !band.ignored && band.gain != 0 {
				for _, section := range band.sections {
					gain *= polynomialMagnitude(&section.zeros, re, im)
					gain /= polynomialMagnitude(&section.poles, re, im)
				}
			}
		}
		y := 0
		if row := (1 + float64(-20*libm.Log10(gain))/e.gainRange) * float64(e.height) / 2; math.Abs(row) <= math.MaxInt32 {
			y = min(max(int(row), 0), e.height-1)
		}
		if previous < 0 {
			previous = y
		}
		for i := min(y, previous); i <= max(y, previous); i++ {
			copy(e.picture.Data[0][i*e.picture.Linesize[0]+4*x:], color[:])
		}
		previous = y
	}
}

// polynomialMagnitude returns the absolute value of a polynomial of the order 4 for a complex number.
//
// Parameters:
//   - c: the coefficients.
//   - re, im: the two parts of the number. Its absolute value is 1.
func polynomialMagnitude(c *[5]float64, re, im float64) float64 {
	re2, im2 := float64(re*re), float64(im*im)
	real := float64(c[4]*(1-float64(8*re2*im2))) + float64(c[2]*(re2-im2)) + float64(re*(c[1]+float64(c[3]*(re2-float64(3*im2))))) + c[0]
	imaginary := im * (float64(c[3]*(float64(3*re2)-im2)) + c[1] + float64(2*re*(float64(2*c[4]*(re2-im2))+c[2])))
	return libm.Hypot(real, imaginary)
}
