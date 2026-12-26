// filter that shows the constant Q transform of sound
// Copyright (c) 2014-2015 Muhammad Faiz <mfcc64@gmail.com>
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

// Ported to Go from libavfilter/avf_showcqt.c in FFmpeg 9.1.

package visual

import (
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"
	"strings"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/eval"
	"github.com/ffmpeg-go/ffmpeg/avutil/tx"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

// These are the default limits of the frequency. Each half tone is then 16 of the 1920 columns wide.
const (
	lowestTone  = 20.01523126408007475
	highestTone = 20495.59681441799654
)

// usualWidth is the width of the picture for which the filter was made.
const usualWidth = 1920

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "showcqt", Description: "Convert input audio to a CQT (Constant/Clamped Q Transform) spectrum video output.",
		Options: []string{
			"size", "fps", "bar_h", "axis_h", "sono_h", "fullhd", "sono_v", "bar_v", "sono_g", "bar_g", "bar_t", "timeclamp", "attack",
			"basefreq", "endfreq", "coeffclamp", "tlength", "count", "fcount", "fontfile", "font", "fontcolor", "axisfile", "axis", "csp", "cscheme",
		},
		Aliases: map[string]string{
			"s": "size", "rate": "fps", "r": "fps", "volume": "sono_v", "volume2": "bar_v", "gamma": "sono_g", "gamma2": "bar_g", "tc": "timeclamp",
			"text": "axis",
		},
		Inputs: avfilter.AudioPads, Outputs: avfilter.VideoPads,
		New: newTonePlot,
	})
}

// tonePlot is the filter showcqt. The picture has a bar for each tone at the top, then the names of the tones, and the
// history of the tones at the bottom. The length of the window is shorter for higher tones.
type tonePlot struct {
	pictureOutput
	toneTexts
	bar, axis, history         int // The heights of the three parts of the picture.
	historyGamma, barGamma     float32
	transparency               float32
	clamp, attack              float64 // Times in seconds.
	lowest, highest            float64
	perPicture                 int // The number of transforms for each picture.
	perColumn                  int // The number of frequencies for each column.
	showAxis                   bool
	space                      avutil.ColorSpace
	scheme                     [6]float32 // The red, green and blue values for the left and the right channel.
	matrix                     [3][3]float32
	frequencies                []float64
	historyVolumes, barVolumes []float32
	wavelets                   []wavelet
	forward                    *tx.Transform[float32]
	samples                    []tx.Complex[float32] // The left channel is the real part.
	input                      []tx.Complex[float32]
	spectrum                   []tx.Complex[float32]
	attackWindow               []float32
	powers                     [][2]float32 // The powers of the two channels for each frequency.
	painter                    tonePainter

	capacity int             // The number of new samples that the window can have after its center.
	missing  int             // The number of samples before the next transform.
	step     avutil.Rational // The number of samples between two transforms.
	fraction int             // The sum of the fractions of the steps, with the denominator of step.
	count    int             // The number of transforms after the last picture.
}

// toneTexts has the options with expressions and names of files.
type toneTexts struct{ historyVolume, barVolume, length, color, axisFile string }

