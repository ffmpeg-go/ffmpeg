// Prediction of pixels in RealVideo 3 and 4
// Copyright (c) 2007 Mike Melanson, Konstantin Shishkov
// Copyright (c) 2003 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/rv34.c and libavcodec/h264pred.c in FFmpeg 9.1.

package rv34

import (
	"github.com/avsuite-go/ffmpeg/avcodec/blocks"
	"github.com/avsuite-go/ffmpeg/avcodec/intra"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/realvideo"
)

// unknownMode is the prediction mode of a block in a different slice.
const unknownMode = -1

// directions has the direction in the package intra for each prediction mode of a 4x4 block.
var directions = [9]int{
	intra.Mean, intra.Vertical, intra.Horizontal, intra.DownRight, intra.DownLeft, intra.VerticalRight, intra.VerticalLeft,
	intra.HorizontalUp, intra.HorizontalDown,
}

// wholeModes has the mode in the package intra for each prediction mode of a macroblock.
var wholeModes = [4]int{intra.WholeMean, intra.WholeVertical, intra.WholeHorizontal, intra.WholePlane}

// limitWholeMode returns the mode for a complete macroblock after a change for the neighbors that are not available.
//
// Parameters:
//   - mode: the mode in the stream.
func (d *decoder) limitWholeMode(mode int) int {
	hasLeft, hasAbove := d.neighbors[left] != 0, d.neighbors[above] != 0
	switch {
	case hasLeft && hasAbove:
		return mode
	case !hasLeft && !hasAbove:
		return intra.WholeMiddle
	case mode == intra.WholeMean && hasLeft:
		return intra.WholeMeanLeft
	case mode == intra.WholeMean:
		return intra.WholeMeanTop
	case hasLeft:
		return intra.WholeHorizontal
	default:
		return intra.WholeVertical
	}
}

// drawWhole makes a macroblock without motion that has one prediction mode.
//
// Parameters:
//   - pattern: refer to [decoder.readMacroblock].
func (d *decoder) drawWhole(pattern int) {
	mode := wholeModes[d.modes[d.modeIndex()]]
	dst, stride := d.target(0)
	at := len(d.current.planes[0].Pix) - len(dst)
	pix := d.current.planes[0].Pix
	if limited := d.limitWholeMode(mode); limited == intra.WholePlane {
		// The slopes are different from those of H.264.
		slope := func(sum int32) int32 { return (sum + sum>>2) >> 4 }
		horizontal, vertical := intra.SlopeSums(pix, at, stride, macroblockSize, macroblockSize)
		intra.DrawPlane(pix, at, stride, macroblockSize, macroblockSize, slope(horizontal), slope(vertical), 255)
	} else {
		intra.Predict16x16(limited, pix, at, stride, 255)
	}
	d.addLuma(pattern, d.meansOld)

	if mode == intra.WholePlane {
		mode = intra.WholeMean
	}
	mode = d.limitWholeMode(mode)
	for plane := 1; plane < 3; plane++ {
		dst, stride := d.target(plane)
		pix := d.current.planes[plane].Pix
		drawChroma(mode, pix, len(pix)-len(dst), stride)
	}
	d.addChroma(pattern >> 16)
}

// drawChroma predicts a block of 8x8 pixels. The modes with a mean value use all pixels at the edges, and not the pixels of a part as in
// H.264.
//
// Parameters:
//   - mode: the mode.
//   - pix: the plane.
//   - at: the position of the first pixel.
//   - stride: the distance between two rows.
func drawChroma(mode int, pix []byte, at, stride int) {
	const size = 8
	sum, shift := uint32(0), 2
	if mode == intra.WholeMean || mode == intra.WholeMeanTop {
		sum += intra.SumRow(pix, at-stride, size)
		shift++
	}
	if mode == intra.WholeMean || mode == intra.WholeMeanLeft {
		sum += intra.SumColumn(pix, at-1, stride, size)
		shift++
	}
	if shift == 2 {
		intra.PredictChroma(mode, pix, at, stride, size, 255)
		return
	}
	intra.Fill(pix, at, stride, size, size, byte((sum+1<<shift>>1)>>shift))
}

// edgesOf tells which pixels around a 4x4 block are available.
type edgesOf struct{ above, left, belowLeft, aboveRight bool }

// drawBlocks makes a macroblock without motion that has a prediction mode for each block of 4x4 pixels.
//
// Parameters:
//   - pattern: refer to [decoder.readMacroblock].
func (d *decoder) drawBlocks(pattern int) error {
	hasLeft, hasAbove := d.neighbors[left] != 0, d.neighbors[above] != 0
	modes := d.modes[d.modeIndex():]
	dst, stride := d.target(0)
	scale := realvideo.Scales[d.slice.quantizer]
	for y := range 4 {
		for x := range 4 {
			e := edgesOf{y > 0 || hasAbove, x > 0 || hasLeft, x == 0 && y < 3 && hasLeft, x < 3 && (y > 0 || hasAbove)}
			if x == 3 && y == 0 {
				e.aboveRight = d.neighbors[aboveRight] != 0
			}
			if err := d.drawBlock(0, 4*x, 4*y, modes[y*d.modeStride+x], e); err != nil {
				return err
			}
			if pattern&1 != 0 {
				d.addBlock(dst[4*y*stride+4*x:], stride, d.lumaTable, 0, scale, scale)
			}
			pattern >>= 1
		}
	}

	// A chroma block uses the mode of the luma block at the same position.
	meanScale, scale := realvideo.ChromaScales(d.slice.quantizer)
	for plane := 1; plane < 3; plane++ {
		dst, stride := d.target(plane)
		for y := range 2 {
			for x := range 2 {
				e := edgesOf{y > 0 || hasAbove, x > 0 || hasLeft, x == 0 && y == 0, x == 0 && (y > 0 || hasAbove)}
				if x == 1 && y == 0 {
					e.aboveRight = d.neighbors[aboveRight] != 0
				}
				if err := d.drawBlock(plane, 4*x, 4*y, modes[2*y*d.modeStride+2*x], e); err != nil {
					return err
				}
				if pattern&1 != 0 {
					d.addBlock(dst[4*y*stride+4*x:], stride, d.chromaTable, 1, meanScale, scale)
				}
				pattern >>= 1
			}
		}
	}
	return nil
}

