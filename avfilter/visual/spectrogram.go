// filters that show the spectrum of sound over the time
// Copyright (c) 2012-2013 Clément Bœsch
// Copyright (c) 2013 Rudolf Polzer <divverent@xonotic.org>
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

// Ported to Go from libavfilter/avf_showspectrum.c in FFmpeg 9.1.

package visual

import (
	"errors"
	"fmt"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avfilter"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/avutil/tx"
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
)

// spectrogramOptions has the options that the two filters have.
var spectrogramOptions = []string{
	"size", "mode", "color", "scale", "fscale", "saturation", "win_func", "orientation", "gain", "legend", "rotation", "start", "stop",
	"drange", "limit", "opacity",
}

func init() {
	register(kind{
		name: "showspectrum", description: "Convert input audio to a spectrum video output.",
		options: append([]string{"slide", "overlap", "data", "fps"}, spectrogramOptions...), aliases: map[string]string{"s": "size"},
		samples: []avutil.SampleFormat{avutil.SampleFloatPlanar}, pixels: spectrogramPixels, ownRate: true,
		make: func(o *avutil.Options) (painter, error) {
			s := &spectrumHistory{
				spectrogram: newSpectrogram(o, 0, scaleSquareRoot, false),
				size:        avfilter.OptionSize(o, "size", [2]int{640, 512}),
				slide: avutil.Choice(o, "slide", slideReplace, map[string]slideMode{
					"replace": slideReplace, "scroll": slideScroll, "fullframe": slideFull, "rscroll": slideBack, "lreplace": slideReplaceBack,
				}),
				overlap: float32(o.Float("overlap", 0, 0, 1)),
				fps:     o.String("fps", "auto"),
				last:    avutil.NoTimestamp,
			}
			s.data = o.NamedInt("data", 0, 0, 2, map[string]int{"magnitude": 0, "phase": 1, "uphase": 2})
			return s, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "showspectrumpic", Description: "Convert input audio to a spectrum video output single picture.",
		Options: spectrogramOptions, Aliases: map[string]string{"s": "size"},
		Inputs: avfilter.AudioPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			return &spectrumSummary{
				summary:     newSummary(c, avfilter.OptionSize(o, "size", [2]int{4096, 2048})),
				spectrogram: newSpectrogram(o, 1, scaleLogarithm, true),
			}, nil
		},
	})
}

// spectrogramPixels has the pixel formats of the two filters.
var spectrogramPixels = []avutil.PixelFormat{avutil.PixelFormatYUV444P, avutil.PixelFormatYUVJ444P, avutil.PixelFormatYUVA444P}

// spectrumScale is a curve for the magnitudes.
type spectrumScale int

const (
	scaleLinear spectrumScale = iota
	scaleSquareRoot
	scaleCubeRoot
	scaleLogarithm
	scaleFourthRoot
	scaleFifthRoot
)

// spectrogram draws the spectrum of the sound as one line of a picture for each time. If the lines are vertical, the
// lowest frequency is at the bottom. If they are horizontal, the lowest frequency is on the left.
type spectrogram struct {
	spectrum
	spectrumColors
	horizontal  bool // The lines are horizontal.
	scale       spectrumScale
	logarithmic bool // The curve for the frequency is logarithmic.
	gain        float32
	legend      bool
	start, stop int // The range of frequencies. If stop is 0, all frequencies are in the picture.
	dynamics    float32
	limit       float32
	data        int // Show the magnitude (0), the phase (1) or the continuous phase (2).

	width, height int // The size of the part of the picture with the spectrum.
	left, top     int // The position of this part.
	rate          int // The sample rate.
	layout        string
	lowest        float32 // The value for the level 0.
	highest       float32 // The value for the level 1.
	zoom          *chirpTransform
	factor        float32     // The factor for the magnitudes.
	samples       [][]float32 // The samples in the window for each channel.
	values        [][]float32 // The magnitudes or the phases for each channel.
	levels        []float32
	positions     []float32 // The index in levels for each pixel if the curve is logarithmic.
	strengths     [][3]float32
	line          [][4]float32 // The sum of the colors for each pixel of a line.
	position      int          // The position of the next line.
}

