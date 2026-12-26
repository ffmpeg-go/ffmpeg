// sources that draw fractals
// Copyright (c) 2011 Michael Niedermayer
// Copyright (c) 2019 Paul B Mahol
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

// Ported to Go from libavfilter/vsrc_mandelbrot.c and libavfilter/vsrc_sierpinski.c in FFmpeg 9.1.

package source

import (
	"math"
	"math/rand/v2"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/lfg"
	"github.com/avsuite-go/ffmpeg/internal/libm"
)

func init() {
	registerSized(kind{
		name: "mandelbrot", description: "Render a Mandelbrot fractal.", size: [2]int{640, 480}, formats: pixels("rgb0"),
		options: []string{
			"size", "rate", "maxiter", "start_x", "start_y", "start_scale", "end_scale", "end_pts", "bailout", "morphxf", "morphyf", "morphamp", "outer", "inner",
		},
		make: func(o *avutil.Options) painter {
			radius := o.Float("bailout", 10, 0, math.MaxFloat32)
			return &mandelbrot{
				limit: o.Int("maxiter", 7189, 1, math.MaxInt32), radius: float64(radius * radius),
				x: o.Float("start_x", -0.743643887037158704752191506114774, -100, 100), y: o.Float("start_y", -0.131825904205311970493132056385139, -100, 100),
				first: o.Float("start_scale", 3, 0, math.MaxFloat32), last: o.Float("end_scale", 0.3, 0, math.MaxFloat32), end: o.Float("end_pts", 400, 0, math.MaxInt64),
				morphX: o.Float("morphxf", 0.01, -math.MaxFloat32, math.MaxFloat32), morphY: o.Float("morphyf", 0.0123, -math.MaxFloat32, math.MaxFloat32),
				amplitude: o.Float("morphamp", 0, -math.MaxFloat32, math.MaxFloat32),
				outer: o.NamedInt("outer", outerSmooth, 0, math.MaxInt32, map[string]int{
					"iteration_count": outerCount, "normalized_iteration_count": outerSmooth, "white": outerWhite, "outz": outerPosition,
				}),
				inner: o.NamedInt("inner", innerNearest, 0, math.MaxInt32, map[string]int{
					"black": innerBlack, "period": innerPeriod, "convergence": innerTime, "mincol": innerNearest,
				}),
			}
		},
	})
	registerSized(kind{
		name: "sierpinski", description: "Render a Sierpinski fractal.", size: [2]int{640, 480}, formats: pixels("rgb0"),
		options: []string{"size", "rate", "seed", "jump", "type"},
		make: func(o *avutil.Options) painter {
			seed := o.Int("seed", -1, -1, math.MaxUint32)
			if seed < 0 {
				seed = int(rand.Uint32())
			}
			s := &sierpinski{random: lfg.New(uint32(seed)), jump: o.Int("jump", 100, 1, 10000), mask: middleDigits}
			if o.NamedInt("type", 0, 0, 1, map[string]int{"carpet": 0, "triangle": 1}) == 1 {
				s.mask = func(v int) uint32 { return uint32(v) }
			}
			return s
		},
	})
}

// These are the colors for the points that are not in the set.
const (
	outerCount    = iota // The number of steps.
	outerSmooth          // The number of steps with a fraction.
	outerWhite           // White.
	outerPosition        // The last position.
)

// These are the colors for the points in the set.
const (
	innerBlack   = iota // Black.
	innerPeriod         // The number of steps after which the position occurs again.
	innerTime           // The number of steps before the position occurs again.
	innerNearest        // The position nearest to zero.
)

// opaque is the byte of a pixel that shows that the pixel has a color.
const opaque = 0xFF000000

// mandelbrot draws the Mandelbrot set. The picture shows a smaller part of the set for each frame.
type mandelbrot struct {
	limit                     int     // The largest number of steps for a point.
	radius                    float64 // The square of the distance from zero at which the steps stop.
	x, y                      float64 // The center.
	first, last, end          float64 // The size of a pixel at the start, and at the time end.
	morphX, morphY, amplitude float64 // The start of the steps moves on a curve with these frequencies.
	outer, inner              int

	points, next []setPoint // The known points of the last picture and of this picture, in the order of the rows.
	path         [][2]float64
	random       uint32 // Selects between two adjacent colors for innerTime and innerNearest.
}

