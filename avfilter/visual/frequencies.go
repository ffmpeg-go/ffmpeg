// filter that shows the frequencies of sound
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

// Ported to Go from libavfilter/avf_showfreqs.c in FFmpeg 9.1.

package visual

import (
	"encoding/binary"
	"fmt"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/tx"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/window"
)

func init() {
	register(kind{
		name: "showfreqs", description: "Convert input audio to a frequencies video output.",
		options: []string{
			"mode", "ascale", "fscale", "win_size", "win_func", "overlap", "averaging", "colors", "cmode", "minamp", "data", "channels",
		},
		size: [2]int{1024, 512}, samples: []avutil.SampleFormat{avutil.SampleFloatPlanar},
		make: func(o *avutil.Options) (painter, error) {
			return &frequencyPlot{
				spectrum:  newSpectrum(o, 2048, 16),
				mode:      avutil.Choice(o, "mode", plotBars, map[string]plotMode{"line": plotLine, "bar": plotBars, "dot": plotDots}),
				curve:     o.NamedInt("ascale", 3, 0, 3, map[string]int{"lin": 0, "sqrt": 1, "cbrt": 2, "log": 3}),
				axis:      o.NamedInt("fscale", 0, 0, 2, map[string]int{"lin": 0, "log": 1, "rlog": 2}),
				overlap:   float32(o.Float("overlap", 1, 0, 1)),
				averaging: o.Int("averaging", 1, 0, math.MaxInt32),
				names:     o.String("colors", defaultColors),
				separate:  o.NamedInt("cmode", 0, 0, 1, map[string]int{"combined": 0, "separate": 1}) == 1,
				smallest:  float32(o.Float("minamp", 1e-6, 0x1p-126, 1e-6)),
				data:      o.NamedInt("data", 0, 0, 2, map[string]int{"magnitude": 0, "phase": 1, "delay": 2}),
				channels:  o.String("channels", "all"),
				lastPTS:   avutil.NoTimestamp,
			}, nil
		},
	})
}

// spectrum calculates the spectrum of a part of the sound.
type spectrum struct {
	size    int
	shape   window.Function
	window  []float32
	forward *tx.Transform[float32]
	input   []tx.Complex[float32]
	bins    [][]tx.Complex[float32] // The spectrum of each channel.
}

// newSpectrum reads the options win_size and win_func.
//
// Parameters:
//   - o: the options.
//   - size, smallest: the default size and the smallest size of the window.
func newSpectrum(o *avutil.Options, size, smallest int) spectrum {
	return spectrum{size: o.Int("win_size", size, smallest, 65536), shape: windowShape(o)}
}

// windowShape reads the option win_func.
//
// Parameters:
//   - o: the options.
func windowShape(o *avutil.Options) window.Function {
	return window.Function(o.NamedInt("win_func", int(window.Hann), 0, int(window.Kaiser), window.Names))
}

// shift moves the samples in a window and adds new ones at the end.
//
// Parameters:
//   - samples: the samples in the window.
//   - fresh: the new samples. If there are fewer than step, the others have the value 0.
//   - step: the number of samples that leave the window.
func shift(samples, fresh []float32, step int) {
	copy(samples, samples[step:])
	end := samples[len(samples)-step:]
	clear(end[copy(end, fresh):])
}

// prepare makes the tables.
//
// Parameters:
//   - channels: the number of channels.
func (s *spectrum) prepare(channels int) (err error) {
	s.window = window.New(s.shape, s.size)
	s.input = make([]tx.Complex[float32], s.size)
	s.bins = make([][]tx.Complex[float32], channels)
	for c := range s.bins {
		s.bins[c] = make([]tx.Complex[float32], s.size)
	}
	s.forward, err = tx.New[float32](tx.FFT, s.size, false, 1, 0)
	return err
}

// transform calculates the spectrum of one channel.
//
// Parameters:
//   - c: the channel.
//   - samples: the samples in the window.
func (s *spectrum) transform(c int, samples []float32) {
	for i, x := range samples[:s.size] {
		s.input[i] = tx.Complex[float32]{Re: x * s.window[i]}
	}
	s.forward.Complex(s.bins[c], s.input, 1)
}

// plotMode is a method to draw a value.
type plotMode int

const (
	plotLine plotMode = iota
	plotBars
	plotDots
)

