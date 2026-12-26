// The rotation of a picture by a small angle.
// Copyright (c) 2010 Georg Martius <georg.martius@web.de>
// Copyright (c) 2010 Daniel G. Taylor <dan@programmer-art.org>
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

// Ported to Go from libavfilter/transform.c in FFmpeg 9.1.

package picture

import (
	"github.com/ffmpeg-go/ffmpeg/internal/libm"
	"github.com/ffmpeg-go/ffmpeg/internal/pixels"
)

// turnEdge selects the pixels for the positions out of the picture. The numbers are the numbers of FFmpeg.
type turnEdge int

// These are the modes.
const (
	turnEdgeBlank    turnEdge = iota // Use the value 0.
	turnEdgeOriginal                 // Use the pixel of the input at the same position.
	turnEdgeClamp                    // Repeat the last pixel.
	turnEdgeMirror                   // Continue with a mirror picture.
)

// cornerTurn moves a picture and turns it around its top left corner.
type cornerTurn struct {
	x, y         float32 // The movement.
	sine, cosine float32
}

// newCornerTurn returns a rotation.
//
// Parameters:
//   - x, y: the movement.
//   - angle: the angle.
func newCornerTurn(x, y, angle float32) cornerTurn {
	return cornerTurn{x, y, float32(libm.Sin(float64(angle))), float32(libm.Cos(float64(angle)))}
}

// row calculates one row of the new picture.
//
// Parameters:
//   - dst: receives the row.
//   - src: the plane.
//   - y: the index of the row.
//   - edge: selects the pixels out of the picture.
func (r cornerTurn) row(dst []uint8, src pixels.RowSet, y int, edge turnEdge) {
	startX, startY := float32(float32(y)*-r.sine), float32(float32(y)*r.cosine)
	lastX, lastY := src.Width-1, src.Height-1
	for x := range dst {
		fromX := float32(float32(x)*r.cosine) + startX + r.x
		fromY := float32(float32(x)*r.sine) + startY + r.y
		outside := uint8(0)
		switch edge {
		case turnEdgeMirror: // This mode uses the nearest pixel, as in FFmpeg.
			dst[x] = src.Data[reflectIndex(int(fromY), lastY)*src.Stride+reflectIndex(int(fromX), lastX)]
			continue
		case turnEdgeOriginal:
			outside = src.Data[y*src.Stride+x]
		case turnEdgeClamp:
			fromX, fromY = min(max(fromX, 0), float32(lastX)), min(max(fromY, 0), float32(lastY))
			outside = src.Data[int(fromY)*src.Stride+int(fromX)]
		}
		dst[x] = pixelBetween(src, fromX, fromY, outside)
	}
}

// pixelBetween returns the value at a position between four pixels.
//
// Parameters:
//   - src: the plane.
//   - x, y: the position.
//   - outside: the value of the pixels out of the picture.
func pixelBetween(src pixels.RowSet, x, y float32, outside uint8) uint8 {
	if x < -1 || x > float32(src.Width) || y < -1 || y > float32(src.Height) {
		return outside
	}
	left, top := int(x), int(y) // The conversion rounds to zero.
	value := func(x, y int) float32 {
		if x < 0 || y < 0 || x >= src.Width || y >= src.Height {
			return float32(outside)
		}
		return float32(src.Data[y*src.Stride+x])
	}
	partX, partY := x-float32(left), y-float32(top)
	restX, restY := float32(left+1)-x, float32(top+1)-y
	sum := float32(float32(value(left+1, top+1)*partX)*partY) + float32(value(left+1, top)*float32(partX*restY))
	sum += float32(float32(value(left, top+1)*restX) * partY)
	sum += float32(value(left, top) * float32(restX*restY))
	return uint8(int32(sum))
}
