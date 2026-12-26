// filter that shows the two channels of sound as positions
// Copyright (c) 2013 Paul B Mahol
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

// Ported to Go from libavfilter/avf_avectorscope.c in FFmpeg 9.1.

package visual

import (
	"encoding/binary"
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	register(kind{
		name: "avectorscope", description: "Convert input audio to vectorscope video output.",
		options: []string{"mode", "rc", "gc", "bc", "ac", "rf", "gf", "bf", "af", "zoom", "draw", "scale", "swap", "mirror"},
		aliases: map[string]string{"m": "mode"}, size: [2]int{400, 400}, stereo: true,
		samples: []avutil.SampleFormat{avutil.SampleS16, avutil.SampleFloat},
		make: func(o *avutil.Options) (painter, error) {
			return &vectorScope{
				mode:     o.NamedInt("mode", 0, 0, 2, map[string]int{"lissajous": scopeRotated, "lissajous_xy": scopeStraight, "polar": scopePolar}),
				contrast: [4]int{o.Int("rc", 40, 0, 255), o.Int("gc", 160, 0, 255), o.Int("bc", 80, 0, 255), o.Int("ac", 255, 0, 255)},
				fade:     [4]int{o.Int("rf", 15, 0, 255), o.Int("gf", 10, 0, 255), o.Int("bf", 5, 0, 255), o.Int("af", 5, 0, 255)},
				zoom:     o.Float("zoom", 1, 0, 10),
				line:     o.NamedInt("draw", 0, 0, 2, map[string]int{"dot": 0, "line": 1, "aaline": 2}),
				curve:    scopeCurves[o.NamedInt("scale", 0, 0, 3, map[string]int{"lin": 0, "sqrt": 1, "cbrt": 2, "log": 3})],
				swap:     o.Bool("swap", true),
				mirror:   o.NamedInt("mirror", 0, 0, 3, map[string]int{"none": 0, "x": 1, "y": 2, "xy": 3}),
			}, nil
		},
	})
}

// These are the values of the option mode.
const (
	scopeRotated  = iota // Equal channels make a vertical line.
	scopeStraight        // The channels are the axes.
	scopePolar
)

// scopeCurves has the functions that change the absolute value of a sample.
var scopeCurves = [...]func(v float32) float32{
	func(v float32) float32 { return v },
	func(v float32) float32 { return float32(math.Sqrt(float64(v))) },
	libm.Cbrt32,
	func(v float32) float32 { return libm.Log32(1+v) / libm.Log32(2) },
}

// vectorScope is the painter of avectorscope. Each pair of samples gives a position in the picture.
type vectorScope struct {
	mode           int
	contrast, fade [4]int
	zoom           float64 // If it is less than 1, the largest sample sets the zoom.
	line           int     // Connect the positions with lines (1) or with smooth lines (2).
	curve          func(float32) float32
	swap           bool
	mirror         int

	width, height       int
	centerX, centerY    int
	previousX, previous int
	samples             []float32 // The present sound.
}

// configure implements [painter].
func (v *vectorScope) configure(s *screen, _ *avfilter.Link) error {
	v.width, v.height = s.width, s.height
	v.centerX, v.centerY = v.width/2, v.height/2
	if v.mode == scopePolar {
		v.centerY = v.height - 1
	}
	v.previousX, v.previous = v.centerX, v.centerY
	return nil
}

// paint implements [painter].
func (v *vectorScope) paint(s *screen, sound *avutil.Frame) (*avutil.Frame, error) {
	v.read(sound)
	zoom := v.zoom
	if zoom < 1 {
		largest := float32(0)
		for _, x := range v.samples {
			largest = max(largest, x, -x)
		}
		if largest = v.curve(largest); largest > 0 {
			zoom = 1 / float64(largest)
		}
	}
	return s.draw(sound.PTS, func(canvas *avutil.Frame) {
		v.fadeOut(canvas)
		for i := 0; i+1 < len(v.samples); i += 2 {
			left, right := v.change(v.samples[i], 1), v.change(v.samples[i+1], 2)
			if v.swap {
				left, right = right, left
			}
			x, y := v.position(left, right, zoom)
			switch v.line {
			case 0:
				v.dot(canvas, x, y, 255)
			case 1:
				v.drawLine(canvas, x, y, v.previousX, v.previous)
			default:
				v.drawSmoothLine(canvas, x, y, v.previousX, v.previous)
			}
			v.previousX, v.previous = x, y
		}
	})
}

// read converts the samples to numbers from -1 to 1.
//
// Parameters:
//   - sound: the frame.
func (v *vectorScope) read(sound *avutil.Frame) {
	v.samples = v.samples[:0]
	if sound.SampleFormat == avutil.SampleFloat {
		v.samples = append(v.samples, avutil.View[float32](sound.Data[0])[:sound.Samples*2]...)
		return
	}
	for _, x := range avutil.View[int16](sound.Data[0])[:sound.Samples*2] {
		v.samples = append(v.samples, float32(x)/math.MaxInt16)
	}
}

// change applies the curve and the mirror to a sample.
//
// Parameters:
//   - x: the sample.
//   - axis: the bit of the channel in the option mirror.
func (v *vectorScope) change(x float32, axis int) float32 {
	if x > 0 {
		x = v.curve(x)
	} else {
		x = -v.curve(-x)
	}
	if v.mirror&axis != 0 {
		return -x
	}
	return x
}

