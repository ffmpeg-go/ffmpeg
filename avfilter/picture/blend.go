// blending of two pictures
// Copyright (c) 2010 Stefano Sabatini
// Copyright (c) 2010 Baptiste Coudurier
// Copyright (c) 2007 Bobby Bingham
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

// Ported to Go from libavfilter/vf_overlay.c in FFmpeg 9.1.

package picture

import (
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/kernel"
)

// blender blends a picture that has alpha with a different picture.
type blender struct {
	main, second *avutil.Frame
	x, y         int  // The position of the second picture.
	mainAlpha    bool // The main picture has alpha.
	mainStraight bool // The main picture has alpha, and its colors are not multiplied with it.
	straight     bool // The colors of the second picture are not multiplied with its alpha.
	overlay      *overlay
}

// area returns the part of a plane of the second picture that is on the main picture.
//
// Parameters:
//   - shiftX, shiftY: the chroma subsampling.
//
// The results are the first column, the column after the last one, the first row, and the row after the last one.
func (b *blender) area(shiftX, shiftY int) (left, right, top, bottom int) {
	size := func(v, shift int) int { return (v + 1<<shift - 1) >> shift }
	width, height := size(b.second.Width, shiftX), size(b.second.Height, shiftY)
	mainWidth, mainHeight := size(b.main.Width, shiftX), size(b.main.Height, shiftY)
	x, y := b.x>>shiftX, b.y>>shiftY
	left, top = max(-x, 0), max(-y, 0)
	return left, min(mainWidth-x, width), top, min(top+min(mainHeight-y, height, mainHeight, y+height), height)
}

// divide255 divides a number by 255 and rounds the result to the nearest integer.
//
// Parameters:
//   - v: the number. It must be smaller than 65407.
func divide255(v int32) int32 { return (v + 128) * 257 >> 16 }

// straightAlpha returns the opacity of a color for a main picture that also has alpha. Thus the result has the correct
// color, although its alpha is different.
//
// Parameters:
//   - alpha: the alpha of the color. It must not be zero.
//   - mainAlpha: the alpha of the main picture. FFmpeg uses only the low 8 bits.
func straightAlpha(alpha, mainAlpha int32) int32 {
	return alpha * (255 * 255) / ((alpha+mainAlpha)*255 - alpha*mainAlpha)
}

// packed blends pictures in packed RGB formats.
func (b *blender) packed() {
	d, e := b.main.PixelFormat.Descriptor(), b.second.PixelFormat.Descriptor()
	step, secondStep := d.Component[0].Step, e.Component[0].Step
	var to, from [4]int // The positions of red, green, blue and alpha in a pixel.
	for i := range to {
		to[i], from[i] = d.Component[i].Offset, e.Component[i].Offset
	}
	left, right, top, bottom := b.area(0, 0)
	for row := top; row < bottom; row++ {
		dst := b.main.Data[0][(b.y+row)*b.main.Linesize[0]:]
		src := b.second.Data[0][row*b.second.Linesize[0]:]
		for column := left; column < right; column++ {
			s, p := src[column*secondStep:][:4], dst[(b.x+column)*step:][:step]
			own := int32(s[from[3]])
			alpha := own
			if b.mainStraight && alpha != 0 && alpha != 255 {
				alpha = straightAlpha(alpha, int32(p[to[3]]))
			}
			switch {
			case alpha == 0:
				continue
			case alpha == 255:
				for i := range 3 {
					p[to[i]] = s[from[i]]
				}
				if b.mainAlpha {
					p[to[3]] = uint8(own)
				}
				continue
			}
			for i := range 3 {
				old, color := int32(p[to[i]]), int32(s[from[i]])
				if b.straight {
					p[to[i]] = uint8(divide255(old*(255-alpha) + color*alpha))
				} else {
					p[to[i]] = uint8(min(divide255(old*(255-alpha))+color, 255))
				}
			}
			if b.mainAlpha {
				p[to[3]] += uint8(divide255((255 - int32(p[to[3]])) * own))
			}
		}
	}
}

// blendPlanes blends pictures in planar formats. The main picture can also have the two chroma components in one plane.
//
// Parameters:
//   - b: the pictures.
func blendPlanes[T uint8 | uint16](b *blender) {
	d := b.main.PixelFormat.Descriptor()
	if d.Flags&avutil.PixelRGB != 0 || d.ChromaShiftX == 0 && d.ChromaShiftY == 0 {
		blendGroup[T](b, 0, 0, 0, 1, 2)
	} else {
		blendGroup[T](b, 0, 0, 0)
		blendGroup[T](b, d.ChromaShiftX, d.ChromaShiftY, 1, 2)
	}
	if b.mainAlpha {
		compositeAlpha[T](b)
	}
}

