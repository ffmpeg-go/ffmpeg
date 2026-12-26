// color bars and other charts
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

package source

import (
	"math"

	"github.com/avsuite-go/ffmpeg/avfilter"
	"github.com/avsuite-go/ffmpeg/avfilter/draw"
	"github.com/avsuite-go/ffmpeg/avutil"
)

func init() {
	registerBars("pal75bars", "Generate PAL 75% color bars.", avutil.SpaceBT470BG, func(b *bars) {
		b.rainbow(append([]tint{white}, bars75[1:]...))
	})
	registerBars("pal100bars", "Generate PAL 100% color bars.", avutil.SpaceBT470BG, func(b *bars) { b.rainbow(bars100[:]) })
	registerBars("smptebars", "Generate SMPTE color bars.", avutil.SpaceBT470BG, (*bars).smpte)
	registerBars("smptehdbars", "Generate SMPTE HD color bars.", avutil.SpaceBT709, (*bars).smpteHD)

	register(kind{
		name: "allyuv", description: "Generate all yuv colors.", fixed: true, still: true,
		formats: pixels("yuv444p gbrp"), make: func(*avutil.Options) painter { return allYUV{} },
	})
	register(kind{
		name: "allrgb", description: "Generate all RGB colors.", fixed: true, still: true,
		formats: pixels("rgb24"), make: func(*avutil.Options) painter { return allRGB{} },
	})
	register(kind{
		name: "haldclutsrc", description: "Provide an identity Hald CLUT.", fixed: true, still: true,
		first: []string{"level"},
		formats: pixels("rgb24 bgr24 rgba bgra argb abgr 0rgb 0bgr rgb0 bgr0 rgb48 bgr48 rgba64 bgra64 " +
			"gbrp gbrap gbrp9 gbrp10 gbrap10 gbrp12 gbrap12 gbrp14 gbrp16 gbrap16"),
		make: func(o *avutil.Options) painter { return hald{o.Int("level", 6, 2, 16)} },
	})
	register(kind{
		name: "colorspectrum", description: "Generate colors spectrum.", still: true,
		last: []string{"type"}, formats: pixels("gbrpf32le"),
		make: func(o *avutil.Options) painter {
			return spectrum{avutil.Choice(o, "type", fadeToBlack, map[string]fade{"black": fadeToBlack, "white": fadeToWhite, "all": fadeFromWhite})}
		},
	})
	register(kind{
		name: "colorchart", description: "Generate color checker chart.", fixed: true, still: true,
		last: []string{"patch_size", "preset"}, formats: pixels("gbrp"),
		make: func(o *avutil.Options) painter {
			return &chart{
				patch:  avfilter.OptionSize(o, "patch_size", [2]int{64, 64}),
				colors: chartColors[avutil.Choice(o, "preset", 0, map[string]int{"reference": 0, "skintones": 1})],
			}
		},
	})
}

// tint is a color that has the components Y, U and V.
type tint [3]uint8

// These are the colors of the bars.
var (
	bars75 = [7]tint{
		{180, 128, 128}, {162, 44, 142}, {131, 156, 44}, {112, 72, 58}, {84, 184, 198}, {65, 100, 212}, {35, 212, 114},
	}
	bars100 = [7]tint{
		{235, 128, 128}, {210, 16, 146}, {170, 166, 16}, {145, 54, 34}, {106, 202, 222}, {81, 90, 240}, {41, 240, 110},
	}
	barsHD = [7]tint{
		{180, 128, 128}, {168, 44, 136}, {145, 147, 44}, {133, 63, 52}, {63, 193, 204}, {51, 109, 212}, {28, 212, 120},
	}
	white, black      = gray(235), gray(16)
	inPhase, quadrate = tint{57, 156, 97}, tint{44, 171, 147}
)

// gray returns a color without saturation.
func gray(level uint8) tint { return tint{level, 128, 128} }

// bars draws a picture that has vertical bars. It fills rows of bars from left to right.
type bars struct {
	draw           func(b *bars)
	frame          *avutil.Frame
	width, height  int
	shiftX, shiftY int
	x, y, rows     int // The position of the next bar, and its height.
}