// newSpectrogram reads the options that the two filters have.
//
// Parameters:
//   - o: the options.
//   - palette: the default palette.
//   - scale: the default curve for the magnitudes.
//   - legend: the default for the legend.
func newSpectrogram(o *avutil.Options, palette int, scale spectrumScale, legend bool) spectrogram {
	const largest = math.MaxInt32
	return spectrogram{
		spectrum:       spectrum{shape: windowShape(o)},
		spectrumColors: newSpectrumColors(o, palette),
		horizontal:     o.NamedInt("orientation", 0, 0, 1, map[string]int{"vertical": 0, "horizontal": 1}) == 1,
		scale: avutil.Choice(o, "scale", scale, map[string]spectrumScale{
			"lin": scaleLinear, "sqrt": scaleSquareRoot, "cbrt": scaleCubeRoot, "log": scaleLogarithm, "4thrt": scaleFourthRoot, "5thrt": scaleFifthRoot,
		}),
		logarithmic: o.NamedInt("fscale", 0, 0, 1, map[string]int{"lin": 0, "log": 1}) == 1,
		gain:        float32(o.Float("gain", 1, 0, 128)),
		legend:      o.Bool("legend", legend),
		start:       o.Int("start", 0, 0, largest),
		stop:        o.Int("stop", 0, 0, largest),
		dynamics:    float32(o.Float("drange", 120, 10, 200)),
		limit:       float32(o.Float("limit", 0, -100, 100)),
	}
}

// lines returns the number of lines in a picture.
func (g *spectrogram) lines() int {
	if g.horizontal {
		return g.height
	}
	return g.width
}

// prepare makes the tables. It adds the space for the legend to the size of the output.
//
// Parameters:
//   - p: the output. Its size is the size of the part with the spectrum.
//   - in: the input.
func (g *spectrogram) prepare(p *pictureOutput, in *avfilter.Link) error {
	g.channels, g.rate, g.layout = in.Layout.Channels, in.SampleRate, in.Layout.String()
	g.lowest = libm.Exp32(float32(float64(g.limit-g.dynamics) * math.Ln10 / 20))
	g.highest = libm.Exp32(float32(float64(g.limit) * math.Ln10 / 20))
	g.stop = min(g.stop, g.rate/2)
	if (g.stop != 0 || g.start != 0) && g.stop <= g.start {
		return errors.New("the stop frequency must be higher than the start frequency")
	}
	g.width, g.height = p.width, p.height
	if g.legend {
		g.left, g.top = int((libm.Log10(float64(g.rate))+1)*25), 64
		p.width, p.height = p.width+2*g.left, p.height+2*g.top
	}
	size := g.height // The number of pixels in a line.
	if g.horizontal {
		size = g.width
	}
	part := size
	if g.separate {
		part /= g.channels
	}
	if part == 0 {
		return errors.New("the picture is too small for the channels")
	}
	g.size = 2 * part
	if err := g.spectrum.prepare(g.channels); err != nil {
		return err
	}
	if g.stop != 0 {
		var err error
		if g.zoom, err = newChirpTransform(g.size, g.start, g.stop, g.rate); err != nil {
			return err
		}
		for c := range g.bins {
			g.bins[c] = make([]tx.Complex[float32], 2*g.size)
		}
	}
	g.factor = g.gain * g.normalization()
	g.samples, g.values = make([][]float32, g.channels), make([][]float32, g.channels)
	g.strengths = make([][3]float32, g.channels)
	for c := range g.channels {
		// The continuous phase uses more frequencies than the picture shows if each channel has its own part.
		g.samples[c], g.values[c] = make([]float32, g.size), make([]float32, min(size, len(g.bins[c])))
		g.strengths[c] = g.strength(c)
	}
	g.levels, g.line = make([]float32, part), make([][4]float32, size)
	if g.logarithmic {
		g.positions = make([]float32, part)
		low, high := g.frequencies()
		octaves := libm.Log232(high-low) - libm.Log232(20)
		for i := range g.positions {
			power := libm.Exp232(float32(float32(i)*octaves) / float32(part))
			g.positions[i] = float32((float32(20*power)+20)*float32(part)) / (high - low)
		}
	}
	return nil
}

// normalization returns the factor that removes the influence of the window on the magnitudes.
func (g *spectrogram) normalization() float32 {
	power := 0.0
	for _, v := range g.window {
		power += float64(float32(v * v))
	}
	scale := float64(1 / float32(math.Sqrt(float64(float32(power)))))
	if g.scale == scaleLogarithm {
		scale *= scale
	}
	return float32(scale)
}

// frequencies returns the lowest and the highest frequency in the picture.
func (g *spectrogram) frequencies() (low, high float32) {
	if g.stop != 0 {
		return float32(g.start), float32(g.start) + float32(g.stop-g.start)
	}
	return float32(g.start), float32(g.start) + float32(g.rate/2)
}

