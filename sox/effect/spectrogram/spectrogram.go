// SoX Effect Spectrogram
// Copyright (c) 2008-9 robs@users.sourceforge.net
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

// Ported to Go from src/spectrogram.c in sox_ng 14.9.0.1.

// Package spectrogram has the effect "spectrogram", which draws the frequencies of a sound in a PNG picture.
package spectrogram

import (
	"errors"
	"fmt"
	"image/png"
	"io"
	"math"
	"os"

	"github.com/avsuite-go/ffmpeg/sox/effect"
	"github.com/avsuite-go/ffmpeg/sox/internal/dsp"
)

func init() {
	effect.Register(&effect.Descriptor{
		Name: "spectrogram",
		Usage: "[-x|-y|-Y size] [-X pixels-per-second] [-d duration] [-S start] [-z range] [-Z maximum] [-L] [-R low:high] [-i] [-n] " +
			"[-q colors] [-w window] [-W adjustment] [-s] [-f frequency] [-a] [-r] [-g] [-l] [-m] [-h] [-p order] [-A] [-t title] " +
			"[-c comment] [-T] [-o file]",
		New: newSpectrogram,
	})
}

const (
	maxSize       = 1000000 // The maximum width and height of the picture. The C version of libpng has this limit.
	maxPixelRate  = 5000    // The maximum number of pixels for one second.
	defaultWidth  = 800
	defaultHeight = 550
)

// windows has the names of the windows. The order is the same as for the constants.
var windows = []string{"Hann", "Hamming", "Bartlett", "Rectangular", "Kaiser", "Dolph"}

const (
	hann = iota
	hamming
	bartlett
	rectangular
	kaiser
	dolph
)

// options has the arguments of the effect.
type options struct {
	width, height, totalHeight int     // The sizes in pixels, or 0. The height is for one channel.
	pixelRate                  float64 // The number of pixels for one second, or 0.
	duration                   string  // Empty if it is not given.
	start                      effect.Position
	resolution                 float64 // The distance between two frequencies in hertz, or 0.
	window                     int
	adjustment                 float64 // Changes the side lobes of the windows Kaiser and Dolph.
	slack                      bool    // Decrease the overlap of the windows.
	truncate                   bool    // Stop the sound at the end of the picture.
	file                       string

	style
}

// spectrogram is the effect "spectrogram".
type spectrogram struct {
	options
	channels []*channel
}

// newSpectrogram makes the effect "spectrogram".
func newSpectrogram(args []string) (effect.Effect, error) {
	s := &spectrogram{options: options{
		file:  "spectrogram.png",
		style: style{levels: 249, depth: 120, order: 1, comment: "Created by SoX", low: -1, high: -1},
	}}
	flags := map[byte]*bool{
		's': &s.slack, 'A': &s.alternative, 'a': &s.noAxes, 'r': &s.raw, 'm': &s.gray, 'n': &s.normalize, 'l': &s.light,
		'h': &s.highColor, 'g': &s.clock, 'T': &s.truncate, 'L': &s.logarithmic, 'i': &s.interpolate,
	}
	texts := map[byte]*string{'t': &s.title, 'c': &s.comment, 'o': &s.file}
	type limited struct {
		value     *int
		low, high float64
	}
	numbers := map[byte]limited{
		'x': {&s.width, 100, maxSize}, 'y': {&s.height, 64, maxSize}, 'Y': {&s.totalHeight, 130, maxSize}, 'z': {&s.depth, 20, 180},
		'Z': {&s.top, -100, 100}, 'q': {&s.levels, 0, 249}, 'p': {&s.order, 1, 6},
	}

	a := effect.Arguments{List: args}
	for a.Err() == nil {
		letter, value := a.Option("S:d:x:X:y:Y:z:Z:q:p:W:w:sf:t:c:AarglmnhTo:LiR:")
		if letter == 0 {
			break
		}
		name := "value of -" + string(letter)
		var err error
		switch {
		case flags[letter] != nil:
			*flags[letter] = true
		case texts[letter] != nil:
			*texts[letter] = value
		case numbers[letter].value != nil:
			n := numbers[letter]
			*n.value = int(a.Limited(name, value, n.low, n.high))
		case letter == 'X':
			s.pixelRate = a.Limited(name, value, 1, maxPixelRate)
		case letter == 'W':
			s.adjustment = a.Limited(name, value, -10, 10)
		case letter == 'f':
			s.resolution = a.Limited(name, value, 1./3600, math.Inf(1))
		case letter == 'w':
			if s.window = effect.FindName(value, windows...); s.window < 0 {
				err = fmt.Errorf("the window %q does not exist", value)
			}
		case letter == 'S':
			var list []effect.Position
			if list, err = effect.ParsePositions([]string{value}, '='); err == nil {
				s.start = list[0]
			}
		case letter == 'd':
			_, rest, wrong := effect.ParseSamples(value, 1e5)
			if s.duration = value; wrong != nil || rest != "" {
				err = fmt.Errorf("the duration %q is not correct", value)
			}
		case letter == 'R':
			err = s.parseRange(value)
		}
		if err != nil {
			return nil, err
		}
	}
	if err := a.Finish(); err != nil {
		return nil, err
	}
	switch {
	case s.width > 0 && s.pixelRate > 0 && s.duration != "":
		return nil, errors.New("only two of the options -x, -X and -d are possible")
	case s.height > 0 && s.totalHeight > 0:
		return nil, errors.New("only one of the options -y and -Y is possible")
	case s.logarithmic && s.low == 0:
		return nil, errors.New("the lowest frequency on a logarithmic axis must be more than 0")
	}
	return s, nil
}

