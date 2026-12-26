// dav1d, warped motion
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/warpmv.c and src/env.h in dav1d 1.6.0.

package dav1d

import "math/bits"

// warpKind is the type of a motion that can be different at each position.
type warpKind uint8

const (
	warpNone warpKind = iota
	warpTranslation
	warpRotation // The motion can include a rotation and a change of the size.
	warpAffine
)

// warp describes the motion of an area.
type warp struct {
	kind   warpKind
	matrix [6]int32
	shear  [4]int16 // The same motion as two shears: alpha, beta, gamma and delta.
}

// noWarp is the motion of an area that does not move.
var noWarp = warp{matrix: [6]int32{2: 1 << 16, 5: 1 << 16}}

const (
	warpOne        = 1 << 16
	mostWarpOffset = 1<<23 - 1
)

// reciprocals has 1 << 22 divided by the numbers from 256 to 512.
var reciprocals = func() (list [257]int32) {
	for i := range list {
		d := int32(256 + i)
		list[i] = (1<<22 + d/2) / d
	}
	return list
}()

// reciprocal returns a factor and a shift that replace a division.
//
// Parameters:
//   - d: the divisor. It is positive.
func reciprocal(d uint64) (factor int32, shift int) {
	shift = bits.Len64(d) - 1
	rest := int64(d - 1<<uint(shift))
	if shift > 8 {
		rest = (rest + 1<<uint(shift-9)) >> uint(shift-8)
	} else {
		rest <<= uint(8 - shift)
	}
	return reciprocals[rest], shift + 14
}

// scaleProduct divides a number by a power of two. It returns the nearest integer.
//
// Parameters:
//   - v: the number.
//   - shift: the logarithm of the divisor.
func scaleProduct(v int64, shift int) int32 {
	r := int32((max(v, -v) + 1<<uint(shift)>>1) >> uint(shift))
	if v < 0 {
		return -r
	}
	return r
}

// setShear calculates the shears from the matrix. The result is false if the filter cannot use the motion.
func (w *warp) setShear() bool {
	m := &w.matrix
	if m[2] <= 0 {
		return false
	}
	// limited returns a value with a precision of 10 bits.
	limited := func(v int32) int32 {
		v = clip(v, -0x8000, 0x7fff)
		return withSign((abs(v)+32)>>6, v) << 6
	}
	factor, shift := reciprocal(uint64(m[2]))
	alpha, beta := limited(m[2]-warpOne), limited(m[3])
	gamma := limited(scaleProduct(int64(m[4])*warpOne*int64(factor), shift))
	delta := limited(m[5] - scaleProduct(int64(m[3])*int64(m[4])*int64(factor), shift) - warpOne)
	w.shear = [4]int16{int16(alpha), int16(beta), int16(gamma), int16(delta)}
	return 4*abs(alpha)+7*abs(beta) < warpOne && 4*abs(gamma)+4*abs(delta) < warpOne
}

// setOffset calculates the constant part of the motion from the vector of a block.
//
// Parameters:
//   - v: the vector.
//   - x, y: the position of the block. The unit is 4 samples.
//   - width, height: the size of the block. The unit is 4 samples.
func (w *warp) setOffset(v vector, x, y, width, height int) {
	m := &w.matrix
	middleX, middleY := int32(x*4+2*width-1), int32(y*4+2*height-1)
	m[0] = clip(int32(v.x)*0x2000-(middleX*(m[2]-warpOne)+middleY*m[3]), -mostWarpOffset-1, mostWarpOffset)
	m[1] = clip(int32(v.y)*0x2000-(middleX*m[4]+middleY*(m[5]-warpOne)), -mostWarpOffset-1, mostWarpOffset)
}

// samplePair is the position of a block in the present frame and in the reference. The unit is one eighth of a sample.
type samplePair struct{ fromX, fromY, toX, toY int32 }

// fit finds the motion that agrees best with the vectors of the adjacent blocks. The result is false if there is no solution.
//
// Parameters:
//   - pairs: the positions of the adjacent blocks. They are relative to the block.
//   - v: the vector.
//   - x, y: the position of the block. The unit is 4 samples.
//   - width, height: the size of the block. The unit is 4 samples.
func (w *warp) fit(pairs []samplePair, v vector, x, y, width, height int) bool {
	var xx, xy, yy int32
	var bx, by [2]int32
	middleX, middleY := int32(2*width-1)*8, int32(2*height-1)*8
	for _, p := range pairs {
		dx, dy := p.toX-middleX-int32(v.x), p.toY-middleY-int32(v.y)
		sx, sy := p.fromX-middleX, p.fromY-middleY
		if abs(sx-dx) >= 256 || abs(sy-dy) >= 256 {
			continue
		}
		xx += sx*sx>>2 + sx*2 + 8
		xy += sx*sy>>2 + sx + sy + 4
		yy += sy*sy>>2 + sy*2 + 8
		bx[0] += sx*dx>>2 + sx + dx + 8
		bx[1] += sy*dx>>2 + sy + dx + 4
		by[0] += sx*dy>>2 + sx + dy + 4
		by[1] += sy*dy>>2 + sy + dy + 8
	}
	determinant := int64(xx)*int64(yy) - int64(xy)*int64(xy)
	if determinant == 0 {
		return false
	}
	factor, shift := reciprocal(uint64(max(determinant, -determinant)))
	if determinant < 0 {
		factor = -factor
	}
	if shift -= 16; shift < 0 {
		factor <<= uint(-shift)
		shift = 0
	}
	// solve returns one element of the matrix. The parameter one is its value for an area that does not move.
	solve := func(a, b, c, d, one int32) int32 {
		product := (int64(a)*int64(b) - int64(c)*int64(d)) * int64(factor)
		return clip(scaleProduct(product, shift), one-0x1fff, one+0x1fff)
	}
	m := &w.matrix
	m[2], m[3] = solve(yy, bx[0], xy, bx[1], warpOne), solve(xx, bx[1], xy, bx[0], 0)
	m[4], m[5] = solve(yy, by[0], xy, by[1], 0), solve(xx, by[1], xy, by[0], warpOne)
	w.setOffset(v, x, y, width, height)
	return true
}

// vectorAt returns the vector of a block with this motion.
//
// Parameters:
//   - x, y: the position of the block. The unit is 4 samples.
//   - width, height: the size of the block. The unit is 4 samples.
//   - h: the header of the frame.
func (w *warp) vectorAt(x, y, width, height int, h *frameHeader) vector {
	m := &w.matrix
	var v vector
	switch w.kind {
	case warpNone:
		return v
	case warpTranslation:
		v = vector{int16(m[0] >> 13), int16(m[1] >> 13)}
	default:
		middleX, middleY := int32(x*4+width*2-1), int32(y*4+height*2-1)
		coarse := uint(number(!h.eighths))
		shift := 13 + coarse
		at := func(v int32) int16 { return int16(withSign((abs(v)+1<<shift>>1)>>shift<<coarse, v)) }
		v.x = at((m[2]-warpOne)*middleX + m[3]*middleY + m[0])
		v.y = at((m[5]-warpOne)*middleY + m[4]*middleX + m[1])
	}
	if h.integerVectors {
		v = v.whole()
	}
	return v
}