// setPoint is a point with a known color.
type setPoint struct {
	x, y  float64
	color uint32
}

// configure implements [painter].
func (m *mandelbrot) configure(g *generator, _ *avfilter.Link) error {
	if err := avutil.CheckImageSize(g.width, g.height); err != nil {
		return err
	}
	m.first /= float64(g.height)
	m.last /= float64(g.height)
	m.path = make([][2]float64, m.limit+16)
	return nil
}

// copyPoints takes the points of the last picture up to a vertical position.
//
// Parameters:
//   - g: the source.
//   - index: the index of the first point.
//   - y: the position.
//   - scale: the size of a pixel.
//   - row: receives the colors, or nil.
//   - keep: the filter also uses the points for the next picture.
//
// The result is the index of the first point after the position.
func (m *mandelbrot) copyPoints(g *generator, index int, y, scale float64, row []uint32, keep bool) int {
	for ; index < len(m.points) && !(m.points[index].y > y); index++ {
		p := m.points[index]
		x := math.RoundToEven((p.x-m.x)/scale + float64(g.width/2))
		if !(x >= 0 && x < float64(g.width)) {
			continue
		}
		if row != nil {
			row[int(x)] = p.color
		}
		if keep {
			m.keep(g, p)
		}
	}
	return index
}

// keep saves a point for the next picture.
//
// Parameters:
//   - g: the source.
//   - p: the point.
func (m *mandelbrot) keep(g *generator, p setPoint) {
	if len(m.next) < 3*g.width*g.height {
		m.next = append(m.next, p)
	}
}

// paint implements [painter].
func (m *mandelbrot) paint(g *generator, frame *avutil.Frame) {
	time, scale := float64(g.pts), m.first
	scale *= libm.Pow(m.last/m.first, time/m.end)
	row := func(y int) []uint32 { return avutil.View[uint32](frame.Data[0][y*frame.Linesize[0]:][:4*g.width]) }
	uses := m.amplitude == 0
	index := 0 // The next point for the next picture.
	if uses {
		index = m.copyPoints(g, 0, m.y+float64(scale*(float64(-g.height/2)-0.5)), scale, nil, false)
	}
	near := index // The next point for this picture.
	for y := range g.height {
		ci := m.y + float64(scale*float64(y-g.height/2))
		if uses {
			index = m.copyPoints(g, index, ci, scale, nil, true)
			if y+1 < g.height {
				near = m.copyPoints(g, near, ci+float64(3*scale/2), scale, row(y+1), false)
			}
		}
		colors := row(y)
		for x := range colors {
			cr := m.x + float64(scale*float64(x-g.width/2))
			dither := float64(m.random) / (1 << 32)
			m.random = m.random*1664525 + 1013904223
			if colors[x]&opaque != 0 {
				continue
			}
			zr, zi := cr, ci
			if uses {
				if x > 0 && y > 0 && x+1 < g.width && y+1 < g.height {
					if color, ok := meanColor(g, x, y, row(y-1), colors, row(y+1)); ok {
						colors[x] = color
						m.keep(g, setPoint{cr, ci, color})
						continue
					}
				}
			} else {
				zr += float64(libm.Cos(float64(time*m.morphX)) * m.amplitude)
				zi += float64(libm.Sin(float64(time*m.morphY)) * m.amplitude)
			}
			// A distance to an older position that is not larger than epsilon shows that the positions occur again.
			epsilon := -1.0
			if x == 0 || m.inner != innerBlack || colors[x-1] == opaque {
				pixels := max(x-g.width/2, g.width/2-x) + max(y-g.height/2, g.height/2-y)
				epsilon = float64(float32(float64(scale*float64(pixels)) / float64(g.width)))
			}
			colors[x] = m.color(zr, zi, cr, ci, epsilon, dither) | opaque
			m.keep(g, setPoint{cr, ci, colors[x]})
		}
		if uses {
			index = m.copyPoints(g, index, ci+float64(scale/2), scale, nil, true)
		}
	}
	m.points, m.next = m.next, m.points[:0]
}

