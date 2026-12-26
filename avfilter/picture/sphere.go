// projections of a sphere on a picture
// Copyright (c) 2015-2021 Facebook, Inc.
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

// Ported to Go from libavfilter/vf_ssim360.c in FFmpeg 9.1.

package picture

import (
	"errors"
	"math"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/libm"
	"github.com/avsuite-go/ffmpeg/internal/pixels"
)

// These are the projections of a sphere on a picture.
const (
	projectionCube32      = iota // The faces of a cube in two rows.
	projectionCube23             // The faces of a cube in three rows. The cube is turned.
	projectionBarrel             // A cylinder and two circles.
	projectionSplitBarrel        // A cylinder in two parts and four half circles.
	projectionEquirect           // The axes are the longitude and the latitude.
)

// These are the layouts of the pictures for the two eyes.
const (
	stereoVertical = iota
	stereoHorizontal
	stereoNone
)

// These numbers have the precision of the C code.
const (
	pi               = float32(math.Pi)
	halfPi           = float32(math.Pi / 2)
	quarterPi        = float32(math.Pi / 4)
	root2            = float32(math.Sqrt2)
	sphereExpansion  = float32(1.01) // The faces are larger by this factor, thus the pixels at the edges have neighbors.
	barrelLongitudes = sphereExpansion * 2 * pi
	barrelLatitudes  = sphereExpansion * halfPi
	third            = float32(1) / 3
	twoThirds        = float32(2) / 3
)

// sphereView describes a spherical video.
type sphereView struct {
	projection int
	stereo     int
	expansion  float32
}

// wrapAngle returns the same angle in the range from -pi to pi.
//
// Parameters:
//   - angle: the angle.
func wrapAngle(angle float32) float32 {
	turns := int(angle / (2 * pi))
	if angle < 0 {
		turns--
	}
	angle -= float32(2 * pi * float32(turns))
	angle -= float32(2 * pi * float32(int(angle/pi)))
	return min(pi, max(-pi, angle))
}

// project returns the position of a direction in the picture. The coordinates are from 0 to 1.
//
// Parameters:
//   - latitude, longitude: the direction.
func (v *sphereView) project(latitude, longitude float32) (x, y float32) {
	switch v.projection {
	case projectionCube23:
		return projectCube23(latitude, longitude, v.expansion)
	case projectionCube32:
		return projectCube32(latitude, longitude)
	case projectionBarrel:
		return projectBarrel(latitude, longitude)
	case projectionSplitBarrel:
		return projectSplitBarrel(latitude, longitude, v.expansion)
	}
	return .5 + longitude/(2*pi), .5 - latitude/pi
}

// resolution returns the largest angle between two pixels at the equator.
//
// Parameters:
//   - width, height: the size of the picture for one eye.
func (v *sphereView) resolution(width, height int) float32 {
	w, h := float32(width), float32(height)
	switch v.projection {
	case projectionCube23:
		return v.expansion / (float32(root2*w) / 4)
	case projectionCube32:
		return sphereExpansion / (w / 6)
	case projectionBarrel:
		return max(barrelLongitudes/float32(.8*w), barrelLatitudes/h)
	case projectionSplitBarrel:
		return max(float32(v.expansion*pi)/float32(twoThirds*w), float32(v.expansion*halfPi)/(h/2))
	}
	return max(2*pi/w, pi/h)
}

// projectOnDisk returns the position of a direction near a pole in a circle with the radius 1.
//
// Parameters:
//   - latitude: the distance to the equator.
//   - longitude: the angle.
//   - expansion: the factor for the size.
func projectOnDisk(latitude, longitude, expansion float32) (x, y float32) {
	radius := libm.Cos32(latitude) / float32(libm.Sin32(latitude)*expansion)
	return float32(radius * libm.Sin32(longitude)), float32(radius * libm.Cos32(longitude))
}

// projectBarrel is the projection on a cylinder with two circles at its right side.
//
// Parameters: refer to [sphereView.project].
func projectBarrel(latitude, longitude float32) (x, y float32) {
	size := max(latitude, -latitude)
	if size <= quarterPi {
		return float32(.8 * (.5 + longitude/barrelLongitudes)), .5 - latitude/barrelLatitudes
	}
	x, y = projectOnDisk(size, longitude, sphereExpansion)
	top := float32(.25)
	if latitude < 0 {
		y, top = -y, .75
	}
	return .8 + float32(.1*(1+x)), top + float32(.25*y)
}

