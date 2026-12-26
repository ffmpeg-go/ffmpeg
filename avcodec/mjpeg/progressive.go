// Progressive pictures for the Motion JPEG decoder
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
	"math"

	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
)

// A progressive picture has many scans. The first scans contain the most important bits of the coefficients, and the next ones
// contain more coefficients and more bits. The decoder transforms the blocks at the end of the picture.

// clearCoefficients prepares the blocks for a new picture.
func (d *decoder) clearCoefficients() error {
	const mostMemory, blockSize = math.MaxInt32, 128
	columns, rows := groups(d.width, 8*d.h), groups(d.height, 8*d.v)
	for i := range d.components {
		c := &d.components[i]
		size := columns * rows * c.h * c.v
		if size*blockSize > mostMemory {
			return picture.Invalid("size of the progressive picture")
		}
		if len(c.blocks) != size {
			c.blocks, c.last = make([]blocks.Block, size), make([]uint8, size)
		} else {
			clear(c.blocks)
			clear(c.last)
		}
		c.inRow = columns * c.h
		c.finished = 0
	}
	return nil
}

// readFirst reads the DC coefficient of a block, or one more bit of it.
//
// Parameters:
//   - c: the component.
//   - x, y: the position of the block.
func (d *decoder) readFirst(c *scanComponent, x, y int) error {
	part := &d.components[c.index]
	b := &part.blocks[y*part.inRow+x]
	factor := int32(c.quantizer[0]) << uint(d.low)
	if d.high != 0 {
		b[0] += int16(int32(d.bits.Bit()) * factor)
		return nil
	}
	*b = blocks.Block{}
	difference, err := d.readDC(d.dc[c.dc])
	if err != nil {
		return err
	}
	c.predicted += difference * factor
	b[0] = int16(c.predicted)
	return nil
}

// scanCoefficients reads a scan with some AC coefficients of one component.
func (d *decoder) scanCoefficients() error {
	if d.end < d.first || d.end > 63 {
		return picture.Invalid("number of the coefficients in the scan")
	}
	c := &d.scan[0]
	part := &d.components[c.index]
	part.finished |= 2<<uint(d.end) - 1<<uint(d.first)
	read := d.readCoefficients
	if d.high != 0 {
		read = d.refineCoefficients
	}
	empty := 0 // The number of blocks that have no more coefficients in the scan.
	d.startScan()
	for y := range d.rows {
		row := y * part.inRow
		for x := range d.groupsInRow {
			if d.restart() {
				empty = 0
			}
			if err := read(c, &part.blocks[row+x], &part.last[row+x], &empty); err != nil {
				return err
			}
			if d.bits.Left() < 0 {
				return picture.Invalid("size of the scan")
			}
		}
	}
	return nil
}

// readRun reads the number of blocks without more coefficients. The current block is one of them.
//
// Parameters:
//   - size: the number of bits in the number, without the highest one.
func (d *decoder) readRun(size int) int { return 1<<uint(size) + int(d.bits.Bits(size)) }

// readCoefficients reads the first bits of the coefficients in a block.
//
// Parameters:
//   - c: the component.
//   - b: the block.
//   - last: refer to [component].
//   - empty: the number of blocks, this one included, that have no more coefficients.
func (d *decoder) readCoefficients(c *scanComponent, b *blocks.Block, last *uint8, empty *int) error {
	if *empty > 0 {
		*empty--
		return nil
	}
	table := d.ac[c.ac]
	i := d.first
	for ; ; i++ {
		window := d.bits.Window()
		symbol, length := table.find(window)
		if symbol < 0 {
			return errCode
		}
		run, size := int(symbol>>4), int(symbol&15)
		d.bits.Skip(length + size)
		if size == 0 {
			if run < 15 {
				*empty = d.readRun(run) - 1
				break
			}
			if i += 15; i >= d.end {
				return picture.Invalid("number of coefficients")
			}
			continue
		}
		if i += run; i > d.end {
			return picture.Invalid("number of coefficients")
		}
		b[blocks.Zigzag[i&63]] = int16(extend(window<<uint(length), size) * (int32(c.quantizer[i&63]) << uint(d.low)))
		if i == d.end {
			break
		}
	}
	*last = uint8(max(i, int(*last)))
	return nil
}

// refineCoefficients reads one more bit of each coefficient that is not zero, and coefficients that become 1 or -1. The
// parameters are the same as for [decoder.readCoefficients].
func (d *decoder) refineCoefficients(c *scanComponent, b *blocks.Block, last *uint8, empty *int) error {
	r := &d.bits
	end := min(d.end, int(*last))
	// refine reads one more bit of a coefficient.
	refine := func(i int, v *int16) {
		if r.Bit() != 0 {
			factor := int32(c.quantizer[i]) << uint(d.low)
			if *v < 0 {
				factor = -factor
			}
			*v += int16(factor)
		}
	}
	i := d.first
	// pass goes to the position after some coefficients that are zero, and refines the other coefficients.
	pass := func(run int) error {
		for ; ; i++ {
			if i > end {
				if i += run; i > d.end {
					return picture.Invalid("number of coefficients")
				}
				return nil
			}
			if v := &b[blocks.Zigzag[i]]; *v != 0 {
				refine(i, v)
			} else if run == 0 {
				return nil
			} else {
				run--
			}
		}
	}
	if *empty > 0 {
		*empty--
	} else {
		table := d.ac[c.ac]
		for ; ; i++ {
			code, length := table.find(r.Window())
			r.Skip(length)
			if code < 0 {
				code = math.MaxInt32 // As in FFmpeg, the coefficients before the error get their next bit.
			}
			run := int(code >> 4)
			if code&15 == 0 && run < 15 {
				*empty = d.readRun(run) - 1
				break
			}
			isNew := code&15 != 0
			isPositive := isNew && r.Bit() != 0
			if err := pass(run); err != nil {
				return err
			}
			if !isNew {
				continue
			}
			v := int32(c.quantizer[i]) << uint(d.low)
			if !isPositive {
				v = -v
			}
			b[blocks.Zigzag[i]] = int16(v)
			if i == d.end {
				*last = uint8(max(i, int(*last)))
				return nil
			}
		}
		*last = uint8(max(i, int(*last)))
	}
	for ; i <= end; i++ {
		if v := &b[blocks.Zigzag[i]]; *v != 0 {
			refine(i, v)
		}
	}
	return nil
}

// transformAll changes the coefficients of a progressive picture to samples.
func (d *decoder) transformAll() {
	for i := range d.components {
		c := &d.components[i]
		stride := d.stride(i)
		if stride == 0 {
			continue
		}
		columns, rows := groups(d.width, d.h/c.h*8), groups(d.height, d.v/c.v*8)
		for y := range rows {
			for x := range columns {
				d.putBlock(d.frame.Data[i][d.offset(stride, x, y):], stride, &c.blocks[y*c.inRow+x], 63)
			}
		}
	}
}