// step returns the number of samples between two lines.
//
// Parameters:
//   - overlap: the part of the window that is also in the next window. If it is 1, the window function sets it.
func (g *spectrogram) step(overlap float32) (int, error) {
	if overlap == 1 {
		overlap = g.shape.Overlap()
	}
	step := int((1 - overlap) * float32(g.size))
	if step < 1 {
		return 0, fmt.Errorf("the overlap %g is too large", overlap)
	}
	return step, nil
}

// analyze calculates the spectrum after new samples.
//
// Parameters:
//   - c: the channel.
//   - fresh: the new samples.
//   - step: the number of samples between two lines.
func (g *spectrogram) analyze(c int, fresh []float32, step int) {
	samples := g.samples[c]
	shift(samples, fresh, step)
	if g.zoom != nil {
		g.zoom.transform(g.bins[c], samples, g.window)
	} else {
		g.transform(c, samples)
	}
}

// addMagnitudes adds the magnitudes of the spectrum to the values of a channel.
//
// Parameters:
//   - c: the channel.
func (g *spectrogram) addMagnitudes(c int) {
	for i, bin := range g.bins[c][:len(g.levels)] {
		g.values[c][i] += float32(magnitude(bin) * g.factor)
	}
}

// setPhases stores the phases of the spectrum as values from 0 to 1.
//
// Parameters:
//   - c: the channel.
func (g *spectrogram) setPhases(c int) {
	values := g.values[c]
	for i := range values {
		bin := g.bins[c][i]
		values[i] = libm.Atan232(bin.Im, bin.Re)
	}
	if g.data == 1 {
		for i, v := range values {
			values[i] = float32((float64(v)/math.Pi + 1) / 2)
		}
		return
	}
	low, high := unwrap(values)
	scale := 1 / (high - low + 0x1p-126)
	for i, v := range values {
		v = float32((v - low) * scale)
		values[i] = max(v, -v)
	}
}

// unwrap adds full turns to the phases to remove the jumps. It returns the lowest and the highest result.
//
// Parameters:
//   - phases: the phases.
func unwrap(phases []float32) (low, high float32) {
	const turn, half = float32(2 * math.Pi), float32(math.Pi)
	low, high = math.MaxFloat32, -math.MaxFloat32
	sum := float32(0)
	for i, v := range phases {
		next := float32(0)
		if i+1 < len(phases) {
			next = phases[i+1]
		}
		jump := next - v
		turns := float32(math.Ceil(float64(max(jump, -jump)/turn))) * turn
		switch {
		case jump >= half:
			turns = -turns
		case jump > -half:
			turns = 0
		}
		v += turns + sum
		sum += turns
		phases[i] = v
		low, high = min(low, v), max(high, v)
	}
	return low, high
}

// level returns the position of a value on the scale from 0 to 1.
//
// Parameters:
//   - v: the value.
func (g *spectrogram) level(v float32) float32 {
	v = min(max(v, g.lowest), g.highest)
	if g.scale == scaleLogarithm {
		v = (g.dynamics - g.limit + float32(libm.Log1032(v)*20)) / g.dynamics
		return min(max(v, 0), 1)
	}
	v = (v - g.lowest) / (g.highest - g.lowest)
	switch g.scale {
	case scaleSquareRoot:
		v = squareRoot(v)
	case scaleCubeRoot:
		v = libm.Cbrt32(v)
	case scaleFourthRoot:
		v = squareRoot(squareRoot(v))
	case scaleFifthRoot:
		v = libm.Pow32(v, .2)
	}
	return min(max(v, 0), 1)
}

// squareRoot returns the square root of a number.
//
// Parameters:
//   - v: the number.
func squareRoot(v float32) float32 { return float32(math.Sqrt(float64(v))) }

// value returns the value for a level. It is the opposite of the function level.
//
// Parameters:
//   - v: the level.
func (g *spectrogram) value(v float32) float32 {
	power := 1
	switch g.scale {
	case scaleLogarithm:
		return libm.Exp32(float32(math.Ln10 * float64(float32(v*g.dynamics)-g.dynamics+g.limit) / 20))
	case scaleSquareRoot:
		power = 2
	case scaleCubeRoot:
		power = 3
	case scaleFourthRoot:
		power = 4
	case scaleFifthRoot:
		power = 5
	}
	result := v
	for range power - 1 {
		result *= v
	}
	return float32(result*(g.highest-g.lowest)) + g.lowest
}