// newTonePlot makes the filter.
//
// Parameters:
//   - c: the filter in the graph.
//   - o: the options.
func newTonePlot(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
	size := avfilter.OptionSize(o, "size", [2]int{usualWidth, 1080})
	if !o.Bool("fullhd", true) {
		if size != [2]int{usualWidth, 1080} {
			return nil, errors.New("the option size needs fullhd=1")
		}
		size = [2]int{usualWidth / 2, 540}
	}
	height := func(name string) int { return o.Int(name, -1, -1, math.MaxInt32) }
	p := &tonePlot{
		pictureOutput: pictureOutput{
			context: c, width: size[0], height: size[1], rate: avutil.Option(o, "fps", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
		},
		toneTexts: toneTexts{
			historyVolume: o.String("sono_v", "16"), barVolume: o.String("bar_v", "sono_v"), length: o.String("tlength", "384*tc/(384+tc*f)"),
			color:    o.String("fontcolor", "st(0, (midi(f)-59.5)/12);st(1, if(between(ld(0),0,1), 0.5-0.5*cos(2*PI*ld(0)), 0));r(1-ld(1)) + b(ld(1))"),
			axisFile: o.String("axisfile", ""),
		},
		bar: height("bar_h"), axis: height("axis_h"), history: height("sono_h"),
		historyGamma: float32(o.Float("sono_g", 3, 1, 7)),
		barGamma:     float32(o.Float("bar_g", 1, 1, 7)),
		transparency: float32(o.Float("bar_t", 1, 0, 1)),
		clamp:        o.Float("timeclamp", .17, .002, 1),
		attack:       o.Float("attack", 0, 0, 1),
		lowest:       o.Float("basefreq", lowestTone, 10, 100000),
		highest:      o.Float("endfreq", highestTone, 10, 100000),
		perPicture:   o.Int("count", 6, 1, 30),
		perColumn:    o.Int("fcount", 0, 0, 10),
		showAxis:     o.Bool("axis", true),
		space: avutil.Choice(o, "csp", avutil.SpaceUnspecified, map[string]avutil.ColorSpace{
			"unspecified": avutil.SpaceUnspecified, "bt709": avutil.SpaceBT709, "fcc": avutil.SpaceFCC, "bt470bg": avutil.SpaceBT470BG,
			"smpte170m": avutil.SpaceSMPTE170M, "smpte240m": avutil.SpaceSMPTE240M, "bt2020ncl": avutil.SpaceBT2020NCL,
		}),
	}
	if o.String("fontfile", "") != "" || o.String("font", "") != "" {
		c.Log("the port does not read fonts, thus it ignores the options fontfile and font")
	}
	if p.perColumn == 0 {
		p.perColumn = min(max((usualWidth+p.width-1)/p.width, 1), 10)
	}
	p.setMatrix()
	if err := p.divide(); err != nil {
		return nil, err
	}
	return p, p.parseScheme(o.String("cscheme", "1|0.5|0|0|0.5|1"))
}

// divide calculates the heights of the parts that the user did not set.
func (p *tonePlot) divide() error {
	if p.axis < 0 {
		p.axis = (p.width/60 + 1) &^ 1
		switch {
		case p.bar >= 0 && p.history >= 0:
			p.axis = p.height - p.bar - p.history
		case p.bar >= 0:
			p.axis = min(p.axis, p.height-p.bar)
		case p.history >= 0:
			p.axis = min(p.axis, p.height-p.history)
		}
	}
	if p.bar < 0 {
		p.bar = (p.height - p.axis) / 2 &^ 1
		if p.history >= 0 {
			p.bar = p.height - p.history - p.axis
		}
	}
	if p.history < 0 {
		p.history = p.height - p.axis - p.bar
	}
	if (p.width|p.height|p.bar|p.axis|p.history)&1 != 0 || min(p.bar, p.axis, p.history) < 0 || p.bar+p.axis+p.history != p.height {
		return fmt.Errorf("the heights %d, %d and %d are not correct for the picture size %dx%d", p.bar, p.axis, p.history, p.width, p.height)
	}
	return nil
}

// parseScheme reads the option cscheme.
//
// Parameters:
//   - text: six numbers with the character "|" between them.
func (p *tonePlot) parseScheme(text string) error {
	parts := strings.Split(text, "|")
	if len(parts) != len(p.scheme) {
		return fmt.Errorf("the color scheme %q must have six numbers", text)
	}
	for i, part := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(part), 32)
		if err != nil || !(v >= 0 && v <= 1) {
			return fmt.Errorf("the number %q in the color scheme is not from 0 to 1", part)
		}
		p.scheme[i] = float32(v)
	}
	return nil
}

// setMatrix calculates the matrix that converts RGB to YUV.
func (p *tonePlot) setMatrix() {
	red, blue := .299, .114
	switch p.space {
	case avutil.SpaceBT709:
		red, blue = .2126, .0722
	case avutil.SpaceFCC:
		red, blue = .30, .11
	case avutil.SpaceSMPTE240M:
		red, blue = .212, .087
	case avutil.SpaceBT2020NCL:
		red, blue = .2627, .0593
	}
	green := 1 - red - blue
	p.matrix = [3][3]float32{
		{float32(219 * red), float32(219 * green), float32(219 * blue)},
		{float32(-112 * red / (1 - blue)), float32(-112 * green / (1 - blue)), 112},
		{112, float32(-112 * green / (1 - red)), float32(-112 * blue / (1 - red))},
	}
}

