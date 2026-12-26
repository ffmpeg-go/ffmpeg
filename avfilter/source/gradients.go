// source of color gradients
// Copyright (c) 2020 Paul B Mahol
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

// Ported to Go from libavfilter/vsrc_gradients.c in FFmpeg 9.1.

package source

import (
	"encoding/binary"
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerSized(kind{
		name: "gradients", description: "Draw a gradients.", size: [2]int{640, 480}, formats: pixels("rgba rgba64 gbrapf32"),
		options: []string{
			"size", "rate", "c0", "c1", "c2", "c3", "c4", "c5", "c6", "c7", "x0", "y0", "x1", "y1", "nb_colors", "seed", "duration", "speed", "type",
		},
		aliases: map[string]string{"n": "nb_colors", "t": "type"},
		make: func(o *avutil.Options) painter {
			s := &gradients{
				colors: make([][4]float32, o.Int("nb_colors", 2, 2, 8)), speed: float32(o.Float("speed", 0.01, 0, 1)),
				shape: o.NamedInt("type", shapeLinear, 0, 4, map[string]int{
					"linear": shapeLinear, "radial": shapeRadial, "circular": shapeCircular, "spiral": shapeSpiral, "square": shapeSquare,
				}),
			}
			for i := range 8 {
				color := avutil.Option(o, "c"+string(rune('0'+i)), [4]uint8(binary.LittleEndian.AppendUint32(nil, rand.Uint32())), avutil.ParseColor)
				if i < len(s.colors) {
					for j, v := range color {
						s.colors[i][j] = float32(v)
					}
				}
			}
			for i, name := range []string{"x0", "y0", "x1", "y1"} {
				s.points[i] = o.Int(name, -1, -1, math.MaxInt32)
			}
			if seed := o.Int("seed", -1, -1, math.MaxUint32); seed >= 0 {
				s.seed = uint32(seed)
			} else {
				s.seed = rand.Uint32()
			}
			return s
		},
	})
}

// These are the shapes of the gradients.
const (
	shapeLinear   = iota
	shapeRadial   // The distance from the first point selects the color.
	shapeCircular // The angle selects the color.
	shapeSpiral
	shapeSquare
)

// gradients draws a gradient between two points. The points turn around the center of the picture.
type gradients struct {
	colors [][4]float32
	points [4]int // The horizontal and the vertical position of the two points. A position that is not in the picture is random.
	seed   uint32
	speed  float32 // The change of the angle for each frame.
	shape  int
	angle  float32
	write  func(frame *avutil.Frame, y int, colors [][4]float32) // It writes a row.
}

// configure implements [painter].
func (s *gradients) configure(g *generator, out *avfilter.Link) error {
	if err := avutil.CheckImageSize(g.width, g.height); err != nil {
		return err
	}
	random := lfg.New(s.seed)
	for i, size := range []int{g.width, g.height, g.width, g.height} {
		if s.points[i] < 0 || s.points[i] >= size {
			s.points[i] = int(random.Next() % uint32(size))
		}
	}
	switch out.PixelFormat.Descriptor().Component[0].Depth {
	case 8:
		s.write = func(frame *avutil.Frame, y int, colors [][4]float32) {
			dst := frame.Data[0][y*frame.Linesize[0]:]
			for x := range colors {
				pixel := (*[4]uint8)(dst[4*x:])
				for i, v := range colors[x] {
					pixel[i] = uint8(roundLevel(v))
				}
			}
		}
	case 16:
		s.write = func(frame *avutil.Frame, y int, colors [][4]float32) {
			dst := avutil.View[uint16](frame.Data[0][y*frame.Linesize[0]:][:8*len(colors)])
			for x := range colors {
				for i, v := range colors[x] {
					dst[4*x+i] = uint16(roundLevel(float32(v * 256)))
				}
			}
		}
	default:
		for i := range s.colors {
			for j := range s.colors[i] {
				s.colors[i][j] /= 255
			}
		}
		planes := [4]int{2, 0, 1, 3} // The planes of red, green, blue and alpha.
		s.write = func(frame *avutil.Frame, y int, colors [][4]float32) {
			for i, plane := range planes {
				dst := avutil.View[float32](frame.Data[plane][y*frame.Linesize[plane]:][:4*len(colors)])
				for x := range colors {
					dst[x] = colors[x][i]
				}
			}
		}
	}
	return nil
}