// frequencyPlot is the painter of showfreqs.
type frequencyPlot struct {
	spectrum
	mode      plotMode
	curve     int // The curve for the amplitude: linear, square root, cube root or logarithmic.
	axis      int // The curve for the frequency: linear, logarithmic or reverse logarithmic.
	overlap   float32
	averaging int
	names     string
	separate  bool // Each channel has its own part of the picture.
	smallest  float32
	data      int    // Show the magnitude (0), the phase (1) or the delay (2).
	channels  string // The channels to show.

	colors  [][4]uint8
	hidden  []bool
	visible int         // The number of channels that are not hidden.
	samples [][]float32 // The last samples of each channel.
	means   [][]float32
	decades float64  // The logarithm of the smallest value.
	power   float32  // The sum of the squares of the window.
	ranges  [][2]int // The first column of each frequency and the column after the last one.
	lastPTS int64    // The time of the last picture in the time base of the output.
}

// configure implements [painter].
func (f *frequencyPlot) configure(s *screen, in *avfilter.Link) error {
	channels := in.Layout.Channels
	if err := f.prepare(channels); err != nil {
		return err
	}
	if f.overlap == 1 {
		f.overlap = f.shape.Overlap()
	}
	s.samples = int((1 - float64(f.overlap)) * float64(f.size))
	if s.samples < 1 {
		return fmt.Errorf("the overlap %g is too large", f.overlap)
	}
	f.decades = libm.Log(float64(f.smallest))
	for _, v := range f.window {
		f.power += float32(v * v)
	}
	f.colors, f.hidden, f.visible = channelColors(f.names, channels), make([]bool, channels), channels
	if f.channels != "all" {
		layout, err := avutil.ParseLayout(f.channels)
		if err != nil {
			return err
		}
		for c, channel := range in.Layout.List() {
			if f.hidden[c] = !slices.Contains(layout.List(), channel); f.hidden[c] {
				f.visible--
			}
		}
	}
	f.samples, f.means = make([][]float32, channels), make([][]float32, channels)
	for c := range channels {
		f.samples[c], f.means[c] = make([]float32, f.size), make([]float32, f.size/2)
	}
	f.ranges = make([][2]int, f.size/2)
	for i := range f.ranges {
		f.ranges[i] = f.columns(i, float64(s.width))
	}
	return nil
}

// columns returns the first column for a frequency and the column after the last one.
//
// Parameters:
//   - i: the index of the frequency.
//   - width: the width of the picture.
func (f *frequencyPlot) columns(i int, width float64) [2]int {
	count := f.size / 2
	last := float64(count) - 1
	var start int
	var size float32
	switch f.axis {
	case 0:
		size = float32(width) / float32(count)
		start = int(size * float32(i))
	case 1:
		position := libm.Pow(width, float64(count-i-1)/last)
		start = int(width - position)
		size = float32(position - libm.Pow(width, float64(count-i-2)/last))
	default:
		position := libm.Pow(width, float64(i)/last)
		start = int(position)
		size = float32(libm.Pow(width, float64(i+1)/last) - position)
	}
	end := int(math.Ceil(float64(float32(start) + size)))
	return [2]int{start, min(end, int(width))}
}

// paint implements [painter].
func (f *frequencyPlot) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	for c, samples := range f.samples {
		shift(samples, avutil.View[float32](sound.Data[c])[:sound.Samples], s.samples)
	}
	out := s.output()
	pts := avutil.RescaleTime(sound.PTS, s.context.Inputs[0].TimeBase, out.TimeBase)
	if f.lastPTS != avutil.NoTimestamp && f.lastPTS >= pts {
		return nil, nil
	}
	f.lastPTS = pts
	picture, err := s.newPicture(sound.PTS)
	if err != nil {
		return nil, err
	}
	position := 0
	for c, samples := range f.samples {
		if f.hidden[c] {
			continue
		}
		f.transform(c, samples)
		f.plot(picture, c, position, int(out.FramesIn))
		position++
	}
	return picture, nil
}