// projectSplitBarrel is the projection on a cylinder in two parts. The front is above the back.
//
// Parameters:
//   - latitude, longitude: refer to [sphereView.project].
//   - expansion: the factor for the size.
func projectSplitBarrel(latitude, longitude, expansion float32) (x, y float32) {
	size := max(latitude, -latitude)
	turn := longitude/pi + .5 // The front is from 0 to 1, and the back is from 1 to 2.
	if turn < 0 {
		turn += 2
	}
	back := float32(0)
	if turn >= 1 {
		back = 1
	}
	if size <= quarterPi {
		return float32(twoThirds * (.5 + (turn-back-.5)/expansion)), .25 + float32(.5*back) - latitude/float32(pi*expansion)
	}
	x, y = projectOnDisk(size, longitude, expansion)
	top := float32(.25)
	if back == 1 {
		x, top = -x, .75
		if y >= 0 {
			y = 1 - y
		} else {
			y = -1 - y
		}
	}
	if latitude < 0 {
		y = -y
	}
	return twoThirds + float32(float32(.5)/3*(1+x)), top + float32(.25*y)/expansion
}

// These are the faces of a cube.
const (
	faceRight = iota
	faceLeft
	faceTop
	faceBottom
	faceFront
	faceBack
)

// cubeFace returns the face of a cube in a direction and the position on the face, from -1 to 1.
//
// Parameters:
//   - x, y, z: the direction. The axes go to the right, to the top and to the front.
func cubeFace(x, y, z float32) (face int, column, row float32) {
	const limit = .577 // A component below this value is not the largest one.
	inside := func(a, b float32) bool { return max(a, -a) <= 1 && max(b, -b) <= 1 }
	if size := max(y, -y); size > limit {
		if a, b := x/size, z/y; inside(a, b) {
			if y > 0 {
				return faceTop, a, b
			}
			return faceBottom, a, b
		}
	}
	if size := max(x, -x); size > limit {
		if a, b := -z/x, y/size; inside(a, b) {
			if x > 0 {
				return faceRight, a, -b
			}
			return faceLeft, a, -b
		}
	}
	face = faceBack
	if z > 0 {
		face = faceFront
	}
	return face, x / z, -y / max(z, -z)
}

// direction returns the vector for a latitude and a longitude.
//
// Parameters:
//   - latitude, longitude: the angles.
func direction(latitude, longitude float32) (x, y, z float32) {
	length := libm.Cos32(latitude)
	return float32(length * libm.Sin32(longitude)), libm.Sin32(latitude), float32(length * libm.Cos32(longitude))
}

// projectCube32 is the projection on a cube. The first row has the faces right, left and top.
//
// Parameters: refer to [sphereView.project].
func projectCube32(latitude, longitude float32) (x, y float32) {
	face, column, row := cubeFace(direction(latitude, longitude))
	return float32(third*float32(face%3)) + (column/sphereExpansion+1)/6, float32(.5*float32(face/3)) + float32((row/sphereExpansion+1)/4)
}

// projectCube23 is the projection on a cube that is turned by 45 degrees around two axes.
//
// Parameters: refer to [projectSplitBarrel].
func projectCube23(latitude, longitude, expansion float32) (x, y float32) {
	a, b, c := direction(latitude, longitude+quarterPi)
	face, column, row := cubeFace(a, (b+c)/root2, (c-b)/root2)
	switch face {
	case faceTop, faceBottom:
		column, row = -column, -row
	case faceLeft, faceFront, faceRight:
		column, row = -row, column
	}
	position := [...]int{faceLeft: 0, faceTop: 1, faceFront: 2, faceBack: 3, faceRight: 4, faceBottom: 5}[face]
	return float32(.5*float32(position&1)) + float32((column/expansion+1)/4), float32(third*float32(position>>1)) + (row/expansion+1)/6
}

// sphereSample calculates a value between four pixels.
type sphereSample struct {
	first, right, below int32    // The index of the first pixel, and the distances to its neighbors.
	factors             [4]int32 // The factors for the pixels, multiplied by 65536.
}

// sphereTape has the pixels on a tape around the sphere. The tape is 8 pixels wide.
type sphereTape struct {
	length     int
	resolution float32
	samples    [2][]sphereSample // The samples of the main frame and of the reference frame.
}