// meanColor returns the mean color of the pixels around a pixel, if their colors are almost equal. The result ok is false near the center of the picture.
//
// Parameters:
//   - g: the source.
//   - x, y: the position. It must not be at the border.
//   - above, row, below: the rows of pixels. A pixel without a color has the value 0.
func meanColor(g *generator, x, y int, above, row, below []uint32) (color uint32, ok bool) {
	if max(max(x-g.width/2, g.width/2-x)*g.height, max(y-g.height/2, g.height/2-y)*g.width) < g.width*g.height>>3 {
		return 0, false
	}
	// The pixels a and b are at opposite positions, and also c and d.
	var a, b, c, d uint32
	switch {
	case row[x+1] != 0 && below[x] != 0:
		a, b, c, d = row[x+1], row[x-1], below[x], above[x]
	case below[x-1] != 0 && below[x+1] != 0:
		a, b, c, d = above[x+1], below[x-1], above[x-1], below[x+1]
	case below[x] != 0:
		a, b, c, d = row[x-1], above[x+1], below[x], above[x]
	case below[x+1] != 0:
		a, b, c, d = row[x-1], above[x+1], above[x-1], below[x+1]
	default:
		return 0, false
	}
	color = opaque
	for shift := 0; shift < 24; shift += 8 {
		p, q, r, s := int(uint8(a>>shift)), int(uint8(b>>shift)), int(uint8(c>>shift)), int(uint8(d>>shift))
		change := p + q - r - s
		if max(change, -change) > 5 || max(p-q, q-p)+max(r-s, s-r) > 20 {
			return 0, false
		}
		color |= uint32((p+q+r+s+2)/4) << shift
	}
	return color, true
}

// color calculates the color of a point.
//
// Parameters:
//   - zr, zi: the start of the steps.
//   - cr, ci: the point.
//   - epsilon: the largest distance between two equal positions, or a negative number.
//   - dither: a number from 0 to 1 to add before the conversion to an integer.
func (m *mandelbrot) color(zr, zi, cr, ci, epsilon, dither float64) uint32 {
	path := m.path
	i := 0
search:
	for ; i < m.limit-8; i++ {
		for pair := 0; ; pair++ {
			t := float64(zr*zr) - float64(zi*zi) + cr
			zi = float64(2*zr*zi) + ci
			path[i] = [2]float64{t, zi}
			i++
			zr = float64(t*t) - float64(zi*zi) + cr
			zi = float64(2*t*zi) + ci
			if old := path[i>>1]; math.Abs(old[0]-zr)+math.Abs(old[1]-zi) <= epsilon {
				break search
			}
			path[i] = [2]float64{zr, zi}
			if pair == 3 {
				break
			}
			i++
		}
		if float64(zr*zr)+float64(zi*zi) > m.radius {
			// One of the last eight positions is the first one that is too far away.
			for i -= min(7, i); i < m.limit; i++ {
				if zr, zi = path[i][0], path[i][1]; float64(zr*zr)+float64(zi*zi) > m.radius {
					if color := m.outerColor(zr, zi, i); color != 0 {
						return color
					}
					if m.outer == outerPosition {
						zr /= m.radius
						zi /= m.radius
					}
					break
				}
			}
			break
		}
	}
	if i == 0 {
		return 0
	}
	return m.innerColor(zr, zi, epsilon, dither, i)
}

// outerColor returns the color of a point that is not in the set.
//
// Parameters:
//   - zr, zi: the last position.
//   - steps: the number of steps.
func (m *mandelbrot) outerColor(zr, zi float64, steps int) uint32 {
	switch m.outer {
	case outerCount:
		return waves(float64(steps))
	case outerSmooth:
		// The colors do not need the accuracy of libm.Log and libm.Log2.
		ratio := libm.FastLog(m.radius) / libm.FastLog(float64(zr*zr)+float64(zi*zi))
		return waves(float64(steps) + float64(libm.FastLog(ratio)*(1/math.Ln2)))
	case outerWhite:
		return 0xFFFFFF
	case outerPosition:
		part := func(v float64) uint32 { return uint32(int32(float64(v/m.radius*128)+128)) & 0xFF }
		return part(zr)<<8 + part(zi)
	}
	return 0
}