// Negotiate implements [avfilter.Negotiator].
func (p *tonePlot) Negotiate() error {
	sound := avfilter.AnyAudio()
	sound.SampleFormats = avfilter.NewList(avutil.SampleFloat)
	downmix, err := avutil.ParseLayout("downmix")
	if err != nil {
		return err
	}
	sound.Layouts = avfilter.NewList(avutil.Stereo, downmix)
	p.context.Inputs[0].To = sound
	p.offer(avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P, avutil.PixelFormatRGB24)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *tonePlot) ConfigureOutput(out *avfilter.Link) error {
	p.describe(out)
	rate := p.context.Inputs[0].SampleRate
	p.frequencies = toneFrequencies(p.lowest, p.highest, p.width*p.perColumn)
	if err := p.setVolumes(); err != nil {
		return err
	}
	if err := p.setTransform(rate); err != nil {
		return err
	}
	p.powers = make([][2]float32, len(p.frequencies))
	p.painter = newTonePainter(p, out.PixelFormat)
	if p.axis > 0 {
		if err := p.painter.loadAxis(p); err != nil {
			p.context.Log("the picture does not show the names of the tones: %v", err)
		}
	}
	p.missing = p.capacity
	p.step = avutil.Rational{Num: rate, Den: p.perPicture}.Mul(p.rate.Inverse())
	return nil
}

// toneFrequencies returns frequencies with the same quotient between them.
//
// Parameters:
//   - low, high: the limits.
//   - n: the number of frequencies.
func toneFrequencies(low, high float64, n int) []float64 {
	start, end, inverse := libm.Log(low), libm.Log(high), 1/float64(n)
	frequencies := make([]float64, n)
	for i := range frequencies {
		frequencies[i] = libm.Exp(start + float64(float64((float64(i)+.5)*(end-start))*inverse))
	}
	return frequencies
}

// weighting returns a function for the expressions of the volume. It gives the sensitivity of the ear.
//
// Parameters:
//   - name: the name of the function.
//   - curve: the function without the part that all curves have.
func weighting(name string, curve func(square, hertz float64) float64) eval.Function {
	return eval.Function{Name: name, Parameters: 1, Call: func(_ any, hertz, _ float64) float64 {
		return curve(float64(hertz*hertz), hertz)
	}}
}

// These are the corner frequencies of the weighting curves.
const (
	cornerLow  = float64(20.6)
	cornerHigh = float64(12200)
	cornerA1   = float64(107.7)
	cornerA2   = float64(737.9)
	cornerB    = float64(158.5)
)

// weightings has the functions for the expressions of the volume.
var weightings = []eval.Function{
	weighting("a_weighting", func(square, f float64) float64 {
		root := math.Sqrt(float64((square + cornerA1*cornerA1) * (square + cornerA2*cornerA2)))
		return cornerHigh * cornerHigh * float64(square*f*f) / float64(float64((square+cornerLow*cornerLow)*(square+cornerHigh*cornerHigh))*root)
	}),
	weighting("b_weighting", func(square, f float64) float64 {
		return cornerHigh * cornerHigh * float64(square*f) / float64(float64((square+cornerLow*cornerLow)*(square+cornerHigh*cornerHigh))*math.Sqrt(square+cornerB*cornerB))
	}),
	weighting("c_weighting", func(square, _ float64) float64 {
		return cornerHigh * cornerHigh * square / float64((square+cornerLow*cornerLow)*(square+cornerHigh*cornerHigh))
	}),
}

// toneNames has the names of the constants that all expressions have.
var toneNames = []string{"timeclamp", "tc", "frequency", "freq", "f"}

// toneValues returns the values of the constants in toneNames.
//
// Parameters:
//   - hertz: the frequency.
//   - more: the values of more constants.
func (p *tonePlot) toneValues(hertz float64, more ...float64) []float64 {
	return append([]float64{p.clamp, p.clamp, hertz, hertz, hertz}, more...)
}

// limit limits the result of an expression and shows a message if the result is not permitted.
//
// Parameters:
//   - name: the name of the option.
//   - i: the index of the frequency.
//   - v: the result.
//   - low, high: the limits.
//   - replacement: the value if v is not a number.
func (p *tonePlot) limit(name string, i int, v, low, high, replacement float64) float64 {
	switch {
	case v != v:
		p.context.Log("[%d] %s is nan, setting it to %g.", i, name, replacement)
		return replacement
	case v < low:
		p.context.Log("[%d] %s is too low (%g), setting it to %g.", i, name, v, low)
		return low
	case v > high:
		p.context.Log("[%d] %s it too high (%g), setting it to %g.", i, name, v, high)
		return high
	}
	return v
}