// mixLine calculates the colors of a line from the values of all channels.
func (g *spectrogram) mixLine() {
	for i := range g.line {
		g.line[i] = background
	}
	part := len(g.levels)
	for c, values := range g.values {
		line := g.line
		if g.separate {
			line = line[c*part:]
		}
		for i, v := range values[:part] {
			g.levels[i] = g.level(v)
		}
		for i := range part {
			level := g.levels[i]
			if g.logarithmic {
				position := g.positions[i]
				fraction := position - float32(math.Floor(float64(position)))
				level = float32(fraction*g.levels[min(int(position+1), part-1)]) + float32((1-fraction)*g.levels[min(int(position), part-1)])
			}
			g.add(&line[i], &g.strengths[c], level)
		}
	}
}

// drawLine writes the present line to the picture.
//
// Parameters:
//   - picture: the picture.
func (g *spectrogram) drawLine(picture *avutil.Frame) {
	for p, data := range picture.Data {
		position, step := g.pixel(picture, p, g.position, g.height-1), -picture.Linesize[p]
		if g.horizontal {
			position, step = g.pixel(picture, p, 0, g.position), 1
		}
		for i := range g.line {
			data[position] = byte(math.RoundToEven(float64(min(max(g.line[i][p], 0), 255))))
			position += step
		}
	}
}

// pixel returns the index of a pixel in a plane.
//
// Parameters:
//   - picture: the picture.
//   - p: the plane.
//   - x, y: the position in the part with the spectrum.
func (g *spectrogram) pixel(picture *avutil.Frame, p, x, y int) int {
	return (g.top+y)*picture.Linesize[p] + g.left + x
}

// newCanvas returns a black picture. If the picture has an alpha plane, it is fully transparent.
//
// Parameters:
//   - p: the output.
func (g *spectrogram) newCanvas(p *pictureOutput) (*avutil.Frame, error) {
	picture, err := p.newPicture(0)
	if err != nil {
		return nil, err
	}
	picture.Color.Range = avutil.RangeFull
	erase(picture, 0, 0)
	return picture, nil
}

// erase makes a part of the picture black.
//
// Parameters:
//   - picture: the picture.
//   - left, top: the first column and the first row of the part.
func erase(picture *avutil.Frame, left, top int) {
	for p := range picture.Data {
		value := byte(0)
		if p == 1 || p == 2 {
			value = 128
		}
		for y := top; y < picture.Height; y++ {
			line := picture.Data[p][y*picture.Linesize[p]:][left:picture.Width]
			for x := range line {
				line[x] = value
			}
		}
	}
}

// slideMode is a method to show the new lines.
type slideMode int

const (
	slideReplace     slideMode = iota // The new lines replace the old ones from the left to the right.
	slideScroll                       // The new lines are on the right.
	slideFull                         // Each picture has new lines only.
	slideBack                         // The new lines are on the left.
	slideReplaceBack                  // The new lines replace the old ones from the right to the left.
)

// spectrumHistory is the painter of showspectrum.
type spectrumHistory struct {
	spectrogram
	size    [2]int
	slide   slideMode
	overlap float32
	fps     string // The rate of the pictures, or "auto".

	begin int64  // The time of the first line in a picture.
	last  int64  // The time of the last picture in the time base of the output.
	end   int64  // The time of the last line in the time base of the output.
	clock string // The time in the legend.
}

// configure implements [painter].
func (h *spectrumHistory) configure(s *screen, in *avfilter.Link) (err error) {
	s.width, s.height = h.size[0], h.size[1]
	if err = h.prepare(&s.pictureOutput, in); err != nil {
		return err
	}
	if s.samples, err = h.step(h.overlap); err != nil {
		return err
	}
	if h.fps != "auto" {
		s.rate, err = avutil.ParseFrameRate(h.fps)
	} else if s.rate = (avutil.Rational{Num: in.SampleRate, Den: s.samples}); h.slide == slideFull {
		s.rate = s.rate.Mul(avutil.Rational{Num: 1, Den: h.lines()})
	}
	switch h.slide {
	case slideScroll, slideReplaceBack:
		h.position = h.lines() - 1
	}
	return err
}

// paint implements [painter].
func (h *spectrumHistory) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	for c := range h.samples {
		h.analyze(c, avutil.View[float32](sound.Data[c])[:sound.Samples], s.samples)
		if h.data == 0 {
			clear(h.values[c])
			h.addMagnitudes(c)
		} else {
			h.setPhases(c)
		}
	}
	h.mixLine()
	if s.canvas == nil {
		var err error
		if s.canvas, err = h.newCanvas(&s.pictureOutput); err != nil {
			return nil, err
		}
		if h.legend {
			h.drawLegend(s.canvas, 0)
		}
	}
	switch h.slide {
	case slideScroll:
		h.scroll(s.canvas, 1)
	case slideBack:
		h.scroll(s.canvas, -1)
	}
	if h.slide != slideFull || h.position == 0 {
		h.begin = sound.PTS
		h.end = avutil.RescaleTime(sound.PTS, s.context.Inputs[0].TimeBase, s.output().TimeBase)
	}
	h.drawLine(s.canvas)
	h.advance()
	if h.slide == slideFull {
		if h.position != 0 {
			return nil, nil
		}
	} else if h.last >= h.end {
		return nil, nil
	}
	h.last = h.end
	if h.legend {
		h.drawClock(s.canvas, sound.PTS)
	}
	s.canvas.PTS = h.begin
	return s.canvas.Copy()
}

