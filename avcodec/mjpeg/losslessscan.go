// Lossless pictures for the Motion JPEG decoder
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
// Copyright (c) 2003 Konstantin Shishkov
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

// Ported to Go from libavcodec/mjpegdec.c, libavcodec/mjpeg.h and libavcodec/jpeglsdec.c in FFmpeg 9.1.

package mjpeg

import (
	"github.com/avsuite-go/ffmpeg/avcodec/jpegls"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// predict returns the prediction for a sample.
//
// Parameters:
//   - mode: the number of the method.
//   - corner, top, left: the samples to the left above, above, and to the left.
func predict(mode int, corner, top, left int32) int32 {
	switch mode {
	case 0:
		return 0
	case 1:
		return left
	case 2:
		return top
	case 3:
		return corner
	case 4:
		return left + top - corner
	case 5:
		return left + (top-corner)>>1
	case 6:
		return top + (left-corner)>>1
	}
	return (left + top) >> 1
}

// errEnd shows that a scan has less data than necessary.
var errEnd = picture.Invalid("size of the lossless scan")

// scanPacked reads a lossless scan for a frame that has all colors of a pixel together.
func (d *decoder) scanPacked() error {
	count := len(d.scan)
	all := len(d.components)
	hasTransform := d.reversible || d.pegasus
	switch {
	case d.isBayer && (all > 2 || hasTransform || d.depth <= 8), !d.isBayer && all < 3, hasTransform && count != all,
		d.v != 1 || d.h != 1:
		return picture.Invalid("components of the lossless picture")
	}
	if len(d.previousRow) < d.groupsInRow {
		d.previousRow = make([][mostComponents]uint16, d.groupsInRow)
	}
	row := d.previousRow[:d.groupsInRow]
	middle := int32(1) << uint(d.depth-1)
	mask := (int32(1)<<uint(d.depth) - 1) << uint(d.low)
	for i := range row[0] {
		row[0][i] = uint16(middle)
	}
	stride := d.stride(0)
	restartX, restartY := 0, 0
	d.startScan()
	for y := range d.rows {
		var corner, top, left [mostComponents]int32
		for i := range left {
			left[i] = int32(row[0][i])
		}
		top = left
		for x := range row {
			if d.restart() {
				restartX, restartY = x, y
				for i := range left {
					left[i] = middle
				}
				top = left
			}
			if d.bits.Left() < 1 {
				return errEnd
			}
			mode := d.first
			if x == 0 || y == restartY || y == restartY+1 && x < restartX {
				mode = 1
			}
			for i := range count {
				corner[i], top[i] = top[i], int32(row[x][i])
				difference, err := d.readDC(d.dc[d.scan[i].dc])
				if err != nil {
					return err
				}
				left[i] = mask & (predict(mode, corner[i], top[i], left[i]) + difference<<uint(d.low))
				row[x][i] = uint16(left[i])
			}
		}
		offset := y * stride
		if d.isInterlaced && d.isBottom {
			offset += stride / 2
		}
		if err := d.writePacked(d.frame.Data[0][offset:], row); err != nil {
			return err
		}
	}
	return nil
}

// writePacked writes a row of pixels.
//
// Parameters:
//   - dst: the row of the frame.
//   - row: the components of each pixel, in the order of the scan.
func (d *decoder) writePacked(dst []byte, row [][mostComponents]uint16) error {
	size := len(d.components)
	if d.reversible || d.pegasus {
		first, shift := 0, uint16(0)
		if d.reversible {
			shift = 0x200
		}
		if size == 4 && d.reversible {
			first = 1 // The alpha value is before the colors.
		} else if size == 4 {
			return d.writeComponents(dst, row)
		}
		for x, v := range row {
			pixel := dst[size*x:][:size]
			green := byte(int32(v[0]) - (int32(v[1])+int32(v[2])-int32(shift))>>2)
			pixel[first], pixel[first+1], pixel[first+2] = byte(v[1])+green, green, byte(v[2])+green
			if first != 0 {
				pixel[0] = byte(v[3])
			}
		}
		return nil
	}
	return d.writeComponents(dst, row)
}

// writeComponents is [decoder.writePacked] for pixels without a color transform.
func (d *decoder) writeComponents(dst []byte, row [][mostComponents]uint16) error {
	size := len(d.components)
	if d.isBayer {
		samples := avutil.View[uint16](dst)
		for x, v := range row {
			copy(samples[len(d.scan)*x:][:len(d.scan)], v[:])
		}
		return nil
	}
	if d.depth == 9 {
		return picture.Unsupported("lossless picture with 9 bits")
	}
	for i := range d.scan {
		position := size - 1 - d.scan[i].index // Blue is the first color in the frame.
		if size == 4 && d.depth > 8 {
			position = d.scan[i].index
		}
		if d.depth <= 8 {
			for x := range row {
				dst[size*x+position] = byte(row[x][i])
			}
			continue
		}
		samples := avutil.View[uint16](dst)
		for x := range row {
			samples[size*x+position] = row[x][i]
		}
	}
	return nil
}

// scanPlanes reads a lossless scan for a frame that has a plane for each component.
func (d *decoder) scanPlanes() error {
	if d.depth <= 8 {
		return scanSamples[uint8](d, 8)
	}
	return scanSamples[uint16](d, 16)
}

// scanSamples is [decoder.scanPlanes] for one type of samples.
//
// Parameters:
//   - d: the decoder.
//   - size: the number of bits in a sample of the frame.
func scanSamples[T uint8 | uint16](d *decoder, size int) error {
	shift := uint(d.low + size - d.depth)
	mask := (int32(1)<<uint(d.depth) - 1) << shift
	restartX, restartY := 0, 0
	d.startScan()
	for y := range d.rows {
		for x := range d.groupsInRow {
			if d.restart() {
				restartX, restartY = x, y
			}
			if d.bits.Left() < 1 {
				return errEnd
			}
			isTop := y == restartY || y == restartY+1 && x < restartX
			isLeft := x == 0 || y == restartY && x == restartX
			for i := range d.scan {
				c := &d.scan[i]
				stride := d.stride(c.index) * 8 / size
				if stride == 0 {
					return picture.Invalid("component of the lossless scan")
				}
				plane := avutil.View[T](d.frame.Data[c.index])
				for j := range c.blocks {
					difference, err := d.readDC(d.dc[c.dc])
					if err != nil {
						return err
					}
					column, row := x*c.h+j%c.h, y*c.v+j/c.h
					if column >= d.width || row >= d.height {
						continue
					}
					at := row*stride + column
					hasTop, hasLeft := !isTop || row > y*c.v, !isLeft || column > x*c.h
					var prediction int32
					switch {
					case hasTop && hasLeft:
						prediction = predict(d.first, int32(plane[at-stride-1]), int32(plane[at-stride]), int32(plane[at-1]))
					case hasTop:
						prediction = int32(plane[at-stride])
					case hasLeft:
						prediction = int32(plane[at-1])
					default:
						prediction = 1 << uint(size-1)
					}
					if d.isInterlaced && d.isBottom {
						at += stride / 2
					}
					plane[at] = T(prediction&mask + difference<<shift)
				}
			}
		}
	}
	return nil
}

// readParameters reads the segment with the parameters of JPEG-LS, or with a palette.
func (d *decoder) readParameters() error {
	s := &d.segment
	size, kind := int(s.Big16()), s.Byte()
	switch kind {
	case 1:
		if size < 13 {
			return picture.Invalid("size of the parameters")
		}
		t := &d.thresholds
		t.Largest, t.T1, t.T2, t.T3, t.Period = int(s.Big16()), int(s.Big16()), int(s.Big16()), int(s.Big16()), int(s.Big16())
	case 2:
		d.paletteIndex = 0
		return d.readPalette(size)
	case 3:
		return d.readPalette(size)
	default:
		return picture.Invalid("type of the parameters")
	}
	return nil
}

// readPalette reads colors for a picture with one component.
//
// Parameters:
//   - size: the size of the segment.
func (d *decoder) readPalette(size int) error {
	const headSize = 5
	s := &d.segment
	s.Byte() // The number of the palette.
	each := int(s.Byte())
	if size < headSize || each < 1 || each > mostComponents {
		return picture.Invalid("size of the palette")
	}
	last := d.thresholds.Largest
	switch {
	case last == 0:
		last = 255
	case headSize+each*(last+1) >= 65535:
		last = 65530/each - 1
	}
	if last > 255 {
		return picture.Unsupported("palette with more than 256 colors")
	}
	last = min(last, (size-headSize)/each+d.paletteIndex)
	if d.paletteIndex > last {
		return picture.Invalid("size of the palette")
	}
	isGray := func(format avutil.PixelFormat) bool {
		return format == avutil.PixelFormatGRAY8 || format == avutil.PixelFormatPAL8
	}
	if !isGray(d.Stream.PixelFormat) || d.frame == nil || !isGray(d.frame.PixelFormat) {
		return nil
	}
	shift := uint(0)
	if bits := d.Stream.BitsPerRawSample; bits > 0 && bits < 8 {
		last = min(last, 1<<uint(bits)-1)
		shift = uint(8 - bits)
	}
	d.needsPalette++
	if d.frame.PixelFormat != avutil.PixelFormatPAL8 {
		if d.needsPalette > 1 {
			return picture.Invalid("palette of the picture")
		}
		return errAgain
	}
	palette := picture.Palette(d.frame)
	for ; d.paletteIndex <= last; d.paletteIndex++ {
		var color uint32
		for range each {
			color = color<<8 | uint32(s.Byte())
		}
		if each < 4 {
			color |= picture.Opaque
		}
		palette[byte(d.paletteIndex<<shift)] = color
	}
	return nil
}

// scanLS reads a scan of a JPEG-LS picture.
func (d *decoder) scanLS() error {
	// A correct picture has one row of data for each row of a component. The limit is larger because of damaged files.
	if d.lines > d.height*2*mostComponents {
		return picture.Invalid("number of scans")
	}
	if err := d.state.Start(d.first, d.depth, d.thresholds); err != nil {
		return err
	}
	shift := uint(d.low + 8 - d.depth)
	if d.depth > 8 {
		shift += 8
	}
	if shift >= 16 || d.end > 1 {
		return picture.Unsupported("order of the samples")
	}
	if d.end == 0 && d.scans > len(d.components) {
		return picture.Invalid("number of scans")
	}
	var rows int
	var err error
	if d.depth > 8 && d.end == 0 {
		rows, err = readRowsLS[uint16](d)
	} else {
		rows, err = readRowsLS[uint8](d)
	}
	d.lines += rows
	d.finishLS(rows, shift)
	return err
}

// readRowsLS reads the rows of a JPEG-LS scan, and returns the number of correct rows.
//
// Parameters:
//   - d: the decoder.
func readRowsLS[T uint8 | uint16](d *decoder) (rows int, err error) {
	step := 1 // The distance between two samples of a component.
	if len(d.components) > 1 {
		step = 3
	}
	from, to := 0, step // The components in the scan.
	if d.end == 0 {
		from = min(max(d.scans-1, 0), step-1)
		to = from + 1
	}
	stride := d.frame.Linesize[0]
	if len(d.emptyLine) < stride {
		d.emptyLine = make([]byte, stride)
	}
	width := d.width * step
	line := func(y int) []T { return avutil.View[T](picture.Row(d.frame, 0, y)) }
	empty := avutil.View[T](d.emptyLine)
	last := empty
	var corner [3]int
	d.startScan()
	for y := range d.height {
		if d.restart() {
			d.state.Reset()
			corner = [3]int{}
			last = empty
		}
		current := line(y)
		for c := from; c < to; c++ {
			if err := jpegls.DecodeLine(&d.state, &d.bits, last[c:], current[c:], corner[c], width, step, c); err != nil {
				return y, err
			}
			corner[c] = int(last[c])
		}
		last = current
	}
	return d.height, nil
}

// finishLS applies the color transform and the shift to the rows.
//
// Parameters:
//   - rows: the number of rows.
//   - shift: the number of bits.
func (d *decoder) finishLS(rows int, shift uint) {
	count := len(d.components)
	from, step := 0, 1
	if count > 1 && d.end == 0 {
		from, step = min(max(d.scans-1, 0), 2), 3
	} else if count > 1 {
		step = 3
	}
	for y := range rows {
		row := picture.Row(d.frame, 0, y)
		if d.depth > 8 {
			samples := avutil.View[uint16](row)[:d.width*count]
			for x := range samples {
				samples[x] <<= shift
			}
			continue
		}
		row = row[:d.width*count]
		if count == 3 {
			transformRow(row[from:], d.transform)
		}
		if shift != 0 {
			for x := from; x < len(row); x += step {
				row[x] <<= shift
			}
		}
	}
}

// transformRow applies the inverse of a color transform.
//
// Parameters:
//   - row: the pixels.
//   - mode: the number of the transform, or zero.
func transformRow(row []byte, mode int) {
	if mode < 1 || mode > 4 {
		return
	}
	clip := func(v int32) byte { return byte(min(max(v, 0), 255)) }
	for ; len(row) >= 3; row = row[3:] {
		a, b, c := row[0], row[1], row[2]
		switch mode {
		case 1:
			row[0], row[2] = a+b+128, c+b+128
		case 2:
			a += b + 128
			row[0], row[2] = a, c+byte((int(a)+int(b))>>1)+128
		case 3:
			green := a - byte((int(c)+int(b))>>2) + 64
			row[0], row[1], row[2] = c+green+128, green, b+green+128
		case 4:
			luma, cb, cr := int32(a), int32(b)-128, int32(c)-128
			row[0] = clip(luma - (359*cr+490)>>8)
			row[1] = clip(luma - (88*cb-183*cr+30)>>8)
			row[2] = clip(luma + (454*cb+574)>>8)
		}
	}
}
