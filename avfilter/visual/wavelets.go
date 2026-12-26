// filter that shows the wavelet transform of sound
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

// Ported to Go from libavfilter/avf_showcwt.c in FFmpeg 9.1.

package visual

import (
	"fmt"
	"io"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "showcwt", Description: "Convert input audio to a CWT (Continuous Wavelet Transform) spectrum video output.",
		Options: []string{
			"size", "rate", "scale", "iscale", "min", "max", "imin", "imax", "logb", "deviation", "pps", "mode", "slide", "direction", "bar", "rotation",
		},
		Aliases: map[string]string{"s": "size", "r": "rate"},
		Inputs:  avfilter.AudioPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			size := avfilter.OptionSize(o, "size", [2]int{640, 512})
			direction := o.NamedInt("direction", 0, 0, 3, map[string]int{"lr": 0, "rl": 1, "ud": 2, "du": 3})
			return &waveletPlot{
				pictureOutput: pictureOutput{context: c, width: size[0], height: size[1]},
				fps:           o.String("rate", "25"),
				curve: avutil.Choice(o, "scale", frequencyLinear, map[string]frequencyCurve{
					"linear": frequencyLinear, "log": frequencyLogarithm, "bark": frequencyBark, "mel": frequencyMel, "erbs": frequencyERB,
					"sqrt": frequencySquareRoot, "cbrt": frequencyCubeRoot, "qdrt": frequencyFourthRoot, "fm": frequencyModulation,
				}),
				intensity: o.NamedInt("iscale", 0, 0, 4, map[string]int{"log": 0, "linear": 1, "sqrt": 2, "cbrt": 3, "qdrt": 4}),
				lowest:    float32(o.Float("min", 20, 1, 192000)),
				highest:   float32(o.Float("max", 20000, 1, 192000)),
				darkest:   float32(o.Float("imin", 0, 0, 1)),
				brightest: float32(o.Float("imax", 1, 0, 1)),
				basis:     float32(o.Float("logb", .0001, 0, 1)),
				deviation: float32(o.Float("deviation", 1, 0, 100)),
				perSecond: o.Int("pps", 64, 1, 1024),
				mode:      o.NamedInt("mode", 0, 0, 4, map[string]int{"magnitude": 0, "phase": 1, "magphase": 2, "channel": 3, "stereo": 4}),
				slide:     avutil.Choice(o, "slide", slideReplace, map[string]slideMode{"replace": slideReplace, "scroll": slideScroll, "frame": slideFull}),
				vertical:  direction >= 2,
				backward:  direction%2 == 1,
				barRatio:  float32(o.Float("bar", 0, 0, 1)),
				rotation:  float32(o.Float("rotation", 0, -1, 1)),
				lastPTS:   avutil.NoTimestamp,
				endPTS:    avutil.NoTimestamp,
			}, nil
		},
	})
}

// frequencyCurve is a curve for the axis of the frequency.
type frequencyCurve int

const (
	frequencyLinear frequencyCurve = iota
	frequencyLogarithm
	frequencyBark
	frequencyMel
	frequencyERB
	frequencySquareRoot
	frequencyCubeRoot
	frequencyFourthRoot
	frequencyModulation
)

// position returns the position of a frequency on the axis.
//
// Parameters:
//   - hertz: the frequency.
func (c frequencyCurve) position(hertz float32) float32 {
	switch c {
	case frequencyLogarithm:
		return libm.Log32(hertz) / math.Ln2
	case frequencyBark:
		return 6 * libm.Asinh32(hertz/600)
	case frequencyMel:
		return 2595 * libm.Log1032(1+hertz/700)
	case frequencyERB:
		return 11.17268 * libm.Log32(1+float32(46.06538*hertz)/(hertz+14678.49))
	case frequencySquareRoot:
		return squareRoot(hertz)
	case frequencyCubeRoot:
		return libm.Cbrt32(hertz)
	case frequencyFourthRoot:
		return libm.Pow32(hertz, .25)
	case frequencyModulation:
		return libm.Pow32(9*float32(hertz*hertz)/4, 1.0/3)
	}
	return hertz
}