// position returns the position in the picture for two samples. It can be out of the picture.
//
// Parameters:
//   - a, b: the samples.
//   - zoom: the factor for the samples.
func (v *vectorScope) position(a, b float32, zoom float64) (x, y int) {
	width, height := float64(v.centerX), float64(v.centerY)
	switch v.mode {
	case scopeRotated:
		return wrapInt((float64(float64(float64(b-a)*zoom)/2) + 1) * width), wrapInt((1 - float64(float64(float64(a+b)*zoom)/2)) * height)
	case scopeStraight:
		return wrapInt((float64(float64(b)*zoom) + 1) * width), wrapInt((float64(float64(a)*zoom) + 1) * height)
	}
	sx, sy := float32(float64(b)*zoom), float32(float64(a)*zoom)
	cx := float32(sx * float32(math.Sqrt(float64(float32(1-float64(0.5*float64(sy)*float64(sy)))))))
	cy := float32(sy * float32(math.Sqrt(float64(float32(1-float64(0.5*float64(sx)*float64(sx)))))))
	side := float32(v.centerX)
	if !(cx+cy > 0) {
		side = -side
	}
	distance := float32(v.height) * float32(math.Abs(float64(cx+cy)))
	return wrapInt(width + float64(float64(side*(cx-cy))*.7)), wrapInt(float64(v.height) - float64(float64(distance)*.7))
}

// wrapInt converts a number to an integer with 32 bits.
//
// Parameters:
//   - v: the number.
func wrapInt(v float64) int { return int(int32(int64(v))) }

// fadeOut makes the last picture darker.
//
// Parameters:
//   - canvas: the picture.
func (v *vectorScope) fadeOut(canvas *avutil.Frame) {
	if v.fade[0]|v.fade[1]|v.fade[2] == 0 {
		return
	}
	all := v.fade[0] == 255 && v.fade[1] == 255 && v.fade[2] == 255
	var fade [4]uint8
	for i, f := range v.fade {
		fade[i] = uint8(f)
	}
	for y := range v.height {
		line := row(canvas, y)
		if all {
			clear(line)
			continue
		}
		for x := 0; x+4 <= len(line); x += 4 {
			pixel := line[x : x+4 : x+4]
			if binary.LittleEndian.Uint32(pixel) == 0 {
				continue // Most pixels are empty.
			}
			for i, f := range fade {
				pixel[i] -= min(pixel[i], f)
			}
		}
	}
}

// dot adds the contrast to a pixel.
//
// Parameters:
//   - canvas: the picture.
//   - x, y: the position. If there is no zoom, the last row or column has the positions out of the picture.
//   - limit: the largest value of the result.
func (v *vectorScope) dot(canvas *avutil.Frame, x, y, limit int) {
	if uint(x) >= uint(v.width) || uint(y) >= uint(v.height) {
		if v.zoom > 1 {
			return
		}
		x, y = int(min(uint(x), uint(v.width-1))), int(min(uint(y), uint(v.height-1)))
	}
	position := y*canvas.Linesize[0] + x*4
	pixel := canvas.Data[0][position : position+4 : position+4]
	pixel[0] = uint8(min(int(pixel[0])+v.contrast[0], limit))
	pixel[1] = uint8(min(int(pixel[1])+v.contrast[1], limit))
	pixel[2] = uint8(min(int(pixel[2])+v.contrast[2], limit))
	pixel[3] = uint8(min(int(pixel[3])+v.contrast[3], limit))
}

// drawLine draws a line with the method of Bresenham.
//
// Parameters:
//   - canvas: the picture.
//   - x0, y0, x1, y1: the ends of the line.
func (v *vectorScope) drawLine(canvas *avutil.Frame, x0, y0, x1, y1 int) {
	dx, sx := direction(x0, x1)
	dy, sy := direction(y0, y1)
	rest := -dy / 2
	if dx > dy {
		rest = dx / 2
	}
	for {
		v.dot(canvas, x0, y0, 255)
		if x0 == x1 && y0 == y1 {
			return
		}
		last := rest
		if last > -dx {
			rest -= dy
			x0 += sx
		}
		if last < dy {
			rest += dx
			y0 += sy
		}
	}
}

// drawSmoothLine draws a line. The values of the pixels depend on the distance to the line.
//
// Parameters:
//   - canvas: the picture.
//   - x0, y0, x1, y1: the ends of the line.
func (v *vectorScope) drawSmoothLine(canvas *avutil.Frame, x0, y0, x1, y1 int) {
	const one = 0xff0000 // The distance of one pixel.
	dx, sx := direction(x0, x1)
	dy, sy := direction(y0, y1)
	unit := 1
	if dx+dy != 0 {
		unit = 0xffffff / (dx + dy)
	}
	dx *= unit
	dy *= unit
	rest := dx - dy
	for {
		distance := rest - dx + dy
		v.dot(canvas, x0, y0, 255-max(distance, -distance)>>16)
		last, x := rest, x0
		if 2*last >= -dx {
			if x0 == x1 {
				return
			}
			if last+dy < one {
				v.dot(canvas, x0, y0+sy, 255-(last+dy)>>16)
			}
			rest -= dy
			x0 += sx
		}
		if 2*last <= dy {
			if y0 == y1 {
				return
			}
			if dx-last < one {
				v.dot(canvas, x+sx, y0, 255-(dx-last)>>16)
			}
			rest += dx
			y0 += sy
		}
	}
}

// direction returns the distance between two coordinates and the step from the first to the second.
//
// Parameters:
//   - from, to: the coordinates.
func direction(from, to int) (distance, step int) {
	if from < to {
		return to - from, 1
	}
	return from - to, -1
}