// setVolumes calculates the volume for each frequency. Each of the two expressions can use the result of the other one.
func (p *tonePlot) setVolumes() error {
	history, err := eval.Parse(p.historyVolume, append(toneNames[:5:5], "bar_v"), weightings...)
	if err != nil {
		return err
	}
	bar, err := eval.Parse(p.barVolume, append(toneNames[:5:5], "sono_v"), weightings...)
	if err != nil {
		return err
	}
	p.historyVolumes, p.barVolumes = make([]float32, len(p.frequencies)), make([]float32, len(p.frequencies))
	for i, hertz := range p.frequencies {
		calculate := func(name string, e *eval.Expression, other float64) float64 {
			return p.limit(name, i, e.Eval(p.toneValues(hertz, other)), 0, 100, 0)
		}
		volume := calculate("bar_v", bar, calculate("sono_v", history, 0))
		p.barVolumes[i] = float32(volume * volume)
		volume = calculate("sono_v", history, volume)
		p.historyVolumes[i] = float32(volume * volume)
	}
	return nil
}

// setTransform makes the Fourier transform and the wavelets.
//
// Parameters:
//   - rate: the sample rate.
func (p *tonePlot) setTransform(rate int) (err error) {
	size := 1 << max(int(math.Ceil(libm.Log2(float64(rate)*p.clamp))), 4)
	if p.forward, err = tx.New[float32](tx.FFT, size, false, 1, 0); err != nil {
		return err
	}
	p.samples, p.input = make([]tx.Complex[float32], size), make([]tx.Complex[float32], size)
	// The value after the last one is always zero.
	p.spectrum = make([]tx.Complex[float32], size+1)
	p.capacity = size / 2
	if p.attack > 0 {
		length := float64(rate) * p.attack
		p.capacity = min(p.capacity, int(math.Ceil(length)))
		p.attackWindow = make([]float32, p.capacity)
		for i := range p.attackWindow {
			p.attackWindow[i] = float32(nuttall(math.Pi * float64(i) / length))
		}
	}
	expression, err := eval.Parse(p.length, toneNames)
	if err != nil {
		return err
	}
	p.wavelets = make([]wavelet, len(p.frequencies))
	for i, hertz := range p.frequencies {
		if hertz > .5*float64(rate) {
			continue
		}
		length := p.limit("tlength", i, expression.Eval(p.toneValues(hertz)), .001, p.clamp, p.clamp)
		width := 8 * float64(size) / float64(length*float64(rate))
		center := float64(hertz*float64(size)) / float64(rate)
		start := int(max(0, math.Ceil(center-float64(.5*width))))
		end := int(min(float64(size), math.Floor(center+float64(.5*width))))
		kernel := make([]float32, max(end-start+1, 0))
		scale := 1 / float64(size)
		for j := range kernel {
			factor := scale
			if (start+j)&1 != 0 {
				factor = -scale
			}
			kernel[j] = float32(nuttall(float64(2*math.Pi*(float64(start+j)-center))*(1/width)) * factor)
		}
		p.wavelets[i] = wavelet{start: start, kernel: kernel}
	}
	return nil
}

// nuttall returns the value of the Nuttall window.
//
// Parameters:
//   - angle: the position in the window from -pi to pi.
func nuttall(angle float64) float64 {
	return .355768 + float64(.487396*libm.Cos(angle)) + float64(.144232*libm.Cos(2*angle)) + float64(.012604*libm.Cos(3*angle))
}

// Activate implements [avfilter.Activator].
func (p *tonePlot) Activate() error {
	if p.context.StopIfClosed() {
		return nil
	}
	in, out := p.context.Inputs[0], p.context.Outputs[0]
	size := (p.step.Num + p.fraction) / p.step.Den
	if sound := in.NextSamples(size, size); sound != nil {
		defer sound.Release()
		sent, err := p.collect(sound)
		if !sent && err == nil {
			p.context.SetReady()
		}
		return err
	}
	if status, pts := in.Status(); status != nil {
		pts = avutil.RescaleTime(pts, in.TimeBase, out.TimeBase)
		if status == io.EOF {
			var err error
			if pts, err = p.finish(pts); err != nil {
				return err
			}
		}
		out.Finish(status, pts)
		return nil
	}
	return p.context.ForwardRequest()
}