// registerBars adds a source that draws bars.
//
// Parameters:
//   - name, description: the texts for the user.
//   - space: the color space.
//   - draw: draws the picture.
func registerBars(name, description string, space avutil.ColorSpace, draw func(b *bars)) {
	register(kind{
		name: name, description: description, still: true,
		formats: func() avfilter.Formats {
			formats := pixels("yuv420p yuv422p yuv440p yuv444p yuv410p yuv411p")()
			formats.Spaces, formats.Ranges = avfilter.NewList(space), avfilter.NewList(avutil.RangeLimited)
			return formats
		},
		make: func(*avutil.Options) painter { return &bars{draw: draw} },
	})
}

// configure implements [painter].
func (b *bars) configure(g *generator, out *avfilter.Link) error {
	d := out.PixelFormat.Descriptor()
	b.width, b.height, b.shiftX, b.shiftY = g.width, g.height, d.ChromaShiftX, d.ChromaShiftY
	return nil
}

// paint implements [painter].
func (b *bars) paint(_ *generator, frame *avutil.Frame) {
	b.frame, b.x, b.y, b.rows = frame, 0, 0, b.height
	b.draw(b)
	b.frame = nil
}

// align rounds a number up to a multiple of a power of two.
//
// Parameters:
//   - v: the number.
//   - shift: the logarithm of the power.
func align(v, shift int) int { return (v + 1<<shift - 1) >> shift << shift }

// row starts a new row of bars.
//
// Parameters:
//   - y: the position of the row.
//   - height: the height of the row.
func (b *bars) row(y, height int) { b.x, b.y, b.rows = 0, y, height }

// bar draws a bar at the current position, and moves the position to its end. It does not draw outside the picture,
// but it always draws one row, as in FFmpeg.
//
// Parameters:
//   - color: the color.
//   - width: the width.
func (b *bars) bar(color tint, width int) {
	x, y := min(b.x, b.width-1), min(b.y, b.height-1)
	b.x += width
	columns, rows := max(min(width, b.width-x), 0), max(min(b.rows, b.height-y), 1)
	for p, level := range color {
		if p == 1 {
			x, y, columns, rows = x>>b.shiftX, y>>b.shiftY, align(columns, b.shiftX)>>b.shiftX, align(rows, b.shiftY)>>b.shiftY
		}
		for i := range rows {
			line := b.frame.Data[p][(y+i)*b.frame.Linesize[p]+x:][:columns]
			for i := range line {
				line[i] = level
			}
		}
	}
}

// rest fills the row to the right side of the picture.
//
// Parameters:
//   - color: the color.
func (b *bars) rest(color tint) { b.bar(color, b.width-b.x) }

// rainbow draws seven bars and a black bar.
//
// Parameters:
//   - colors: the colors of the seven bars.
func (b *bars) rainbow(colors []tint) {
	width := align((b.width+7)/8, b.shiftX)
	for _, color := range colors {
		b.bar(color, width)
	}
	b.bar(black, width)
}

// smpte draws the bars of the recommendation SMPTE ECR 1-1978.
func (b *bars) smpte() {
	width := align((b.width+6)/7, b.shiftX)
	top := align(b.height*2/3, b.shiftY)
	middle := align(b.height*3/4-top, b.shiftY)
	b.row(0, top)
	for _, color := range bars75 {
		b.bar(color, width)
	}
	b.row(top, middle)
	for i := range bars75 {
		if i%2 == 0 {
			b.bar(bars75[6-i], width)
		} else {
			b.bar(gray(19), width)
		}
	}
	b.row(top+middle, b.height-top-middle)
	wide, narrow := align(width*5/4, b.shiftX), align(width/3, b.shiftX)
	b.bar(inPhase, wide)
	b.bar(white, wide)
	b.bar(quadrate, wide)
	b.bar(black, align(5*width-b.x, b.shiftX))
	b.bar(gray(7), narrow)
	b.bar(black, narrow)
	b.bar(gray(24), narrow)
	b.rest(black)
}

