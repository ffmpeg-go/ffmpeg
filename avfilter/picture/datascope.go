// Values of single pixels
// Copyright (c) 2016 Paul B Mahol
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

// Ported to Go from libavfilter/vf_datascope.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"strconv"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

func init() {
	avfilter.Register(&avfilter.Descriptor{
		Name: "datascope", Description: "Video data analysis.",
		Commands: avfilter.Except("size"),
		Options:  []string{"size", "x", "y", "mode", "axis", "opacity", "format", "components"}, Aliases: map[string]string{"s": "size"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			d := &datascope{
				probe: probe{context: c}, x: o.Int("x", 0, 0, math.MaxInt32), y: o.Int("y", 0, 0, math.MaxInt32),
				mode: o.NamedInt("mode", 0, 0, 2, map[string]int{"mono": 0, "color": 1, "color2": 2}), axis: o.Bool("axis", false),
				opacity: float32(o.Float("opacity", 0.75, 0, 1)), decimal: o.NamedInt("format", 0, 0, 1, map[string]int{"hex": 0, "dec": 1}) == 1,
				components: o.Int("components", 15, 1, 15),
			}
			var err error
			d.width, d.height, err = avutil.ParseImageSize(o.String("size", "hd720"))
			return d, err
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "pixscope", Description: "Pixel data analysis.", Options: []string{"x", "y", "w", "h", "o", "wx", "wy"},
		Inputs: avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value, low float64) float32 { return float32(o.Float(name, value, low, 1)) }
			return &pixscope{
				probe: probe{context: c}, positionX: number("x", 0.5, 0), positionY: number("y", 0.5, 0), width: o.Int("w", 7, 1, 80), height: o.Int("h", 7, 1, 80),
				opacity: number("o", 0.5, 0), windowX: number("wx", -1, -1), windowY: number("wy", -1, -1),
			}, nil
		},
	})
	avfilter.Register(&avfilter.Descriptor{
		Name: "oscilloscope", Description: "2D Video Oscilloscope.",
		Commands: avfilter.AllOptions,
		Options:  []string{"x", "y", "s", "t", "o", "tx", "ty", "tw", "th", "c", "g", "st", "sc"},
		Inputs:   avfilter.VideoPads, Outputs: avfilter.VideoPads, Timeline: avfilter.GenericTimeline,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			number := func(name string, value, low float64) float32 { return float32(o.Float(name, value, low, 1)) }
			return &oscilloscope{
				probe: probe{context: c}, x: number("x", 0.5, 0), y: number("y", 0.5, 0), size: number("s", 0.8, 0), tilt: number("t", 0.5, 0),
				opacity: number("o", 0.8, 0), traceX: number("tx", 0.5, 0), traceY: number("ty", 0.9, 0), traceWidth: number("tw", 0.8, 0.1),
				traceHeight: number("th", 0.3, 0.1), components: o.Int("c", 7, 0, 15), grid: o.Bool("g", true), statistics: o.Bool("st", true),
				scope: o.Bool("sc", true),
			}, nil
		},
	})
}

// probe is the common part of the filters that show the values of single pixels.
type probe struct {
	context *avfilter.Context
	drawer  *draw.Drawer
	white   draw.Color
	count   int  // The number of components.
	depth   int  // The number of bits of a value.
	isRGB   bool // The components are red, green, blue and alpha. If not, they are luma, Cb, Cr and alpha.
}

// Negotiate implements [avfilter.Negotiator].
func (p *probe) Negotiate() error {
	p.context.SetCommon(avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(draw.Supported)})
	return nil
}

// configure prepares the drawer.
//
// Parameters:
//   - f: the pixel format.
//   - color: the color properties.
func (p *probe) configure(f avutil.PixelFormat, color avutil.Color) (err error) {
	if p.drawer, err = draw.New(f, color); err != nil {
		return err
	}
	d := f.Descriptor()
	p.count, p.depth, p.isRGB = d.Components, d.Component[0].Depth, d.Flags&avutil.PixelRGB != 0
	p.white = p.opaque(0xffffff)
	return nil
}

// opaque returns a color without transparency.
//
// Parameters:
//   - rgb: the color with 8 bits for each component.
func (p *probe) opaque(rgb uint32) draw.Color {
	return p.drawer.Color([4]uint8{uint8(rgb >> 16), uint8(rgb >> 8), uint8(rgb), 255})
}