// collect adds samples to the window and does the transforms. It returns true if it sent a picture.
//
// Parameters:
//   - sound: the samples.
func (p *tonePlot) collect(sound *avutil.Frame) (sent bool, err error) {
	in := p.context.Inputs[0]
	samples := avutil.View[float32](sound.Data[0])[:2*sound.Samples]
	for len(samples) > 0 {
		n := min(p.missing, len(samples)/2)
		position := len(p.samples)/2 + p.capacity - p.missing
		for i := max(0, -position); i < n; i++ {
			p.samples[position+i] = tx.Complex[float32]{Re: samples[2*i], Im: samples[2*i+1]}
		}
		samples = samples[2*n:]
		if p.missing -= n; p.missing > 0 {
			break
		}
		picture, err := p.plot()
		if err != nil {
			return sent, err
		}
		if picture != nil {
			used := int64(sound.Samples - len(samples)/2 - p.capacity)
			picture.PTS = sound.PTS + avutil.RescaleTime(used, avutil.Rational{Num: 1, Den: in.SampleRate}, in.TimeBase)
			sent = true
			if err := p.send(picture); err != nil {
				return sent, err
			}
		}
		p.missing = p.advance()
	}
	return sent, nil
}

// advance removes the oldest samples from the window. It returns the number of samples.
func (p *tonePlot) advance() int {
	sum := p.step.Num + p.fraction
	step := sum / p.step.Den
	p.fraction = sum % p.step.Den
	if used := len(p.samples)/2 + p.capacity; step < used {
		copy(p.samples, p.samples[step:used])
	}
	return step
}

// finish shows the last samples. It returns the end time.
//
// Parameters:
//   - pts: the time in the time base of the output.
func (p *tonePlot) finish(pts int64) (int64, error) {
	for p.missing < p.capacity {
		position := len(p.samples)/2 + p.capacity - p.missing
		clear(p.samples[max(position, 0):][:p.missing+min(position, 0)])
		picture, err := p.plot()
		if err != nil {
			return pts, err
		}
		p.missing += p.advance()
		pts++
		if picture != nil {
			picture.PTS, picture.Duration = pts, 1
			return pts, p.context.Outputs[0].Push(picture)
		}
	}
	return pts, nil
}

// plot does one transform. It returns a picture after the first of perPicture transforms, or nil after the others.
func (p *tonePlot) plot() (*avutil.Frame, error) {
	copy(p.input, p.samples)
	for i, factor := range p.attackWindow {
		sample := &p.input[len(p.input)/2+i]
		sample.Re *= factor
		sample.Im *= factor
	}
	p.forward.Complex(p.spectrum[:len(p.input)], p.input, 1)
	for i := range p.wavelets {
		p.powers[i] = p.wavelets[i].powers(p.spectrum)
	}
	if p.count == 0 {
		p.painter.setBars(p)
	}
	p.painter.setColors(p)
	if p.history > 0 {
		p.painter.addHistory()
	}
	var picture *avutil.Frame
	if p.count == 0 {
		var err error
		if picture, err = p.context.Outputs[0].NewVideoFrame(); err != nil {
			return nil, err
		}
		picture.SampleAspect, picture.Color.Range, picture.Color.Space = avutil.Rational{Num: 1, Den: 1}, avutil.RangeLimited, p.space
		p.painter.paint(picture)
	}
	p.count = (p.count + 1) % p.perPicture
	return picture, nil
}

// powers returns the powers of the left and the right channel for one frequency. The left channel is the real part of the
// input, thus the spectrum has the sum of two spectra. The value for the negative frequency separates them.
//
// Parameters:
//   - spectrum: the spectrum and one more value.
func (w *wavelet) powers(spectrum []tx.Complex[float32]) [2]float32 {
	var a, b tx.Complex[float32]
	last := len(spectrum) - 1 - w.start
	for i, factor := range w.kernel {
		low, high := spectrum[w.start+i], spectrum[last-i]
		a.Re += float32(factor * low.Re)
		a.Im += float32(factor * low.Im)
		b.Re += float32(factor * high.Re)
		b.Im += float32(factor * high.Im)
	}
	left := tx.Complex[float32]{Re: a.Re + b.Re, Im: a.Im - b.Im}
	right := tx.Complex[float32]{Re: b.Im + a.Im, Im: b.Re - a.Re}
	return [2]float32{
		float32(left.Re*left.Re) + float32(left.Im*left.Im), float32(right.Re*right.Re) + float32(right.Im*right.Im),
	}
}

// Close implements [avfilter.Closer].
func (p *tonePlot) Close() {
	p.painter.close()
	p.pictureOutput.Close()
}