// newSphereTapes returns a tape for each eye.
//
// Parameters:
//   - views: the descriptions of the main video and of the reference video.
//   - main, reference: the frames.
//   - plane: the index of the plane.
func newSphereTapes(views *[2]sphereView, main, reference *avutil.Frame, plane int) ([]sphereTape, error) {
	eyes := 2
	var width, height, stride [2]int
	for i, frame := range []*avutil.Frame{main, reference} {
		width[i], height[i] = pixels.PlaneSize(frame, plane)
		stride[i] = frame.Linesize[plane] / frame.PixelFormat.Descriptor().Component[plane].Step
		switch views[i].stereo {
		case stereoVertical:
			height[i] /= 2
		case stereoHorizontal:
			width[i] /= 2
		default:
			eyes = 1
		}
	}
	resolution := views[1].resolution(width[1], height[1])
	scale := halfPi / float32(resolution*resolution)
	start := float32(scale * libm.Sin32(-halfPi+float32(4*resolution)))
	span := float32(scale*libm.Sin32(halfPi-float32(3*resolution))) - start
	blocks := (span + 2) / 4
	if !(blocks >= 2) || blocks > math.MaxInt32/64 {
		return nil, errors.New("the size of the spherical video is not possible")
	}
	tapes := make([]sphereTape, eyes)
	for eye := range tapes {
		t := sphereTape{length: 4 * int(blocks), resolution: resolution}
		var left, top [2]int // The position of the picture for the eye.
		for i, view := range views {
			t.samples[i] = make([]sphereSample, 8*t.length)
			switch view.stereo {
			case stereoVertical:
				top[i] = eye * height[i]
			case stereoHorizontal:
				left[i] = eye * width[i]
			}
		}
		for y := range t.length {
			middle := libm.Asin32((start + float32(span*(float32(y)/(float32(t.length)-1)))) / scale)
			longitude := wrapAngle(float32(middle*halfPi) / resolution)
			for x := range 8 {
				latitude := middle + float32(resolution*(3-float32(x)))
				for i := range views {
					u, v := views[i].project(latitude, longitude)
					t.samples[i][8*y+x] = newSphereSample(pixelPosition(u, width[i], left[i]), pixelPosition(v, height[i], top[i]), stride[i])
				}
			}
		}
		tapes[eye] = t
	}
	return tapes, nil
}

// pixelPosition converts a coordinate from 0 to 1 to a position in pixels.
//
// Parameters:
//   - x: the coordinate.
//   - size: the number of pixels.
//   - offset: the position of the first pixel.
func pixelPosition(x float32, size, offset int) float32 {
	last := float32(size - 1)
	return min(max(float32(x*last), 0), last) + float32(offset)
}

// newSphereSample returns the sample for a position.
//
// Parameters:
//   - x, y: the position in pixels.
//   - stride: the distance between two rows.
func newSphereSample(x, y float32, stride int) sphereSample {
	column, row := int(x), int(y)
	x, y = x-float32(column), y-float32(row)
	s := sphereSample{first: int32(row*stride + column)}
	const least = 1e-6
	if float64(x) > least {
		s.right = 1
	}
	if float64(y) > least {
		s.below = int32(stride)
	}
	const scale = 65536
	left, above := 1-x, 1-y
	s.factors = [4]int32{
		int32(float32(float32(left*above) * scale)), int32(float32(float32(x*above) * scale)),
		int32(float32(float32(left*y) * scale)), int32(float32(float32(x*y) * scale)),
	}
	return s
}

// sampleBlock calculates the values of 32 samples.
//
// Parameters:
//   - out: the function writes the values here.
//   - data: the plane.
//   - samples: the samples.
func sampleBlock[T uint8 | uint16](out *[32]int, data []T, samples *[32]sphereSample) {
	for i := range samples {
		s := &samples[i]
		above, below := int(s.first), int(s.first+s.below)
		right := int(s.right)
		sum := int(s.factors[0])*int(data[above]) + int(s.factors[1])*int(data[above+right]) +
			int(s.factors[2])*int(data[below]) + int(s.factors[3])*int(data[below+right])
		out[i] = (sum + 1<<15) >> 16
	}
}

// sampleTape returns the sums for a block with 8x4 pixels of the tape.
//
// Parameters:
//   - tape: the tape.
//   - main, reference: the frames.
//   - plane: the index of the plane.
//   - y: the position of the block.
func sampleTape[T uint8 | uint16](tape *sphereTape, main, reference *avutil.Frame, plane, y int) (sums blockSums) {
	var first, second [32]int
	sampleBlock(&first, avutil.View[T](main.Data[plane]), (*[32]sphereSample)(tape.samples[0][32*y:]))
	sampleBlock(&second, avutil.View[T](reference.Data[plane]), (*[32]sphereSample)(tape.samples[1][32*y:]))
	for i, v := range first {
		w := second[i]
		sums.first += v
		sums.second += w
		sums.squares += v*v + w*w
		sums.products += v * w
	}
	return sums
}