// shade returns black with an opacity.
//
// Parameters:
//   - opacity: the opacity from 0 to 1.
func (p *probe) shade(opacity float32) draw.Color {
	return p.drawer.Color([4]uint8{3: uint8(opacity * 255)})
}

// text writes a text with small characters.
//
// Parameters:
//   - f: the frame.
//   - c: the color.
//   - x, y: the position of the first character.
//   - text: the text.
func (p *probe) text(f *avutil.Frame, c *draw.Color, x, y int, text string) {
	p.drawer.Text(f, c, &draw.CGA, x, y, text, false)
}

// channel tells how to show one component.
type channel struct {
	letter string
	color  draw.Color
	index  int // The index in a [draw.Pixel].
}

// channels returns the components.
//
// Parameters:
//   - blue, red: the colors for Cb and Cr.
func (p *probe) channels(blue, red uint32) (channels []channel) {
	letters, colors := "YUVA", [4]uint32{0xffffff, blue, red, 0xffffff}
	if p.isRGB {
		letters, colors = "RGBA", [4]uint32{0xff0000, 0x00ff00, 0x0000ff, 0xffffff}
	}
	for i := range p.count {
		index := i
		if p.isRGB {
			index = p.drawer.Index(i)
		}
		channels = append(channels, channel{letters[i : i+1], p.opaque(colors[i]), index})
	}
	return channels
}

// datascope writes the values of the pixels as numbers.
type datascope struct {
	probe
	width, height int // The size of the output.
	x, y          int // The first pixel.
	mode          int // The mode is 1 to write in the color of the pixel, and 2 to fill the background with this color.
	axis          bool
	opacity       float32
	decimal       bool
	components    int // The values to show. Each value has one bit.

	black, yellow, gray draw.Color
	indexes             []int // The values to show, as indexes in a [draw.Pixel].
	digits              int   // The number of digits of a value.
	verb                string
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (d *datascope) ConfigureInput(in *avfilter.Link) error {
	if err := d.configure(in.PixelFormat, in.Color); err != nil {
		return err
	}
	d.black, d.yellow, d.gray = d.shade(d.opacity), d.opaque(0xffff00), d.opaque(0x4d4d4d)
	d.indexes = nil
	for i := range d.count {
		if d.components>>i&1 != 0 {
			d.indexes = append(d.indexes, i)
		}
	}
	if d.digits, d.verb = (d.depth+7)/8*2, "X"; d.decimal {
		d.digits, d.verb = d.digits+1, "d"
	}
	d.verb = fmt.Sprintf("%%0%d%s", d.digits, d.verb)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (d *datascope) ConfigureOutput(out *avfilter.Link) error {
	out.Width, out.Height, out.SampleAspect = d.width, d.height, avutil.Rational{Num: 1, Den: 1}
	return nil
}

// FilterFrame implements [avfilter.FrameFilter].
func (d *datascope) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Draw(d.context, frame, func(out *avutil.Frame) {
		out.SampleAspect = d.context.Outputs[0].SampleAspect
		d.drawer.Fill(out, &d.black, 0, 0, d.width, d.height)
		// Each pixel has a cell with one row for each value.
		lines := max(len(d.indexes), 1)
		cellWidth, cellHeight := d.digits*10, lines*12
		left, top := 0, 0
		if d.axis {
			left = 10 * len(strconv.Itoa(d.y+d.height/cellHeight))
			top = 10 * len(strconv.Itoa(d.x+d.width/cellWidth))
			for y := range (d.height - top) / cellHeight {
				at := top + y*cellHeight + (lines+1)*lines
				d.drawer.Fill(out, &d.gray, 0, at-2, min(left, d.width), 10)
				d.text(out, &d.yellow, 2, at, strconv.Itoa(d.y+y))
			}
			for x := range (d.width - left) / cellWidth {
				at := left + x*cellWidth + 2*d.digits
				d.drawer.Fill(out, &d.gray, at-2, 0, 10, min(top, d.height))
				d.drawer.Text(out, &d.yellow, &draw.CGA, at, 2, strconv.Itoa(d.x+x), true)
			}
		}
		for y := range min((d.height-top)/cellHeight, frame.Height-d.y) {
			for x := range min((d.width-left)/cellWidth, frame.Width-d.x) {
				d.drawCell(out, d.drawer.Pick(frame, d.x+x, d.y+y), left+x*cellWidth, top+y*cellHeight)
			}
		}
	})
}

// drawCell writes the values of one pixel.
//
// Parameters:
//   - out: the output.
//   - pixel: the pixel.
//   - x, y: the position of the cell.
func (d *datascope) drawCell(out *avutil.Frame, pixel draw.Pixel, x, y int) {
	ink := d.white
	if d.mode > 0 {
		ink = d.drawer.PixelColor(pixel)
	}
	if d.mode == 2 {
		d.drawer.Fill(out, &ink, x, y, d.digits*10, max(len(d.indexes), 1)*12)
		ink = d.drawer.PixelColor(d.opposite(pixel))
	}
	for i, index := range d.indexes {
		d.text(out, &ink, x+2, y+i*10+2, fmt.Sprintf(d.verb, pixel[index]))
	}
}

// opposite returns a pixel that has a high contrast to the given one.
//
// Parameters:
//   - pixel: the pixel.
func (d *datascope) opposite(pixel draw.Pixel) (result draw.Pixel) {
	last := uint16(1<<d.depth - 1)
	middle := last/2 + 1
	if d.depth == 8 {
		middle = 127 // As in FFmpeg, the limit is different for 8 bits.
	}
	for i, v := range pixel {
		if v <= middle {
			result[i] = last
		}
	}
	return result
}

// pixscope shows a small area of the picture with large pixels, and statistics of their values.
type pixscope struct {
	probe
	positionX, positionY float32 // The position of the area from 0 to 1.
	width, height        int     // The size of the area.
	opacity              float32
	windowX, windowY     float32 // The position of the window from 0 to 1. If it is negative, the window keeps away from the area.

	x, y        int // The position of the area in pixels.
	dark, black draw.Color
	channelList []channel
}

// These are the sizes of the window of pixscope.
const (
	pixscopeWidth  = 300
	pixscopeHeight = 480
)

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *pixscope) ConfigureInput(in *avfilter.Link) error {
	if err := s.configure(in.PixelFormat, avutil.Color{}); err != nil {
		return err
	}
	s.dark, s.black, s.channelList = s.shade(s.opacity), s.opaque(0), s.channels(0x0000ff, 0xff0000)
	if in.Width < 640 || in.Height < 480 {
		return errors.New("pixscope: the smallest supported size is 640x480")
	}
	s.x, s.y = int(s.positionX*float32(in.Width-1)), int(s.positionY*float32(in.Height-1))
	if s.x+s.width >= in.Width || s.y+s.height >= in.Height {
		s.context.Log("scope position is out of range, clipping")
		s.x, s.y = min(s.x, in.Width-s.width), min(s.y, in.Height-s.height)
	}
	return nil
}