// frequency returns the frequency at a position on the axis, and its derivative.
//
// Parameters:
//   - x: the position.
func (c frequencyCurve) frequency(x float32) (hertz, slope float32) {
	switch c {
	case frequencyLogarithm:
		hertz = libm.Pow32(2, x)
		return hertz, math.Ln2 * hertz
	case frequencyBark:
		hertz = 600 * libm.Sinh32(x/6)
		return hertz, squareRoot(float32(hertz*hertz)+360000) / 6
	case frequencyMel:
		hertz = float32(700 * (libm.Pow32(10, x/2595) - 1))
		return hertz, float32(float32(hertz+700)*math.Ln10) / 2595
	case frequencyERB:
		hertz = 676170.4/(47.06538-libm.Exp32(x*.08950404)) - 14678.49
		return hertz, (float32(hertz*hertz) + float32(14990.4*hertz) + 4577850) / 160514
	case frequencySquareRoot:
		hertz = x * x
		return hertz, 2 * squareRoot(hertz)
	case frequencyCubeRoot:
		hertz = x * x * x
		return hertz, 3 * libm.Pow32(hertz, 2.0/3)
	case frequencyFourthRoot:
		hertz = x * x * x * x
		return hertz, 4 * libm.Pow32(hertz, 3.0/4)
	case frequencyModulation:
		hertz = 2 * libm.Pow32(x, 3.0/2) / 3
		return hertz, squareRoot(hertz)
	}
	return x, 1
}

// wavelet is the filter for one frequency. It is a bell curve around the frequency in the spectrum.
type wavelet struct {
	start  int // The index of the first factor in the spectrum. It can be negative.
	kernel []float32
}

// newWavelet calculates the factors for a frequency.
//
// Parameters:
//   - frequency: the index of the frequency in the spectrum.
//   - deviation: the inverse of the width of the curve.
//   - size: the size of the spectrum.
func newWavelet(frequency, deviation float32, size int) (wavelet, error) {
	reach := float32(12 * squareRoot(1/deviation))
	start := int(max(frequency-reach-.5, float32(-size)))
	end := int(min(frequency+reach-.5, float32(size+start)))
	first, last := end, start-1
	kernel := make([]float32, max(end-start, 0))
	for i := range kernel {
		distance := float32(start+i) + .5 - frequency
		kernel[i] = libm.Exp32(float32(-distance*distance) * deviation)
		if kernel[i] != 0 {
			first, last = min(first, start+i), start+i
		}
	}
	if first > last {
		return wavelet{}, fmt.Errorf("the deviation is too small for the frequency with the index %g", frequency)
	}
	return wavelet{start: first, kernel: kernel[first-start : last+1-start]}, nil
}

// apply multiplies the spectrum with the factors and adds the results that have the same frequency at the lower sample
// rate of the output. The sizes of the two spectra are powers of two.
//
// Parameters:
//   - dst: the spectrum for the output. The function clears it first.
//   - src: the spectrum of the sound.
func (w *wavelet) apply(dst, src []tx.Complex[float32]) {
	clear(dst)
	for i := 0; i < len(w.kernel); {
		from, to := (w.start+i)&(len(src)-1), (w.start+i)&(len(dst)-1)
		n := min(len(w.kernel)-i, len(src)-from, len(dst)-to)
		values, sums := src[from:from+n], dst[to:to+n]
		for j, factor := range w.kernel[i : i+n] {
			sums[j].Re += float32(values[j].Re * factor)
			sums[j].Im += float32(values[j].Im * factor)
		}
		i += n
	}
}

