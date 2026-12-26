// Scans with transformed blocks for the Motion JPEG decoder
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

// Ported to Go from libavcodec/mjpegdec.c and libavcodec/mjpegdec.h in FFmpeg 9.1.

package mjpeg

import (
	"bytes"
	"math"

	"github.com/ffmpeg-go/ffmpeg/avcodec/blocks"
	"github.com/ffmpeg-go/ffmpeg/avcodec/picture"
	"github.com/ffmpeg-go/ffmpeg/avutil"
	"github.com/ffmpeg-go/ffmpeg/internal/bitio"
)

// zigzag has the position in the block for each coefficient.
var zigzag = [64]uint8{
	0, 1, 8, 16, 9, 2, 3, 10, 17, 24, 32, 25, 18, 11, 4, 5,
	12, 19, 26, 33, 40, 48, 41, 34, 27, 20, 13, 6, 7, 14, 21, 28,
	35, 42, 49, 56, 57, 50, 43, 36, 29, 22, 15, 23, 30, 37, 44, 51,
	58, 59, 52, 45, 38, 31, 39, 46, 53, 60, 61, 54, 47, 55, 62, 63,
}

// readScan reads the header and the data of a scan.
func (d *decoder) readScan() error {
	if !d.isOpen {
		return picture.Invalid("the scan has no picture header")
	}
	size, err := d.readSize()
	if err != nil {
		return err
	}
	s := &d.segment
	count := int(s.Byte())
	if count < 1 || count > mostComponents || size != 4+2*count {
		return picture.Invalid("number of components in the scan")
	}
	scan := d.scan[:0]
	for i := range count {
		id, tables := s.Byte(), s.Byte()
		index := 0
		for index < len(d.components) && d.components[index].id != id {
			index++
		}
		if index == len(d.components) {
			return picture.Invalid("component of the scan")
		}
		if d.Tag() == "MTSJ" && count == 3 && len(d.components) == 3 && i > 0 {
			index = 3 - i // This encoder exchanges the components.
		}
		c := &d.components[index]
		part := scanComponent{index: index, blocks: c.h * c.v, h: c.h, v: c.v, dc: int(tables >> 4), ac: int(tables & 15)}
		part.quantizer = &d.quantizers[c.quantizer]
		scan = append(scan, part)
		ac := part.ac
		if d.progressive {
			ac = scan[0].ac
		}
		if part.dc >= len(d.dc) || part.ac >= len(d.ac) || d.dc[part.dc] == nil || d.ac[ac] == nil {
			return picture.Invalid("table of the scan")
		}
	}
	d.scan = scan
	d.first, d.end = int(s.Byte()), int(s.Byte())
	approximation := int(s.Byte())
	d.high, d.low = approximation>>4, approximation&15

	block := 8
	if d.lossless {
		block = 1
	}
	if count > 1 {
		d.groupsInRow, d.rows = groups(d.width, d.h*block), groups(d.height, d.v*block)
	} else if !d.isLS {
		// The groups of a scan with one component have only one block.
		c := &scan[0]
		d.groupsInRow, d.rows = groups(d.width, d.h/c.h*block), groups(d.height, d.v/c.v*block)
		c.blocks, c.h, c.v = 1, 1, 1
	}
	if d.skip < 0 {
		s.Skip(s.Left())
	} else {
		s.Skip(d.skip)
	}
	if !d.progressive && !d.lossless && !d.isPartial {
		if d.decoded += count; d.decoded > len(d.components) {
			return picture.Invalid("number of scans")
		}
	}

	switch {
	case d.isLS:
		err = d.scanLS()
	case d.lossless && (d.isRGB || d.isBayer):
		err = d.scanPacked()
	case d.lossless:
		err = d.scanPlanes()
	case d.progressive && d.first != 0:
		err = d.scanCoefficients()
	default:
		err = d.scanBlocks()
	}
	if err == nil && d.raw {
		// Only the decoder knows the size of the data.
		s.Skip((d.bits.Position() + 7) / 8)
	}
	return err
}

// groups returns the number of parts that contain all samples.
//
// Parameters:
//   - size: the number of samples.
//   - part: the number of samples in a part.
func groups(size, part int) int { return (size + part - 1) / part }

// startScan prepares the counter for [decoder.restart].
func (d *decoder) startScan() { d.left = -1 }

// restart goes to the next part of the data if a restart is necessary before the next group. This is also correct for the first
// group. If the result is true, the predictions start again.
func (d *decoder) restart() bool {
	isFirst := d.left < 0
	if d.restarts != 0 {
		if d.left > 0 {
			d.left--
			return false
		}
		d.left = d.restarts - 1
	} else {
		if !isFirst {
			return false
		}
		d.left = 0
	}
	if d.alignRestart && !isFirst {
		d.bits.Align()
	} else {
		d.findData()
	}
	return true
}