// smpteHD draws the bars of the recommendation SMPTE RP 219-2002.
func (b *bars) smpteHD() {
	side := align(b.width/8, b.shiftX)
	width := align((b.width+3)/4*3/7, b.shiftX)
	y, height := align(b.height*7/12, b.shiftY), align(b.height/12, b.shiftY)
	b.row(0, y)
	b.bar(gray(104), side)
	for _, color := range barsHD {
		b.bar(color, width)
	}
	b.rest(gray(104))

	b.row(y, height)
	b.bar(tint{188, 154, 16}, side)
	b.bar(inPhase, width)
	b.bar(barsHD[0], 6*width)
	right := b.x
	b.rest(tint{32, 240, 118})

	b.row(y+height, height)
	b.bar(tint{219, 16, 138}, side)
	b.bar(quadrate, width)
	step := 1 << b.shiftX
	for x := 0; x < 6*width; x += step {
		b.bar(gray(uint8(x*255/(6*width))), step)
	}
	b.rest(tint{63, 102, 240})

	b.row(y+2*height, b.height-y-2*height)
	narrow := align(width/3, b.shiftX)
	b.bar(gray(49), side)
	b.bar(black, align(width*3/2, b.shiftX))
	b.bar(white, align(width*2, b.shiftX))
	b.bar(black, align(width*5/6, b.shiftX))
	for _, level := range []uint8{12, 16, 20, 16, 25} {
		b.bar(gray(level), narrow)
	}
	b.bar(black, right-b.x)
	b.rest(gray(49))
}

// allSize is the width and the height of a picture with one pixel for each 24-bit color.
const allSize = 4096

// everyColor is the common part of the sources that draw all colors.
type everyColor struct{}

// configure implements [painter].
func (everyColor) configure(g *generator, _ *avfilter.Link) error {
	g.width, g.height = allSize, allSize
	return nil
}

// allYUV draws each combination of Y, U and V one time.
type allYUV struct{ everyColor }

// paint implements [painter].
func (allYUV) paint(_ *generator, frame *avutil.Frame) {
	for y := range allSize {
		var rows [3][]byte
		for p := range rows {
			rows[p] = frame.Data[p][y*frame.Linesize[p]:][:allSize]
		}
		// The right half is a reflection of the left half, with different values of U.
		for x := range allSize / 2 {
			u := uint8(y%16 + x%8*16)
			rows[0][x], rows[0][allSize-1-x] = uint8(x/8), uint8(x/8)
			rows[1][x], rows[1][allSize-1-x] = u, 128+u
		}
		for x := range rows[2] {
			rows[2][x] = uint8(y / 16)
		}
	}
}

// allRGB draws each combination of red, green and blue one time.
type allRGB struct{ everyColor }

// paint implements [painter].
func (allRGB) paint(_ *generator, frame *avutil.Frame) {
	for y := range allSize {
		row := frame.Data[0][y*frame.Linesize[0]:][:3*allSize]
		for x := range allSize {
			row[3*x], row[3*x+1], row[3*x+2] = uint8(x), uint8(y), uint8(x>>8|y>>8<<4)
		}
	}
}

// hald draws a color table that does not change the colors.
type hald struct{ level int }

// configure implements [painter].
func (h hald) configure(g *generator, _ *avfilter.Link) error {
	g.width = h.level * h.level * h.level
	g.height = g.width
	return nil
}

// paint implements [painter].
func (h hald) paint(g *generator, frame *avutil.Frame) {
	d, count := frame.PixelFormat.Descriptor(), h.level*h.level
	largest := 1<<d.Component[0].Depth - 1
	scale := float32(largest) / float32(count-1)
	position := 0
	pixel := func() (x, y int) { return position % g.width, position / g.width }
	for blue := range count {
		for green := range count {
			for red := range count {
				x, y := pixel()
				for i, v := range [3]int{red, green, blue} {
					put(frame, d.Component[i], x, y, int(float32(v)*scale))
				}
				if d.Components == 4 {
					put(frame, d.Component[3], x, y, largest)
				}
				position++
			}
		}
	}
	if d.Components == 3 && d.Component[0].Step == 4 {
		fillUnused(frame)
	}
}

