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

package spectrogram

import (
	_ "embed"
	"image/color"
	"math"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// style has the options that change only the drawing.
type style struct {
	low, high   float64 // The limits of the frequencies, or -1.
	depth       int     // The difference between the maximum and the minimum level in dB.
	top         int     // The maximum level in dB.
	levels      int     // The number of colors between the maximum and the minimum level.
	order       int     // The order of the three basic colors, from 1 to 6.
	gray        bool    // Use one color.
	light       bool    // Use a light background.
	highColor   bool    // Use more different colors.
	alternative bool    // Use a table of colors.
	normalize   bool    // Move the maximum level of the sound to the maximum of the picture.
	logarithmic bool
	interpolate bool // Calculate a level between two frequencies, or the mean of more frequencies.
	noAxes      bool // Draw no lines around the spectrum.
	raw         bool // Draw only the spectrum.
	clock       bool // Show the time in hours, minutes and seconds.
	title       string
	comment     string
}

// The colors before the colors of the levels in the palette.
const (
	background = iota
	text
	labels
	grid
	fixedColors
)

// alternativeColors has three bytes for each color of the option -A.
//
//go:embed palette.bin
var alternativeColors []byte

// colors returns the number of colors for the levels. It includes the colors for the minimum and the maximum.
func (s *style) colors() int {
	if s.alternative {
		return min(s.levels+2, len(alternativeColors)/3)
	}
	return s.levels + 2
}

// color returns the position of a level in the palette.
//
// Parameters:
//   - level: the level in dB, relative to the maximum of the picture.
func (s *style) color(level float64) uint8 {
	depth, colors := float64(s.depth), s.colors()
	switch {
	case level >= 0:
		return uint8(fixedColors + colors - 1)
	case level >= -depth:
		return uint8(fixedColors + 1 + int(float64((1+level/depth)*float64(colors-2))))
	}
	return fixedColors
}

// rgb is a color with levels from 0 to 1.
type rgb [3]float64

// opaque returns the color for a picture.
func (c rgb) opaque() color.RGBA {
	level := func(v float64) uint8 { return uint8(float64(255*v) + .5) }
	return color.RGBA{level(c[0]), level(c[1]), level(c[2]), 255}
}

// permute returns the color with a different order of the basic colors.
//
// Parameters:
//   - order: the order, from 0 to 5.
func (c rgb) permute(order int) rgb {
	return rgb{c[order%3], c[(1+order+order%2)%3], c[(2+order-order%2)%3]}
}

// palette returns all colors of the picture.
func (s *style) palette() color.Palette {
	gray := func(v uint8) color.Color { return color.RGBA{v, v, v, 255} }
	p := color.Palette{gray(0), gray(255), gray(191), gray(127)}
	if s.light {
		p = color.Palette{color.RGBA{221, 216, 208, 255}, gray(0), gray(63), gray(63)}
		if s.gray {
			p[0] = gray(223)
		}
	}
	scale := rgb.permute
	mix := warm
	switch {
	case s.gray && s.highColor:
		mix, scale = func(x float64) rgb { return tinted(x, s.order-1) }, unchanged
	case s.gray:
		mix, scale = func(x float64) rgb { return rgb{x, x, x} }, unchanged
	case s.highColor:
		mix = rainbow
	case s.alternative:
		mix = tabular
	}
	n := s.colors()
	for i := range n {
		if s.light {
			i = n - 1 - i
		}
		p = append(p, scale(mix(float64(i)/float64(n-1)), s.order-1).opaque())
	}
	return p
}

// unchanged returns the color. It has the same parameters as [rgb.permute].
func unchanged(c rgb, _ int) rgb { return c }

// warm returns a color from black through blue, red and yellow to white. This is the usual palette.
//
// Parameters:
//   - x: the level, from 0 to 1.
func warm(x float64) rgb {
	// rise returns the first quarter of a sine between two levels.
	rise := func(low, width float64) float64 {
		switch {
		case x < low:
			return 0
		case x < low+width:
			return libm.Sin((x - low) / width * math.Pi / 2)
		}
		return 1
	}
	c := rgb{rise(.13, .60), rise(.60, .31), 0}
	if x < .60 {
		c[2] = float64(.5 * libm.Sin(x/.60*math.Pi))
	} else if x >= .78 {
		c[2] = (x - .78) / .22
	}
	return c
}

// tinted returns a gray color with less of one or two of the basic colors.
//
// Parameters:
//   - x: the level, from 0 to 1.
//   - order: the basic colors to change, from 0 to 5.
func tinted(x float64, order int) rgb {
	c, weak := rgb{x, x, x}, 0.
	if x >= .4 {
		weak = float64(5 / 3. * (x - .4))
	}
	c[(1+order)%3] = weak
	if order < 3 {
		c[(2+order)%3] = weak
	}
	return c
}

// tabular returns a color from the table of the option -A.
//
// Parameters:
//   - x: the level, from 0 to 1.
func tabular(x float64) rgb {
	at := 3 * int(float64(x*float64(len(alternativeColors)/3-1))+.5)
	var c rgb
	for i := range c {
		c[i] = float64(alternativeColors[at+i]) / 255
	}
	return c
}

// rainbowPhases has the functions for the basic colors in the seven phases of [rainbow].
var rainbowPhases = [3][7]func(x float64) float64{
	{linearRise, linearFall, zero, zero, sineRise, one, one},
	{zero, zero, sineRise, one, one, sineFall, sineRise},
	{linearRise, one, one, sineFall, zero, zero, sineRise},
}

func zero(float64) float64         { return 0 }
func one(float64) float64          { return 1 }
func sineRise(x float64) float64   { return libm.Sin(x * math.Pi / 2) }
func sineFall(x float64) float64   { return libm.Cos(x * math.Pi / 2) }
func linearRise(x float64) float64 { return x }
func linearFall(x float64) float64 { return 1 - x }

// rainbow returns a color with many different hues.
//
// Parameters:
//   - x: the level, from 0 to 1.
func rainbow(x float64) rgb {
	phase := min(int(7*x), 6)
	var c rgb
	for i := range c {
		c[i] = rainbowPhases[i][phase](float64(7*x) - float64(phase))
	}
	return c
}