// window returns the position of the window.
//
// Parameters:
//   - width, height: the size of the picture.
func (s *pixscope) window(width, height int) (x, y int) {
	place := func(space int, position float32) int { return int(float32(space) * position) }
	spaceX, spaceY := width-pixscopeWidth, height-pixscopeHeight
	x, y = place(spaceX, max(s.windowX, -s.windowX)), place(spaceY, max(s.windowY, -s.windowY))
	// hides tells if the window is above the area.
	hides := func() bool {
		right, bottom := s.x+s.width, s.y+s.height
		return right >= x && right <= x+pixscopeWidth && bottom >= y && bottom <= y+pixscopeHeight
	}
	if s.windowX < 0 && hides() {
		x = place(spaceX, 1+s.windowX)
	}
	if s.windowY < 0 && hides() {
		y = place(spaceY, 1+s.windowY)
	}
	return x, y
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *pixscope) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Replace(s.context, frame, func(out *avutil.Frame) {
		left, top := s.window(out.Width, out.Height)
		s.drawer.Blend(out, &s.dark, left, top, pixscopeWidth, pixscopeHeight)
		cellWidth, cellHeight := pixscopeWidth/s.width, pixscopeWidth/s.height
		start := left + (pixscopeWidth-4-s.width*cellWidth)/2
		values := make([]draw.Pixel, 0, s.width*s.height)
		for y := range s.height {
			for x := range s.width {
				pixel := s.drawer.Pick(frame, s.x+x, s.y+y)
				color := s.drawer.PixelColor(pixel)
				s.drawer.Fill(out, &color, start+x*cellWidth, top+2+y*cellHeight, cellWidth, cellHeight)
				values = append(values, pixel)
			}
		}
		s.drawFrame(out)

		column, row := left+28, top+pixscopeWidth
		s.text(out, &s.white, column, row+5, "CH   AVG    MIN    MAX    RMS")
		s.text(out, &s.white, column, row+75, "CH   STD")
		for i, c := range s.channelList {
			m := summarize(values, c.index)
			s.text(out, &c.color, column, row+15*(i+1), fmt.Sprintf("%s  %07.1f %05d %05d %07.1f", c.letter, m.average, m.low, m.high, m.rms))
			s.text(out, &c.color, column, row+15*(i+6), fmt.Sprintf("%s  %07.2f", c.letter, m.deviation))
		}
	})
}

