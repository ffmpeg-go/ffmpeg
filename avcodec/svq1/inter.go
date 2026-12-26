// Prediction for Sorenson Video 1
// Copyright (c) 2002 The Xine project
// Copyright (c) 2002 The FFmpeg project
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

// Ported to Go from libavcodec/svq1dec.c in FFmpeg 9.1.

package svq1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// store writes the pixels of a vector.
//
// Parameters:
//   - dst: gets the pixels.
//   - stride: the distance between two rows of dst.
//   - v: the vector.
//   - width: the number of columns.
func store(dst []byte, stride int, v []int16, width int) {
	for ; len(v) >= width; v = v[width:] {
		row := dst[:width]
		for x := range row {
			row[x] = pixels.ClipUint8(int(v[x]))
		}
		dst = dst[min(stride, len(dst)):]
	}
}

// add adds a vector to the pixels. The parameters are the same as for [store].
func add(dst []byte, stride int, v []int16, width int) {
	for ; len(v) >= width; v = v[width:] {
		row := dst[:width]
		for x := range row {
			row[x] = pixels.ClipUint8(int(row[x]) + int(v[x]))
		}
		dst = dst[min(stride, len(dst)):]
	}
}

// The types of a macroblock.
const (
	skippedMacroblock = iota // A copy of the previous picture.
	interMacroblock          // The macroblock has one motion vector.
	splitMacroblock          // The macroblock has four motion vectors.
	intraMacroblock
)

// point is a position, or a motion vector. The unit of a motion vector is half a pixel.
type point struct{ x, y int }

// readInterPlane reads a plane that has a reference.
//
// Parameters:
//   - f: gets the plane.
//   - plane: the number of the plane.
//   - width, height: the size of the plane.
func (d *decoder) readInterPlane(f *avutil.Frame, plane, width, height int) error {
	p := d.previous
	if p == nil || p.Width != f.Width || p.Height != f.Height {
		return picture.Invalid("sequence of the pictures")
	}
	d.vectors = make([]point, width/8+3)
	stride := f.Linesize[plane]
	for y := 0; y < height; y += macroblockSize {
		for x := 0; x < width; x += macroblockSize {
			at := y*stride + x
			dst := f.Data[plane][at:]
			kind := d.r.VLC(d.types)
			table, isIntra := &d.inter, false
			switch kind {
			case skippedMacroblock, intraMacroblock:
				d.vectors[0], d.vectors[x/8+2], d.vectors[x/8+3] = point{}, point{}, point{}
				table, isIntra = &d.intra, true
			case interMacroblock:
				v, ok := d.readVector(d.predictors(x, y))
				if !ok {
					return errVector
				}
				d.vectors[0], d.vectors[x/8+2], d.vectors[x/8+3] = v, v, v
				move(dst, p.Data[plane], stride, point{x, y}, v, point{width, height}, blocks.Size16)
			default:
				vectors, ok := d.readVectors(x, y)
				if !ok {
					return errVector
				}
				for i, v := range vectors {
					// The limits are for the position of the macroblock. This is the same as in the original decoder.
					right, down := i&1*8, i>>1*8
					v.x, v.y = v.x+2*right, v.y+2*down
					move(dst[down*stride+right:], p.Data[plane], stride, point{x, y}, v, point{width, height}, blocks.Size8)
				}
			}
			if kind == skippedMacroblock {
				blocks.HalfPels[blocks.Put][blocks.Size16][0].Best(dst, p.Data[plane][at:], stride, macroblockSize)
				continue
			}
			if err := d.readBlock(dst, stride, table, isIntra); err != nil {
				return err
			}
		}
		d.vectors[0] = point{}
	}
	return nil
}

// move copies a block of the reference.
//
// Parameters:
//   - dst: gets the block.
//   - reference: the plane of the previous picture.
//   - stride: the distance between two rows in dst and reference.
//   - at: the position of the block.
//   - v: the motion vector. The function changes it if the block of the reference is not in the plane.
//   - size: the size of the plane.
//   - kind: the size of the block, from the package blocks.
func move(dst, reference []byte, stride int, at, v, size point, kind int) {
	block := macroblockSize >> kind
	v.x = min(max(v.x, -2*at.x), 2*(size.x-at.x-block))
	v.y = min(max(v.y, -2*at.y), 2*(size.y-at.y-block))
	from := (at.y+v.y>>1)*stride + at.x + v.x>>1
	blocks.HalfPels[blocks.Put][kind][v.y&1<<1|v.x&1].Best(dst, reference[from:], stride, block)
}

// errVector shows that a motion vector is not correct.
var errVector = picture.Invalid("motion vector")

// predictors returns the motion vectors that predict the first one of a macroblock. The list of the decoder has the motion
// vector to the left at index 0. The motion vectors of the row above start at index 2, with one for each 8 pixels. The last
// two motion vectors of a macroblock replace them.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) predictors(x, y int) (left, above, right point) {
	left = d.vectors[0]
	if y == 0 {
		return left, left, left
	}
	return left, d.vectors[x/8+2], d.vectors[x/8+4]
}

// readVector reads a motion vector. The result is false if a code is not correct.
//
// Parameters:
//   - a, b, c: the predictors.
func (d *decoder) readVector(a, b, c point) (v point, ok bool) {
	read := func(prediction int) int {
		const unused = 32 - 6 // The number of bits that a component does not have.
		difference := int(d.r.VLC(d.tables.vectors))
		if difference < 0 {
			ok = false
		}
		if difference > 0 && d.r.Flag() {
			difference = -difference
		}
		return int(int32(difference+prediction) << unused >> unused)
	}
	ok = true
	v.x = read(blocks.Median(a.x, b.x, c.x))
	v.y = read(blocks.Median(a.y, b.y, c.y))
	return v, ok
}

// readVectors reads the four motion vectors of a macroblock. The result is false if a code is not correct.
//
// Parameters:
//   - x, y: the position of the macroblock.
func (d *decoder) readVectors(x, y int) (v [4]point, ok bool) {
	above := d.vectors[x/8+1:]
	if v[0], ok = d.readVector(d.predictors(x, y)); !ok {
		return v, false
	}
	b, c := v[0], v[0]
	if y > 0 {
		b, c = above[2], above[3]
	}
	if v[1], ok = d.readVector(v[0], b, c); !ok {
		return v, false
	}
	d.vectors[0] = v[1] // For x = 0, this is also the motion vector to the left of the third block.
	if v[2], ok = d.readVector(v[0], v[1], above[0]); !ok {
		return v, false
	}
	above[1] = v[2]
	v[3], ok = d.readVector(v[0], v[1], v[2])
	above[2] = v[3]
	return v, ok
}
