// Copyright (c) 2002-2014 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/huffyuvdec.c in FFmpeg 9.1.

package huffyuv

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// step returns the distance from a row to the row for its prediction.
func (h *header) step() int {
	if h.isInterlaced {
		return 2
	}
	return 1
}

// readRow decodes the differences for one row of one component. After the end of the data, the differences are zero.
//
// Parameters:
//   - r: the bitstream.
//   - row: gets the differences.
//   - table: the codes.
//   - low: the number of bits that follow each code. They are the lowest bits of the difference.
func readRow[T losslessvideo.Sample](r *bitio.Reader, row []T, table *losslessvideo.Table[T], low int) {
	x := 0
	if low == 0 {
		x = table.Read(r, row)
	}
	for ; x < len(row); x++ {
		// The samples are in pairs. Only a pair that starts after the end of the data does not exist.
		if x%2 == 0 && r.Left() <= 0 {
			clear(row[x:])
			return
		}
		row[x] = T(r.VLC(table.Codes))
		if low > 0 {
			row[x] = row[x]<<low + T(r.Bits(low))
		}
	}
}

// decodePlane decodes one plane of version 3.
//
// Parameters:
//   - d: the decoder.
//   - r: the bitstream.
//   - f: the frame.
//   - plane: the number of the plane.
//   - height: the number of rows of the slice.
//   - table: the codes.
func decodePlane[T losslessvideo.Sample](d *decoder, r *bitio.Reader, f *avutil.Frame, plane, height int, table *losslessvideo.Table[T]) {
	width, step, low := d.Stream.Width, d.step(), 0
	if d.hasChroma && (plane == 1 || plane == 2) {
		width, height = width>>d.shiftX, height>>d.shiftY
	}
	if width == 0 {
		return
	}
	if d.depth == 16 {
		low = 2 // The codes are only for the highest 14 bits.
	}
	mask := T(1<<d.depth - 1)
	diffs := avutil.View[T](d.diffs[0])[:width]
	row := func(y int) []T { return avutil.View[T](picture.Row(f, plane, y))[:width] }
	left := T(0)
	var n losslessvideo.Neighbors[T]
	for y := range height {
		readRow(r, diffs, table, low)
		switch {
		case y < step || d.predictor == predictLeft:
			left = losslessvideo.AddLeft(row(y), diffs, left, mask)
		case d.predictor == predictPlane:
			left = losslessvideo.AddGradient(row(y), row(y-step), diffs, left, mask)
		default:
			if y == step {
				// FFmpeg uses only the lowest 8 bits of the first sample.
				n = losslessvideo.Neighbors[T]{Left: left, Corner: row(0)[0] & 0xff}
			}
			losslessvideo.AddMedian(row(y), row(y-step), diffs, &n, mask, int(mask))
		}
	}
}

// channel is one component of a picture with 4:2:2 or 4:2:0 subsampling.
type channel struct {
	frame *avutil.Frame
	plane int
	width int
	top   int // The number of the first row.
	step  int // Refer to header.step.
	diffs []byte
	n     losslessvideo.Neighbors[uint8]
}

// row returns the samples of a row.
//
// Parameters:
//   - y: the number of the row in the slice.
func (c *channel) row(y int) []byte { return picture.Row(c.frame, c.plane, c.top+y)[:c.width] }

// addLeft adds the left samples to a part of a row.
//
// Parameters:
//   - y: the number of the row.
//   - start, end: the positions of the first sample and of the sample after the part.
func (c *channel) addLeft(y, start, end int) {
	c.n.Left = losslessvideo.AddLeft(c.row(y)[start:end], c.diffs[:end-start], c.n.Left, 0xff)
}

// addMedian adds the median prediction to the end of a row.
//
// Parameters:
//   - y: the number of the row.
//   - start: the position of the first sample.
func (c *channel) addMedian(y, start int) {
	losslessvideo.AddMedian(c.row(y)[start:], c.row(y - c.step)[start:], c.diffs[:c.width-start], &c.n, 0xff, 0xff)
}

// addPlane adds the left samples and the row above to a row.
//
// Parameters:
//   - y: the number of the row.
//   - hasAbove: true if there is a prediction from the row above.
func (c *channel) addPlane(y int, hasAbove bool) {
	if hasAbove {
		c.n.Left = losslessvideo.AddGradient(c.row(y), c.row(y-c.step), c.diffs[:c.width], c.n.Left, 0xff)
	} else {
		c.addLeft(y, 0, c.width)
	}
}

// decodeYUV decodes a slice with luma and chroma of the versions before 3.
//
// Parameters:
//   - r: the bitstream.
//   - f: the frame.
//   - s: the position of the slice.
func (d *decoder) decodeYUV(r *bitio.Reader, f *avutil.Frame, s slice) error {
	var channels [3]channel
	for i := range channels {
		c := &channels[i]
		*c = channel{frame: f, plane: i, width: d.Stream.Width, step: d.step(), diffs: d.diffs[i]}
		if d.predictor != predictMedian {
			c.top = s.top // FFmpeg writes all other slices to the first rows.
		}
		if i > 0 {
			c.width /= 2
		}
	}
	luma, u, v := &channels[0], &channels[1], &channels[2]
	v.n.Left = uint8(r.Bits(8))
	luma.n.Left = uint8(r.Bits(8))
	u.n.Left = uint8(r.Bits(8))
	first := luma.row(0)
	first[0], first[1] = uint8(r.Bits(8)), luma.n.Left
	u.row(0)[0], v.row(0)[0] = u.n.Left, v.n.Left

	d.readPairs(r, luma.width-2)
	luma.addLeft(0, 2, luma.width)
	u.addLeft(0, 1, u.width)
	v.addLeft(0, 1, v.width)
	if d.predictor == predictMedian {
		return d.decodeMedian(r, &channels, s.height)
	}
	hasPlane := d.predictor == predictPlane
	for y, chromaY := 1, 1; y < s.height; y, chromaY = y+1, chromaY+1 {
		if d.shiftY > 0 {
			readRow(r, luma.diffs[:luma.width], d.bytes[0], 0)
			luma.addPlane(y, hasPlane && y >= luma.step)
			if y++; y >= s.height {
				break
			}
		}
		d.readPairs(r, luma.width)
		hasAbove := hasPlane && chromaY >= luma.step
		luma.addPlane(y, hasAbove)
		u.addPlane(chromaY, hasAbove)
		v.addPlane(chromaY, hasAbove)
	}
	return nil
}