// blendGroup blends the planes that have the same chroma subsampling.
//
// Parameters:
//   - b: the pictures.
//   - shiftX, shiftY: the chroma subsampling.
//   - planes: the planes of the second picture.
func blendGroup[T uint8 | uint16](b *blender, shiftX, shiftY int, planes ...int) {
	d := b.main.PixelFormat.Descriptor()
	left, right, top, bottom := b.area(shiftX, shiftY)
	if left >= right {
		return
	}
	size := (d.Component[0].Depth + 7) >> 3
	if need := 2 * size * (right - left); len(b.overlay.alphas) < need {
		b.overlay.alphas = make([]byte, need+15) // This also has a row for the alpha of the main picture.
	}
	buffer := avutil.View[T](b.overlay.alphas)
	alphas, mainAlphas := buffer[:right-left], buffer[right-left:][:right-left]
	x, y := b.x>>shiftX, b.y>>shiftY
	smooth := smoother{shiftX, shiftY, (b.second.Width + 1<<shiftX - 1) >> shiftX, (b.second.Height + 1<<shiftY - 1) >> shiftY}

	for row := top; row < bottom; row++ {
		smoothAlpha(alphas, b.second, smooth, row, left, 0, 0)
		if b.mainStraight {
			smoothAlpha(mainAlphas, b.main, smooth, row, left, x, y)
			for i, v := range alphas {
				if v != 0 && int(v) != 1<<d.Component[0].Depth-1 {
					alphas[i] = T(straightAlpha(int32(v), int32(uint8(mainAlphas[i]))))
				}
			}
		}
		for _, p := range planes {
			to, step := p, 1
			if d.Flags&avutil.PixelRGB == 0 {
				to, step = d.Component[p].Plane, d.Component[p].Step/size
			}
			offset := (x + left) * step * size
			if step > 1 {
				offset += d.Component[p].Offset
			}
			dst := avutil.View[T](b.main.Data[to][(y+row)*b.main.Linesize[to]+offset:])
			src := avutil.View[T](b.second.Data[p][row*b.second.Linesize[p]+left*size:])[:right-left]
			blendRow(dst[:(right-left-1)*step+1], step, src, alphas, b.mixer(p))
		}
	}
}

// smoother describes how to calculate the alpha for a chroma value from the alpha of the pixels around it.
type smoother struct {
	shiftX, shiftY int
	width, height  int // The size of the chroma planes of the second picture.
}

// smoothAlpha calculates the alpha for a row of a plane.
//
// Parameters:
//   - dst: receives the alpha.
//   - frame: the picture with the alpha.
//   - s: the description of the plane.
//   - row, left: the position of the first value in the second picture.
//   - x, y: the position of the second picture relative to the frame, in chroma values.
func smoothAlpha[T uint8 | uint16](dst []T, frame *avutil.Frame, s smoother, row, left, x, y int) {
	line := func(y int) []T { return avutil.View[T](frame.Data[3][y*frame.Linesize[3]:])[:frame.Width] }
	first := (y + row) << s.shiftY
	a := line(first)[(x+left)<<s.shiftX:]
	if s.shiftX == 0 && s.shiftY == 0 {
		copy(dst, a)
		return
	}
	next := a
	below := s.shiftY > 0 && row+1 < s.height && first+1 < frame.Height
	if below {
		next = line(first + 1)[(x+left)<<s.shiftX:]
	}
	// The last value can have only one column of pixels.
	pairs := 0
	if s.shiftX > 0 {
		pairs = max(min(len(dst), s.width-1-left, len(a)/2), 0)
	}
	if below {
		for i := range dst[:pairs] {
			dst[i] = T((uint32(a[2*i]) + uint32(a[2*i+1]) + uint32(next[2*i]) + uint32(next[2*i+1])) >> 2)
		}
	} else {
		for i := range dst[:pairs] {
			v := uint32(a[2*i])
			dst[i] = T(((v+uint32(a[2*i+1]))>>1 + v) >> 1)
		}
	}
	for i := pairs; i < len(dst); i++ {
		v := uint32(a[i<<s.shiftX])
		dst[i] = T((v + (v+uint32(next[i<<s.shiftX]))>>1) >> 1)
	}
}