// roundLevel converts a level to an integer.
//
// Parameters:
//   - v: the level. It must not be negative.
func roundLevel(v float32) int32 {
	const round = 1 << 23 // The addition removes the fraction.
	return int32(float32(v+round) - round)
}

// paint implements [painter].
func (s *gradients) paint(g *generator, frame *avutil.Frame) {
	angle := float32(math.Mod(float64(s.angle), float64(float32(2*math.Pi))))
	s.angle = angle + s.speed
	sin, cos := libm.Sin32(angle), libm.Cos32(angle)
	halfX, halfY := float32(float32(g.width)/2), float32(float32(g.height)/2)
	// turn returns the position of a point after the turn.
	turn := func(x, y int) (float32, float32) {
		dx, dy := float32(x)-halfX, float32(y)-halfY
		return float32(dx*cos) - float32(dy*sin) + halfX, float32(dx*sin) + float32(dy*cos) + halfY
	}
	line := gradientLine{shape: s.shape}
	line.x, line.y = turn(s.points[0], s.points[1])
	endX, endY := turn(s.points[2], s.points[3])
	line.prepare(endX, endY)
	colors := make([][4]float32, g.width)
	for y := range g.height {
		for x := range colors {
			colors[x] = s.color(line.position(float32(x), float32(y)))
		}
		s.write(frame, y, colors)
	}
}

// color returns the color for a position in the gradient.
//
// Parameters:
//   - position: the position, from 0 to 1.
func (s *gradients) color(position float32) (color [4]float32) {
	last := len(s.colors) - 1
	switch {
	case position <= 0:
		return s.colors[0]
	case position >= 1:
		return s.colors[last]
	}
	parts := last
	if s.shape == shapeCircular || s.shape == shapeSpiral {
		parts++ // The last color changes to the first color.
	}
	place := float32(position * float32(parts))
	i := int(place)
	next := i + 1
	if i >= last {
		i, next = last, 0
	}
	part := place - float32(i)
	rest := 1 - part
	for j := range color {
		color[j] = float32(s.colors[i][j]*rest) + float32(s.colors[next][j]*part)
	}
	return color
}

// gradientLine is the line of a gradient.
type gradientLine struct {
	shape  int
	x, y   float32 // The first point.
	dx, dy float32 // The distance to the second point.
	size   float32 // The divisor for the positions.
	period float32 // The distance between two turns of a spiral.
}

// prepare calculates the values that are the same for all pixels.
//
// Parameters:
//   - endX, endY: the second point.
func (l *gradientLine) prepare(endX, endY float32) {
	l.dx, l.dy, l.period = endX-l.x, endY-l.y, max(l.x, endX)
	switch l.shape {
	case shapeLinear:
		l.size = float32(l.dx*l.dx) + float32(l.dy*l.dy)
	case shapeRadial:
		l.size = length(l.dx, l.dy)
	case shapeCircular, shapeSpiral:
		l.size = 2 * math.Pi
	default:
		l.size = max(l.dx, -l.dx, l.dy, -l.dy)
	}
}

// length returns the length of a line.
//
// Parameters:
//   - x, y: the distance between the ends in each direction.
func length(x, y float32) float32 {
	return float32(math.Sqrt(float64(float32(x*x) + float32(y*y))))
}

// position returns the position of a pixel in the gradient, from 0 to 1.
//
// Parameters:
//   - x, y: the pixel.
func (l *gradientLine) position(x, y float32) float32 {
	dx, dy := x-l.x, y-l.y
	var place float32
	switch l.shape {
	case shapeLinear:
		place = float32(dx*l.dx) + float32(dy*l.dy)
	case shapeRadial:
		place = length(dx, dy)
	case shapeCircular:
		place = float32(float64(libm.Atan232(dx, dy)) + math.Pi)
	case shapeSpiral:
		place = float32(math.Mod(float64(float32(float64(libm.Atan232(dx, dy))+math.Pi+float64(x/l.period))), float64(float32(2*math.Pi))))
	default:
		place = max(dx, -dx, dy, -dy)
	}
	return min(max(place/l.size, 0), 1)
}