// waveletPlot is the filter showcwt. It divides the sound into blocks that overlap. For each frequency, it calculates the
// wavelet transform of a block with the Fourier transform, at a low sample rate. Then it draws the lines of the block.
type waveletPlot struct {
	pictureOutput
	fps       string // The rate of the pictures, or "auto".
	curve     frequencyCurve
	intensity int     // The curve for the intensity.
	lowest    float32 // The lowest frequency.
	highest   float32
	darkest   float32 // The smallest intensity.
	brightest float32
	basis     float32 // The basis of the logarithm for the intensity.
	deviation float32
	perSecond int // The number of lines in one second.
	mode      int // Show the magnitude, the phase, the two, the channels or the difference between two channels.
	slide     slideMode
	vertical  bool // The time goes from the top to the bottom or back.
	backward  bool
	barRatio  float32
	rotation  float32

	bar, lines int // The number of lines in the bar and in the other part of the picture.
	position   int // The position of the next line.
	wavelets   []wavelet
	forward    *tx.Transform[float32]
	inverse    *tx.Transform[float32]
	block      [][]float32             // The last samples of each channel.
	input      []tx.Complex[float32]   // The block with zeros before and after it.
	spectrum   []tx.Complex[float32]   // The spectrum of the input.
	narrow     []tx.Complex[float32]   // The spectrum for one frequency.
	result     []tx.Complex[float32]   // The transform of narrow.
	values     [][]tx.Complex[float32] // The transform for each frequency, for the lines of all channels.
	overlaps   [][]tx.Complex[float32] // The part of the transform for the next block.
	heights    []float32               // The level for each line of the bar.
	hues       [][2]float32            // The factors for the colors of each channel.
	turn       [2]float32              // The cosine and the sine of the rotation.
	logScale   float32

	filled   int  // The number of new samples in the block.
	line     int  // The number of lines from the block that are in the picture.
	step     int  // The number of lines in a block.
	ended    bool // There is no more sound.
	complete bool // The picture has all its lines.
	blockPTS int64
	lastPTS  int64 // The time of the last picture in the time base of the output.
	endPTS   int64
}

// Negotiate implements [avfilter.Negotiator].
func (p *waveletPlot) Negotiate() error {
	p.context.Inputs[0].To = avfilter.AnyAudio()
	p.context.Inputs[0].To.SampleFormats = avfilter.NewList(avutil.SampleFloatPlanar)
	p.offer(lumaPixels...)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *waveletPlot) ConfigureOutput(out *avfilter.Link) (err error) {
	in := p.context.Inputs[0]
	length, bands := p.width, p.height
	if p.vertical {
		length, bands = bands, length
	}
	p.bar = int(float32(length) * p.barRatio)
	p.lines = length - p.bar
	p.heights = make([]float32, p.bar)
	for i := range p.heights {
		height := p.bar - i
		if p.backward {
			height = i
		}
		p.heights[i] = float32(height) * (1 / float32(p.bar))
	}
	p.restart()
	low, high := p.lowest, min(p.highest, float32(in.SampleRate)*.5)
	if low >= high {
		return fmt.Errorf("the lowest frequency %g must be lower than the highest frequency %g", low, high)
	}
	if err = p.makeTables(in, bands, p.curve.position(low), p.curve.position(high)); err != nil {
		return err
	}
	if p.rate = (avutil.Rational{Num: in.SampleRate, Den: len(p.block[0])}); p.fps != "auto" {
		if p.rate, err = avutil.ParseFrameRate(p.fps); err != nil {
			return err
		}
	}
	p.describe(out)
	p.canvas, err = p.newCanvas()
	return err
}