// drawFrame draws a white and a black frame around the area.
//
// Parameters:
//   - out: the output.
func (s *pixscope) drawFrame(out *avutil.Frame) {
	x, y, w, h := s.x, s.y, s.width, s.height
	for _, line := range [...]struct {
		color               *draw.Color
		x, y, width, height int
	}{
		{&s.black, x - 2, y - 2, w + 4, 1}, {&s.white, x - 1, y - 1, w + 2, 1}, {&s.white, x - 1, y - 1, 1, h + 2}, {&s.black, x - 2, y - 2, 1, h + 4},
		{&s.white, x - 1, y + 1 + h, w + 3, 1}, {&s.black, x - 2, y + 2 + h, w + 4, 1}, {&s.white, x + 1 + w, y - 1, 1, h + 2}, {&s.black, x + 2 + w, y - 2, 1, h + 5},
	} {
		s.drawer.Blend(out, line.color, line.x, line.y, line.width, line.height)
	}
}

// measurement contains the statistics of a component.
type measurement struct {
	average        float32
	low, high      int
	rms, deviation float64
}

// summarize calculates the statistics of a component.
//
// Parameters:
//   - values: the pixels.
//   - index: the index of the component in a pixel.
func summarize(values []draw.Pixel, index int) measurement {
	m := measurement{low: math.MaxInt32}
	for _, pixel := range values {
		v := int(pixel[index])
		m.low, m.high = min(m.low, v), max(m.high, v)
		m.average += float32(v)
		m.rms += float64(v * v)
	}
	m.average /= float32(len(values))
	m.rms = math.Sqrt(m.rms / float64(len(values)))
	for _, pixel := range values {
		difference := float32(pixel[index]) - m.average
		m.deviation += float64(difference * difference)
	}
	m.deviation = math.Sqrt(m.deviation / float64(len(values)))
	return m
}

// oscilloscope shows the values of the pixels on a line as a graph.
type oscilloscope struct {
	probe
	x, y, size, tilt        float32 // The center, the length and the direction of the line.
	opacity                 float32
	traceX, traceY          float32 // The position of the graph from 0 to 1.
	traceWidth, traceHeight float32 // The size of the graph from 0 to 1.
	components              int     // The components to show. Each component has one bit.
	grid, statistics, scope bool

	x1, y1, x2, y2           int // The ends of the line.
	left, top, width, height int // The rectangle of the graph.
	dark, gray               draw.Color
	channelList              []channel
	frames                   int
}

// ConfigureInput implements [avfilter.InputConfigurer].
func (s *oscilloscope) ConfigureInput(in *avfilter.Link) error {
	if err := s.configure(in.PixelFormat, avutil.Color{}); err != nil {
		return err
	}
	s.dark, s.gray, s.channelList = s.shade(s.opacity), s.opaque(0x808080), s.channels(0x00ffff, 0xff00ff)
	s.width, s.height = int(s.traceWidth*float32(in.Width)), int(s.traceHeight*float32(in.Height))
	s.left, s.top = int(float32(in.Width-s.width)*s.traceX), int(float32(in.Height-s.height)*s.traceY)

	diagonal := int(math.Hypot(float64(in.Width), float64(in.Height)))
	half := float64(int(float32(diagonal)*s.size)) / 2
	sin, cos := math.Sincos((float64(s.tilt) - 0.5) * math.Pi)
	x, y := float64(int(s.x*float32(in.Width-1))), float64(int(s.y*float32(in.Height-1)))
	s.x1, s.x2 = int(x-float64(half*cos)), int(x+float64(half*cos))
	s.y1, s.y2 = int(y-float64(half*sin)), int(y+float64(half*sin))
	return nil
}