// advance sets the position of the next line.
func (h *spectrumHistory) advance() {
	last := h.lines() - 1
	switch h.slide {
	case slideReplace, slideFull:
		if h.position++; h.position > last {
			h.position = 0
		}
	case slideReplaceBack:
		if h.position--; h.position < 0 {
			h.position = last
		}
	}
}

// finish implements [finisher].
func (h *spectrumHistory) finish(s *screen) (*avutil.Frame, int64) {
	if h.slide != slideFull || h.position == 0 {
		return nil, h.end
	}
	// This erases a part of the legend also.
	if h.horizontal {
		erase(s.canvas, 0, h.position)
	} else {
		erase(s.canvas, h.position, 0)
	}
	picture := s.canvas
	s.canvas, picture.PTS = nil, h.begin
	return picture, h.end
}

// scroll moves the old lines.
//
// Parameters:
//   - picture: the picture.
//   - direction: the lines move to the start of the picture (1) or to the end (-1).
func (h *spectrumHistory) scroll(picture *avutil.Frame, direction int) {
	for p, data := range picture.Data {
		stride := picture.Linesize[p]
		if !h.horizontal {
			for y := range h.height {
				line := data[h.pixel(picture, p, 0, y):][:h.width]
				if direction > 0 {
					copy(line, line[1:])
				} else {
					copy(line[1:], line)
				}
			}
			continue
		}
		start, step := h.pixel(picture, p, 0, 0), stride*direction
		if direction < 0 {
			start = h.pixel(picture, p, 0, h.height-1)
		}
		for range h.height - 1 {
			copy(data[start:][:h.width], data[start+step:])
			start += step
		}
	}
}

// spectrumSummary is the filter showspectrumpic. It makes one picture for the complete sound.
type spectrumSummary struct {
	summary
	spectrogram
}

// Negotiate implements [avfilter.Negotiator].
func (p *spectrumSummary) Negotiate() error {
	p.context.Inputs[0].To = avfilter.AnyAudio()
	p.context.Inputs[0].To.SampleFormats = avfilter.NewList(avutil.SampleFloatPlanar)
	p.offer(spectrogramPixels...)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (p *spectrumSummary) ConfigureOutput(out *avfilter.Link) error {
	p.make = p.summarize
	if err := p.prepare(&p.pictureOutput, p.context.Inputs[0]); err != nil {
		return err
	}
	p.describe(out)
	return nil
}

// summarize returns the picture for all sound that the filter keeps. If there are more samples than the windows of all
// lines need, a line shows the average of some windows.
func (p *spectrumSummary) summarize() (*avutil.Frame, error) {
	picture, err := p.newCanvas(&p.pictureOutput)
	if err != nil {
		return nil, err
	}
	sound := make([][]float32, p.channels)
	fresh := make([][]float32, p.channels)
	lines, all := p.lines(), p.size*p.lines()
	step := max(1, int(float64(p.size)*(float64(p.total)/(float64(all)*math.Ceil(float64(float32(p.total)/float32(all)))))))
	for c := range sound {
		fresh[c] = make([]float32, step)
		sound[c] = make([]float32, 0, p.total)
		for _, frame := range p.sounds {
			sound[c] = append(sound[c], avutil.View[float32](frame.Data[c])[:frame.Samples]...)
		}
	}
	windows := max(1, p.total/(step*lines))
	for p.position = range lines {
		for range windows {
			for c := range sound {
				// After the end of the sound, FFmpeg uses the last samples again.
				sound[c] = sound[c][copy(fresh[c], sound[c]):]
				p.analyze(c, fresh[c], step)
				p.addMagnitudes(c)
			}
		}
		for _, values := range p.values {
			for i := range values {
				values[i] *= 1 / float32(windows)
			}
		}
		p.mixLine()
		p.drawLine(picture)
		for _, values := range p.values {
			clear(values)
		}
	}
	if p.legend {
		p.drawLegend(picture, p.total)
	}
	return picture, nil
}
