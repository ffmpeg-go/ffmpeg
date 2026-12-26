// colors of the filters that show the spectrum of sound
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
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// spectrumPalettes has the names of the palettes. The palette of the channels has a color for each channel.
var spectrumPalettes = map[string]int{
	"channel": 0, "intensity": 1, "rainbow": 2, "moreland": 3, "nebulae": 4, "fire": 5, "fiery": 6, "fruit": 7, "cool": 8, "magma": 9,
	"green": 10, "viridis": 11, "plasma": 12, "cividis": 13, "terrain": 14,
}

// paletteColor is one color of a palette.
type paletteColor struct{ level, y, u, v float32 }

// paletteColors has the colors for the levels from 0 to 1. The filter calculates the colors between them.
var paletteColors = [...][]paletteColor{
	{},
	{ // intensity
		{0, 0, 0, 0},
		{0.13, .03587126228984074, .1573300977624594, -.02548747583751842},
		{0.30, .18572281794568020, .1772436246393981, .17475554840414750},
		{0.60, .28184980583656130, -.1593064119945782, .47132074554608920},
		{0.73, .65830621175547810, -.3716070802232764, .24352759331252930},
		{0.78, .76318535758242900, -.4307467689263783, .16866496622310430},
		{0.91, .95336363636363640, -.2045454545454546, .03313636363636363},
		{1, 1, 0, 0},
	},
	{ // rainbow
		{0, 0, 0, 0},
		{0.13, 44 / 256.0, (189 - 128) / 256.0, (138 - 128) / 256.0},
		{0.25, 29 / 256.0, (186 - 128) / 256.0, (119 - 128) / 256.0},
		{0.38, 119 / 256.0, (194 - 128) / 256.0, (53 - 128) / 256.0},
		{0.60, 111 / 256.0, (73 - 128) / 256.0, (59 - 128) / 256.0},
		{0.73, 205 / 256.0, (19 - 128) / 256.0, (149 - 128) / 256.0},
		{0.86, 135 / 256.0, (83 - 128) / 256.0, (200 - 128) / 256.0},
		{1, 73 / 256.0, (95 - 128) / 256.0, (225 - 128) / 256.0},
	},
	{ // moreland
		{0, 44 / 256.0, (181 - 128) / 256.0, (112 - 128) / 256.0},
		{0.13, 126 / 256.0, (177 - 128) / 256.0, (106 - 128) / 256.0},
		{0.25, 164 / 256.0, (163 - 128) / 256.0, (109 - 128) / 256.0},
		{0.38, 200 / 256.0, (140 - 128) / 256.0, (120 - 128) / 256.0},
		{0.60, 201 / 256.0, (117 - 128) / 256.0, (141 - 128) / 256.0},
		{0.73, 177 / 256.0, (103 - 128) / 256.0, (165 - 128) / 256.0},
		{0.86, 136 / 256.0, (100 - 128) / 256.0, (183 - 128) / 256.0},
		{1, 68 / 256.0, (117 - 128) / 256.0, (203 - 128) / 256.0},
	},
	{ // nebulae
		{0, 10 / 256.0, (134 - 128) / 256.0, (132 - 128) / 256.0},
		{0.23, 21 / 256.0, (137 - 128) / 256.0, (130 - 128) / 256.0},
		{0.45, 35 / 256.0, (134 - 128) / 256.0, (134 - 128) / 256.0},
		{0.57, 51 / 256.0, (130 - 128) / 256.0, (139 - 128) / 256.0},
		{0.67, 104 / 256.0, (116 - 128) / 256.0, (162 - 128) / 256.0},
		{0.77, 120 / 256.0, (105 - 128) / 256.0, (188 - 128) / 256.0},
		{0.87, 140 / 256.0, (105 - 128) / 256.0, (188 - 128) / 256.0},
		{1, 1, 0, 0},
	},
	{ // fire
		{0, 0, 0, 0},
		{0.23, 44 / 256.0, (132 - 128) / 256.0, (127 - 128) / 256.0},
		{0.45, 62 / 256.0, (116 - 128) / 256.0, (140 - 128) / 256.0},
		{0.57, 75 / 256.0, (105 - 128) / 256.0, (152 - 128) / 256.0},
		{0.67, 95 / 256.0, (91 - 128) / 256.0, (166 - 128) / 256.0},
		{0.77, 126 / 256.0, (74 - 128) / 256.0, (172 - 128) / 256.0},
		{0.87, 164 / 256.0, (73 - 128) / 256.0, (162 - 128) / 256.0},
		{1, 1, 0, 0},
	},
	{ // fiery
		{0, 0, 0, 0},
		{0.23, 36 / 256.0, (116 - 128) / 256.0, (163 - 128) / 256.0},
		{0.45, 52 / 256.0, (102 - 128) / 256.0, (200 - 128) / 256.0},
		{0.57, 116 / 256.0, (84 - 128) / 256.0, (196 - 128) / 256.0},
		{0.67, 157 / 256.0, (67 - 128) / 256.0, (181 - 128) / 256.0},
		{0.77, 193 / 256.0, (40 - 128) / 256.0, (155 - 128) / 256.0},
		{0.87, 221 / 256.0, (101 - 128) / 256.0, (134 - 128) / 256.0},
		{1, 1, 0, 0},
	},
	{ // fruit
		{0, 0, 0, 0},
		{0.20, 29 / 256.0, (136 - 128) / 256.0, (119 - 128) / 256.0},
		{0.30, 60 / 256.0, (119 - 128) / 256.0, (90 - 128) / 256.0},
		{0.40, 85 / 256.0, (91 - 128) / 256.0, (85 - 128) / 256.0},
		{0.50, 116 / 256.0, (70 - 128) / 256.0, (105 - 128) / 256.0},
		{0.60, 151 / 256.0, (50 - 128) / 256.0, (146 - 128) / 256.0},
		{0.70, 191 / 256.0, (63 - 128) / 256.0, (178 - 128) / 256.0},
		{1, 98 / 256.0, (80 - 128) / 256.0, (221 - 128) / 256.0},
	},
	{ // cool
		{0, 0, 0, 0},
		{.15, 0, .5, -.5},
		{1, 1, -.5, .5},
	},
	{ // magma
		{0, 0, 0, 0},
		{0.10, 23 / 256.0, (175 - 128) / 256.0, (120 - 128) / 256.0},
		{0.23, 43 / 256.0, (158 - 128) / 256.0, (144 - 128) / 256.0},
		{0.35, 85 / 256.0, (138 - 128) / 256.0, (179 - 128) / 256.0},
		{0.48, 96 / 256.0, (128 - 128) / 256.0, (189 - 128) / 256.0},
		{0.64, 128 / 256.0, (103 - 128) / 256.0, (214 - 128) / 256.0},
		{0.92, 205 / 256.0, (80 - 128) / 256.0, (152 - 128) / 256.0},
		{1, 1, 0, 0},
	},
	{ // green
		{0, 0, 0, 0},
		{.75, .5, 0, -.5},
		{1, 1, 0, 0},
	},
	{ // viridis
		{0, 0, 0, 0},
		{0.10, 0x39 / 255.0, (0x9D - 128) / 255.0, (0x8F - 128) / 255.0},
		{0.23, 0x5C / 255.0, (0x9A - 128) / 255.0, (0x68 - 128) / 255.0},
		{0.35, 0x69 / 255.0, (0x93 - 128) / 255.0, (0x57 - 128) / 255.0},
		{0.48, 0x76 / 255.0, (0x88 - 128) / 255.0, (0x4B - 128) / 255.0},
		{0.64, 0x8A / 255.0, (0x72 - 128) / 255.0, (0x4F - 128) / 255.0},
		{0.80, 0xA3 / 255.0, (0x50 - 128) / 255.0, (0x66 - 128) / 255.0},
		{1, 0xCC / 255.0, (0x2F - 128) / 255.0, (0x87 - 128) / 255.0},
	},
	{ // plasma
		{0, 0, 0, 0},
		{0.10, 0x27 / 255.0, (0xC2 - 128) / 255.0, (0x82 - 128) / 255.0},
		{0.58, 0x5B / 255.0, (0x9A - 128) / 255.0, (0xAE - 128) / 255.0},
		{0.70, 0x89 / 255.0, (0x44 - 128) / 255.0, (0xAB - 128) / 255.0},
		{0.80, 0xB4 / 255.0, (0x2B - 128) / 255.0, (0x9E - 128) / 255.0},
		{0.91, 0xD2 / 255.0, (0x38 - 128) / 255.0, (0x92 - 128) / 255.0},
		{1, 1, 0, 0.0},
	},
	{ // cividis
		{0, 0, 0, 0},
		{0.20, 0x28 / 255.0, (0x98 - 128) / 255.0, (0x6F - 128) / 255.0},
		{0.50, 0x48 / 255.0, (0x95 - 128) / 255.0, (0x74 - 128) / 255.0},
		{0.63, 0x69 / 255.0, (0x84 - 128) / 255.0, (0x7F - 128) / 255.0},
		{0.76, 0x89 / 255.0, (0x75 - 128) / 255.0, (0x84 - 128) / 255.0},
		{0.90, 0xCE / 255.0, (0x35 - 128) / 255.0, (0x95 - 128) / 255.0},
		{1, 1, 0, 0.0},
	},
	{ // terrain
		{0, 0, 0, 0},
		{0.15, 0, .5, 0},
		{0.60, 1, -.5, -.5},
		{0.85, 1, -.5, .5},
		{1, 1, 0, 0},
	},
}