// findData finds the data before the next marker, and removes the bytes that the encoder added after bytes with the value 255.
func (d *decoder) findData() {
	if d.raw {
		d.bits = bitio.NewReader(d.segment.Rest())
		return
	}
	src := d.segment.Rest()
	used := len(src)
	var out bitio.Writer // JPEG-LS adds a bit and not a byte.
	d.buffer = d.buffer[:0]
	if d.isLS {
		out = bitio.NewWriter(d.buffer)
	}
	put := func(data []byte) {
		if d.isLS {
			out.Append(data)
		} else {
			d.buffer = append(d.buffer, data...)
		}
	}
	start := 0 // The first byte that is not in the buffer.
	for i := 0; ; {
		n := bytes.IndexByte(src[i:], 0xFF)
		if n < 0 || i+n+1 == len(src) {
			put(src[start:])
			break
		}
		put(src[start : i+n])
		i += n + 1
		v := src[i]
		for i++; v == 0xFF && i < len(src); i++ {
			v = src[i]
		}
		start = i
		if d.isLS && v < 0x80 {
			out.Bits(15, 0x7F80|uint32(v))
			continue
		}
		if !d.isLS && v == 0 {
			d.buffer = append(d.buffer, 0xFF)
			continue
		}
		if used = i; v < markerRestart || v > lastRestart {
			used = i - 2 // The next segment starts with this marker.
		}
		break
	}
	if d.isLS {
		d.buffer = out.Bytes()
	}
	d.segment.Skip(used)
	d.bits = bitio.NewReader(d.buffer)
}

// errCode shows that a Huffman code is not correct.
var errCode = picture.Invalid("Huffman code")

// extend returns a coefficient. The highest bit of its code is zero if the coefficient is negative.
//
// Parameters:
//   - window: the bits. The first bit of the code is the highest one.
//   - size: the number of bits, from 1 to 16.
func extend(window uint64, size int) int32 {
	sign := int32(^window>>32) >> 31 // It is -1 for a negative number.
	return int32(uint32(sign^int32(window>>32))>>(32-uint(size))) ^ sign - sign
}

// readDC reads the difference of a DC coefficient.
//
// Parameters:
//   - table: the codes.
func (d *decoder) readDC(table *huffman) (int32, error) {
	const largest = 16
	window := d.bits.Window()
	size, length := table.find(window)
	if uint32(size) > largest {
		return 0, errCode
	}
	d.bits.Skip(length + int(size))
	if size == 0 {
		return 0, nil
	}
	return extend(window<<uint(length), int(size)), nil
}

// readBlock reads the coefficients of a block into the field block. The result last is the position of the last coefficient.
//
// Parameters:
//   - c: the component.
func (d *decoder) readBlock(c *scanComponent) (last int, err error) {
	b, quantizer := &d.block, c.quantizer
	*b = blocks.Block{}
	difference, err := d.readDC(d.dc[c.dc])
	if err != nil {
		return 0, err
	}
	c.predicted += difference * int32(quantizer[0])
	b[0] = int16(min(max(c.predicted, math.MinInt16), math.MaxInt16))

	table := d.ac[c.ac]
	r := &d.bits
	for i := 1; i < 64; i++ {
		window := r.Window()
		symbol, length := table.find(window)
		if symbol <= 0 {
			if symbol < 0 {
				return 0, errCode
			}
			r.Skip(length)
			break // All coefficients that remain are zero.
		}
		i += int(symbol >> 4)
		size := int(symbol & 15)
		r.Skip(length + size)
		if size != 0 {
			if i > 63 {
				return 0, picture.Invalid("number of coefficients")
			}
			b[zigzag[i&63]] = int16(extend(window<<uint(length), size) * int32(quantizer[i&63]))
			last = i
		}
	}
	return last, nil
}