// value returns the value of a frequency from 0 to 1.
//
// Parameters:
//   - c: the channel.
//   - i: the index of the frequency.
func (f *frequencyPlot) value(c, i int) float64 {
	present := f.bins[c][i]
	switch f.data {
	case 0:
		size := math.Sqrt(float64(float32(present.Re*present.Re) + float32(present.Im*present.Im)))
		return min(size/float64(f.power), 1)
	case 1:
		return min(max((math.Pi+libm.Atan2(float64(present.Im), float64(present.Re)))/(2*math.Pi), 0), 1)
	}
	var last tx.Complex[float32]
	if i > 0 {
		last = f.bins[c][i-1]
	}
	turn := libm.Atan2(float64(float32(present.Re*last.Re)+float32(present.Im*last.Im)),
		float64(float32(present.Im*last.Re)-float32(last.Im*present.Re)))
	return min(max((math.Pi-turn)/(2*math.Pi), 0), 1)
}

// height returns the row for a value. It is negative if the value is too large for the picture.
//
// Parameters:
//   - v: the value.
//   - part, top: the height and the first row of the part for the channel.
func (f *frequencyPlot) height(v float64, part, top int) int {
	switch f.curve {
	case 0:
		v = 1 - v
	case 1:
		v = 1 - math.Sqrt(v)
	case 2:
		v = 1 - math.Cbrt(v)
	default:
		v = libm.FastLog(min(max(v, float64(f.smallest)), 1)) / f.decades
	}
	return int(float64(top) + float64(v*float64(part)) - 1)
}

// average returns the mean of a row and the last rows for the same frequency.
//
// Parameters:
//   - mean: the last mean. The function changes it.
//   - y: the present row.
//   - pictures: the number of pictures before this one.
//   - height: the height of the picture.
func (f *frequencyPlot) average(mean *float32, y, pictures, height int) int {
	switch f.averaging {
	case 0:
		if pictures > 0 {
			y = min(y, 0)
		}
		*mean = float32(y)
	case 1:
	default:
		*mean += float32(float32(y)*(float32(y)-*mean)) / float32(float32(min(pictures+1, f.averaging))*float32(y))
		if *mean != *mean {
			return 0
		}
		return min(max(int(*mean), 0), height-1)
	}
	return y
}

// plot draws the spectrum of one channel.
//
// Parameters:
//   - picture: the picture.
//   - c: the channel.
//   - position: the number of visible channels before this one.
//   - pictures: the number of pictures before this one.
func (f *frequencyPlot) plot(picture *avutil.Frame, c, position, pictures int) {
	part, top := picture.Height, 0
	if f.separate {
		part /= f.visible
		top = part * position
	}
	color := binary.LittleEndian.Uint32(f.colors[c][:])
	previous := -1
	// bars has the first row of the bar for each column.
	bars := make([]int, picture.Width)
	for x := range bars {
		bars[x] = top + part
	}
	for i, columns := range f.ranges {
		y := f.height(f.value(c, i), part, top)
		if y < 0 || columns[0] >= picture.Width {
			continue
		}
		y = f.average(&f.means[c][i], y, pictures, picture.Height)
		switch f.mode {
		case plotLine:
			if previous < 0 {
				previous = y
			}
			for row := min(y, previous); row <= max(y, previous); row++ {
				mark(picture, columns[0], row, color)
			}
			for x := columns[0] + 1; x < columns[1]; x++ {
				mark(picture, x, y, color)
			}
			previous = y
		case plotBars:
			for x := columns[0]; x < columns[1]; x++ {
				bars[x] = min(bars[x], y)
			}
		default:
			for x := columns[0]; x < columns[1]; x++ {
				mark(picture, x, y, color)
			}
		}
	}
	if f.mode != plotBars {
		return
	}
	for y := slices.Min(bars); y < top+part; y++ {
		line := row(picture, y)
		for x, first := range bars {
			if y < first {
				continue
			}
			pixel := line[x*4 : x*4+4 : x*4+4]
			value := color
			if old := binary.LittleEndian.Uint32(pixel); old&0xFFFFFF != 0 {
				value |= old
			}
			binary.LittleEndian.PutUint32(pixel, value)
		}
	}
}

// mark changes the color of a pixel. If the pixel already has a color, the two colors are mixed.
//
// Parameters:
//   - picture: the picture.
//   - x, y: the position.
//   - color: the four bytes of the pixel.
func mark(picture *avutil.Frame, x, y int, color uint32) {
	pixel := picture.Data[0][y*picture.Linesize[0]+x*4:][:4]
	if old := binary.LittleEndian.Uint32(pixel); old&0xFFFFFF != 0 {
		color |= old
	}
	binary.LittleEndian.PutUint32(pixel, color)
}
