// Global motion of MPEG-4 video
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2002-2010 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/mpeg4videodec.c in FFmpeg 9.1.

package mpeg4video

import (
	"math"
	"math/bits"
	"sync"

	"github.com/avsuite-go/ffmpeg/avcodec/mpegtables"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// Warp describes the motion of the complete picture. The position of a pixel in the reference is
//
//	x' = Offset[plane][0] + Delta[0][0]*x + Delta[0][1]*y
//	y' = Offset[plane][1] + Delta[1][0]*x + Delta[1][1]*y
//
// The numbers have Shift fraction bits, and the fraction bits of the points of the global motion.
type Warp struct {
	Points int       // One point tells that all pixels have the same motion. Then only Offset is important.
	Offset [2][2]int // The first index is 0 for the luma, and 1 for the chroma.
	Delta  [2][2]int
	Shift  int
}

// trajectoryCodes has the codes for the sizes of a point.
var trajectoryCodes = sync.OnceValue(func() *bitio.VLC {
	return bitio.MustVLC(6, bitio.CodesFromLengths[int8](mpegtables.TrajectoryLengths[:], nil))
})

// readPoint reads one part of a point of the global motion.
//
// Parameters:
//   - r: the header.
func readPoint(r *bitio.Reader) int {
	if size := int(r.VLC(trajectoryCodes())); size > 0 {
		return ReadDifference(r, size)
	}
	return 0
}

// ReadDifference reads a number with its sign. The numbers that start with a zero bit are negative.
//
// Parameters:
//   - r: the bitstream.
//   - size: the number of bits, more than zero.
func ReadDifference(r *bitio.Reader, size int) int {
	v := int(r.Bits(size))
	if v>>(size-1) == 0 {
		v -= 1<<size - 1
	}
	return v
}

// readWarp reads the points of the global motion and calculates the motion of the pixels.
//
// Parameters:
//   - r: the header.
func (h *Headers) readWarp(r *bitio.Reader) error {
	if h.Width <= 0 || h.Height <= 0 {
		return invalid("size")
	}
	// This version of DivX writes other numbers.
	isOldDivX := h.DivX.IsKnown && h.DivX.Number == 500 && h.DivX.Build == 413
	var points [3][2]int
	for i := range h.Points {
		points[i][0] = readPoint(r)
		if !isOldDivX {
			r.Skip(1)
		}
		points[i][1] = readPoint(r)
		r.Skip(1)
	}

	// The reference has the motion of the top left corner, the top right corner and the bottom left corner.
	unit := 2 << h.Accuracy
	corners := [3][2]int{{0, 0}, {h.Width, 0}, {0, h.Height}}
	var reference [3][2]int
	for i := range reference {
		for j := range 2 {
			moved := points[0][j]
			if i > 0 {
				moved += points[i][j]
			}
			if isOldDivX {
				reference[i][j] = unit*corners[i][j] + moved
			} else {
				reference[i][j] = unit >> 1 * (2*corners[i][j] + moved)
			}
		}
	}
	w := warper{unit: unit, scale: 16 / unit, fraction: 3 - h.Accuracy, width: h.Width, height: h.Height, reference: reference}
	warp, ok := w.calculate(h.Points)
	h.Warp = warp
	if !ok {
		return unsupported("global motion that is too large")
	}
	return nil
}

// warper calculates a [Warp] from the motion of the corners.
type warper struct {
	unit          int // The number for one pixel in reference.
	scale         int // The number of 1/16 pixels in one step of reference.
	fraction      int // The number of bits of scale.
	width, height int
	reference     [3][2]int // The positions of the corners.
}

// calculate returns the motion. The result is false if the numbers are too large.
//
// Parameters:
//   - points: the number of points in the header.
func (w *warper) calculate(points int) (Warp, bool) {
	unit := w.unit
	warp := Warp{Points: points, Delta: [2][2]int{{unit, 0}, {0, unit}}}
	first := w.reference[0]
	switch points {
	case 0:
	case 1:
		warp.Offset = [2][2]int{first, {first[0]>>1 | first[0]&1, first[1]>>1 | first[1]&1}}
	case 2:
		w.fromTwo(&warp)
	default:
		w.fromThree(&warp)
	}

	if shift := warp.Shift; warp.Delta == [2][2]int{{unit << shift, 0}, {0, unit << shift}} {
		for i := range 2 {
			warp.Offset[0][i] >>= shift
			if shift > 0 {
				warp.Offset[1][i] >>= shift + 2
			}
		}
		warp.Points, warp.Shift, warp.Delta = 1, 0, [2][2]int{{unit, 0}, {0, unit}}
		return warp, true
	}
	// The function for the pixels needs 16 fraction bits.
	const wanted = 16
	luma, chroma := wanted-warp.Shift, wanted-warp.Shift-2
	if chroma < 0 {
		return Warp{Points: warp.Points, Shift: warp.Shift}, false
	}
	isOutside := func(v, limit int) bool { return max(v, -v) >= limit }
	for i := range 2 {
		if isOutside(warp.Offset[0][i], math.MaxInt32>>luma) || isOutside(warp.Offset[1][i], math.MaxInt32>>chroma) ||
			isOutside(warp.Delta[0][i], math.MaxInt32>>luma) || isOutside(warp.Delta[1][i], math.MaxInt32>>luma) {
			return Warp{}, false
		}
	}
	for i := range 2 {
		warp.Offset[0][i] <<= luma
		warp.Offset[1][i] <<= chroma
		warp.Delta[0][i] <<= luma
		warp.Delta[1][i] <<= luma
	}
	warp.Shift = wanted
	// No position in the picture or near it can have more than 32 bits.
	right, bottom := w.width+16, w.height+16
	for i := range 2 {
		offset := warp.Offset[0][i]
		for _, delta := range [2][2]int{warp.Delta[i], {warp.Delta[i][0] - unit<<wanted, warp.Delta[i][1] - unit<<wanted}} {
			x, y := delta[0]*right, delta[1]*bottom
			for _, v := range [...]int{offset + x, offset + y, offset + x + y, delta[0], delta[1]} {
				if isOutside(v, math.MaxInt32) {
					return Warp{}, false
				}
			}
		}
		if isOutside(warp.Delta[i][0]*right, math.MaxInt32) || isOutside(warp.Delta[i][1]*bottom, math.MaxInt32) {
			return Warp{}, false
		}
	}
	return warp, true
}

// virtual returns the position of a corner of a larger picture. The size of that picture is a power of two, thus a shift can replace
// a division.
//
// Parameters:
//   - corner: 1 for the top right corner, and 2 for the bottom left corner.
//   - part: 0 for the horizontal position, and 1 for the vertical one.
//   - size, larger: the size of the picture in the direction of the corner, and that of the larger picture.
func (w *warper) virtual(corner, part, size, larger int) int {
	other := w.scale * w.reference[corner][part] // The position of the corner in the picture, without its motion.
	result := 0
	if part == corner-1 {
		other -= 16 * size
		result = 16 * larger
	}
	return result + int(roundedDivision(int64((size-larger)*w.scale*w.reference[0][part]+larger*other), int64(size)))
}

// powerOf returns the smallest number of bits for a size, but not less than least.
//
// Parameters:
//   - size: the size.
//   - least: the smallest result.
func powerOf(size, least int) int { return max(bits.Len(uint(size-1)), least) }

// fromTwo calculates the motion from two points: a move, a rotation and a zoom.
//
// Parameters:
//   - warp: gets the result.
func (w *warper) fromTwo(warp *Warp) {
	power := powerOf(w.width, 1)
	larger := 1 << power
	first := w.reference[0]
	x := w.virtual(1, 0, w.width, larger) - w.scale*first[0]
	y := w.virtual(1, 1, w.width, larger) - w.scale*first[1]
	shift := power + w.fraction
	warp.Shift = shift
	warp.Delta = [2][2]int{{x, -y}, {y, x}}
	for i, part := range first {
		warp.Offset[0][i] = part<<shift + 1<<(shift-1)
		warp.Offset[1][i] = 2*larger*w.scale*part - 16*larger + 1<<(shift+1)
	}
	warp.Offset[1][0] += x - y
	warp.Offset[1][1] += y + x
}

// fromThree calculates the motion from three points.
//
// Parameters:
//   - warp: gets the result.
func (w *warper) fromThree(warp *Warp) {
	powerX, powerY := powerOf(w.width, 1), powerOf(w.height, 0)
	least := min(powerX, powerY)
	largerX, largerY := 1<<powerX, 1<<powerY
	factorX, factorY := largerY>>least, largerX>>least
	first := w.reference[0]
	shift := powerX + powerY + w.fraction - least
	warp.Shift = shift
	for i, part := range first {
		warp.Delta[i] = [2]int{
			(w.virtual(1, i, w.width, largerX) - w.scale*part) * factorX,
			(w.virtual(2, i, w.height, largerY) - w.scale*part) * factorY,
		}
		warp.Offset[0][i] = part<<shift + 1<<(shift-1)
		warp.Offset[1][i] = warp.Delta[i][0] + warp.Delta[i][1] + 2*largerX*factorX*w.scale*part - 16*largerX*factorX + 1<<(shift+1)
	}
}