// makeTables calculates the wavelets and makes the memory for the blocks.
//
// Parameters:
//   - in: the input.
//   - bands: the number of frequencies.
//   - low, high: the first and the last position on the axis of the frequency.
func (p *waveletPlot) makeTables(in *avfilter.Link, bands int, low, high float32) (err error) {
	// This is the smallest product of the time and the frequency (the limit of Gabor).
	width := squareRoot(float32(float64(p.deviation) / (4 * math.Pi)))
	centers, widths := make([]float32, bands), make([]float32, bands)
	for y := range bands {
		center, slope := p.curve.frequency(float32((high-low)*(1-float32(y)/float32(bands))) + low)
		if p.curve == frequencyLinear {
			slope = (high - low) / float32(bands)
		} else {
			slope *= (high - low) / float32(bands)
		}
		centers[y], widths[y] = center, slope*width
	}
	longest := float32(in.SampleRate) * (1 / widths[bands-1])
	block := powerAbove(int(min(max(longest, 1), 65536)))
	size := powerAbove(block)
	samples := int(max(1, avutil.Rescale(int64(block), int64(p.perSecond), int64(in.SampleRate), avutil.RoundNearest)))
	narrow := powerAbove(samples)
	p.step = narrow / 2
	if p.forward, err = tx.New[float32](tx.FFT, size, false, 1, 0); err != nil {
		return err
	}
	if p.inverse, err = tx.New[float32](tx.FFT, narrow, true, 1, 0); err != nil {
		return err
	}
	p.wavelets = make([]wavelet, bands)
	factor := float32(size) / float32(in.SampleRate)
	for y := range p.wavelets {
		deviation := 1 / float32(widths[y]*factor*float32(samples))
		if p.wavelets[y], err = newWavelet(centers[y]*factor, deviation, size); err != nil {
			return err
		}
	}
	channels := in.Layout.Channels
	p.input, p.spectrum = make([]tx.Complex[float32], size), make([]tx.Complex[float32], size)
	p.narrow, p.result = make([]tx.Complex[float32], narrow), make([]tx.Complex[float32], narrow)
	p.block, p.hues = make([][]float32, channels), make([][2]float32, channels)
	for c := range p.block {
		p.block[c] = make([]float32, block)
		angle := float32(2 * math.Pi * float64(float32(float32(c)*(1/float32(channels)))+p.rotation))
		p.hues[c] = [2]float32{libm.Sin32(angle), libm.Cos32(angle)}
	}
	p.values, p.overlaps = make([][]tx.Complex[float32], bands), make([][]tx.Complex[float32], bands)
	for y := range bands {
		p.values[y], p.overlaps[y] = make([]tx.Complex[float32], channels*p.step), make([]tx.Complex[float32], channels*p.step)
	}
	rotation := float32(float64(p.rotation) * math.Pi)
	p.turn = [2]float32{libm.Cos32(rotation), libm.Sin32(rotation)}
	p.logScale = 1 / libm.Log32(p.basis)
	return nil
}

// powerAbove returns the smallest power of two that is larger than a number.
//
// Parameters:
//   - n: the number.
func powerAbove(n int) int { return 1 << bits.Len(uint(n)) }

// restart moves the position to the first line.
func (p *waveletPlot) restart() {
	p.position = p.bar
	if p.backward {
		p.position = max(p.lines-1, 0)
	}
}

// Activate implements [avfilter.Activator].
func (p *waveletPlot) Activate() error {
	if p.context.StopIfClosed() {
		return nil
	}
	in, out := p.context.Inputs[0], p.context.Outputs[0]
	size := len(p.block[0])
	if p.filled < size {
		if p.ended {
			p.filled = size
		} else if sound := in.NextSamples(1, size-p.filled); sound != nil {
			p.collect(sound)
			sound.Release()
		}
	}
	if p.filled >= size {
		if p.line == 0 {
			p.analyze()
		}
		if sent, err := p.show(); sent || err != nil {
			return err
		}
	}
	if p.ended {
		if p.slide == slideFull {
			if _, err := p.show(); err != nil {
				return err
			}
		}
		out.Finish(io.EOF, p.endPTS)
		return nil
	}
	if status, pts := in.Status(); status != nil {
		if status != io.EOF {
			out.Finish(status, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase))
			return nil
		}
		p.ended, p.endPTS = true, avutil.RescaleTime(pts, in.TimeBase, out.TimeBase)
	}
	if p.ended || p.filled >= size || in.QueuedSamples() > 0 {
		p.context.SetReady()
		return nil
	}
	return p.context.ForwardRequest()
}

// collect adds samples to the block.
//
// Parameters:
//   - sound: the samples.
func (p *waveletPlot) collect(sound *avutil.Frame) {
	in, out := p.context.Inputs[0], p.context.Outputs[0]
	for c, block := range p.block {
		shift(block, avutil.View[float32](sound.Data[c])[:sound.Samples], sound.Samples)
	}
	if p.filled == 0 {
		p.blockPTS = sound.PTS
		if p.lastPTS == avutil.NoTimestamp {
			p.lastPTS = avutil.RescaleTime(sound.PTS, in.TimeBase, out.TimeBase) - 1
		}
	}
	p.filled += sound.Samples
}