// spectrumColors converts levels to colors.
type spectrumColors struct {
	palette    int
	saturation float32
	rotation   float32
	opacity    float32
	channels   int  // The number of channels.
	separate   bool // Each channel has its own part of the picture.
}

// newSpectrumColors reads the options for the colors.
//
// Parameters:
//   - o: the options.
//   - palette: the default palette.
func newSpectrumColors(o *avutil.Options, palette int) spectrumColors {
	return spectrumColors{
		palette:    o.NamedInt("color", palette, 0, len(paletteColors)-1, spectrumPalettes),
		saturation: float32(o.Float("saturation", 1, -10, 10)),
		rotation:   float32(o.Float("rotation", 0, -1, 1)),
		opacity:    float32(o.Float("opacity", 1, 0, 10)) * 255,
		separate:   o.NamedInt("mode", 0, 0, 1, map[string]int{"combined": 0, "separate": 1}) == 1,
	}
}

// background is the color without sound.
var background = [4]float32{0, 127.5, 127.5, 0}

// strength returns the factors for the luma and for the two chroma components of a channel.
//
// Parameters:
//   - c: the channel.
func (s *spectrumColors) strength(c int) [3]float32 {
	luma := float32(256)
	if !s.separate {
		luma /= float32(s.channels)
	}
	u, v := luma, luma
	turn := float64(math.Pi * float64(s.rotation))
	if s.palette > 0 {
		u += float32(u * libm.Sin32(float32(turn)))
		v += float32(v * libm.Cos32(float32(turn+math.Pi/2)))
		return [3]float32{luma, u * s.saturation, v * s.saturation}
	}
	if !s.separate {
		// The mixed colors of many channels are weak. This factor is correct for an infinite number of channels.
		u = float32(float64(luma) * math.Pi)
		v = u
	}
	if s.channels > 1 {
		angle := float32(float64(2*math.Pi*float64(c)/float64(s.channels)) + turn)
		u *= .5 * libm.Sin32(angle)
		v *= .5 * libm.Cos32(angle)
	} else {
		u *= .5 * libm.Sin32(float32(turn))
		v *= .5 * libm.Cos32(float32(turn+math.Pi/2))
	}
	return [3]float32{luma, u * s.saturation, v * s.saturation}
}