// errMode shows that a prediction mode is not correct.
var errMode = picture.Invalid("prediction mode")

// drawBlock predicts a block of 4x4 pixels.
//
// Parameters:
//   - plane: the number of the plane.
//   - x, y: the position in the macroblock.
//   - mode: the prediction mode.
//   - e: the available pixels.
func (d *decoder) drawBlock(plane, x, y int, mode int8, e edgesOf) error {
	if int(mode) >= len(directions) || mode < 0 {
		return errMode
	}
	direction := directions[mode]
	switch {
	case !e.above && !e.left:
		direction = intra.Middle
	case !e.above && direction == intra.Vertical:
		direction = intra.Horizontal
	case !e.above && direction == intra.Mean:
		direction = intra.MeanLeft
	case !e.left && direction == intra.Horizontal:
		direction = intra.Vertical
	case !e.left && direction == intra.Mean:
		direction = intra.MeanTop
	}
	p, size := &d.current.planes[plane], macroblockSize>>min(plane, 1)
	x, y = x+size*d.x, y+size*d.y
	at := y*p.Stride + x
	switch direction {
	case intra.DownRight, intra.VerticalRight, intra.HorizontalDown:
		if x == 0 || y == 0 {
			return errMode // The pixels do not exist.
		}
	case intra.DownLeft, intra.VerticalLeft, intra.HorizontalUp:
		drawDraft(direction, p, x, y, e)
		return nil
	}
	intra.Predict4x4(direction, p.Pix, at, p.Stride, false, 128)
	return nil
}

// drawDraft predicts a 4x4 block with one of the three directions that are different from H.264. They use a mean of the pixels above and
// the pixels to the left.
//
// Parameters:
//   - direction: the direction in the package intra.
//   - p: the plane.
//   - x, y: the position in the plane.
//   - e: the available pixels.
func drawDraft(direction int, p *blocks.Plane, x, y int, e edgesOf) {
	const n = 4
	var t, l [2*n + 1]uint32 // The pixels above and to the left. The last one occurs two times, for the filter with three pixels.
	for i := range t {
		t[i], l[i] = 128, 128 // For pixels outside of the picture. Only damaged streams use them.
	}
	at := y*p.Stride + x
	if y > 0 {
		count := n
		if e.aboveRight {
			count = 2 * n
		}
		for i := range t {
			t[i] = uint32(p.Pix[at-p.Stride+min(i, count-1)])
		}
	}
	if x > 0 {
		count := n
		if e.left && e.belowLeft {
			count = 2 * n
		}
		for i := range l {
			l[i] = uint32(p.Pix[at-1+min(i, count-1)*p.Stride])
		}
	}
	two := func(v *[2*n + 1]uint32, i int) uint32 { return v[i] + v[i+1] }
	three := func(v *[2*n + 1]uint32, i int) uint32 { return v[i] + 2*v[i+1] + v[i+2] }
	put := func(x, y int, v uint32) { p.Pix[at+y*p.Stride+x] = byte(v) }

	switch direction {
	case intra.DownLeft:
		for i := range 2*n - 1 {
			v := (three(&t, i) + three(&l, i) + 4) >> 3
			if i == 2*n-2 {
				v = (two(&t, i) + two(&l, i) + 2) >> 2
			}
			for y := max(i-n+1, 0); y <= min(i, n-1); y++ {
				put(i-y, y, v)
			}
		}
	case intra.VerticalLeft:
		for i := range n {
			for y := range 2 {
				put(i, 2*y, (two(&t, i+y)+1)>>1)
				put(i, 2*y+1, (three(&t, i+y)+2)>>2)
			}
		}
		put(0, 0, (2*two(&t, 0)+three(&l, 1)+4)>>3)
		put(0, 1, (three(&t, 0)+three(&l, 2)+4)>>3)
	case intra.HorizontalUp:
		// Each row is the row above it, moved by two pixels.
		var both [10]uint32
		for i := range 3 {
			both[2*i] = (three(&t, 2*i+1) + 2*two(&l, i) + 4) >> 3
			both[2*i+1] = (three(&t, 2*i+2) + three(&l, i) + 4) >> 3
		}
		both[5] = (three(&t, 6) + l[2] + 3*l[3] + 4) >> 3 // The filter for the left column stops here.
		both[6] = (two(&t, 6) + two(&l, 3) + 2) >> 2
		both[7] = (three(&l, 3) + 2) >> 2
		both[8] = (two(&l, 4) + 1) >> 1
		both[9] = (three(&l, 4) + 2) >> 2
		for y := range n {
			for x := range n {
				put(x, y, both[2*y+x])
			}
		}
	}
}