// eachPoint visits the pixels of a line that are in the picture.
//
// Parameters:
//   - f: the picture.
//   - x, y: the first point.
//   - endX, endY: the last point.
//   - visit: gets the position of a pixel.
func eachPoint(f *avutil.Frame, x, y, endX, endY int, visit func(x, y int)) {
	stepX, stepY := 1, 1
	if x >= endX {
		stepX = -1
	}
	if y >= endY {
		stepY = -1
	}
	width, height := distance(x, endX), distance(y, endY)
	balance := -height / 2
	if width > height {
		balance = width / 2
	}
	for {
		if x >= 0 && y >= 0 && x < f.Width && y < f.Height {
			visit(x, y)
		}
		if x == endX && y == endY {
			return
		}
		old := balance
		if old > -width {
			balance -= height
			x += stepX
		}
		if old < height {
			balance += width
			y += stepY
		}
	}
}

// Succeed implements [avfilter.Successor].
func (s *oscilloscope) Succeed(previous avfilter.Filter) {
	s.frames = previous.(*oscilloscope).frames
}

// FilterFrame implements [avfilter.FrameFilter].
func (s *oscilloscope) FilterFrame(_ *avfilter.Link, frame *avutil.Frame) error {
	return pixels.Edit(s.context, frame, func(frame *avutil.Frame) {
		s.frames++
		values := s.pickLine(frame)
		height := s.height
		if s.statistics {
			height += 20
		}
		s.drawer.Blend(frame, &s.dark, s.left, s.top, s.width, height)
		if s.grid && frame.Height >= 10 {
			s.drawGrid(frame)
		}
		s.drawTrace(frame, values)
		if s.statistics && s.height > 10 && s.width > 280*bits.OnesCount(uint(s.components)) {
			x := s.left + 2
			for i, c := range s.channelList {
				if s.components>>i&1 != 0 {
					m := summarize(values, c.index)
					s.text(frame, &s.white, x, s.top+s.height+4, fmt.Sprintf("%s avg:%.1f min:%d max:%d", c.letter, m.average, m.low, m.high))
					x += 280
				}
			}
		}
	})
}

// pickLine reads the pixels on the line. It also draws the line with black and white dots.
//
// Parameters:
//   - frame: the picture.
func (s *oscilloscope) pickLine(frame *avutil.Frame) (values []draw.Pixel) {
	eachPoint(frame, s.x1, s.y1, s.x2, s.y2, func(x, y int) {
		pixel := s.drawer.Pick(frame, x, y)
		values = append(values, pixel)
		if !s.scope {
			return
		}
		dot := uint16(0)
		if (len(values)+s.frames)&1 != 0 {
			dot = uint16(1<<s.depth - 1)
		}
		// In a planar format, only the first plane has the dots.
		if frame.PixelFormat.Descriptor().Planes() > 1 {
			pixel[0] = dot
		} else {
			pixel = draw.Pixel{dot, dot, dot, dot}
		}
		color := s.drawer.PixelColor(pixel)
		s.drawer.Fill(frame, &color, x, y, 1, 1)
	})
	return values
}

// drawGrid draws the lines behind the graph.
//
// Parameters:
//   - frame: the picture.
func (s *oscilloscope) drawGrid(frame *avutil.Frame) {
	s.drawer.Fill(frame, &s.gray, s.left, s.top, s.width-1, 1)
	for i := 1; i < 5; i++ {
		s.drawer.Fill(frame, &s.gray, s.left, s.top+i*(s.height-1)/4, s.width, 1)
	}
	for i := range 10 {
		s.drawer.Fill(frame, &s.gray, s.left+i*(s.width-1)/10, s.top, 1, s.height)
	}
	s.drawer.Fill(frame, &s.gray, s.left+s.width-1, s.top, 1, s.height)
}

// drawTrace draws the graph.
//
// Parameters:
//   - frame: the picture.
//   - values: the pixels on the line.
func (s *oscilloscope) drawTrace(frame *avutil.Frame, values []draw.Pixel) {
	for i := 1; i < len(values); i++ {
		for j := range s.channelList {
			if s.components>>j&1 == 0 {
				continue
			}
			c := &s.channelList[j]
			at := func(i int) (x, y int) {
				return s.left + i*s.width/len(values), s.top + s.height - int(values[i][c.index])*s.height>>s.depth
			}
			x, y := at(i)
			oldX, oldY := at(i - 1)
			eachPoint(frame, x, y, oldX, oldY, func(x, y int) { s.drawer.Fill(frame, &c.color, x, y, 1, 1) })
		}
	}
}