// analyze calculates the wavelet transform of the block.
func (p *waveletPlot) analyze() {
	size := len(p.block[0])
	scale := 1 / float32(len(p.input))
	for c, block := range p.block {
		padded := p.input[(len(p.input)-size)/2:]
		for i, x := range block {
			padded[i].Re = x
		}
		p.forward.Complex(p.spectrum, p.input, 1)
		for i := range p.spectrum {
			p.spectrum[i].Re *= scale
			p.spectrum[i].Im *= scale
		}
		for y := range p.wavelets {
			p.wavelets[y].apply(p.narrow, p.spectrum)
			p.inverse.Complex(p.result, p.narrow, 1)
			values, overlap := p.values[y][c*p.step:][:p.step], p.overlaps[y][c*p.step:][:p.step]
			for i, v := range p.result[:p.step] {
				values[i] = tx.Complex[float32]{Re: v.Re + overlap[i].Re, Im: v.Im + overlap[i].Im}
			}
			copy(overlap, p.result[p.step:])
		}
	}
}

// show draws the next line of the block. It returns true if it sent a picture.
func (p *waveletPlot) show() (bool, error) {
	if p.slide == slideScroll && p.lines > 0 {
		p.scroll()
	}
	for y := range p.wavelets {
		p.drawValue(y)
	}
	p.advance()
	if p.slide == slideFull && p.ended {
		p.eraseRest()
	}
	line, size := p.line, len(p.block[0])
	if p.line++; p.line >= p.step {
		p.line, p.filled = 0, 0
	}
	if p.slide == slideFull {
		if !p.complete && !p.ended {
			return false, nil
		}
		line = 0 // The time of the picture is the time of the block.
	}
	in, out := p.context.Inputs[0], p.context.Outputs[0]
	offset := avutil.Rescale(int64(line), int64(size), int64(p.step), avutil.RoundNearest) - int64((len(p.input)-size)/2)
	offset = avutil.RescaleTime(offset, avutil.Rational{Num: 1, Den: in.SampleRate}, in.TimeBase)
	p.canvas.PTS = p.blockPTS + offset
	pts := avutil.RescaleTime(p.canvas.PTS, in.TimeBase, out.TimeBase)
	if p.lastPTS >= pts {
		return false, nil
	}
	p.lastPTS, p.complete = pts, false
	picture, err := p.canvas.Copy()
	if err != nil {
		return false, err
	}
	return true, p.send(picture)
}

// scroll moves the old lines.
func (p *waveletPlot) scroll() {
	direction := -1
	if p.backward {
		direction = 1
	}
	if !p.vertical {
		scroll(p.canvas, 0, 0, p.width, p.height, false, direction)
		return
	}
	top := p.bar
	if p.backward {
		top = 0
	}
	scroll(p.canvas, 0, top, p.width, p.lines, true, direction)
}

// advance sets the position of the next line.
func (p *waveletPlot) advance() {
	if p.slide == slideScroll {
		p.restart()
		return
	}
	if p.backward {
		p.position--
	} else {
		p.position++
	}
	if p.position < 0 || p.position >= p.bar+p.lines {
		p.restart()
		p.complete = true
	}
}

// eraseRest erases the lines of the last picture that have no new values.
func (p *waveletPlot) eraseRest() {
	start, count := p.position, p.bar+p.lines-p.position
	if p.backward {
		start, count = 0, min(p.position+1, p.lines)
	}
	if p.vertical {
		erase(p.canvas, 0, start, p.width, count)
	} else {
		erase(p.canvas, start, 0, count, p.height)
	}
}

// pixel returns the index of a pixel in a plane.
//
// Parameters:
//   - plane: the plane.
//   - line: the position of the line.
//   - y: the index of the frequency.
func (p *waveletPlot) pixel(plane, line, y int) int {
	if p.vertical {
		return line*p.canvas.Linesize[plane] + p.width - 1 - y
	}
	return y*p.canvas.Linesize[plane] + line
}

