// test picture sources
// Copyright (c) 2007 Nicolas George <nicolas.george@normalesup.org>
// Copyright (c) 2011 Stefano Sabatini
// Copyright (c) 2012 Paul B Mahol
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

// Ported to Go from libavfilter/vsrc_testsrc.c in FFmpeg 9.1.

// Package source has sources that calculate their frames.
package source

import (
	"fmt"
	"io"
	"maps"
	"math"
	"slices"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// painter draws the pictures of a [generator].
type painter interface {
	// configure prepares the painter. It can change the size of the pictures.
	configure(g *generator, out *avfilter.Link) error
	// paint draws one picture.
	paint(g *generator, frame *avutil.Frame)
}

// generator is a source of pictures.
type generator struct {
	context       *avfilter.Context
	painter       painter
	formats       avfilter.Formats
	width, height int
	rate, aspect  avutil.Rational
	duration      int64 // In microseconds, or a negative number.
	still         bool  // All pictures are equal.
	picture       *avutil.Frame
	pts           int64
}

// kind describes a source of pictures.
type kind struct {
	name, description string
	first, last       []string                // The options before and after the options that all sources have.
	aliases           map[string]string       // The short names of the options in first and last.
	formats           func() avfilter.Formats // It is nil if the painter has a method with this name.
	options           []string                // All options, if they are not first, size, rate, duration, sar and last.
	size              [2]int                  // The usual size. If it is zero, the painter must set the size.
	fixed             bool                    // The user cannot select the size.
	still             bool                    // All pictures are equal.
	make              func(o *avutil.Options) painter
}

// register adds a source of pictures.
//
// Parameters:
//   - k: the description of the source.
func register(k kind) {
	k.size = [2]int{320, 240}
	registerSized(k)
}

// registerSized adds a source that has its own usual size.
//
// Parameters:
//   - k: the description of the source.
func registerSized(k kind) {
	names, options := map[string]string{"r": "rate", "d": "duration"}, slices.Clone(k.first)
	if !k.fixed {
		names["s"], options = "size", append(options, "size")
	}
	maps.Copy(names, k.aliases)
	options = append(append(options, "rate", "duration", "sar"), k.last...)
	if k.options != nil {
		options = k.options
		maps.DeleteFunc(names, func(_, name string) bool { return !slices.Contains(options, name) })
	}
	avfilter.Register(&avfilter.Descriptor{
		Name: k.name, Description: k.description, Options: options, Aliases: names, Outputs: avfilter.VideoPads,
		New: func(c *avfilter.Context, o *avutil.Options) (avfilter.Filter, error) {
			size := k.size
			if !k.fixed {
				size = avfilter.OptionSize(o, "size", size)
			}
			painter, formats := k.make(o), avfilter.Formats{}
			if f, ok := painter.(interface{ formats() avfilter.Formats }); ok {
				formats = f.formats()
			} else {
				formats = k.formats()
			}
			return &generator{
				context: c, painter: painter, formats: formats, width: size[0], height: size[1], still: k.still,
				rate:     avutil.Option(o, "rate", avutil.Rational{Num: 25, Den: 1}, avutil.ParseFrameRate),
				aspect:   avutil.Option(o, "sar", avutil.Rational{Num: 1, Den: 1}, avfilter.ParseFraction),
				duration: o.Duration("duration", -1),
			}, nil
		},
	})
}

// pixels returns a function that makes formats with only a list of pixel formats. The negotiation changes the lists. Thus each
// source needs its own list.
//
// Parameters:
//   - names: the names of the pixel formats, with spaces between them.
func pixels(names string) func() avfilter.Formats {
	return func() avfilter.Formats {
		return avfilter.Formats{PixelFormats: avfilter.NewList(avfilter.PixelFormatsByName(names)...)}
	}
}

func init() {
	// anyFormat makes formats with all pixel formats that satisfy a condition.
	anyFormat := func(condition func(d *avutil.PixelDescriptor) bool) func() avfilter.Formats {
		return func() avfilter.Formats { return avfilter.Formats{PixelFormats: avfilter.AnyPixelFormat(condition)} }
	}
	drawable := anyFormat(draw.Supported)
	register(kind{
		name: "nullsrc", description: "Null video source, return unprocessed video frames.",
		formats: anyFormat(nil), make: func(*avutil.Options) painter { return blank{} },
	})
	register(kind{
		name: "color", description: "Provide an uniformly colored input.", still: true,
		first: []string{"color"}, aliases: map[string]string{"c": "color"}, formats: drawable,
		make: func(o *avutil.Options) painter {
			return &uniform{rgba: avutil.Option(o, "color", [4]uint8{3: 255}, avutil.ParseColor)}
		},
	})
	register(kind{
		name: "testsrc", description: "Generate test pattern.",
		last: []string{"decimals"}, aliases: map[string]string{"n": "decimals"}, formats: pixels("rgb24"),
		make: func(o *avutil.Options) painter { return &counter{decimals: o.Int("decimals", 0, 0, 17)} },
	})
	register(kind{
		name: "testsrc2", description: "Generate another test pattern.", last: []string{"alpha"}, formats: drawable,
		make: func(o *avutil.Options) painter { return &motion{alpha: uint8(o.Int("alpha", 255, 0, 255))} },
	})
	register(kind{
		name: "rgbtestsrc", description: "Generate RGB test pattern.", still: true,
		last: []string{"complement"}, aliases: map[string]string{"co": "complement"}, formats: rampFormats,
		make: func(o *avutil.Options) painter { return &ramp{complement: o.Bool("complement", false)} },
	})
	register(kind{
		name: "yuvtestsrc", description: "Generate YUV test pattern.", still: true, formats: yuvRampFormats,
		make: func(*avutil.Options) painter { return yuvRamp{} },
	})
}

// Negotiate implements [avfilter.Negotiator].
func (g *generator) Negotiate() error {
	g.context.SetCommon(g.formats)
	return nil
}

// ConfigureOutput implements [avfilter.OutputConfigurer].
func (g *generator) ConfigureOutput(out *avfilter.Link) error {
	if g.rate.Num <= 0 || g.rate.Den <= 0 {
		return fmt.Errorf("the frame rate %s is not positive", g.rate)
	}
	if err := g.painter.configure(g, out); err != nil {
		return err
	}
	out.Width, out.Height, out.SampleAspect = g.width, g.height, g.aspect
	out.FrameRate, out.TimeBase = g.rate, g.rate.Inverse()
	return nil
}

// Activate implements [avfilter.Activator].
func (g *generator) Activate() error {
	out := g.context.Outputs[0]
	if !out.Wanted() {
		return avfilter.ErrNotReady
	}
	if g.duration >= 0 && g.time(avutil.Microseconds) >= g.duration {
		out.Finish(io.EOF, g.pts)
		return nil
	}
	frame := g.picture
	if frame == nil {
		var err error
		if frame, err = out.NewVideoFrame(); err != nil {
			return err
		}
		frame.Duration, frame.Key, frame.Picture = 1, true, avutil.PictureI
		for _, plane := range frame.Data {
			clear(plane) // Some painters do not write the unused bits.
		}
		g.painter.paint(g, frame)
	}
	if g.still {
		g.picture = frame
		frame = frame.Share()
	}
	frame.PTS = g.pts
	g.pts++
	return out.Push(frame)
}

// Close implements [avfilter.Closer].
func (g *generator) Close() {
	if g.picture != nil {
		g.picture.Release()
	}
}

// time returns the time of the frame.
//
// Parameters:
//   - unit: the time base of the result.
func (g *generator) time(unit avutil.Rational) int64 {
	return avutil.RescaleTime(g.pts, g.rate.Inverse(), unit)
}

// share returns a part of a size: a*b/c with rounding.
func share(a, b, c int) int {
	return int(avutil.Rescale(int64(a), int64(b), int64(c), avutil.RoundNearest))
}

// blank does not draw.
type blank struct{}

func (blank) configure(*generator, *avfilter.Link) error { return nil }
func (blank) paint(*generator, *avutil.Frame)            {}

// uniform fills the picture with one color.
type uniform struct {
	rgba   [4]uint8
	drawer *draw.Drawer
}

// configure implements [painter].
func (u *uniform) configure(_ *generator, out *avfilter.Link) (err error) {
	u.drawer, err = draw.New(out.PixelFormat, out.Color)
	return err
}

// paint implements [painter].
func (u *uniform) paint(g *generator, frame *avutil.Frame) {
	color := u.drawer.Color(u.rgba)
	u.drawer.Fill(frame, &color, 0, 0, g.width, g.height)
}

// ramp draws bars with an increasing intensity.
type ramp struct{ complement bool }

// rampFormats are the formats of rgbtestsrc.
var rampFormats = pixels("rgba argb bgra abgr bgr24 rgb24 rgb444le bgr444le rgb565le bgr565le rgb555le bgr555le " +
	"rgb48le bgr48le rgba64le bgra64le gbrp gbrp9le gbrp10le gbrp12le gbrp14le gbrp16le gbrap gbrap10le gbrap12le " +
	"gbrap14le gbrap16le x2rgb10le x2bgr10le")

// configure implements [painter].
func (*ramp) configure(*generator, *avfilter.Link) error { return nil }

// paint implements [painter].
func (r *ramp) paint(g *generator, frame *avutil.Frame) {
	// Each bar has a set of the components red, green and blue.
	bars := [][3]bool{{true, false, false}, {false, true, false}, {false, false, true}}
	if r.complement {
		bars = [][3]bool{{true, false, false}, {false, true, true}, {false, true, false},
			{true, false, true}, {false, false, true}, {true, true, false}}
	}
	d := frame.PixelFormat.Descriptor()
	components := d.Component
	depth := max(components[0].Depth, 8)
	if packed := d.Flags&avutil.PixelPlanar == 0; packed && components[0].Depth != 8 && components[0].Depth != 10 {
		// FFmpeg exchanges red and blue in these formats.
		components[0], components[2] = components[2], components[0]
	}
	hidden := packed10(d)
	for y := range g.height {
		bar := bars[0]
		for i := 1; i < len(bars) && len(bars)*y >= i*g.height; i++ {
			bar = bars[i]
		}
		for x := range g.width {
			level := (x << depth) / g.width
			for i, on := range bar {
				if on {
					put(frame, components[i], x, y, level>>(depth-components[i].Depth))
				} else {
					put(frame, components[i], x, y, 0)
				}
			}
			if d.Components == 4 {
				put(frame, components[3], x, y, level)
			}
			if hidden {
				frame.Data[0][y*frame.Linesize[0]+4*x+3] |= 0xC0
			}
		}
	}
}

// packed10 tells if a format has 10 bits for each component, and two bits without a function.
func packed10(d *avutil.PixelDescriptor) bool {
	return d.Flags&avutil.PixelPlanar == 0 && d.Component[0].Depth == 10
}

// put writes a component of a pixel.
//
// Parameters:
//   - frame: the frame.
//   - c: the component.
//   - x, y: the position.
//   - v: the value.
func put(frame *avutil.Frame, c avutil.PixelComponent, x, y, v int) {
	bytes := frame.Data[c.Plane][y*frame.Linesize[c.Plane]+x*c.Step+c.Offset:]
	mask := (1<<c.Depth - 1) << c.Shift
	v <<= c.Shift
	for i := 0; mask>>(8*i) != 0; i++ {
		bytes[i] = bytes[i]&^uint8(mask>>(8*i)) | uint8(v>>(8*i))
	}
}

// yuvRampFormats are the formats of yuvtestsrc.
var yuvRampFormats = pixels("yuv444p yuvj444p yuv444p9 yuv444p10 yuv444p12 yuv444p14 yuv444p16 vyu444 yuva444p " +
	"yuva444p9 yuva444p10 yuva444p12 yuva444p16 yuv444p10msb yuv444p12msb ayuv uyva ayuv64 vuya vuyx xv48 xv30le v30xle " +
	"xv36 nv24 nv42 p410 p412 p416")

// yuvRamp draws one bar for each of the components Y, U and V.
type yuvRamp struct{}

// configure implements [painter].
func (yuvRamp) configure(*generator, *avfilter.Link) error { return nil }

// paint implements [painter].
func (yuvRamp) paint(g *generator, frame *avutil.Frame) {
	d := frame.PixelFormat.Descriptor()
	depth := d.Component[0].Depth
	fourth := d.Component[3]
	for y := range g.height {
		bar := min((3*y)/g.height, 2)
		for x := range g.width {
			level := (x << depth) / g.width
			for i, c := range d.Component[:3] {
				if i == bar {
					put(frame, c, x, y, level)
				} else {
					put(frame, c, x, y, 1<<(depth-1))
				}
			}
			if d.Components == 4 {
				put(frame, fourth, x, y, level)
			} else if fourth.Depth > 0 {
				put(frame, fourth, x, y, 1<<fourth.Depth-1) // The unused bits are 1.
			}
		}
	}
}

// counter is the painter of testsrc. It draws bars, a circle, a line with colors that move, and the time.
type counter struct{ decimals int }

// configure implements [painter].
func (*counter) configure(*generator, *avfilter.Link) error { return nil }

// paint implements [painter].
func (c *counter) paint(g *generator, frame *avutil.Frame) {
	pixels, stride := frame.Data[0], frame.Linesize[0]
	c.bars(g.width, g.height, pixels, stride)
	line := pixels[stride*(g.height*3/4):]
	c.gradient(line[:3*g.width], uint32(g.pts)*256*uint32(g.rate.Den)/uint32(g.rate.Num)%gradientSize)
	for y := 1; y <= g.height/8; y++ {
		copy(line[y*stride:], line[:3*g.width])
	}

	size := g.width / 80 // The width of the lines in the digits.
	if size < 1 || g.height < 13*size {
		return
	}
	scale := int64(math.Pow10(c.decimals))
	if g.rate.Inverse().Float()*float64(g.pts)*float64(scale) >= math.MaxInt32 {
		return
	}
	value := avutil.Rescale(g.pts*int64(g.rate.Den), scale, int64(g.rate.Num), avutil.RoundZero)
	x, y := g.width-(g.width-size*64)/2, (g.height-size*13)/2
	for range 8 {
		x -= 8 * size
		drawDigit(pixels[x*3+y*stride:], stride, size, int(value%10))
		if value /= 10; value == 0 {
			break
		}
	}
}

// bars draws eight bars and a circle.
//
// Parameters:
//   - width, height: the size of the picture.
//   - pixels: the RGB pixels.
//   - stride: the number of bytes from one row to the next.
func (*counter) bars(width, height int, pixels []byte, stride int) {
	radius := (width + height) / 4
	rowDistance := width*width/4 + height*height/4 - radius*radius
	for y := range height {
		row := pixels[y*stride:][:3*width]
		distance, color, rest := rowDistance, 0, 0
		for x := range width {
			c := color
			if distance < 0 {
				c ^= 7
			}
			distance += 1 - width + 2*x
			for i := range 3 {
				row[3*x+i] = uint8(-(c >> i & 1))
			}
			if rest += 8; rest >= width {
				rest -= width
				color++
			}
		}
		rowDistance += 1 - height + 2*y
	}
}

// gradientSize is the number of colors in a gradient.
const gradientSize = 6 * 256

// gradient draws a row that has all saturated colors.
//
// Parameters:
//   - row: the RGB pixels.
//   - start: the color of the first pixel.
func (*counter) gradient(row []byte, start uint32) {
	width := len(row) / 3
	color, rest := int(start), 0
	for x := range width {
		rgb := gradientColor(color)
		row[3*x], row[3*x+1], row[3*x+2] = uint8(rgb>>16), uint8(rgb>>8), uint8(rgb)
		color += gradientSize / width
		if rest += gradientSize % width; rest >= gradientSize {
			color++
			rest -= gradientSize
		}
		if color >= gradientSize {
			color -= gradientSize
		}
	}
}

// gradientColor returns a saturated color as 0xRRGGBB.
//
// Parameters:
//   - index: the position in the gradient, from 0 to gradientSize-1.
func gradientColor(index int) uint32 {
	up := uint32(index & 0xFF)
	down := 0xFF - up
	switch index >> 8 {
	case 0:
		return 0xFF0000 + up<<8
	case 1:
		return 0x00FF00 + down<<16
	case 2:
		return 0x00FF00 + up
	case 3:
		return 0x0000FF + down<<8
	case 4:
		return 0x0000FF + up<<16
	}
	return 0xFF0000 + down
}

// digitLines has the position and the size of the seven lines in a digit.
var digitLines = [7][4]int{{1, 0, 5, 1}, {1, 6, 5, 1}, {1, 12, 5, 1}, {0, 1, 1, 5}, {0, 7, 1, 5}, {6, 1, 1, 5}, {6, 7, 1, 5}}

// digitMasks has one bit for each line of each digit.
var digitMasks = [10]uint8{0b1111101, 0b1100000, 0b0110111, 0b1100111, 0b1101010, 0b1001111, 0b1011111, 0b1100001, 0b1111111, 0b1101111}

// drawDigit draws a white digit on black.
//
// Parameters:
//   - pixels: the RGB pixels. The digit is at the start.
//   - stride: the number of bytes from one row to the next.
//   - size: the width of the lines.
//   - digit: the digit.
func drawDigit(pixels []byte, stride, size, digit int) {
	rectangle := func(value uint8, area [4]int) {
		for y := size * area[1]; y < size*(area[1]+area[3]); y++ {
			row := pixels[y*stride+3*size*area[0]:][:3*size*area[2]]
			for i := range row {
				row[i] = value
			}
		}
	}
	rectangle(0, [4]int{0, 0, 8, 13})
	for i, line := range digitLines {
		if digitMasks[digit]>>i&1 != 0 {
			rectangle(255, line)
		}
	}
}

// motion is the painter of testsrc2. It draws objects that move.
type motion struct {
	alpha  uint8
	drawer *draw.Drawer
	frame  *avutil.Frame
	size   [2]int
}

// configure implements [painter].
func (m *motion) configure(g *generator, out *avfilter.Link) (err error) {
	if m.drawer, err = draw.New(out.PixelFormat, out.Color); err != nil {
		return err
	}
	g.width, g.height = m.drawer.AlignX(g.width, avutil.RoundDown), m.drawer.AlignY(g.height, avutil.RoundDown)
	return nil
}

// color converts a color to the format of the picture.
//
// Parameters:
//   - rgb: the color as 0xRRGGBB.
//   - alpha: the opacity.
func (m *motion) color(rgb uint32, alpha uint8) draw.Color {
	return m.drawer.Color([4]uint8{uint8(rgb >> 16), uint8(rgb >> 8), uint8(rgb), alpha})
}

// paint implements [painter].
func (m *motion) paint(g *generator, frame *avutil.Frame) {
	m.background(g, frame)
	if g.height >= 64 {
		m.gradient(g, frame)
	}
	if g.width >= 64 && g.height >= 64 {
		m.hands(g, frame)
		m.rectangles(g, frame)
	}
	m.noise(g, frame)
	if g.width >= 16 && g.height >= 16 {
		m.square(g, frame)
	}
	m.clock(g, frame)
}

// background draws six bars.
func (m *motion) background(g *generator, frame *avutil.Frame) {
	x := 0
	for i := 1; i < 7; i++ {
		next := m.drawer.AlignX(share(i, g.width, 6), avutil.RoundNearest)
		color := m.color(uint32(i&1)*0xFF0000|uint32(i>>1&1)*0xFF00|uint32(i>>2)*0xFF, m.alpha)
		m.drawer.Fill(frame, &color, x, 0, next-x, frame.Height)
		x = next
	}
}

// gradient draws an oblique line with all saturated colors. It moves up and down.
func (m *motion) gradient(g *generator, frame *avutil.Frame) {
	step, limit := m.drawer.AlignX(1, avutil.RoundUp), g.height-16
	top, first := int(g.time(avutil.Rational{Num: 2, Den: limit})), int(g.time(avutil.Rational{Num: 1, Den: 128}))
	for x := 0; x < g.width; x += step {
		color := m.color(gradientColor((share(x, gradientSize, g.width)+first)%gradientSize), m.alpha)
		y := reflect(top+share(x, g.height/2, g.width), limit)
		m.drawer.Fill(frame, &color, x, m.drawer.AlignY(y, avutil.RoundNearest), step, 16)
	}
}

// reflect moves a position into the range from 0 to a limit, as if there were mirrors at the two ends.
func reflect(v, limit int) int {
	if v %= 2 * limit; v > limit {
		v = 2*limit - v
	}
	return v
}

// hands draws the three hands of a clock that has a square face.
func (m *motion) hands(g *generator, frame *avutil.Frame) {
	length := (min(g.width, g.height) - 32) >> 1
	steps, cycle := max(4, length>>5), 4*length
	for i := range 3 {
		color := m.color(0xBBBBBB^0xFF<<(8*i), m.alpha)
		position := int(g.time(avutil.Rational{Num: 64 >> (2 * i), Den: cycle})) % cycle
		x, y := 0, cycle-position
		switch position / length {
		case 0:
			x, y = position, 0
		case 1:
			x, y = length, position-length
		case 2:
			x, y = 3*length-position, length
		}
		for step := 1; step <= steps; step++ {
			m.drawer.Fill(frame, &color,
				m.drawer.AlignX(share(x-length>>1, step, steps)+g.width>>2+g.width>>1, avutil.RoundDown),
				m.drawer.AlignY(share(y-length>>1, step, steps)+g.height>>2, avutil.RoundDown), 8, 8)
		}
	}
}

// rectangles draws a cross and a rectangle that change their size.
func (m *motion) rectangles(g *generator, frame *avutil.Frame) {
	limit := (min(g.width, g.height) - 16) >> 2
	x, y := g.width>>2, g.height>>2+g.height>>1
	size := int(g.time(avutil.Rational{Num: 4, Den: limit << 3}))
	step := size / limit
	if size %= limit; step&1 != 0 {
		size = limit - size
	}
	color := m.color(0x808080, 0xFF)
	fill := func(halfWidth, halfHeight int) {
		left, right := m.drawer.AlignX(x-halfWidth, avutil.RoundDown), m.drawer.AlignX(x+halfWidth, avutil.RoundUp)
		top, bottom := m.drawer.AlignY(y-halfHeight, avutil.RoundDown), m.drawer.AlignY(y+halfHeight, avutil.RoundUp)
		m.drawer.Fill(frame, &color, left, top, right-left, bottom-top)
	}
	step = step >> 1 & 3
	if step == 0 || step == 2 {
		fill(4+size, 8)
	}
	if step == 1 || step == 2 {
		fill(8, 4+size)
	}
	if step == 3 {
		fill(4+size, 4+size)
	}
}

// noise draws a checkerboard with random opacity.
func (m *motion) noise(g *generator, frame *avutil.Frame) {
	mask := draw.Mask{Pixels: make([]uint8, 256), Width: 16, Height: 16}
	color := m.color(0x00FF80, 0xFF)
	random := uint32(g.pts)
	left, right := share(5, g.width, 8), share(7, g.width, 8)
	for y := share(5, g.height, 8); y+15 < share(7, g.height, 8); y += 16 {
		for x := left; x+15 < right; x += 16 {
			if (x^y)&16 != 0 {
				continue
			}
			for i := range mask.Pixels {
				random = random*1664525 + 1013904223
				mask.Pixels[i] = uint8(random >> 24)
			}
			m.drawer.BlendMask(frame, &color, mask, x, y)
		}
	}
}

// square draws a square that bounces from the edges.
func (m *motion) square(g *generator, frame *avutil.Frame) {
	width, height := g.width-8, g.height-8
	x := reflect(int(g.time(avutil.Rational{Num: 233, Den: 55 * width})), width)
	y := reflect(int(g.time(avutil.Rational{Num: 233, Den: 89 * height})), height)
	color := m.color(0x8000FF, 0xFF)
	m.drawer.Fill(frame, &color, m.drawer.AlignX(x, avutil.RoundDown), m.drawer.AlignY(y, avutil.RoundDown), 8, 8)
}

// clock writes the time and the number of the frame.
func (m *motion) clock(g *generator, frame *avutil.Frame) {
	ms := g.time(avutil.Rational{Num: 1, Den: 1000}) % 86400000
	background, color := m.color(0, 0xC0), m.color(0xFF8000, 0xFF)
	m.drawer.Blend(frame, &background, 2, 2, 100, 36)
	m.drawer.Text(frame, &color, &draw.VGA, 4, 4, fmt.Sprintf("%02d:%02d:%02d.%03d\n%12d",
		ms/3600000, ms/60000%60, ms/1000%60, ms%1000, g.pts), false)
}
