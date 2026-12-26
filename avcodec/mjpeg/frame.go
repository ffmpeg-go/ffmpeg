// Headers of the pictures for the Motion JPEG decoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/mjpegdec.c in FFmpeg 9.1.

package mjpeg

import (
	"slices"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// readHeader reads the header of a picture and makes the frame.
func (d *decoder) readHeader() error {
	d.scans = 0
	size, err := d.readSize()
	if err != nil {
		return err
	}
	const headSize = 6
	if size < headSize {
		return picture.Invalid("size of the header")
	}
	s := &d.segment
	depth, height, width, count := int(s.Byte()), int(s.Big16()), int(s.Big16()), int(s.Byte())
	if depth < 1 || depth > 16 {
		return picture.Invalid("number of bits")
	}
	d.Stream.BitsPerRawSample = depth
	switch {
	case d.pegasus:
		depth = 9
	case depth == 9:
		d.reversible = true
	}
	if d.isInterlaced && d.width == width && d.height == height+1 {
		height = d.height // Some files have an incorrect height in the second field.
	}
	if avutil.CheckImageSize(width, height) != nil {
		return picture.Invalid("size of the picture")
	}
	// A correct frame has two or more bits for each block.
	if !d.progressive && !d.isLS && d.size > 0 && (width+7)/8*((height+7)/8) > d.size*4 {
		return picture.Invalid("size of the packet")
	}
	isSecond := d.isInterlaced && d.isBottom != d.bottomIsFirst
	if count < 1 || count > mostComponents || size != headSize+3*count || isSecond && count != len(d.components) {
		return picture.Invalid("number of components")
	}
	if d.isLS && depth > 8 && count > 1 {
		return picture.Unsupported("JPEG-LS with more than one component of more than 8 bits")
	}
	components := make([]component, count)
	d.h, d.v = 1, 1
	for i := range components {
		id, sampling, quantizer := s.Byte(), int(s.Byte()), int(s.Byte())
		c := component{id: id, h: sampling >> 4, v: sampling & 15, quantizer: quantizer}
		if quantizer >= len(d.quantizers) || c.h == 0 || c.v == 0 {
			return picture.Invalid("component")
		}
		d.h, d.v = max(d.h, c.h), max(d.v, c.v)
		components[i] = c
	}
	if d.isLS && (d.h > 1 || d.v > 1) {
		return picture.Unsupported("JPEG-LS with components of different sizes")
	}
	isSame := width == d.width && height == d.height && depth == d.depth &&
		slices.EqualFunc(d.components, components, func(a, b component) bool { return a.h == b.h && a.v == b.v })
	if isSame {
		for i := range components { // Keep the memory for the coefficients.
			components[i].blocks, components[i].last = d.components[i].blocks, d.components[i].last
		}
	}
	d.components = components
	if d.names("CMYK") {
		d.adobe = 0
	}
	if !isSame {
		if err := d.changeSize(width, height, depth); err != nil {
			return err
		}
	}
	d.decoded = 0
	return d.start()
}

// names tells if the components have these names.
//
// Parameters:
//   - names: one letter for each component.
func (d *decoder) names(names string) bool {
	if len(d.components) < len(names) {
		return false
	}
	for i := range len(names) {
		if d.components[i].id != names[i] {
			return false
		}
	}
	return true
}

// changeSize sets the size of the pictures. It also finds if a picture is only one field.
//
// Parameters:
//   - width, height: the size in the header.
//   - depth: the number of bits in a sample.
func (d *decoder) changeSize(width, height, depth int) error {
	d.width, d.height, d.depth = width, height, depth
	d.isInterlaced, d.isOpen = false, false
	if base := d.Stream.TimeBase; !d.started && (!d.isMultiscope || base.Den >= 25*base.Num) &&
		d.streamHeight != 0 && height < d.streamHeight*3/4 {
		d.isInterlaced, d.isBottom = true, d.bottomIsFirst
		height *= 2
	}
	if err := d.SetSize(width, height); err != nil {
		return err
	}
	d.codedWidth, d.codedHeight = width, height
	if d.isAvid() && d.streamHeight < height && d.stacked == 0 {
		d.Stream.Height = d.streamHeight
	}
	if d.isBayer && len(d.components) == 2 {
		d.Stream.Width *= 2 // Each component has one half of the columns.
	}
	d.started = true
	return nil
}

// isAvid tells if the pictures can have more rows at the top than the user must see.
func (d *decoder) isAvid() bool { return d.Tag() == "AVRn" || d.Tag() == "AVDJ" }

// start makes the frame for a picture, if the picture is not the second field of the current frame.
func (d *decoder) start() error {
	if d.stacked != 0 {
		if d.Stream.Height = d.codedHeight / d.stacked; d.Stream.Height == 0 {
			return picture.Invalid("number of frames in the picture")
		}
	}
	if d.isBayer && d.progressive {
		return picture.Unsupported("progressive picture from a sensor")
	}
	if !d.isOpen || !d.isInterlaced || d.isBottom == d.bottomIsFirst {
		if err := d.open(); err != nil {
			return err
		}
	} else if d.progressive {
		return picture.Unsupported("progressive picture with two fields")
	}
	if d.isRGB && !d.lossless || !d.isRGB && d.isLS && len(d.components) > 1 ||
		d.Stream.PixelFormat == avutil.PixelFormatPAL8 && !d.isLS {
		return picture.Unsupported("type of compression for these colors")
	}
	if d.progressive {
		return d.clearCoefficients()
	}
	return nil
}

// open selects the pixel format and makes the frame.
func (d *decoder) open() error {
	count := len(d.components)
	if d.v == 1 && d.h == 1 && d.lossless && count >= 3 {
		d.isRGB = true
	} else if !d.lossless {
		d.isRGB = false
	}
	if err := d.setFormat(); err != nil {
		return err
	}
	if d.isLS {
		for i := range d.components {
			d.components[i].widen, d.components[i].heighten = 0, 0
		}
		format := &d.Stream.PixelFormat
		switch {
		case count == 3:
			*format = avutil.PixelFormatRGB24
		case count != 1:
			return picture.Unsupported("number of components")
		case d.depth > 8:
			*format = avutil.PixelFormatGRAY16LE
		case d.paletteIndex != 0 || d.needsPalette != 0:
			*format = avutil.PixelFormatPAL8
		default:
			*format = avutil.PixelFormatGRAY8
		}
	}
	f, err := d.NewBlockFrame(max(d.codedWidth, d.Stream.Width), d.codedHeight)
	if err != nil {
		return err
	}
	f.Key, f.Picture = true, avutil.PictureI
	d.setFrame(f)
	d.isOpen = true
	return nil
}

// sampling returns the sizes of the components as one number. The highest 4 bits are the horizontal size of the first
// component, and the next 4 bits are its vertical size.
func (d *decoder) sampling() (id uint32) {
	for i, c := range d.components {
		id |= uint32(c.h<<4|c.v) << (24 - 8*i)
	}
	// If all horizontal or all vertical sizes are 2, they have the same meaning as 1.
	for _, mask := range []uint32{0xF0F0F0F0, 0x0F0F0F0F} {
		if id&mask&0xDDDDDDDD == 0 {
			id -= id & mask >> 1
		}
	}
	return id
}

// findEnlarged finds the components that are smaller than the component next to them by a factor of two.
//
// Parameters:
//   - id: refer to [decoder.sampling].
func (d *decoder) findEnlarged(id uint32) {
	size := func(i int) uint32 { return id >> (4 * i) & 15 }
	for i := range 8 { // The even numbers are the vertical sizes, and the first component has the last two numbers.
		other := 6 + i&1 - i&6
		if size(i) != 1 {
			continue
		}
		larger := size(other)
		for _, next := range []int{2, 4} {
			if larger != 2 && (i < 2 || i > 5) {
				larger = size(next + i&1)
			}
		}
		if c := other / 2; larger == 2 && c < len(d.components) {
			if i&1 != 0 {
				d.components[c].widen = 1
			} else {
				d.components[c].heighten = 1
			}
		}
	}
}

// enlargeColors sets how the decoder must enlarge the second and the third component.
//
// Parameters:
//   - widen, heighten: refer to [decoder.enlarge]. The function ignores a negative value.
func (d *decoder) enlargeColors(widen, heighten int) {
	for i := 1; i <= 2; i++ {
		if widen >= 0 {
			d.components[i].widen = widen
		}
		if heighten >= 0 {
			d.components[i].heighten = heighten
		}
	}
}

// chroma is a relation between the sizes of the luma and the chroma, with the pixel format for each range.
type chroma struct {
	full, limited avutil.PixelFormat
	deep          avutil.PixelFormat // For samples with more than 8 bits, or 0.
}

// only8 returns the relation without the format for samples with more than 8 bits.
func (c chroma) only8() chroma { return chroma{full: c.full, limited: c.limited} }

// These are the formats for the usual relations.
var (
	chroma444 = chroma{avutil.PixelFormatYUVJ444P, avutil.PixelFormatYUV444P, avutil.PixelFormatYUV444P16LE}
	chroma422 = chroma{avutil.PixelFormatYUVJ422P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV422P16LE}
	chroma420 = chroma{avutil.PixelFormatYUVJ420P, avutil.PixelFormatYUV420P, avutil.PixelFormatYUV420P16LE}
	chroma440 = chroma{full: avutil.PixelFormatYUVJ440P, limited: avutil.PixelFormatYUV440P}
	chroma411 = chroma{full: avutil.PixelFormatYUVJ411P, limited: avutil.PixelFormatYUV411P}
	alpha444  = chroma{avutil.PixelFormatYUVA444P, avutil.PixelFormatYUVA444P, avutil.PixelFormatYUVA444P16LE}
	alpha420  = chroma{avutil.PixelFormatYUVA420P, avutil.PixelFormatYUVA420P, avutil.PixelFormatYUVA420P16LE}
)

// setFormat finds the pixel format from the sizes of the components.
func (d *decoder) setFormat() error {
	id := d.sampling()
	d.findEnlarged(id)
	format := &d.Stream.PixelFormat
	named := d.names("RGB")
	isDeep := d.depth > 8

	unsupported := picture.Unsupported("sizes of the components")
	// luma selects a format with luma and chroma.
	luma := func(c chroma) error {
		if isDeep && c.deep == 0 {
			return unsupported
		}
		if *format = c.full; d.isLimited {
			*format = c.limited
		}
		d.Stream.Color.Range = avutil.RangeFull
		if d.isLimited {
			d.Stream.Color.Range = avutil.RangeLimited
		}
		if isDeep {
			*format = c.deep
		}
		return nil
	}
	// planes selects a format with separate planes for red, green and blue.
	planes := func(f avutil.PixelFormat) error {
		if isDeep {
			return unsupported
		}
		*format = f
		return nil
	}
	isSensor := id == 0x11110000 || id == 0x11000000
	if d.isBayer && !isSensor {
		return unsupported
	}

	switch id {
	case 0x11110000:
		if !d.isBayer {
			return unsupported
		}
		*format = avutil.PixelFormatGRAY16LE
	case 0x11111100:
		switch {
		case d.isRGB && d.depth <= 9:
			*format = avutil.PixelFormatBGR24
		case d.isRGB:
			*format = avutil.PixelFormatBGR48LE
		case (d.adobe == 0 || named) && isDeep:
			*format = avutil.PixelFormatGBRP16LE
		case d.adobe == 0 || named:
			*format = avutil.PixelFormatGBRP
		default:
			return luma(chroma444)
		}
	case 0x11111111:
		switch {
		case d.isRGB && d.depth <= 9:
			*format = avutil.PixelFormatABGR
		case d.isRGB:
			*format = avutil.PixelFormatRGBA64LE
		case d.adobe == 0 && !isDeep:
			*format = avutil.PixelFormatGBRAP
		default:
			return luma(alpha444)
		}
	case 0x11412100:
		if !named {
			return unsupported
		}
		d.components[0].widen, d.components[1].widen, d.components[2].widen = 4, 0, 1
		return planes(avutil.PixelFormatGBRP)
	case 0x22111122, 0x22111111:
		if d.adobe != 0 && d.adobe != 2 || isDeep {
			return luma(alpha420)
		}
		d.enlargeColors(1, 1)
		if d.adobe == 0 {
			return planes(avutil.PixelFormatGBRAP)
		}
		return luma(alpha444)
	case 0x12121100, 0x22122100, 0x21211100, 0x21112100, 0x22211200, 0x22221100, 0x22112200, 0x11222200:
		if d.adobe == 0 || named {
			return planes(avutil.PixelFormatGBRP)
		}
		return luma(chroma444.only8())
	case 0x11000000, 0x13000000, 0x14000000, 0x31000000, 0x33000000, 0x34000000, 0x41000000, 0x43000000, 0x44000000:
		switch {
		case isDeep:
			*format = avutil.PixelFormatGRAY16LE
		case d.needsPalette != 0:
			*format = avutil.PixelFormatPAL8
		default:
			*format = avutil.PixelFormatGRAY8
		}
	case 0x12111100, 0x14121200, 0x14111100, 0x22211100, 0x22112100:
		if named {
			d.enlargeColors(-1, 1)
			return planes(avutil.PixelFormatGBRP)
		}
		if id == 0x14111100 {
			d.enlargeColors(-1, 1)
		}
		return luma(chroma440)
	case 0x21111100:
		if named {
			d.enlargeColors(1, -1)
			return planes(avutil.PixelFormatGBRP)
		}
		return luma(chroma422)
	case 0x11311100:
		if !named {
			return unsupported
		}
		d.components[0].widen, d.components[2].widen = 2, 2
		return planes(avutil.PixelFormatGBRP)
	case 0x31111100:
		d.enlargeColors(2, -1)
		return luma(chroma444.only8())
	case 0x22121100, 0x22111200, 0x41211100:
		return luma(chroma422.only8())
	case 0x22111100:
		return luma(chroma420)
	case 0x42111100:
		d.enlargeColors(1, -1)
		return luma(chroma420.only8())
	case 0x24111100:
		d.enlargeColors(-1, 1)
		return luma(chroma420.only8())
	case 0x23111100:
		d.enlargeColors(-1, 2)
		return luma(chroma420.only8())
	case 0x41111100:
		return luma(chroma411)
	default:
		return unsupported
	}
	return nil
}

// finish makes the correct format from the decoded planes.
func (d *decoder) finish() {
	f := d.frame
	for i := range d.components {
		if d.components[i].widen != 0 {
			d.enlarge(i, (*decoder).widenPlane)
		}
	}
	for i := range d.components {
		if d.components[i].heighten != 0 {
			d.enlarge(i, (*decoder).heightenPlane)
		}
	}
	if d.isAvid() && d.stacked == 0 && d.codedHeight > d.streamHeight {
		f.Crop.Top = d.codedHeight - d.Stream.Height
	}
	if d.flipped && !d.isRGB && !d.isBayer {
		flip(f, len(d.components))
	}
	f.ApplyCrop(true)
	switch {
	case d.Stream.PixelFormat == avutil.PixelFormatGBRP:
		// The components are red, green and blue, and the planes are green, blue and red.
		f.Data[0], f.Data[1], f.Data[2] = f.Data[1], f.Data[2], f.Data[0]
		f.Linesize[0], f.Linesize[1], f.Linesize[2] = f.Linesize[1], f.Linesize[2], f.Linesize[0]
	case d.adobe == 0 && d.Stream.PixelFormat == avutil.PixelFormatGBRAP:
		convertCMYK(f)
	case d.adobe == 2 && d.Stream.PixelFormat == avutil.PixelFormatYUVA444P:
		convertYCCK(f)
	}
	d.addSideData(f)
}

// enlarge changes the size of a plane that has samples only in a part of its area.
//
// The field [component.widen] is 1 or 2 if only one half or one third of the columns have samples, and 4 for one quarter. The
// field [component.heighten] is 1 or 2 if one half or two thirds of the rows have samples.
//
// Parameters:
//   - i: the number of the component.
//   - change: changes the plane. Its parameters are the component, the plane, the distance between two rows, and the size.
func (d *decoder) enlarge(i int, change func(d *decoder, c *component, plane []byte, stride, width, height int)) {
	f := d.frame
	width, height := d.width, d.height
	if descriptor := f.PixelFormat.Descriptor(); i == 1 || i == 2 {
		width = -(-width >> descriptor.ChromaShiftX)
		height = -(-height >> descriptor.ChromaShiftY)
	}
	stride := f.Linesize[i]
	if d.isInterlaced {
		stride *= 2
	}
	change(d, &d.components[i], f.Data[i], stride, width, height)
}

// widenPlane enlarges the rows of a plane. The parameters are those of the function in [decoder.enlarge].
func (d *decoder) widenPlane(c *component, plane []byte, stride, width, height int) {
	if c.heighten == 1 {
		height = (height + 1) / 2
	}
	for y := range height {
		row := plane[y*stride:]
		if d.depth > 8 {
			widenRow(avutil.View[uint16](row)[:width], c.widen)
		} else {
			widenRow(row[:width], c.widen)
		}
	}
}

// widenRow enlarges a row.
//
// Parameters:
//   - row: the row.
//   - mode: refer to [decoder.enlarge].
func widenRow[T uint8 | uint16](row []T, mode int) {
	last := len(row) - 1
	switch mode {
	case 1:
		row[last] = row[last/2]
		for x := last - 1; x > 0; x-- {
			row[x] = T((int(row[x/2]) + int(row[(x+1)/2])) >> 1)
		}
	case 2:
		row[last] = row[last/3]
		if last > 0 {
			row[last-1] = row[last]
		}
		for x := last - 2; x > 0; x-- {
			row[x] = T((int(row[x/3]) + int(row[(x+1)/3]) + int(row[(x+2)/3]) + 1) / 3)
		}
	case 4:
		row[last] = row[last/4]
		if last > 0 {
			row[last-1] = T((int(row[last/4])*3 + int(row[(last-1)/4])) >> 2)
		}
		if last > 1 {
			row[last-2] = T((int(row[last/4]) + int(row[(last-1)/4])) >> 1)
		}
		for x := last - 3; x > 0; x-- {
			row[x] = T((int(row[(x+3)/4]) + int(row[(x+2)/4]) + int(row[(x+1)/4]) + int(row[x/4])) >> 2)
		}
	}
}

// heightenPlane adds rows to a plane. The parameters are those of the function in [decoder.enlarge].
func (d *decoder) heightenPlane(c *component, plane []byte, stride, width, height int) {
	for y := height - 1; y > 0; y-- {
		first := y * c.heighten / (c.heighten + 1)
		second := (y + 1) * c.heighten / (c.heighten + 1)
		dst, a, b := plane[y*stride:][:width], plane[first*stride:][:width], plane[second*stride:][:width]
		if c.heighten != 2 && (first == second || y == height-1) {
			copy(dst, a)
			continue
		}
		for x := range dst {
			dst[x] = byte((int(a[x]) + int(b[x])) >> 1)
		}
	}
}

// flip changes the order of the rows.
//
// Parameters:
//   - f: the frame.
//   - planes: the number of planes to change.
func flip(f *avutil.Frame, planes int) {
	row := make([]byte, 0, f.Linesize[0])
	for i := range min(planes, len(f.Data)) {
		height := f.Height
		if i == 1 || i == 2 {
			height = -(-height >> f.PixelFormat.Descriptor().ChromaShiftY)
		}
		for a, b := 0, height-1; a < b; a, b = a+1, b-1 {
			top, bottom := picture.Row(f, i, a), picture.Row(f, i, b)
			row = append(row[:0], top...)
			copy(top, bottom)
			copy(bottom, row)
		}
	}
}

// convertCMYK makes a frame with green, blue and red from one with the components of a printer: cyan, magenta, yellow and
// black. All components are inverted.
//
// Parameters:
//   - f: the frame.
func convertCMYK(f *avutil.Frame) {
	for y := range f.Height {
		row := func(plane int) []byte { return picture.Row(f, plane, y)[:f.Width] }
		a, b, c, k := row(0), row(1), row(2), row(3)
		for x, black := range k {
			scale := func(v byte) byte { return byte(int(v) * int(black) * 257 >> 16) }
			a[x], b[x], c[x] = scale(b[x]), scale(c[x]), scale(a[x])
			k[x] = 255
		}
	}
}

// convertYCCK removes the black component from a frame with luma and chroma. The luma is inverted.
//
// Parameters:
//   - f: the frame.
func convertYCCK(f *avutil.Frame) {
	for y := range f.Height {
		row := func(plane int) []byte { return picture.Row(f, plane, y)[:f.Width] }
		luma, cb, cr, k := row(0), row(1), row(2), row(3)
		for x, black := range k {
			scale := func(v int) int { return v * int(black) * 257 >> 16 }
			luma[x] = byte(scale(255 - int(luma[x])))
			cb[x] = byte(scale(128-int(cb[x])) + 128)
			cr[x] = byte(scale(128-int(cr[x])) + 128)
			k[x] = 255
		}
	}
}