// parseRange reads the limits of the frequencies.
//
// Parameters:
//   - text: the lowest frequency, and optionally ":" and the highest frequency.
func (s *style) parseRange(text string) error {
	bad := fmt.Errorf("the range of frequencies %q is not correct", text)
	low, rest, err := effect.ParseFrequency(text)
	if err != nil {
		return bad
	}
	if s.low = low; rest != "" {
		if rest[0] != ':' {
			return bad
		}
		if s.high, rest, err = effect.ParseFrequency(rest[1:]); err != nil || rest != "" {
			return bad
		}
	}
	// As in the C version, one frequency without ":" is an error, because the highest frequency is not known.
	if s.high <= 0 || s.low >= s.high {
		return bad
	}
	return nil
}

// Start implements [effect.Effect].
func (s *spectrogram) Start(c *effect.Context) ([]effect.Processor, error) {
	c.Out.Precision = c.In.Precision
	skip := int64(0)
	if s.start != (effect.Position{}) {
		var err error
		if skip, err = s.start.Resolve(&c.In, 0); err != nil {
			return nil, err
		}
		if skip == effect.UnknownLength {
			return nil, errors.New("the start needs the length of the sound, which is not known")
		}
	}
	l := layout{style: s.style, rate: c.In.Rate, start: float64(skip) / c.In.Rate}
	pixelRate, err := s.fitWidth(c, &l)
	if err != nil {
		return nil, err
	}

	height := s.height
	if height == 0 {
		total := s.totalHeight
		if total == 0 {
			total = defaultHeight
		}
		height = total / c.In.Channels
	}
	size := 2 * (height - 1)
	if s.resolution > 0 {
		size = int(min(c.In.Rate/s.resolution, math.MaxInt32))
	}
	if size < 4 {
		return nil, errors.New("the height is too small")
	}
	l.rows = size/2 + 1

	density := newTaper(s, size).sum
	if s.slack {
		density = math.Sqrt(float64(density * float64(size)))
	}
	step := float64(int(density + .5))
	column := float64(int(max(c.In.Rate/pixelRate+.5, 1)))
	l.step = int(column/math.Ceil(column/step) + .5)
	l.blocks = int(math.Floor(column/float64(l.step) + .5))
	return effect.PerChannel(c, func(int) effect.Processor {
		ch := &channel{
			owner: s, layout: &l, skip: skip, taper: newTaper(s, size), meter: dsp.NewPowerMeter(size), end: size,
			peak: -float64(s.depth), scale: 1 / float64(l.blocks), fill: (l.step - size) / 2,
			block: make([]float64, size), work: make([]float64, size), power: make([]float64, l.rows),
		}
		s.channels = append(s.channels, ch)
		return ch
	}), nil
}