// add adds the color for a level to a pixel.
//
// Parameters:
//   - pixel: the luma, the two chroma components and the alpha.
//   - strength: the factors for the channel.
//   - level: the level from 0 to 1.
func (s *spectrumColors) add(pixel *[4]float32, strength *[3]float32, level float32) {
	y, u, v := level, level, level
	if s.palette > 0 {
		y, u, v = interpolateColor(paletteColors[s.palette], level)
	}
	pixel[0] += float32(y * strength[0])
	pixel[1] += float32(u * strength[1])
	pixel[2] += float32(v * strength[2])
	pixel[3] += float32(level * s.opacity)
}

// interpolateColor returns the color of a palette for a level.
//
// Parameters:
//   - colors: the palette.
//   - level: the level from 0 to 1.
func interpolateColor(colors []paletteColor, level float32) (y, u, v float32) {
	i := 1
	for i < len(colors)-1 && colors[i].level < level {
		i++
	}
	low, high := &colors[i-1], &colors[i]
	switch {
	case level <= low.level:
		return low.y, low.u, low.v
	case level >= high.level:
		return high.y, high.u, high.v
	}
	part := (level - low.level) / (high.level - low.level)
	mix := func(a, b float32) float32 { return float32(a*(1-part)) + float32(b*part) }
	return mix(low.y, high.y), mix(low.u, high.u), mix(low.v, high.v)
}
