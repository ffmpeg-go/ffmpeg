// conversion of the size and the format of pictures
// Copyright (C) 2024 Niklas Haas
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

// Ported to Go from libswscale/graph.c, libswscale/format.c and libswscale/swscale.c in FFmpeg 9.1.

// Package swscale changes the size, the pixel format and the colors of pictures.
//
// A [Context] converts frames. It keeps the filters and the tables from one frame to the next, while the properties
// of the frames stay the same.
package swscale

import (
	"errors"
	"fmt"
	"runtime"
	"sync"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Context converts frames. Only one goroutine can use it at a time.
type Context struct {
	options Options
	fields  [2]*pipeline // For the top field, or the full frame, and for the bottom field.
}

// New makes a context.
//
// Parameters:
//   - options: the options of the conversion.
func New(options Options) *Context { return &Context{options: options} }

// Scale converts a frame.
//
// Parameters:
//   - dst: the output. The caller sets the size, the pixel format and the color properties, and allocates the image.
//   - src: the source.
func (c *Context) Scale(dst, src *avutil.Frame) error {
	if dst.Interlaced != src.Interlaced {
		return errors.New("swscale: one frame is interlaced and the other frame is not")
	}
	count := 1
	if src.Interlaced {
		count = 2
	}
	for i := range count {
		from, to := newDescription(src, i), newDescription(dst, i)
		if from.height < 1 || to.height < 1 {
			return errors.New("swscale: the frame has too few rows")
		}
		if !from.fits(src.Height) || !to.fits(dst.Height) {
			return errors.New("swscale: the bottom field has too few chroma rows")
		}
		if p := c.fields[i]; p == nil || p.from != from || p.to != to {
			p, err := newPipeline(from, to, c.options)
			if err != nil {
				return err
			}
			c.fields[i] = p
		}
		c.fields[i].run(newField(dst, i), newField(src, i))
	}
	return nil
}

// Same tells if two frames have the same format, size and color properties. Then a conversion has no effect.
//
// Parameters:
//   - dst: the output. Only its properties are necessary.
//   - src: the source.
func Same(dst, src *avutil.Frame) bool {
	fields := 1
	if dst.Interlaced {
		fields = 2
	}
	for i := range fields {
		from, to := newDescription(src, i), newDescription(dst, i)
		inferLocation(&from, &to)
		inferLocation(&to, &from)
		if from != to {
			return false
		}
	}
	return true
}

// SetPalette writes the colors that the values of a format with few colors have. The format is RGB8, BGR8, RGB4BYTE or
// BGR4BYTE.
//
// Parameters:
//   - palette: the second plane of a PAL8 picture.
//   - f: the format.
func SetPalette(palette []byte, f avutil.PixelFormat) {
	for i := range 256 {
		r, g, b, a := paletteEntry(f, nil, i)
		copy(palette[4*i:], []byte{b, g, r, a})
	}
}

// description has the properties of a frame that change the conversion.
type description struct {
	pixels        avutil.PixelFormat
	width, height int
	color         avutil.Color
	interlaced    bool
	bottom        bool
	chroma        avutil.PixelFormat // The format that gives the chroma position.
}

// newDescription gets the properties of a frame, without the properties that have no meaning for its format.
//
// Parameters:
//   - f: the frame.
//   - field: 1 for the bottom field.
func newDescription(f *avutil.Frame, field int) description {
	d := description{f.PixelFormat, f.Width, f.Height, f.Color, f.Interlaced, field == 1, f.PixelFormat}
	if d.interlaced {
		d.height = (f.Height + 1 - field) / 2
	}
	p := describe(f.PixelFormat)
	c := &d.color
	switch {
	case p.isRGB() || p.isPalette() || p.isBayer():
		c.Space, c.Range = avutil.SpaceRGB, avutil.RangeFull
	case p.has(avutil.PixelXYZ):
		c.Space, c.Primaries, c.Transfer = avutil.SpaceUnspecified, avutil.PrimariesBT709, avutil.TransferSMPTE428
	case p.Components < 3:
		c.Primaries, c.Space, c.Range = avutil.PrimariesUnspecified, avutil.SpaceUnspecified, avutil.RangeFull
		if p.isFloat() {
			c.Range = avutil.RangeUnknown
		}
	}
	if p.ForcedFullRange() {
		c.Range = avutil.RangeFull
	}
	if p.ChromaShiftX == 0 && p.ChromaShiftY == 0 {
		c.Location = avutil.ChromaUnspecified
	}
	return d
}

// fits reports whether the chroma rows of a field are all in the frame.
//
// Parameters:
//   - height: the height of the frame.
func (d *description) fits(height int) bool {
	shift := describe(d.pixels).ChromaShiftY
	return !d.bottom || 2*ceilShift(d.height, shift) <= ceilShift(height, shift)
}

// chromaPosition returns the chroma position in units of 1/256 of the distance between two luma samples.
func (d *description) chromaPosition() ChromaPosition {
	f := describe(d.chroma)
	position := ChromaPosition{AutoChromaPosition, AutoChromaPosition}
	x, y := chromaCenter, chromaCenter
	if at, ok := chromaLocations[d.color.Location]; ok {
		x, y = at[0], at[1]
	}
	if f.ChromaShiftX != 0 {
		position.X = x * (1<<f.ChromaShiftX - 1)
	}
	if f.ChromaShiftY != 0 {
		position.Y = y * (1<<f.ChromaShiftY - 1)
		if d.interlaced {
			if d.bottom {
				position.Y += 256<<f.ChromaShiftY - 256
			}
			position.Y >>= 1
		}
	}
	return position
}

// chromaCenter is the position in the center between two luma samples.
const chromaCenter = 128

// chromaLocations gives the horizontal and vertical position of the first chroma sample.
var chromaLocations = map[avutil.ChromaLocation][2]int{
	avutil.ChromaLeft: {0, 128}, avutil.ChromaCenter: {128, 128}, avutil.ChromaTopleft: {0, 0},
	avutil.ChromaTop: {128, 0}, avutil.ChromaBottomleft: {0, 256}, avutil.ChromaBottom: {128, 256},
}

// side converts the properties for the scaler.
//
// Parameters:
//   - position: the chroma position from the options. It has priority.
func (d *description) side(position ChromaPosition) side {
	s := side{d.pixels, d.width, d.height, d.color.Range == avutil.RangeFull, matrixFor(d.color.Space), d.chromaPosition()}
	if position.X != AutoChromaPosition && s.chroma.X != AutoChromaPosition {
		s.chroma.X = position.X
	}
	if position.Y != AutoChromaPosition && s.chroma.Y != AutoChromaPosition {
		s.chroma.Y = position.Y
	}
	return s
}

// pipeline is the list of the steps for two descriptions.
type pipeline struct {
	from, to description
	stages   []stage
	temps    []*picture // The pictures between the steps.
	workers  int
}

// newPipeline selects the steps.
//
// Parameters:
//   - from, to: the properties of the source and of the output.
//   - options: the options.
func newPipeline(from, to description, options Options) (*pipeline, error) {
	p := &pipeline{from: from, to: to, workers: options.Threads}
	if p.workers <= 0 {
		p.workers = runtime.GOMAXPROCS(0)
	}
	inferLocation(&from, &to)
	inferLocation(&to, &from)
	inferColors(&from, &to)
	filtered := len(options.LumaFilter) > 1
	if from == to && !filtered {
		p.stages = []stage{{copyStep(describe(from.pixels)), to.pixels, to.width, to.height}}
		return p, nil
	}
	b := &builder{workers: p.workers}
	if !sameColors(from.color, to.color) {
		if err := b.convertColors(&from, to, options); err != nil {
			return nil, err
		}
	}
	if from != to || filtered {
		j := job{from.side(options.InputChroma), to.side(options.OutputChroma), noAdjustment, options}
		if err := b.build(j); err != nil {
			return nil, err
		}
	}
	p.stages = b.stages
	for _, s := range p.stages[:len(p.stages)-1] {
		temp, err := newPicture(s.dst, s.width, s.height)
		if err != nil {
			return nil, err
		}
		p.temps = append(p.temps, temp)
	}
	return p, nil
}

// inferLocation gives a description the chroma location of the other description, if its own is not known.
//
// Parameters:
//   - d: the description to change.
//   - other: the other description.
func inferLocation(d, other *description) {
	f := d.pixels.Descriptor()
	if d.color.Location == avutil.ChromaUnspecified && f.ChromaShiftX+f.ChromaShiftY != 0 {
		d.color.Location = other.color.Location
	}
}

// inferColors gives the two descriptions the same primaries and transfer function if one of them does not know them.
//
// Parameters:
//   - from, to: the descriptions.
func inferColors(from, to *description) {
	if describe(to.pixels).isGray() {
		to.color.Primaries, to.color.Transfer = from.color.Primaries, from.color.Transfer
	} else if describe(from.pixels).isGray() {
		from.color.Primaries, from.color.Transfer = to.color.Primaries, to.color.Transfer
	}
	for _, pair := range [2][2]*avutil.Color{{&to.color, &from.color}, {&from.color, &to.color}} {
		inferPrimaries(pair[0], pair[1])
		inferTransfer(pair[0], pair[1])
	}
}

// sameColors tells if two sets of properties have the same primaries and the same transfer function.
//
// Parameters:
//   - a, b: the properties.
func sameColors(a, b avutil.Color) bool {
	return a.Primaries == b.Primaries && a.Transfer == b.Transfer
}

// convertColors adds the steps that give the source the primaries and the transfer function of the output.
//
// Parameters:
//   - from: the properties of the source. The function changes them to the properties of the last step.
//   - to: the properties of the output.
//   - options: the options.
func (b *builder) convertColors(from *description, to description, options Options) error {
	for _, c := range []avutil.Color{from.color, to.color} {
		if !SupportsPrimaries(c.Primaries) || !SupportsTransfer(c.Transfer) {
			return fmt.Errorf("%w: the primaries %v and the transfer function %v", ErrUnsupported, c.Primaries, c.Transfer)
		}
	}
	if from.pixels != avutil.PixelFormatRGBA64LE {
		middle := *from // The chroma position does not change, although RGB has none. FFmpeg does the same.
		middle.pixels = avutil.PixelFormatRGBA64LE
		j := job{from.side(options.InputChroma), middle.side(options.OutputChroma), noAdjustment, options}
		if err := b.build(j); err != nil {
			return err
		}
		*from = middle
	}
	cube := cubeFor(from.color, to.color, options.Intent, b.workers)
	b.add(cubeStep(cube), from.pixels, from.width, from.height)
	from.color.Primaries, from.color.Transfer = to.color.Primaries, to.color.Transfer
	return nil
}

// inferPrimaries sets the primaries if they are not known.
//
// Parameters:
//   - c: the properties to change.
//   - other: the properties of the other side.
func inferPrimaries(c, other *avutil.Color) {
	if c.Primaries != avutil.PrimariesUnspecified {
		return
	}
	switch other.Primaries {
	case avutil.PrimariesBT470M, avutil.PrimariesBT470BG, avutil.PrimariesSMPTE170M, avutil.PrimariesSMPTE240M:
		c.Primaries = other.Primaries
	default:
		c.Primaries = avutil.PrimariesBT709
	}
}

// inferTransfer sets the transfer function if it is not known.
//
// Parameters: refer to [inferPrimaries].
func inferTransfer(c, other *avutil.Color) {
	if c.Transfer != avutil.TransferUnspecified {
		return
	}
	switch other.Transfer {
	case avutil.TransferUnspecified, avutil.TransferSMPTE2084, avutil.TransferAribStdB67:
		c.Transfer = avutil.TransferBT709
	default:
		c.Transfer = other.Transfer
	}
}

// run converts a picture.
//
// Parameters:
//   - dst: the output.
//   - src: the source.
func (p *pipeline) run(dst, src *picture) {
	for i, s := range p.stages {
		out := dst
		if i < len(p.temps) {
			out = p.temps[i]
		}
		s.start(src)
		p.execute(s, out, src)
		src = out
	}
}

// execute runs one step with all workers.
//
// Parameters:
//   - s: the step.
//   - dst: the output.
//   - src: the source.
func (p *pipeline) execute(s stage, dst, src *picture) {
	height, align := s.height, s.alignment()
	part := (height + p.workers - 1) / p.workers
	part = (part + align - 1) / align * align
	if s.serial() || part >= height {
		s.step.run(0, dst, src, 0, height)
		return
	}
	var group sync.WaitGroup
	for worker := 0; worker*part < height; worker++ {
		group.Go(func() {
			y := worker * part
			s.step.run(worker, dst, src, y, min(part, height-y))
		})
	}
	group.Wait()
}

// newField gives access to the memory of a frame or of a field.
//
// Parameters:
//   - f: the frame.
//   - field: 1 for the bottom field.
func newField(f *avutil.Frame, field int) *picture {
	p := &picture{format: describe(f.PixelFormat), width: f.Width, height: f.Height, stride: f.Linesize}
	copy(p.data[:], f.Data)
	if !f.Interlaced {
		return p
	}
	p.height = (f.Height + 1 - field) / 2
	for i := range p.data {
		if i == 1 && p.isPalette() {
			break
		}
		if len(p.data[i]) > 0 {
			p.data[i] = p.data[i][field*p.stride[i]:]
			p.stride[i] *= 2
		}
	}
	return p
}

// copyStep copies pictures without a change.
//
// Parameters:
//   - f: the format of the two pictures.
func copyStep(f format) step {
	return &simpleStep{1 << f.ChromaShiftY, func(dst, src *picture, y, height int) {
		sizes, err := avutil.ImageLinesizes(f.PixelFormat, dst.width)
		if err != nil {
			panic(err) // The frame has a valid size.
		}
		for i := range f.Planes() {
			if len(src.data[i]) == 0 {
				continue
			}
			_, shift := f.planeShifts(i)
			rows := ceilShift(y+height, shift) - y>>shift
			avutil.CopyRows(dst.row(i, y>>shift), src.row(i, y>>shift), dst.stride[i], src.stride[i], sizes[i], rows)
		}
		if f.isPalette() && y == 0 {
			copy(dst.data[1], src.data[1][:1024])
		}
	}}
}