// fitWidth calculates the width of the picture and returns the number of pixels for one second. It uses the length of the
// sound if the options give less than two of the width, the duration and the number of pixels for one second.
//
// Parameters:
//   - c: the context.
//   - l: gets the width.
func (s *spectrogram) fitWidth(c *effect.Context, l *layout) (float64, error) {
	width, pixelRate, duration := s.width, s.pixelRate, 0.
	if s.duration != "" {
		samples, _, err := effect.ParseSamples(s.duration, c.In.Rate)
		if err != nil {
			return 0, err
		}
		duration = float64(samples) / c.In.Rate
	}
	combine := func() {
		if pixelRate == 0 && width > 0 && duration > 0 {
			pixelRate = min(maxPixelRate, float64(width)/duration)
		} else if width == 0 && pixelRate > 0 && duration > 0 {
			width = int(min(maxSize, float64(pixelRate*duration)+.5))
		}
	}
	combine()
	if duration == 0 {
		if c.In.Length > 0 || c.In.Length == 0 && l.start > 0 { // The picture of an empty sound is not an error.
			if duration = float64(c.In.Length)/(c.In.Rate*float64(c.In.Channels)) - l.start; duration <= 0 {
				return 0, errors.New("the start is after the end of the sound")
			}
			combine()
		} else if pixelRate == 0 && c.In.Length == effect.UnknownLength {
			c.Warn("the length of the sound is not known. Use -d if you know it")
		}
	}
	if width == 0 {
		width = defaultWidth
		combine()
	}
	if pixelRate == 0 {
		pixelRate = 100
	}
	l.columns = width
	return pixelRate, nil
}

// taper is the window for the blocks. Near the start and the end of the sound, it is shorter than the block.
type taper struct {
	kind        int
	attenuation float64 // The attenuation of the side lobes in dB, before the adjustment for the window.
	adjustment  float64
	factors     []float64 // One factor for each sample, and one more.
	sum         float64   // The sum of the factors before the correction of the level.
}

// newTaper makes a window with the length of the block.
//
// Parameters:
//   - s: the effect.
//   - size: the number of samples in a block.
func newTaper(s *spectrogram, size int) *taper {
	t := &taper{
		kind: s.window, attenuation: float64(s.depth - s.top), adjustment: s.adjustment / 50, factors: make([]float64, size+1),
	}
	t.shorten(0)
	return t
}

// shorten calculates the factors.
//
// Parameters:
//   - end: the number of samples without sound at the start of the block, or the negative number at the end of it.
func (t *taper) shorten(end int) {
	clear(t.factors)
	w := t.factors[max(end, 0) : len(t.factors)+min(end, 0)]
	for i := range w {
		w[i] = 1
	}
	switch t.kind {
	case hann:
		dsp.Hann(w)
	case hamming:
		dsp.Hamming(w)
	case bartlett:
		dsp.Bartlett(w)
	case kaiser:
		dsp.Kaiser(w, dsp.KaiserBeta(float64(t.attenuation*(1.1+t.adjustment)), .1))
	case dolph:
		dsp.Dolph(w, float64(t.attenuation*(1.005+t.adjustment))+6)
	}
	size := len(t.factors) - 1
	t.sum = 0
	for _, v := range t.factors[:size] {
		t.sum += v
	}
	part := float64(len(w)-1) / float64(size)
	scale := float64(2 / t.sum * float64(part*part))
	for i := range t.factors[:size] {
		t.factors[i] *= scale
	}
}

// layout has the sizes that are the same for all channels.
type layout struct {
	style
	rate    float64 // The sample rate.
	start   float64 // The time in seconds at the left side.
	columns int     // The maximum number of columns.
	rows    int     // The number of frequencies.
	step    int     // The number of samples between the starts of two blocks.
	blocks  int     // The number of blocks for one column.
}