// scanBlocks reads a scan with all coefficients, or with the DC coefficients of a progressive picture.
func (d *decoder) scanBlocks() error {
	width, height := d.chromaSize()
	for _, c := range d.scan {
		d.components[c.index].finished |= 1
	}
	if d.changed != nil && len(d.changed) != groups(d.groupsInRow*d.rows, 8) {
		return picture.Invalid("size of the list of changes")
	}
	changed := bitio.NewReader(d.changed)
	for field := -1; ; {
		d.startScan()
		for y := range d.rows {
			for x := range d.groupsInRow {
				isSame := d.changed != nil && !changed.Flag()
				if d.restart() {
					for i := range d.scan {
						d.scan[i].predicted = 4 << uint(d.depth)
					}
				}
				if d.bits.Left() < 0 {
					return picture.Invalid("size of the scan")
				}
				for i := range d.scan {
					c := &d.scan[i]
					w, h := d.width, d.height
					if c.index == 1 || c.index == 2 {
						w, h = width, height
					}
					if err := d.scanGroup(c, x, y, w, h, isSame); err != nil {
						return err
					}
				}
			}
		}
		// In AVRn files, the second field comes after a restart marker.
		position := d.segment.Position()
		if !d.isInterlaced || position == field || position <= 2 || d.segment.Left() <= 2 ||
			!bytes.Equal(d.segment.Last(2), []byte{0xFF, markerRestart + 1}) {
			return nil
		}
		field = position
		d.isBottom = !d.isBottom
	}
}

// chromaSize returns the size of the planes with color in the current field.
func (d *decoder) chromaSize() (width, height int) {
	descriptor := d.frame.PixelFormat.Descriptor()
	return -(-d.width >> descriptor.ChromaShiftX), -(-d.height >> descriptor.ChromaShiftY)
}

// scanGroup reads the blocks of one component in a group.
//
// Parameters:
//   - c: the component.
//   - x, y: the position of the group.
//   - width, height: the size of the plane in samples. The decoder ignores the blocks outside it.
//   - isSame: the blocks are not in the data, and are the same as in the frame reference.
func (d *decoder) scanGroup(c *scanComponent, x, y, width, height int, isSame bool) error {
	stride := d.stride(c.index)
	for i := range c.blocks {
		column, row := x*c.h+i%c.h, y*c.v+i/c.h
		if d.progressive {
			if err := d.readFirst(c, column, row); err != nil {
				return err
			}
			continue
		}
		isVisible := 8*column < width && 8*row < height && stride != 0
		if isSame {
			if isVisible {
				d.copyBlock(c.index, stride, d.offset(stride, column, row))
			}
			continue
		}
		last, err := d.readBlock(c)
		if err != nil {
			return err
		}
		if isVisible {
			d.putBlock(d.frame.Data[c.index][d.offset(stride, column, row):], stride, &d.block, last)
		}
	}
	return nil
}

// stride returns the distance between two rows of a field, or zero if the frame does not have the plane.
//
// Parameters:
//   - plane: the number of the plane.
func (d *decoder) stride(plane int) int {
	if plane >= len(d.frame.Data) {
		return 0
	}
	if d.isInterlaced {
		return 2 * d.frame.Linesize[plane]
	}
	return d.frame.Linesize[plane]
}

// offset returns the position of a block in its plane.
//
// Parameters:
//   - stride: refer to [decoder.stride].
//   - x, y: the position in blocks.
func (d *decoder) offset(stride, x, y int) int {
	offset := 8 * (y*stride + x)
	if d.depth > 8 {
		offset += 8 * x
	}
	if d.isInterlaced && d.isBottom {
		offset += stride / 2
	}
	return offset
}

// putBlock transforms a block to samples. The block changes.
//
// Parameters:
//   - dst: the samples.
//   - stride: the distance between two rows.
//   - b: the coefficients.
//   - last: the position of the last coefficient that is not zero, or a larger number.
func (d *decoder) putBlock(dst []byte, stride int, b *blocks.Block, last int) {
	switch depth := d.Stream.BitsPerRawSample; {
	case depth == 9 || depth == 10:
		blocks.Deep10.Write(avutil.View[uint16](dst), stride/2, b)
	case depth == 12:
		blocks.Deep12.Write(avutil.View[uint16](dst), stride/2, b)
	case last == 0:
		blocks.WriteMean(dst, stride, b[0])
	default:
		blocks.Inverse.Best(b)
		blocks.Write.Best(dst, stride, b)
	}
	if d.depth&7 == 0 {
		return
	}
	// The samples of the frame have 8 or 16 bits.
	for y := range 8 {
		if row := dst[y*stride:]; d.depth > 8 {
			samples := avutil.View[uint16](row[:16])
			for x := range samples {
				samples[x] <<= uint(16 - d.depth)
			}
		} else {
			for x := range row[:8] {
				row[x] <<= uint(8 - d.depth)
			}
		}
	}
}

// copyBlock copies a block from the frame reference.
//
// Parameters:
//   - plane: the number of the plane.
//   - stride: the distance between two rows.
//   - offset: the position of the block.
func (d *decoder) copyBlock(plane, stride, offset int) {
	dst, src := d.frame.Data[plane][offset:], d.reference.Data[plane][offset:]
	for y := range 8 {
		copy(dst[y*stride:][:8], src[y*stride:][:8])
	}
}
