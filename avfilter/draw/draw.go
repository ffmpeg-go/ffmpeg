// drawing on frames
// Copyright (c) 2012 Nicolas George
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

// Ported to Go from libavfilter/drawutils.c and libavutil/xga_font_data.c in FFmpeg 9.1.

// Package draw fills and blends rectangles in video frames of many pixel formats.
package draw

import (
	_ "embed"
	"encoding/binary"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Drawer draws on frames with one pixel format.
type Drawer struct {
	descriptor *avutil.PixelDescriptor
	color      avutil.Color
	planes     int
	step       [4]int // The number of bytes from one pixel of a plane to the next.
	shiftX     [4]int // The base-2 logarithm of the chroma subsampling for each plane.
	shiftY     [4]int
	matrix     [3][3]float64 // Converts red, green and blue to luma and chroma.
}

// New makes a drawer.
//
// Parameters:
//   - f: the pixel format.
//   - color: the color space, the range and the alpha mode.
func New(f avutil.PixelFormat, color avutil.Color) (*Drawer, error) {
	d := &Drawer{descriptor: f.Descriptor(), color: color}
	rgb := d.descriptor.Flags&avutil.PixelRGB != 0
	if !Supported(d.descriptor) {
		return nil, fmt.Errorf("drawing on frames with pixel format %s: %w", f, avutil.ErrUnsupported)
	}
	if d.color.Space == avutil.SpaceUnspecified {
		d.color.Space = avutil.SpaceSMPTE170M
		if rgb {
			d.color.Space = avutil.SpaceRGB
		}
	}
	if d.color.Range == avutil.RangeUnknown {
		d.color.Range = avutil.RangeLimited
		if d.descriptor.ForcedFullRange() || d.color.Space == avutil.SpaceRGB {
			d.color.Range = avutil.RangeFull
		}
	}
	if !rgb {
		var ok bool
		if d.matrix, ok = d.color.Space.FromRGB(); !ok {
			return nil, fmt.Errorf("drawing with color space %s: %w", d.color.Space, avutil.ErrUnsupported)
		}
	}
	for _, c := range d.components() {
		d.step[c.Plane] = c.Step
		d.planes = max(d.planes, c.Plane+1)
	}
	for _, p := range []int{1, 2} {
		d.shiftX[p], d.shiftY[p] = d.descriptor.ChromaShiftX, d.descriptor.ChromaShiftY
	}
	return d, nil
}

// Supported tells if the package can draw on frames with a pixel format.
//
// Parameters:
//   - d: the description of the pixel format.
func Supported(d *avutil.PixelDescriptor) bool {
	if d.Components == 0 || d.Flags&^(avutil.PixelPlanar|avutil.PixelRGB|avutil.PixelAlpha) != 0 {
		return false
	}
	var step [4]int
	size := (d.Component[0].Depth + 7) / 8
	for _, c := range d.Component[:d.Components] {
		// The bits must be at one end of the value, and all components must have the same number of bytes.
		if c.Depth < 8 || c.Depth > 16 || c.Shift != 0 && (c.Shift+c.Depth)%8 != 0 || (c.Depth+7)/8 != size ||
			size*(c.Offset+1) > 16 || c.Offset%size != 0 || c.Step >= 8 || step[c.Plane] != 0 && step[c.Plane] != c.Step {
			return false
		}
		step[c.Plane] = c.Step
	}
	return true
}

// components returns the components of the pixel format.
func (d *Drawer) components() []avutil.PixelComponent {
	return d.descriptor.Component[:d.descriptor.Components]
}

// Color is a color in the pixel format of a [Drawer].
type Color struct {
	pixel [4][16]byte // The bytes of one pixel in each plane.
	value [4]uint32   // The value of each component.
	alpha uint32
}

// Color converts a color to the pixel format.
//
// Parameters:
//   - rgba: red, green, blue and alpha.
func (d *Drawer) Color(rgba [4]uint8) Color {
	var in [4]float64
	for i, v := range rgba {
		in[i] = float64(v) / 255
	}
	if d.color.Alpha == avutil.AlphaPremultiplied {
		for i := range 3 {
			in[i] *= in[3]
		}
	}
	rgb := d.descriptor.Flags&avutil.PixelRGB != 0
	out := in
	if !rgb {
		for i, row := range d.matrix {
			out[i] = float64(in[0]*row[0]) + float64(in[1]*row[1]) + float64(in[2]*row[2])
		}
	}
	for i := range 3 {
		chroma := !rgb && i > 0
		switch {
		case d.color.Range == avutil.RangeLimited && chroma:
			out[i] = float64(out[i]*(224./255)) + 128./255
		case d.color.Range == avutil.RangeLimited:
			out[i] = float64(out[i]*(219./255)) + 16./255
		case chroma:
			out[i] += 0.5
		}
	}
	if d.descriptor.Components <= 2 {
		out[1] = out[3] // The second component of a gray format is alpha.
	}
	c := Color{alpha: uint32(rgba[3])}
	for i, info := range d.components() {
		v := uint32(float64(out[i]*float64(uint32(1)<<(info.Depth+info.Shift)-1)) + 0.5)
		c.value[i] = v
		if bytes := c.pixel[info.Plane][info.Offset:]; info.Depth > 8 {
			binary.NativeEndian.PutUint16(bytes, uint16(v))
		} else {
			bytes[0] = byte(v)
		}
	}
	return c
}

// Fill fills a rectangle with a color. The alpha of the color replaces the alpha of the frame.
//
// Parameters:
//   - f: the frame.
//   - c: the color.
//   - x, y, width, height: the rectangle.
func (d *Drawer) Fill(f *avutil.Frame, c *Color, x, y, width, height int) {
	for p := range d.planes {
		step, stride := d.step[p], f.Linesize[p]
		rows, size := ceilShift(height, d.shiftY[p]), ceilShift(width, d.shiftX[p])*step
		if rows <= 0 || size <= 0 {
			continue
		}
		data := f.Data[p][(y>>d.shiftY[p])*stride+(x>>d.shiftX[p])*step:]
		first := data[:size]
		for done := copy(first, c.pixel[p][:step]); done < size; done *= 2 {
			copy(first[done:], first[:done])
		}
		for r := 1; r < rows; r++ {
			copy(data[r*stride:][:size], first)
		}
	}
}

// Copy copies a rectangle from one frame to a different frame.
//
// Parameters:
//   - dst, src: the frames.
//   - dstX, dstY, srcX, srcY: the positions of the rectangle.
//   - width, height: the size of the rectangle.
func (d *Drawer) Copy(dst, src *avutil.Frame, dstX, dstY, srcX, srcY, width, height int) {
	for p := range d.planes {
		at := func(f *avutil.Frame, x, y int) []byte {
			return f.Data[p][(y>>d.shiftY[p])*f.Linesize[p]+(x>>d.shiftX[p])*d.step[p]:]
		}
		avutil.CopyRows(at(dst, dstX, dstY), at(src, srcX, srcY), dst.Linesize[p], src.Linesize[p],
			ceilShift(width, d.shiftX[p])*d.step[p], ceilShift(height, d.shiftY[p]))
	}
}

// ceilShift returns v / (1<<shift) and rounds up.
func ceilShift(v, shift int) int { return (v + 1<<shift - 1) >> shift }

// AlignX moves a horizontal position to a chroma sample.
//
// Parameters:
//   - x: the position.
//   - rounding: the direction.
func (d *Drawer) AlignX(x int, rounding avutil.Rounding) int {
	return align(x, d.descriptor.ChromaShiftX, rounding)
}

// AlignY moves a vertical position to a chroma sample.
//
// Parameters:
//   - y: the position.
//   - rounding: the direction.
func (d *Drawer) AlignY(y int, rounding avutil.Rounding) int {
	return align(y, d.descriptor.ChromaShiftY, rounding)
}

// align rounds a value to a multiple of 1<<shift.
func align(v, shift int, rounding avutil.Rounding) int {
	if shift == 0 {
		return v
	}
	switch rounding {
	case avutil.RoundUp:
		v += 1<<shift - 1
	case avutil.RoundNearest:
		v += 1 << (shift - 1)
	}
	return v >> shift << shift
}

// Mask gives the opacity of each pixel in a rectangle.
type Mask struct {
	Pixels        []uint8
	Width, Height int
}

// span is a range of pixels along one axis of a plane. The first and the last value of a plane can have only a part
// of their pixels in the range.
type span struct{ start, first, middle, last int }

// newSpan divides a range into chroma samples.
//
// Parameters:
//   - position, count: the pixels.
//   - shift: the chroma subsampling.
func newSpan(position, count, shift int) span {
	mask := 1<<shift - 1
	s := span{start: position >> shift, first: min(-position&mask, count)}
	count -= s.first
	s.last, s.middle = count&mask, count>>shift
	return s
}

// each calls a function for each value.
//
// Parameters:
//   - shift: the chroma subsampling.
//   - f: gets the index of the value in the plane, the first pixel relative to the start, and the number of pixels.
func (s span) each(shift int, f func(index, offset, count int)) {
	index, offset := s.start, 0
	if s.first != 0 {
		f(index, 0, s.first)
		index, offset = index+1, s.first
	}
	for range s.middle {
		f(index, offset, 1<<shift)
		index, offset = index+1, offset+1<<shift
	}
	if s.last != 0 {
		f(index, offset, s.last)
	}
}

// clip returns the part of a range that is in the frame.
//
// Parameters:
//   - position, count: the range.
//   - limit: the size of the frame.
//
// The result skipped is the number of pixels before the frame.
func clip(position, count, limit int) (start, size, skipped int) {
	skipped = max(-position, 0)
	start = position + skipped
	return start, min(count-skipped, limit-start), skipped
}

// blender mixes colors with the values of a frame. The opacity is a number from 0 to one.
type blender struct {
	one   uint32
	shift uint
}

// These are the blenders for one byte and for two bytes. They keep the rounding of FFmpeg.
var (
	blender8  = blender{0x1010101, 24}
	blender16 = blender{0x10001, 16}
)

// apply blends one value.
//
// Parameters:
//   - bytes: the position of the value.
//   - color: the value of the color.
//   - opacity: the opacity of the color.
func (b blender) apply(bytes []byte, color, opacity uint32) {
	if b.shift == 24 {
		bytes[0] = byte((uint32(bytes[0])*(b.one-opacity) + color*opacity) >> 24)
		return
	}
	old := uint32(binary.NativeEndian.Uint16(bytes))
	binary.NativeEndian.PutUint16(bytes, uint16((old*(b.one-opacity)+color*opacity)>>16))
}

// visibleComponents calls a function for each component except alpha.
//
// Parameters:
//   - f: gets the index of the component, and the function that blends its values.
func (d *Drawer) visibleComponents(f func(index int, c avutil.PixelComponent, b blender)) {
	components := d.components()
	if d.descriptor.HasAlpha() {
		components = components[:len(components)-1]
	}
	for i, c := range components {
		b := blender8
		if c.Depth > 8 {
			b = blender16
		}
		f(i, c, b)
	}
}

// Blend mixes a rectangle with a color. The alpha of the color is the opacity. The alpha of the frame does not change.
//
// Parameters:
//   - f: the frame.
//   - c: the color.
//   - x, y, width, height: the rectangle. It can be partly out of the frame.
func (d *Drawer) Blend(f *avutil.Frame, c *Color, x, y, width, height int) {
	x, width, _ = clip(x, width, f.Width)
	y, height, _ = clip(y, height, f.Height)
	if width <= 0 || height <= 0 || c.alpha == 0 {
		return
	}
	full := 0x10203*c.alpha + 2
	if d.descriptor.Component[0].Depth > 8 {
		full = 0x101*c.alpha + 2
	}
	d.visibleComponents(func(i int, info avutil.PixelComponent, b blender) {
		p := info.Plane
		shiftX, shiftY := d.shiftX[p], d.shiftY[p]
		columns := newSpan(x, width, shiftX)
		newSpan(y, height, shiftY).each(shiftY, func(row, _, rows int) {
			opacity := full
			if rows < 1<<shiftY {
				opacity >>= 1
			}
			line := f.Data[p][row*f.Linesize[p]+info.Offset:]
			columns.each(shiftX, func(column, _, count int) {
				b.apply(line[column*info.Step:], c.value[i], uint32(count)*opacity>>shiftX)
			})
		})
	})
}

// BlendMask mixes a color with a part of the frame. The mask and the alpha of the color give the opacity.
//
// Parameters:
//   - f: the frame.
//   - c: the color.
//   - m: the mask.
//   - x, y: the position of the mask. It can be partly out of the frame.
func (d *Drawer) BlendMask(f *avutil.Frame, c *Color, m Mask, x, y int) {
	x, width, skipX := clip(x, m.Width, f.Width)
	y, height, skipY := clip(y, m.Height, f.Height)
	if width <= 0 || height <= 0 || c.alpha == 0 {
		return
	}
	full := (0x10307*c.alpha + 3) >> 8
	if d.descriptor.Component[0].Depth > 8 {
		full = (0x101*c.alpha + 2) >> 8
	}
	d.visibleComponents(func(i int, info avutil.PixelComponent, b blender) {
		p := info.Plane
		shiftX, shiftY := d.shiftX[p], d.shiftY[p]
		columns := newSpan(x, width, shiftX)
		newSpan(y, height, shiftY).each(shiftY, func(row, top, rows int) {
			line := f.Data[p][row*f.Linesize[p]+info.Offset:]
			columns.each(shiftX, func(column, left, count int) {
				total := uint32(0)
				for r := range rows {
					start := (skipY+top+r)*m.Width + skipX + left
					for _, v := range m.Pixels[start:][:count] {
						total += uint32(v)
					}
				}
				b.apply(line[column*info.Step:], c.value[i], total>>(shiftX+shiftY)*full)
			})
		})
	})
}

// Font has the shapes of the 256 characters of the IBM PC. Each character is 8 pixels wide.
type Font struct {
	bits   []byte // One byte for each row of each character.
	Height int
}

//go:embed vga16.bin
var vgaBits []byte

//go:embed cga8.bin
var cgaBits []byte

// These are the fonts for the text modes of VGA and CGA.
var (
	VGA = Font{vgaBits, 16}
	CGA = Font{cgaBits, 8}
)

// Row returns one row of a character. The most significant bit is the pixel at the left.
//
// Parameters:
//   - character: the character.
//   - row: the row.
func (f Font) Row(character byte, row int) byte { return f.bits[int(character)*f.Height+row] }

// Text writes a text with the characters of a font.
//
// Parameters:
//   - f: the frame.
//   - c: the color.
//   - font: the font.
//   - x, y: the position of the first character.
//   - text: the text in the character set of the IBM PC. A newline character starts a new row.
//   - vertical: put the characters below each other.
func (d *Drawer) Text(f *avutil.Frame, c *Color, font *Font, x, y int, text string, vertical bool) {
	left := x
	glyph := Mask{make([]uint8, 8*font.Height), 8, font.Height}
	for _, character := range []byte(text) {
		if character == '\n' {
			x, y = left, y+font.Height
			continue
		}
		for row := range font.Height {
			bits := font.Row(character, row)
			for column := range 8 {
				glyph.Pixels[row*8+column] = 255 * (bits >> (7 - column) & 1)
			}
		}
		d.BlendMask(f, c, glyph, x, y)
		if vertical {
			y += font.Height
		} else {
			x += 8
		}
	}
}

// Pixel contains the values of one pixel in the order of the memory: the planes, and in each plane the values.
type Pixel [4]uint16

// valueSize returns the number of bytes of a value.
func (d *Drawer) valueSize() int { return (d.descriptor.Component[0].Depth + 7) / 8 }

// eachValue visits the values of a pixel in the order of the memory.
//
// Parameters:
//   - visit: gets the index in a [Pixel], the plane, and the offset in bytes from the start of the pixel in the plane.
func (d *Drawer) eachValue(visit func(index, plane, offset int)) {
	index, size := 0, d.valueSize()
	for p := range d.planes {
		for offset := 0; offset < d.step[p] && index < len(Pixel{}); offset += size {
			visit(index, p, offset)
			index++
		}
	}
}

// Index returns the index of a component in a [Pixel].
//
// Parameters:
//   - component: the index of the component in the description of the pixel format.
func (d *Drawer) Index(component int) (index int) {
	info := d.descriptor.Component[component]
	d.eachValue(func(i, plane, offset int) {
		if plane == info.Plane && offset == info.Offset {
			index = i
		}
	})
	return index
}

// Pick reads a pixel.
//
// Parameters:
//   - f: the frame.
//   - x, y: the position of the pixel.
func (d *Drawer) Pick(f *avutil.Frame, x, y int) (pixel Pixel) {
	wide := d.valueSize() > 1
	d.eachValue(func(i, p, offset int) {
		data := f.Data[p][(y>>d.shiftY[p])*f.Linesize[p]+(x>>d.shiftX[p])*d.step[p]+offset:]
		if wide {
			pixel[i] = binary.NativeEndian.Uint16(data)
		} else {
			pixel[i] = uint16(data[0])
		}
	})
	return pixel
}

// PixelColor returns the color of a pixel. The color is opaque.
//
// Parameters:
//   - pixel: the values.
func (d *Drawer) PixelColor(pixel Pixel) Color {
	c := Color{alpha: 255}
	wide := d.valueSize() > 1
	d.eachValue(func(i, p, offset int) {
		if wide {
			binary.NativeEndian.PutUint16(c.pixel[p][offset:], pixel[i])
		} else {
			c.pixel[p][offset] = byte(pixel[i])
		}
		for j, info := range d.components() {
			if info.Plane == p && info.Offset == offset {
				c.value[j] = uint32(pixel[i])
			}
		}
	})
	return c
}