// channel collects the levels for one channel. It is the processor.
//
// It calculates the frequencies of a block of samples each time that the number of new samples is equal to the step. The
// mean of some blocks gives one column of the picture.
type channel struct {
	owner  *spectrogram
	layout *layout
	taper  *taper
	meter  *dsp.PowerMeter
	skip   int64 // The number of samples to ignore before the start.

	block, work []float64
	fill        int       // The number of new samples in the block. It is negative before the first block.
	end, last   int       // The parameter for the window, and its last value. Refer to [taper.shorten].
	power       []float64 // The sum for each frequency.
	added       int       // The number of blocks in the sum.
	scale       float64   // The factor for the sum.

	columns [][]float32 // The levels in dB, with the lowest frequency first.
	peak    float64     // The maximum level before the correction with the option -Z.
	full    bool        // The picture has all columns.
}

// Flow implements [effect.Processor].
func (c *channel) Flow(in, out []int32) (int, int, error) {
	n := copy(out, in)
	c.add(in[:n], 0)
	if c.full && c.owner.truncate {
		return n, n, io.EOF
	}
	return n, n, nil
}

// add moves samples to the blocks.
//
// Parameters:
//   - samples: the samples.
//   - endMin: the minimum for the end of the window. It is 0 until the end of the sound.
func (c *channel) add(samples []int32, endMin int) {
	skipped := min(c.skip, int64(len(samples)))
	c.skip -= skipped
	samples = samples[skipped:]
	step := c.layout.step
	for !c.full {
		if c.fill == step {
			copy(c.block, c.block[step:])
			c.fill = 0
		}
		n := min(len(samples), step-c.fill)
		to := c.block[len(c.block)-step+c.fill:]
		for i, sample := range samples[:n] {
			to[i] = float64(sample) * (1. / effect.Scale)
		}
		samples, c.fill, c.end = samples[n:], c.fill+n, c.end-n
		if c.fill != step {
			return
		}
		if c.end = max(c.end, endMin); c.end != c.last {
			c.last = c.end
			c.taper.shorten(c.end)
		}
		for i, v := range c.block {
			c.work[i] = float64(v * c.taper.factors[i])
		}
		c.meter.Add(c.power, c.work)
		if c.added++; c.added == c.layout.blocks {
			c.finishColumn()
		}
	}
}

// finishColumn changes the sum of the blocks to a column.
func (c *channel) finishColumn() {
	if len(c.columns) == c.layout.columns {
		c.full = true
		return
	}
	column := make([]float32, len(c.power))
	for i, power := range c.power {
		level := float64(10 * math.Log10(power*c.scale))
		column[i] = float32(level - float64(c.layout.top))
		if level > c.peak {
			c.peak = level
		}
	}
	c.columns = append(c.columns, column)
	clear(c.power)
	c.added = 0
}

// Drain implements [effect.Drainer]. It completes the last blocks with silence. The output has no more samples.
func (c *channel) Drain([]int32) (int, error) {
	if c.full {
		return 0, io.EOF
	}
	step, size := c.layout.step, len(c.block)
	missing := (size - step) / 2
	if rest := (missing + c.fill) % step; rest >= step/2 {
		missing += step - rest
	}
	c.end = 0
	c.add(make([]int32, missing), -size)
	if c.added > 0 {
		c.scale *= float64(c.layout.blocks) / float64(c.added)
		c.finishColumn()
	}
	c.full = true
	return 0, io.EOF
}

// Stop implements [effect.Stopper]. The first channel draws the picture for all channels.
func (c *channel) Stop() (err error) {
	s := c.owner
	if s.channels[0] != c {
		return nil
	}
	picture := draw(c.layout, s.channels)
	file := os.Stdout
	if s.file != "-" {
		if file, err = os.Create(s.file); err != nil {
			return err
		}
		defer func() { err = errors.Join(err, file.Close()) }()
	}
	return png.Encode(file, picture)
}