// level returns the position of a magnitude on the scale from 0 to 1.
//
// Parameters:
//   - v: the complex number.
func (p *waveletPlot) level(v tx.Complex[float32]) float32 {
	size := magnitude(v) + p.darkest
	if p.intensity == 0 {
		return clip(p.brightest - clip(libm.Log32(size)*p.logScale))
	}
	size = p.brightest - libm.Exp32(size/p.logScale)
	switch p.intensity {
	case 2:
		size = squareRoot(size)
	case 3:
		size = libm.Cbrt32(size)
	case 4:
		size = libm.Pow32(size, .25)
	}
	return clip(size)
}

// clip limits a value to the range from 0 to 1. If the value is not a number, the result is 0.
//
// Parameters:
//   - v: the value.
func clip(v float32) float32 {
	if v > 0 {
		return min(v, 1)
	}
	return 0
}

// drawValue draws the pixel for one frequency in the present line, and the bar.
//
// Parameters:
//   - y: the index of the frequency.
func (p *waveletPlot) drawValue(y int) {
	color := [3]float32{0, .5, .5}
	values := p.values[y][p.line:]
	switch p.mode {
	case 0:
		color[0] = p.level(values[0])
	case 1:
		color[0] = float32(.5 + float64(.5*libm.Atan232(values[0].Im, values[0].Re))/math.Pi)
	case 2:
		color[0] = p.level(values[0])
		color[1] = float32(.5 + float64(float32(.5*libm.Atan232(values[0].Im, values[0].Re))*color[0])/math.Pi)
		color[2] = 1 - color[1]
	case 3:
		share := 1 / float32(len(p.hues))
		for c, hue := range p.hues {
			level := float32(p.level(values[c*p.step]) * share)
			color[0] += level
			color[1] += float32(level * hue[0])
			color[2] += float32(level * hue[1])
		}
	default:
		color = p.compareChannels(values)
	}
	if p.lines > 0 {
		planes := 3
		if p.mode < 2 {
			planes = 1
		}
		for i, v := range color[:planes] {
			p.canvas.Data[i][p.pixel(i, p.position, y)] = roundByte(v * 255)
		}
		if len(p.canvas.Data) > 3 {
			p.canvas.Data[3][p.pixel(3, p.position, y)] = roundByte(color[0] * 255)
		}
	}
	if p.bar > 0 {
		p.drawBar(y, color)
	}
}

// compareChannels returns the color for the difference between the first two channels.
//
// Parameters:
//   - values: the values of the channels. The distance between two channels is step.
func (p *waveletPlot) compareChannels(values []tx.Complex[float32]) [3]float32 {
	left, right := values[0], values[0]
	if len(p.hues) > 1 {
		right = values[p.step]
	}
	sum := p.level(tx.Complex[float32]{Re: left.Re + right.Re, Im: left.Im + right.Im})
	a, b := p.level(left), p.level(right)
	u := libm.Sin32(float32(float64(b-a) * (math.Pi / 2)))
	v := libm.Sin32(float32(float64(a-b) * (math.Pi / 2)))
	return [3]float32{
		sum,
		.5 + float32(float32(.5*sum)*(float32(u*p.turn[0])-float32(v*p.turn[1]))),
		.5 + float32(float32(.5*sum)*(float32(u*p.turn[1])+float32(v*p.turn[0]))),
	}
}

// drawBar draws the bar for one frequency. Its length shows the present level.
//
// Parameters:
//   - y: the index of the frequency.
//   - color: the luma and the two chroma components from 0 to 1.
func (p *waveletPlot) drawBar(y int, color [3]float32) {
	inverse, first := 1/(color[0]+.0001), 0
	if p.backward {
		first = p.lines
	}
	for plane, v := range color {
		data, step := p.canvas.Data[plane][p.pixel(plane, first, y):], 1
		if p.vertical {
			step = p.canvas.Linesize[plane]
		}
		shade, black := byte(0), byte(0)
		if plane > 0 {
			shade, black = roundByte(float32((v-.5)*128)+128), 128
		}
		for i, height := range p.heights {
			value := black
			if color[0] > height {
				value = shade
				if plane == 0 {
					value = byte(math.RoundToEven(float64(float32(v*float32((v-height)*inverse)) * 255)))
				}
			}
			data[i*step] = value
		}
	}
}