// sphereDensity has the area on the sphere for each pixel of a picture.
type sphereDensity struct {
	width, height int
	values        []float64
}

// newSphereDensity calculates the areas.
//
// Parameters:
//   - view: the description of the video.
//   - width, height: the size of the picture.
func newSphereDensity(view *sphereView, width, height int) sphereDensity {
	d := sphereDensity{width, height, make([]float64, width*height)}
	w, h := width, height // The size for one eye.
	switch view.stereo {
	case stereoVertical:
		h /= 2
	case stereoHorizontal:
		w /= 2
	}
	switch view.projection {
	case projectionEquirect:
		for y := range h {
			v := libm.Cos(float64(((.5+float64(y))/float64(h) - .5) * math.Pi))
			for x := range w {
				d.values[y*width+x] = v
			}
		}
	case projectionCube32:
		d.addCube(w, h, 3, 2, float64(sphereExpansion*sphereExpansion))
	case projectionCube23:
		d.addCube(w, h, 2, 3, float64(view.expansion*view.expansion))
	case projectionBarrel:
		d.addBarrel(w, h)
	}
	for y := range h {
		line := d.values[y*width:][:width]
		switch view.stereo {
		case stereoVertical:
			copy(d.values[(y+h)*width:], line)
		case stereoHorizontal:
			copy(line[w:], line[:w])
		}
	}
	return d
}

// addCube calculates the areas for the faces of a cube.
//
// Parameters:
//   - width, height: the size of the picture for one eye.
//   - columns, rows: the number of faces.
//   - expansion: the square of the factor for the size of the faces.
func (d *sphereDensity) addCube(width, height, columns, rows int, expansion float64) {
	halfWidth, halfHeight := width/(2*columns), height/(2*rows)
	for y := range halfHeight {
		for x := range halfWidth {
			a, b := .5+float64(y), .5+float64(x)
			h, w := float64(height/rows), float64(width/columns)
			distance := float64(a/h*a)/h + float64(b/w*b)/w
			distance /= expansion
			v := libm.Pow(.25/(distance+.25), 1.5)
			for face := range columns * rows {
				centerX, centerY := halfWidth+face%columns*width/columns, halfHeight+face/columns*height/rows
				above, below := (centerY-1-y)*d.width+centerX, (centerY+y)*d.width+centerX
				d.values[above-1-x], d.values[above+x], d.values[below-1-x], d.values[below+x] = v, v, v, v
			}
		}
	}
}

// addBarrel calculates the areas for a cylinder with two circles at its right side.
//
// Parameters:
//   - width, height: the size of the picture for one eye.
func (d *sphereDensity) addBarrel(width, height int) {
	const expansion = float64(sphereExpansion)
	w, h := float64(width), float64(height)
	side := width * 4 / 5
	for y := range height {
		line := d.values[y*d.width:][:width]
		v := libm.Cos(float64(float64(((.5+float64(y))/h-.5)*expansion) * (math.Pi / 2)))
		for x := range side {
			line[x] = float64(float64(v*v) * v)
		}
		center := .25
		if y >= height/2 {
			center = .75
		}
		dy := float64(expansion*(.5+float64(y)-float64(h*center))) / float64(h*.25)
		for x := side; x < width; x++ {
			dx := float64(expansion*(.5+float64(x)-float64(w*.90))) / float64(w*.10)
			if distance := float64(dy*dy) + float64(dx*dx); distance <= 1 {
				line[x] = libm.Pow(1/(distance+1), 1.5)
			}
		}
	}
}

// blocks returns the area for each block of a plane.
//
// Parameters:
//   - columns, rows: the number of blocks.
func (d *sphereDensity) blocks(columns, rows int) []float64 {
	weights := make([]float64, 0, max(columns, 0)*max(rows, 0))
	for y := range rows {
		row := d.values[int(float64(float64(y+1)/float64(rows+1)*float64(d.height)))*d.width:]
		for x := range columns {
			weights = append(weights, row[int(float64((.5+float64(x))/float64(columns)*float64(d.width)))])
		}
	}
	return weights
}