// mixer returns the function that blends one value. The result is nil for the usual formula, for which there are faster
// functions.
//
// Parameters:
//   - plane: the plane of the second picture.
func (b *blender) mixer(plane int) func(old, color, alpha int32) int32 {
	d := b.main.PixelFormat.Descriptor()
	limit := int32(1)<<d.Component[0].Depth - 1
	middle := (limit + 1) / 2
	black := (limit + 1) / 16
	chroma := plane > 0 && d.Flags&avutil.PixelRGB == 0
	switch {
	case b.straight:
		return nil
	case limit > 255 && chroma:
		return func(old, color, alpha int32) int32 {
			return min(max((old*(limit-alpha)+color*alpha)/limit+color-middle, -middle), middle) + middle
		}
	case limit > 255:
		return func(old, color, alpha int32) int32 {
			return min(max((old*(limit-alpha)+color*alpha)/limit+color-black, 0), limit)
		}
	case chroma:
		return func(old, color, alpha int32) int32 {
			return min(max(divide255((old-middle)*(255-alpha))+color-middle, -middle), middle) + middle
		}
	}
	return func(old, color, alpha int32) int32 {
		return min(max(divide255(old*(255-alpha))+color-black, 0), 255)
	}
}

// blendRow blends a row of a plane.
//
// Parameters:
//   - dst: the values of the main picture.
//   - step: the distance between two values in dst.
//   - src, alphas: the values and the opacity.
//   - mix: refer to [blender.mixer].
func blendRow[T uint8 | uint16](dst []T, step int, src, alphas []T, mix func(old, color, alpha int32) int32) {
	alphas = alphas[:len(src)]
	if mix != nil {
		for i, v := range src {
			dst[i*step] = T(mix(int32(dst[i*step]), int32(v), int32(alphas[i])))
		}
		return
	}
	if bytes, ok := any(dst).([]uint8); ok {
		src, alphas := any(src).([]uint8), any(alphas).([]uint8)
		if step == 1 {
			blendBytes.Best(bytes, src, alphas)
			return
		}
		for i, v := range src {
			alpha := int32(alphas[i])
			bytes[i*step] = uint8(divide255(int32(bytes[i*step])*(255-alpha) + int32(v)*alpha))
		}
		return
	}
	for i, v := range src {
		alpha := uint32(alphas[i])
		dst[i*step] = T((uint32(dst[i*step])*(1023-alpha) + uint32(v)*alpha) / 1023)
	}
}

// blendBytes is the function that blends a row of bytes.
var blendBytes = kernel.New(blendBytesPlain)

// blendBytesPlain blends a row of bytes.
//
// Parameters:
//   - dst: the values of the main picture.
//   - src, alphas: the values and the opacity. All lengths must be equal.
func blendBytesPlain(dst, src, alphas []uint8) {
	src, alphas = src[:len(dst)], alphas[:len(dst)]
	for i, old := range dst {
		alpha := int32(alphas[i])
		dst[i] = uint8(divide255(int32(old)*(255-alpha) + int32(src[i])*alpha))
	}
}

// compositeAlpha adds the alpha of the second picture to the alpha of the main picture.
//
// Parameters:
//   - b: the pictures.
func compositeAlpha[T uint8 | uint16](b *blender) {
	limit := int32(1)<<b.main.PixelFormat.Descriptor().Component[0].Depth - 1
	left, right, top, bottom := b.area(0, 0)
	if left >= right {
		return
	}
	for row := top; row < bottom; row++ {
		dst := avutil.View[T](b.main.Data[3][(b.y+row)*b.main.Linesize[3]:])[b.x+left : b.x+right]
		src := avutil.View[T](b.second.Data[3][row*b.second.Linesize[3]:])[left:right]
		for i, v := range src {
			own, old := int32(v), int32(dst[i])
			alpha := own
			if b.mainStraight && alpha != 0 && alpha != limit {
				alpha = straightAlpha(alpha, int32(uint8(old)))
			}
			switch {
			case alpha == limit:
				dst[i] = v
			case alpha > 0 && limit > 255:
				dst[i] = T(old + (limit-old)*own/limit)
			case alpha > 0:
				dst[i] = T(old + divide255((limit-old)*own))
			}
		}
	}
}