// decodeMedian decodes all rows after the first one for the median prediction.
//
// Parameters:
//   - r: the bitstream.
//   - channels: the components.
//   - height: the number of rows.
func (d *decoder) decodeMedian(r *bitio.Reader, channels *[3]channel, height int) error {
	luma := &channels[0]
	y := luma.step // The first row that uses the median.
	chromaHeight := (height + d.shiftY) >> d.shiftY
	if height > 1 && min(y, height-1) >= chromaHeight {
		return picture.Unsupported("height for the median prediction")
	}
	if d.isInterlaced && height > 1 {
		d.readPairs(r, luma.width)
		for i := range channels {
			channels[i].addLeft(1, 0, channels[i].width)
		}
	}
	if y >= height {
		return nil
	}

	// The first four pixels of the row do not use the median.
	const start = 4
	d.readPairs(r, start)
	for i := range channels {
		channels[i].addLeft(y, 0, start*channels[i].width/luma.width)
	}
	d.readPairs(r, luma.width-start)
	for i := range channels {
		c := &channels[i]
		x := start * c.width / luma.width
		c.n.Corner = c.row(0)[x-1]
		c.addMedian(y, x)
	}

	chromaY := y + 1
	for y++; y < height; y, chromaY = y+1, chromaY+1 {
		if d.shiftY > 0 {
			for ; 2*chromaY > y && y < height; y++ {
				readRow(r, luma.diffs[:luma.width], d.bytes[0], 0)
				luma.addMedian(y, 0)
			}
			if y >= height {
				break
			}
		}
		d.readPairs(r, luma.width)
		luma.addMedian(y, 0)
		channels[1].addMedian(chromaY, 0)
		channels[2].addMedian(chromaY, 0)
	}
	return nil
}

// readPairs decodes the differences for luma and chroma. After the end of the data, the differences are zero.
//
// Parameters:
//   - r: the bitstream.
//   - width: the number of luma samples.
func (d *decoder) readPairs(r *bitio.Reader, width int) {
	luma, u, v := d.diffs[0][:width], d.diffs[1][:width/2], d.diffs[2][:width/2]
	for i := range u {
		var first, second uint32
		isComplete := r.Left() > 0
		if isComplete {
			first = d.pairs[1].Read(r)
			isComplete = r.Left() > 0
		}
		if !isComplete {
			clear(luma[2*i:])
			clear(u[i:])
			clear(v[i:])
			return
		}
		second = d.pairs[2].Read(r)
		luma[2*i], u[i] = uint8(first), uint8(first>>8)
		luma[2*i+1], v[i] = uint8(second), uint8(second>>8)
	}
}

// decodeRGB decodes a slice with packed pixels. The bottom row is the first one.
//
// Parameters:
//   - r: the bitstream.
//   - f: the frame.
//   - s: the position of the slice.
func (d *decoder) decodeRGB(r *bitio.Reader, f *avutil.Frame, s slice) error {
	const (
		pixel  = 4
		opaque = 0xff << 24
	)
	width, step := d.Stream.Width, d.step()
	row := func(y int) []byte { return picture.Row(f, 0, s.top+y)[:pixel*width] }
	left := r.Bits(32) // The order from the highest bits is alpha, red, green and blue.
	if d.bitsPerPixel != 32 {
		left = left>>8 | opaque
	}
	y := s.height - 1
	binary.LittleEndian.PutUint32(row(y), left)
	diffs := d.diffs[0]
	d.readPixels(r, diffs[:pixel*(width-1)])
	left = losslessvideo.AddPixels(row(y)[pixel:], diffs[:pixel*(width-1)], left)
	for y--; y >= 0; y-- {
		d.readPixels(r, diffs)
		left = losslessvideo.AddPixels(row(y), diffs, left)
		if d.predictor != predictPlane {
			continue
		}
		if d.bitsPerPixel != 32 {
			left &^= opaque
		}
		if y < s.height-step {
			losslessvideo.AddRow(row(y), row(y+step), 0xff)
		}
	}
	return nil
}

// readPixels decodes the differences for packed pixels. After the end of the data, the differences are zero.
//
// Parameters:
//   - r: the bitstream.
//   - diffs: gets the differences for blue, green, red and alpha.
func (d *decoder) readPixels(r *bitio.Reader, diffs []byte) {
	const pixel = 4
	for ; len(diffs) >= pixel; diffs = diffs[pixel:] {
		if r.Left() <= 0 {
			clear(diffs)
			return
		}
		v := d.pixels.Read(r)
		if d.isDecorrelate {
			green := v & 0xff
			blue, red := (v>>8+green)&0xff, (v>>16+green)&0xff
			v = blue | green<<8 | red<<16
		}
		if d.bitsPerPixel == 32 {
			v |= uint32(uint8(r.VLC(d.codes[2]))) << 24
		}
		binary.LittleEndian.PutUint32(diffs, v)
	}
}