// waves returns a color whose components are sine waves with different frequencies.
//
// Parameters:
//   - v: the phase.
func waves(v float64) uint32 {
	wave := func(phase float64) uint32 {
		return uint32(math.RoundToEven(float64(float32(libm.Sin32(float32(phase))+1) * 127)))
	}
	return wave(v) + wave(v/1.234)<<16 + wave(v/100)<<8
}

// innerColor returns the color of a point in the set.
//
// Parameters:
//   - zr, zi: the last position.
//   - epsilon, dither: refer to [mandelbrot.color].
//   - steps: the number of steps.
func (m *mandelbrot) innerColor(zr, zi, epsilon, dither float64, steps int) uint32 {
	switch m.inner {
	case innerPeriod:
		narrow := float32(epsilon)
		limit := float64(float32(float32(narrow*narrow) * 10))
		for j := steps - 1; j > 0; j-- {
			if x, y := m.path[j][0]-zr, m.path[j][1]-zi; float64(x*x)+float64(y*y) < limit {
				c := uint32(steps - j)
				return c<<5&0xE0 + c<<10&0xE000 + c<<15&0xE00000
			}
		}
	case innerTime:
		return uint32(math.Floor(float64(steps)*255/float64(m.limit)+dither)) * 0x010101
	case innerNearest:
		closest, position := 9999.0, m.path[0]
		for j := steps - 1; j >= 0; j-- {
			if p := m.path[j]; float64(p[0]*p[0])+float64(p[1]*p[1]) < closest {
				closest, position = float64(p[0]*p[0])+float64(p[1]*p[1]), p
			}
		}
		closest = math.Sqrt(closest)
		part := func(v float64) uint32 {
			return uint32(math.RoundToEven(float64(float32(float64((v/closest+1)*127) + dither))))
		}
		return part(position[0]) + part(position[1])<<8
	}
	return 0
}

// sierpinski draws a carpet or a triangle that moves to random positions. A pixel is black if the masks of its coordinates have a common bit.
type sierpinski struct {
	random   lfg.Generator
	jump     int // The largest distance to the next position in each direction.
	mask     func(v int) uint32
	position [2]int
	target   [2]int
}

// middleDigits returns a mask with a bit for each digit of a number to the base 3. The bit tells if the digit is 1.
//
// Parameters:
//   - v: the number. The function ignores the sign.
func middleDigits(v int) (mask uint32) {
	v = max(v, -v)
	for bit := uint32(1); v != 0; bit <<= 1 {
		if v%3 == 1 {
			mask |= bit
		}
		v /= 3
	}
	return mask
}

// configure implements [painter].
func (*sierpinski) configure(g *generator, _ *avfilter.Link) error {
	return avutil.CheckImageSize(g.width, g.height)
}

// paint implements [painter].
func (s *sierpinski) paint(g *generator, frame *avutil.Frame) {
	if s.position == s.target {
		random := s.random.Next()
		s.target[0] += int(random&0xFFFF)%(2*s.jump+1) - s.jump
		s.target[1] += int(random>>16)%(2*s.jump+1) - s.jump
	} else {
		for i, target := range s.target {
			s.position[i] += min(max(target-s.position[i], -1), 1)
		}
	}
	columns := make([]uint32, g.width)
	for x := range columns {
		columns[x] = s.mask(s.position[0] + x)
	}
	for y := range g.height {
		mask := s.mask(s.position[1] + y)
		row := avutil.View[uint32](frame.Data[0][y*frame.Linesize[0]:][:4*g.width])
		for x, column := range columns {
			if row[x] = 0; column&mask == 0 {
				row[x] = 0xFFFFFFFF
			}
		}
	}
}