// fillUnused sets the byte without a function in each pixel of a packed RGB format to 255.
//
// Parameters:
//   - frame: the frame.
func fillUnused(frame *avutil.Frame) {
	unused := 6 // The sum of the four offsets.
	for _, c := range frame.PixelFormat.Descriptor().Component[:3] {
		unused -= c.Offset
	}
	for y := range frame.Height {
		row := frame.Data[0][y*frame.Linesize[0]:][:4*frame.Width]
		for x := unused; x < len(row); x += 4 {
			row[x] = 255
		}
	}
}

// fade tells how the colors of a spectrum change from the top to the bottom.
type fade int

// These are the types of a spectrum.
const (
	fadeToBlack fade = iota
	fadeToWhite
	fadeFromWhite // From white to the colors and then to black.
)

// spectrum draws all hues.
type spectrum struct{ fade fade }

// configure implements [painter].
func (spectrum) configure(*generator, *avfilter.Link) error { return nil }

// paint implements [painter].
func (s spectrum) paint(g *generator, frame *avutil.Frame) {
	for y := range g.height {
		// The strength of the hue, and the gray level that replaces the rest.
		strength, level := float32(y)/(float32(g.height)-1), float32(0)
		switch {
		case s.fade == fadeToWhite:
			strength, level = 1-strength, 1
		case s.fade == fadeFromWhite && strength > 0.5:
			strength = 2 * (strength - 0.5)
		case s.fade == fadeFromWhite:
			strength, level = 1-float32(2*strength), 1
		}
		for i, c := range frame.PixelFormat.Descriptor().Component[:3] {
			row := avutil.View[float32](frame.Data[c.Plane][y*frame.Linesize[c.Plane]:])[:g.width]
			turn := [3]float32{0, 4, 2}[i]
			for x := range row {
				angle := float32(float32(x)/(float32(g.width)-1)*6) + turn
				if angle >= 6 {
					angle -= 6
				}
				v := min(max(float32(math.Abs(float64(angle-3)))-1, 0), 1)
				v = float32(v*v) * (3 - float32(2*v))
				row[x] = float32(level*strength) + float32(v*(1-strength))
			}
		}
	}
}

// chart draws a table of patches with known colors.
type chart struct {
	patch  [2]int
	colors [24]uint32
	drawer *draw.Drawer
}

// chartColumns is the number of patches in a row.
const chartColumns = 6

// chartColors has the colors of the presets as 0xRRGGBB. The first one is the usual chart of 24 colors, and the second one has
// the colors of human skin.
var chartColors = [2][24]uint32{
	{
		0x735244, 0xC29682, 0x627A9D, 0x576C43, 0x8580B1, 0x67BDAA,
		0xD67E2C, 0x505BA6, 0xC15A63, 0x5E3C6C, 0x9DBC40, 0xE0A32E,
		0x383D96, 0x469449, 0xAF363C, 0xE7C71F, 0xBB5695, 0x0885A1,
		0xF3F3F2, 0xC8C8C8, 0xA0A0A0, 0x7A7A79, 0x555555, 0x343434,
	},
	{
		0x36262B, 0x692B2A, 0x932B2B, 0x4D292A, 0x862B29, 0xC98676,
		0x3B2929, 0xC0674C, 0xD09C8D, 0x98523D, 0xA28476, 0xD4AB96,
		0xCD5B1F, 0xA46437, 0xCC885F, 0xB28E74, 0xD2986C, 0xD9A783,
		0xCEA67E, 0xD0A361, 0xF5B400, 0xD4B87D, 0xB3A596, 0xC4B869,
	},
}

// configure implements [painter].
func (c *chart) configure(g *generator, out *avfilter.Link) (err error) {
	g.width, g.height = chartColumns*c.patch[0], len(c.colors)/chartColumns*c.patch[1]
	c.drawer, err = draw.New(out.PixelFormat, out.Color)
	return err
}

// paint implements [painter].
func (c *chart) paint(_ *generator, frame *avutil.Frame) {
	for i, rgb := range c.colors {
		color := c.drawer.Color([4]uint8{uint8(rgb >> 16), uint8(rgb >> 8), uint8(rgb), 255})
		c.drawer.Fill(frame, &color, i%chartColumns*c.patch[0], i/chartColumns*c.patch[1], c.patch[0], c.patch[1])
	}
}
