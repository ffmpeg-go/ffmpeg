// projections of a sphere on a picture for the filter v360
// Copyright (c) 2019 Eugene Lyapustin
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

// Ported to Go from libavfilter/vf_v360.c in FFmpeg 9.1.

package picture

import (
	"fmt"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/internal/libm"
)

// vector is a direction in space. The axes go to the right, to the bottom and to the front.
type vector [3]float32

// normalize returns the vector with the length 1.
func (v vector) normalize() vector {
	length := float32(math.Sqrt(float64(float32(v[0]*v[0]) + float32(v[1]*v[1]) + float32(v[2]*v[2]))))
	return vector{v[0] / length, v[1] / length, v[2] / length}
}

// planePosition is a position in a plane of a picture.
type planePosition struct {
	x, y    float32
	area    planeArea
	outside outsideRule
	visible bool // The picture shows the direction.
	empty   bool // The first pixel of the plane replaces all pixels.
}

// planeArea is the part of a plane that contains the pixels near a position. The coordinates of the position start at its corner.
type planeArea struct{ left, top, width, height int }

// outsideRule tells which pixel replaces a pixel outside the area.
type outsideRule int

const (
	nearestInside   outsideRule = iota // The nearest pixel of the area.
	mirroredInside                     // A pixel from the opposite side of the picture.
	oppositeInside                     // A pixel from the opposite side of the sphere.
	otherFaceInside                    // A pixel from another face of the cube.
)

// projection is a method to show a sphere in a picture.
type projection struct {
	names                string // With spaces between them.
	minWidth, minHeight  int    // The smallest size of a plane.
	columns, rows        int    // The number of the faces of a cube, or 0.
	horizontal, vertical ratio  // The size of the picture as a part of the size of an equirectangular picture.
	fieldX, fieldY       float32
	spanX, spanY         func(angle float32) float32 // These functions convert a field of view to the scale of the coordinates, or are nil.
	fields               func(diagonal, width, height float32) (x, y float32)

	// toSphere returns the direction for a pixel. visible is false if the pixel is not a part of the sphere.
	toSphere func(s *sphereSide, x, y, width, height int) (v vector, visible bool)
	// fromSphere returns the position for a direction. It is nil if the projection is only for the output.
	fromSphere func(s *sphereSide, v vector, width, height int) planePosition
}

// ratio is a quotient. A zero has the meaning 1.
type ratio struct{ part, whole float32 }

// toWhole returns the size of the equirectangular picture for the size of a picture.
//
// Parameters:
//   - size: the size.
func (r ratio) toWhole(size float32) float32 { return size / max(r.part, 1) * max(r.whole, 1) }

// fromWhole is the inverse function of toWhole.
//
// Parameters:
//   - size: the size of the equirectangular picture.
func (r ratio) fromWhole(size float32) float32 { return size / max(r.whole, 1) * max(r.part, 1) }

// sphereSide has the options for the input or the output.
type sphereSide struct {
	*projection
	fieldX, fieldY float32 // The field of view in degrees.
	scaleX, scaleY float32
	margin         float32 // The size of the unused border of a face, as a part of the face.
	pixels         int     // The size of this border in pixels, or 0.
	cube           cubeLayout
}

// setFields sets the field of view.
//
// Parameters:
//   - diagonal: the diagonal field of view, or 0.
//   - width, height: the size of the picture.
func (s *sphereSide) setFields(diagonal, width, height float32) {
	if s.fieldX == 0 {
		s.fieldX = s.projection.fieldX
	}
	if s.fieldY == 0 {
		s.fieldY = s.projection.fieldY
	}
	if diagonal > 0 {
		fields := flatFields
		if s.fields != nil {
			fields = s.fields
		}
		s.fieldX, s.fieldY = fields(diagonal, width, height)
	}
	if s.spanX != nil {
		s.scaleX, s.scaleY = s.spanX(s.fieldX), s.spanY(s.fieldY)
	}
}

// used returns the part of a face that contains the picture.
//
// Parameters:
//   - size: the size of the face.
func (s *sphereSide) used(size float32) float32 {
	if s.pixels > 0 {
		return 1 - float32(s.pixels)/size
	}
	return 1 - s.margin
}

// centered converts the index of a pixel to a coordinate from -1 to 1.
//
// Parameters:
//   - x: the index.
//   - size: the number of pixels.
func centered(x int, size float32) float32 { return (float32(2*float32(x))+1)/size - 1 }

// uncentered converts a coordinate from -1 to 1 to a position in pixels.
//
// Parameters:
//   - x: the coordinate.
//   - size: the number of pixels.
func uncentered(x, size float32) float32 { return float32((float32(.5*x) + .5) * (size - 1)) }

// turnTo returns the direction for a longitude and a latitude.
//
// Parameters:
//   - longitude, latitude: the angles.
func turnTo(longitude, latitude float32) vector {
	length := libm.Cos32(latitude)
	return vector{float32(length * libm.Sin32(longitude)), libm.Sin32(latitude), float32(length * libm.Cos32(longitude))}
}

// longitude returns the angle of the direction around the vertical axis.
func (v vector) longitude() float32 { return libm.Atan232(v[0], v[2]) }

// radians returns a function that multiplies an angle by a part of a circle.
//
// Parameters:
//   - divisor: the angle in degrees for the result pi.
func radians(divisor float64) func(angle float32) float32 {
	return func(angle float32) float32 { return float32(float64(float64(angle)*math.Pi) / divisor) }
}

// divided returns a function that divides an angle.
//
// Parameters:
//   - divisor: the divisor.
func divided(divisor float32) func(angle float32) float32 {
	return func(angle float32) float32 { return angle / divisor }
}

// functionOf returns a function that limits an angle, converts it to radians and calculates another function.
//
// Parameters:
//   - f: the function.
//   - limit: the maximum angle in degrees.
//   - divisor: the angle in degrees for pi.
func functionOf(f func(float32) float32, limit float32, divisor float64) func(angle float32) float32 {
	convert := radians(divisor)
	return func(angle float32) float32 { return f(convert(min(angle, limit))) }
}

// inside returns the position in a picture that shows only a part of the sphere.
//
// Parameters:
//   - x, y: the position in pixels.
//   - width, height: the size of the plane.
//   - visible: false if the direction is not in front of the picture.
func inside(x, y float32, width, height int, visible bool) planePosition {
	p := planePosition{x: x, y: y, area: planeArea{width: width, height: height}}
	p.visible = visible && x >= 0 && x < float32(width) && y >= 0 && y < float32(height)
	p.empty = !p.visible
	return p
}

// everywhere returns the position in a picture that shows the full sphere.
//
// Parameters: refer to inside.
func everywhere(x, y float32, width, height int) planePosition {
	return planePosition{x: x, y: y, area: planeArea{width: width, height: height}, visible: true}
}

// atCorner returns the position of the first pixel if the picture does not show the direction.
func (p planePosition) atCorner() planePosition {
	if !p.visible {
		p.x, p.y, p.empty = 0, 0, true
	}
	return p
}

// radial returns a projection where the distance to the center depends only on the angle to the front.
//
// Parameters:
//   - p: the names, the limits and the scale.
//   - distance: returns the distance for an angle.
//   - angle: the inverse function. It returns the angle for a distance.
//   - half: hides the back side of the sphere.
func radial(p projection, distance, angle func(float32) float32, half bool) projection {
	p.vertical, p.fieldX, p.fieldY = ratio{2, 1}, 180, 180
	p.toSphere = func(s *sphereSide, x, y, width, height int) (vector, bool) {
		column, row := float32(centered(x, float32(width))*s.scaleX), float32(centered(y, float32(height))*s.scaleY)
		length := libm.Hypot32(column, row)
		theta := angle(length)
		if half {
			if front := libm.Cos32(theta); front > 0 {
				return vector{column, row, front}, true
			}
			return vector{0, 0, 1}, false
		}
		if !(length > 0) {
			return vector{0, 0, 1}, true
		}
		sine := libm.Sin32(theta)
		return vector{float32(column / length * sine), float32(row / length * sine), libm.Cos32(theta)}, true
	}
	p.fromSphere = func(s *sphereSide, v vector, width, height int) planePosition {
		factor := distance(libm.Acos32(v[2])) / libm.Hypot32(v[0], v[1])
		x, y := float32(v[0]*factor)/s.scaleX, float32(v[1]*factor)/s.scaleY
		return inside(uncentered(x, float32(width)), uncentered(y, float32(height)), width, height, !half || v[2] >= 0).atCorner()
	}
	return p
}

// ofHalf returns a function that calculates another function for one half of an angle.
//
// Parameters:
//   - f: the function.
func ofHalf(f func(float32) float32) func(float32) float32 {
	return func(x float32) float32 { return f(float32(x * .5)) }
}

// twice returns a function that multiplies the result of another function by two.
//
// Parameters:
//   - f: the function.
func twice(f func(float32) float32) func(float32) float32 {
	return func(x float32) float32 { return float32(f(x) * 2) }
}

// projections has all projections. The index is the number of the options input and output.
var projections = [...]projection{
	{
		names: "e equirect", fieldX: 360, fieldY: 180, spanX: radians(360), spanY: radians(360),
		toSphere: func(s *sphereSide, x, y, width, height int) (vector, bool) {
			return turnTo(float32(centered(x, float32(width))*s.scaleX), float32(centered(y, float32(height))*s.scaleY)), true
		},
		fromSphere: func(s *sphereSide, v vector, width, height int) planePosition {
			p := inside(uncentered(v.longitude()/s.scaleX, float32(width)), uncentered(libm.Asin32(v[1])/s.scaleY, float32(height)), width, height, true)
			p.outside, p.empty = oppositeInside, false
			return p
		},
		fields: func(diagonal, _, _ float32) (x, y float32) { return diagonal, float32(diagonal * .5) },
	},
	cubeProjection("c3x2", 3, 2, ratio{3, 4}, ratio{}),
	cubeProjection("c6x1", 6, 1, ratio{3, 2}, ratio{1, 2}),
	{names: "eac", minWidth: 5, minHeight: 9, vertical: ratio{9, 8}, toSphere: equiAngularToSphere, fromSphere: sphereToEquiAngular},
	{
		names: "flat rectilinear gnomonic", fieldX: 90, fieldY: 45,
		spanX: functionOf(libm.Tan32, 360, 360), spanY: functionOf(libm.Tan32, 360, 360),
		toSphere: func(s *sphereSide, x, y, width, height int) (vector, bool) {
			return vector{float32(s.scaleX * centered(x, float32(width))), float32(s.scaleY * centered(y, float32(height))), 1}, true
		},
		fromSphere: sphereToFlat,
	},
	{
		names: "dfisheye", minWidth: 2, fieldX: 180, fieldY: 180, spanX: divided(180), spanY: divided(180),
		toSphere: dualFisheyeToSphere, fromSphere: sphereToDualFisheye,
		fields: func(diagonal, width, height float32) (x, y float32) {
			length := libm.Hypot32(float32(width*.5), height)
			return float32(float32(.5*width) / length * diagonal), float32(height / length * diagonal)
		},
	},
	{names: "barrel fb", minWidth: 5, minHeight: 2, horizontal: ratio{5, 4}, toSphere: barrelToSphere, fromSphere: sphereToBarrel},
	cubeProjection("c1x6", 1, 6, ratio{1, 4}, ratio{3, 1}),
	radial(projection{
		names: "sg", spanX: functionOf(libm.Tan32, 359, 720), spanY: functionOf(libm.Tan32, 359, 720),
		fields: func(diagonal, width, height float32) (x, y float32) {
			length := float32(.5*libm.Hypot32(width, height)) / functionOf(libm.Tan32, 360, 720)(diagonal)
			return toDegrees(float32(2 * libm.Atan232(float32(width*.5), length))), toDegrees(float32(2 * libm.Atan232(float32(height*.5), length)))
		},
	}, ofHalf(libm.Tan32), twice(libm.Atan32), false),
	{names: "mercator", vertical: ratio{2, 1}, toSphere: mercatorToSphere, fromSphere: sphereToMercator},
	{names: "ball", vertical: ratio{2, 1}, toSphere: ballToSphere, fromSphere: sphereToBall},
	{names: "hammer", toSphere: hammerToSphere, fromSphere: sphereToHammer},
	{names: "sinusoidal", toSphere: sinusoidalToSphere, fromSphere: sphereToSinusoidal},
	{
		names: "fisheye", horizontal: ratio{1, 2}, fieldX: 180, fieldY: 180, spanX: divided(180), spanY: divided(180),
		toSphere: fisheyeToSphere, fromSphere: sphereToFisheye,
		fields: func(diagonal, width, height float32) (x, y float32) {
			length := libm.Hypot32(width, height)
			return float32(width / length * diagonal), float32(height / length * diagonal)
		},
	},
	{names: "pannini", fieldX: 360, fieldY: 180, toSphere: panniniToSphere, fromSphere: sphereToPannini},
	cylinder("cylindrical", ratio{1, 2}, 90, 45, functionOf(libm.Tan32, 360, 360), libm.Tan32, libm.Atan32),
	{names: "perspective", horizontal: ratio{1, 2}, fieldX: 360, fieldY: 180, toSphere: perspectiveToSphere},
	{names: "tetrahedron", toSphere: tetrahedronToSphere, fromSphere: sphereToTetrahedron},
	{names: "barrelsplit", minWidth: 3, minHeight: 4, horizontal: ratio{3, 4}, toSphere: splitBarrelToSphere, fromSphere: sphereToSplitBarrel},
	{names: "tsp", toSphere: pyramidToSphere, fromSphere: sphereToPyramid},
	{
		names: "hequirect he", horizontal: ratio{1, 2},
		toSphere: func(_ *sphereSide, x, y, width, height int) (vector, bool) {
			quarter := radians(2)
			return turnTo(quarter(centered(x, float32(width))), quarter(centered(y, float32(height)))), true
		},
		fromSphere: func(_ *sphereSide, v vector, width, height int) planePosition {
			x, y := float32(float64(v.longitude())/(math.Pi/2)), float32(float64(libm.Asin32(v[1]))/(math.Pi/2))
			p := everywhere(uncentered(x, float32(width)), uncentered(y, float32(height)), width, height)
			p.visible = float64(max(x, -x)) <= math.Pi/2
			return p
		},
	},
	radial(projection{
		names: "equisolid", spanX: functionOf(libm.Sin32, 360, 720), spanY: functionOf(libm.Sin32, 360, 720),
		fields: func(diagonal, width, height float32) (x, y float32) {
			length := float32(.5*libm.Hypot32(width, height)) / functionOf(libm.Sin32, 360, 720)(diagonal)
			return toDegrees(float32(2 * libm.Asin32(float32(width*.5)/length))), toDegrees(float32(2 * libm.Asin32(float32(height*.5)/length)))
		},
	}, ofHalf(libm.Sin32), twice(libm.Asin32), false),
	radial(projection{
		names: "og", spanX: functionOf(libm.Sin32, 180, 360), spanY: functionOf(libm.Sin32, 180, 360),
		fields: func(diagonal, width, height float32) (x, y float32) {
			factor := functionOf(libm.Sin32, 360, 360)(diagonal) / float32(.5*libm.Hypot32(width, height))
			x, y = toDegrees(libm.Asin32(float32(float32(width*.5)*factor))), toDegrees(libm.Asin32(float32(float32(height*.5)*factor)))
			if diagonal > 180 {
				return 180 - x, 180 - y
			}
			return x, y
		},
	}, libm.Sin32, libm.Asin32, true),
	{names: "octahedron", vertical: ratio{2, 1}, toSphere: octahedronToSphere, fromSphere: sphereToOctahedron},
	cylinder("cylindricalea", ratio{}, 360, 180, divided(180), libm.Sin32, libm.Asin32),
}

// flatProjection is the index of the usual projection of a camera.
const flatProjection = 4

// toDegrees converts one half of an angle in radians to the full angle in degrees.
//
// Parameters:
//   - angle: one half of the angle.
func toDegrees(angle float32) float32 { return float32(float64(float32(angle*360)) / math.Pi) }

// flatFields returns the horizontal and the vertical field of view of a flat picture.
//
// Parameters:
//   - diagonal: the diagonal field of view.
//   - width, height: the size of the picture.
func flatFields(diagonal, width, height float32) (x, y float32) {
	tangent, length := functionOf(libm.Tan32, 359, 360)(diagonal), libm.Hypot32(width, height)
	field := func(size float32) float32 {
		angle := toDegrees(libm.Atan232(float32(tangent*size), length))
		if angle < 0 {
			angle += 360
		}
		return angle
	}
	return field(width), field(height)
}

// sphereToFlat implements [projection.fromSphere].
func sphereToFlat(s *sphereSide, v vector, width, height int) planePosition {
	distance := libm.Tan32(libm.Acos32(v[2]))
	if !(max(distance, -distance) < 1e6) {
		distance = libm.Hypot32(float32(width), float32(height))
	}
	factor := float32(1)
	if length := libm.Hypot32(v[0], v[1]); length > 1e-6 {
		factor = distance / length
	}
	if v[2] < 0 {
		return planePosition{}.atCorner()
	}
	x, y := float32(v[0]*factor)/s.scaleX, float32(v[1]*factor)/s.scaleY
	return inside(uncentered(x, float32(width)), uncentered(y, float32(height)), width, height, true)
}

// cylinder returns a projection on a cylinder.
//
// Parameters:
//   - name: the name.
//   - vertical: refer to [projection].
//   - fieldX, fieldY: the usual field of view.
//   - spanY: refer to projection.
//   - height: returns the height on the cylinder for a latitude.
//   - latitude: the inverse function of height.
func cylinder(name string, vertical ratio, fieldX, fieldY float32, spanY, height, latitude func(float32) float32) projection {
	return projection{
		names: name, vertical: vertical, fieldX: fieldX, fieldY: fieldY, spanX: radians(360), spanY: spanY,
		toSphere: func(s *sphereSide, x, y, width, rows int) (vector, bool) {
			return turnTo(float32(s.scaleX*centered(x, float32(width))), latitude(float32(s.scaleY*centered(y, float32(rows))))), true
		},
		fromSphere: func(s *sphereSide, v vector, width, rows int) planePosition {
			theta := libm.Asin32(v[1])
			visible := float64(max(theta, -theta)) <= float64(math.Pi*float64(s.fieldY))/180
			return inside(uncentered(v.longitude()/s.scaleX, float32(width)), uncentered(height(theta)/s.scaleY, float32(rows)), width, rows, visible)
		},
	}
}

// fisheyeToSphere implements [projection.toSphere].
func fisheyeToSphere(s *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := float32(s.scaleX*centered(x, float32(width))), float32(s.scaleY*centered(y, float32(height)))
	angle := libm.Atan232(row, column)
	theta := float32(math.Pi / 2 * float64(1-libm.Hypot32(column, row)))
	length := libm.Cos32(theta)
	return vector{float32(length * libm.Cos32(angle)), float32(length * libm.Sin32(angle)), libm.Sin32(theta)}, true
}

// orOne returns a number, or 1 if the number is not positive.
//
// Parameters:
//   - x: the number.
func orOne(x float32) float32 {
	if x > 0 {
		return x
	}
	return 1
}

// sphereToFisheye implements [projection.fromSphere].
func sphereToFisheye(s *sphereSide, v vector, width, height int) planePosition {
	length := libm.Hypot32(v[0], v[1])
	angle := float32(float64(libm.Atan232(length, v[2])) / math.Pi)
	x, y := float32(v[0]/orOne(length)*angle)/s.scaleX, float32(v[1]/orOne(length)*angle)/s.scaleY
	p := everywhere(uncentered(float32(x*2), float32(width)), uncentered(float32(y*2), float32(height)), width, height)
	p.visible = -.5 < x && x < .5 && -.5 < y && y < .5
	return p.atCorner()
}

// dualFisheyeToSphere implements [projection.toSphere]. The left circle shows the back.
func dualFisheyeToSphere(s *sphereSide, x, y, width, height int) (vector, bool) {
	half, side := float32(float32(width)*.5), float32(-1)
	if float32(x) >= half {
		x, side = int(float32(x)-half), 1
	}
	column, row := float32(s.scaleX*centered(x, half)), float32(s.scaleY*centered(y, float32(height)))
	length := libm.Hypot32(column, row)
	theta := float32(float64(side) * (math.Pi / 2) * float64(1-length))
	cosine := libm.Cos32(theta)
	return vector{float32(cosine*side*column) / orOne(length), float32(cosine*row) / orOne(length), libm.Sin32(theta)}, true
}

// sphereToDualFisheye implements [projection.fromSphere].
func sphereToDualFisheye(s *sphereSide, v vector, width, height int) planePosition {
	half, length := float32(float32(width)*.5), orOne(libm.Hypot32(v[0], v[1]))
	theta := float32(float64(libm.Acos32(max(v[2], -v[2]))) / math.Pi)
	// The scale of the output is for one circle, but this scale is for both circles.
	p := everywhere(uncentered(float32(theta*(v[0]/length))/float32(s.scaleX*.5), half), uncentered(float32(theta*(v[1]/length))/float32(s.scaleY*.5), float32(height)),
		int(half), height)
	if v[2] >= 0 {
		p.area.left = int(ceiling(half))
	} else {
		p.x = half - p.x - 1
	}
	return p
}

// ceiling returns the smallest integer that is not smaller than a number.
//
// Parameters:
//   - x: the number.
func ceiling(x float32) float32 { return float32(math.Ceil(float64(x))) }

// floor returns the largest integer that is not larger than a number.
//
// Parameters:
//   - x: the number.
func floor(x float32) float32 { return float32(math.Floor(float64(x))) }

// mercatorToSphere implements [projection.toSphere].
func mercatorToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	longitude := float32(float64(float64(centered(x, float32(width)))*math.Pi) + math.Pi/2)
	row := float32(float64(centered(y, float32(height))) * math.Pi)
	square := libm.Exp32(float32(2 * row))
	sine, cosine := float32(2*libm.Exp32(row))/(square+1), (square-1)/(square+1)
	return vector{float32(-sine * libm.Cos32(longitude)), cosine, float32(sine * libm.Sin32(longitude))}, true
}

// sphereToMercator implements [projection.fromSphere].
func sphereToMercator(_ *sphereSide, v vector, width, height int) planePosition {
	x := float32(float64(v.longitude()) / math.Pi)
	y := min(max(float32(float64(libm.Log32((1+v[1])/(1-v[1])))/(2*math.Pi)), -1), 1)
	return everywhere(uncentered(x, float32(width)), uncentered(y, float32(height)), width, height)
}

// ballToSphere implements [projection.toSphere]. The projection shows the full sphere as a reflection in a ball.
func ballToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := centered(x, float32(width)), centered(y, float32(height))
	length := libm.Hypot32(column, row)
	if length > 1 {
		return vector{0, 1, 0}, false
	}
	z := float32(float32(2*length) * float32(math.Sqrt(float64(1-float32(length*length)))))
	return vector{float32(z*column) / orOne(length), float32(z*row) / orOne(length), 1 - float32(float32(2*length)*length)}, true
}

// sphereToBall implements [projection.fromSphere].
func sphereToBall(_ *sphereSide, v vector, width, height int) planePosition {
	length := orOne(libm.Hypot32(v[0], v[1]))
	radius := float32(float64(float32(math.Sqrt(float64(1-v[2])))) / math.Sqrt2)
	return everywhere(uncentered(float32(radius*v[0])/length, float32(width)), uncentered(float32(radius*v[1])/length, float32(height)), width, height)
}

// hammerToSphere implements [projection.toSphere].
func hammerToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := centered(x, float32(width)), centered(y, float32(height))
	xx, yy := float32(column*column), float32(row*row)
	z := float32(math.Sqrt(float64(1 - float32(xx*.5) - float32(yy*.5))))
	a, b := float32(float64(math.Sqrt2*float64(column))*float64(z)), float32(float32(2*z)*z)-1
	aa, bb := float32(a*a), float32(b*b)
	w := float32(math.Sqrt(float64(1 - float32(float32(float32(2*yy)*z)*z))))
	return vector{
		float32(float32(float32(w*2)*a)*b) / (aa + bb), float32(float64(math.Sqrt2*float64(row)) * float64(z)), float32(w*(bb-aa)) / (aa + bb),
	}, true
}

// sphereToHammer implements [projection.fromSphere].
func sphereToHammer(_ *sphereSide, v vector, width, height int) planePosition {
	half := float32(v.longitude() * .5)
	cosine := float32(math.Sqrt(float64(1 - float32(v[1]*v[1]))))
	z := float32(math.Sqrt(float64(1 + float32(cosine*libm.Cos32(half)))))
	x, y := float32(cosine*libm.Sin32(half))/z, v[1]/z
	return everywhere(float32((x+1)*float32(width))/2, float32((y+1)*float32(height))/2, width, height)
}

// sinusoidalToSphere implements [projection.toSphere].
func sinusoidalToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	latitude := float32(float64(centered(y, float32(height))) * (math.Pi / 2))
	longitude := float32(float64(float64(centered(x, float32(width)))*math.Pi) / float64(libm.Cos32(latitude)))
	return turnTo(longitude, latitude), true
}

// sphereToSinusoidal implements [projection.fromSphere].
func sphereToSinusoidal(_ *sphereSide, v vector, width, height int) planePosition {
	latitude := libm.Asin32(v[1])
	longitude := float32(v.longitude() * libm.Cos32(latitude))
	return everywhere(uncentered(float32(float64(longitude)/math.Pi), float32(width)), uncentered(float32(float64(latitude)/(math.Pi/2)), float32(height)), width, height)
}

// panniniToSphere implements [projection.toSphere]. The field of view is the distance between the projection center and the axis of the
// cylinder.
func panniniToSphere(s *sphereSide, x, y, width, height int) (vector, bool) {
	column, row, d := centered(x, float32(width)), centered(y, float32(height)), s.fieldX
	k := float32(column*column) / float32((d+1)*(d+1))
	discriminant := float32(float32(float32(k*k)*d)*d) - float32((k+1)*(float32(float32(k*d)*d)-1))
	cosine := (float32(-k*d) + float32(math.Sqrt(float64(discriminant)))) / (k + 1)
	factor := (d + 1) / (d + cosine)
	return turnTo(libm.Atan232(column, float32(factor*cosine)), libm.Atan232(row, factor)), true
}

// sphereToPannini implements [projection.fromSphere].
func sphereToPannini(s *sphereSide, v vector, width, height int) planePosition {
	longitude := v.longitude()
	factor := (s.fieldX + 1) / (s.fieldX + libm.Cos32(longitude))
	x, y := float32(factor*libm.Sin32(longitude)), float32(factor*libm.Tan32(libm.Asin32(v[1])))
	return inside(uncentered(x, float32(width)), uncentered(y, float32(height)), width, height, v[2] >= 0)
}

// perspectiveToSphere implements [projection.toSphere]. The field of view is the distance between the observer and the sphere.
func perspectiveToSphere(s *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := centered(x, float32(width)), centered(y, float32(height))
	length, h := libm.Hypot32(column, row), 1+s.fieldY
	sine := (h - float32(math.Sqrt(float64(1-float32(length*length))))) / (h/length + length/h)
	square := float32(sine * sine)
	if !(square <= 1) {
		return vector{0, 1, 0}, false
	}
	theta, angle := libm.Asin32(float32(math.Sqrt(float64(1-square)))), libm.Atan232(column, row)
	cosine := libm.Cos32(theta)
	return vector{float32(cosine * libm.Sin32(angle)), float32(cosine * libm.Cos32(angle)), libm.Sin32(theta)}, true
}

// tetrahedronToSphere implements [projection.toSphere].
func tetrahedronToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := (float32(x)+.5)/float32(width), (float32(y)+.5)/float32(height)
	side := float32(column*4) - 1
	if column >= .5 {
		side = 3 - float32(column*4)
	}
	depth := 1 - float32(column*2) + row
	depth = 1 - max(depth, -depth)
	return vector{side, 1 - float32(row*2), float32(2*max(depth, -depth)) - 1}, true
}

// sphereToTetrahedron implements [projection.fromSphere].
func sphereToTetrahedron(_ *sphereSide, v vector, width, height int) planePosition {
	largest := max(v[0]+v[1]-v[2], -v[0]-v[1]-v[2], v[0]-v[1]+v[2], -v[0]+v[1]+v[2])
	x, y, z := v[0]/largest, v[1]/largest, -v[2]/largest
	column := .75 - float32(.25*x)
	if x+y >= 0 && y+z >= 0 && -z-x <= 0 || x+y <= 0 && -y+z >= 0 && z-x >= 0 {
		column = float32(.25*x) + .25
	}
	p := everywhere(float32(column*float32(width)), float32((.5-float32(y*.5))*float32(height)), width, height)
	p.outside = mirroredInside
	return p
}

// signOf returns 1 for a positive number and -1 for the other numbers.
//
// Parameters:
//   - x: the number.
func signOf(x float32) float32 {
	if x > 0 {
		return 1
	}
	return -1
}

// foldCorner moves a point between the inner square and the corners of the octahedron.
//
// Parameters:
//   - x, y: the point.
func foldCorner(x, y float32) (float32, float32) {
	return float32((1 - max(y, -y)) * signOf(x)), float32((1 - max(x, -x)) * signOf(y))
}

// octahedronToSphere implements [projection.toSphere].
func octahedronToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := centered(x, float32(width)), centered(y, float32(height))
	depth := 1 - (max(column, -column) + max(row, -row))
	if depth < 0 {
		column, row = foldCorner(column, row)
	}
	return vector{column, row, depth}, true
}

// sphereToOctahedron implements [projection.fromSphere].
func sphereToOctahedron(_ *sphereSide, v vector, width, height int) planePosition {
	sum := max(v[0], -v[0]) + max(v[1], -v[1]) + max(v[2], -v[2])
	x, y := v[0]/sum, v[1]/sum
	if v[2] < 0 {
		x, y = foldCorner(x, y)
	}
	return everywhere(uncentered(x, float32(width)), uncentered(y, float32(height)), width, height)
}

// cubeSide is the direction of a face of a cube.
type cubeSide int

const (
	sideRight cubeSide = iota
	sideLeft
	sideUp
	sideDown
	sideFront
	sideBack
)

// cubeLayout tells where the faces of a cube are in a picture.
type cubeLayout struct {
	faces     [6]int      // The face for each side of the cube.
	sides     [6]cubeSide // The side for each face.
	rotations [6]int      // The rotation of each face, in steps of 90 degrees.
}

// parseCubeLayout reads the options for the layout of a cube.
//
// Parameters:
//   - order: the letters of the sides, one for each face.
//   - rotations: the rotation of each face, from 0 to 3.
func parseCubeLayout(order, rotations string) (c cubeLayout, err error) {
	if len(order) < 6 || len(rotations) < 6 {
		return c, fmt.Errorf("the options for the faces of the cube must have six characters: %q and %q", order, rotations)
	}
	for face := range 6 {
		side, rotation := strings.IndexByte("rludfb", order[face]), int(rotations[face])-'0'
		if side < 0 || rotation < 0 || rotation > 3 {
			return c, fmt.Errorf("the face %d of the cube has an incorrect side or rotation: %q and %q", face, order[face], rotations[face])
		}
		c.faces[side], c.sides[face], c.rotations[face] = face, cubeSide(side), rotation
	}
	return c, nil
}

// rotateFace rotates a position on a face.
//
// Parameters:
//   - x, y: the position. The center of the face is 0.
//   - turns: the number of steps of 90 degrees.
func rotateFace(x, y float32, turns int) (float32, float32) {
	switch turns & 3 {
	case 1:
		return -y, x
	case 2:
		return -x, -y
	case 3:
		return y, -x
	}
	return x, y
}

// direction returns the direction for a position on a face.
//
// Parameters:
//   - face: the index of the face.
//   - x, y: the position.
func (c *cubeLayout) direction(face int, x, y float32) vector {
	x, y = rotateFace(x, y, -c.rotations[face])
	switch c.sides[face] {
	case sideRight:
		return vector{1, y, -x}
	case sideLeft:
		return vector{-1, y, x}
	case sideUp:
		return vector{x, -1, y}
	case sideDown:
		return vector{x, 1, -y}
	case sideFront:
		return vector{x, y, 1}
	}
	return vector{-x, y, -1}
}

// position returns the side of the cube in a direction, and the position on its face.
//
// Parameters:
//   - v: the direction.
func (c *cubeLayout) position(v vector) (side cubeSide, x, y float32) {
	longitude, latitude := v.longitude(), libm.Asin32(v[1])
	turn := float64(longitude)
	switch {
	case turn >= -math.Pi/4 && turn < math.Pi/4:
		side = sideFront
	case turn >= -(math.Pi/2+math.Pi/4) && turn < -math.Pi/4:
		side = sideLeft
		turn += math.Pi / 2
	case turn >= math.Pi/4 && turn < math.Pi/2+math.Pi/4:
		side = sideRight
		turn -= math.Pi / 2
	case turn > 0:
		side = sideBack
		turn -= math.Pi
	default:
		side = sideBack
		turn += math.Pi
	}
	if limit := libm.Atan32(libm.Cos32(float32(turn))); latitude > limit {
		side = sideDown
	} else if latitude < -limit {
		side = sideUp
	}
	switch side {
	case sideRight:
		x, y = -v[2]/v[0], v[1]/v[0]
	case sideLeft:
		x, y = -v[2]/v[0], -v[1]/v[0]
	case sideUp:
		x, y = -v[0]/v[1], -v[2]/v[1]
	case sideDown:
		x, y = v[0]/v[1], -v[2]/v[1]
	case sideFront:
		x, y = v[0]/v[2], v[1]/v[2]
	case sideBack:
		x, y = v[0]/v[2], -v[1]/v[2]
	}
	x, y = rotateFace(x, y, c.rotations[c.faces[side]])
	return side, x, y
}

// adjacentSide is the side of the cube after an edge, and the rotation between the two sides.
type adjacentSide struct {
	side  cubeSide
	turns int
}

// adjacentSides has the sides after the left edge, the right edge, the top edge and the bottom edge of each side.
var adjacentSides = [6][4]adjacentSide{
	sideRight: {{sideFront, 0}, {sideBack, 0}, {sideUp, 3}, {sideDown, 1}},
	sideLeft:  {{sideBack, 0}, {sideFront, 0}, {sideUp, 1}, {sideDown, 3}},
	sideUp:    {{sideLeft, 3}, {sideRight, 1}, {sideBack, 2}, {sideFront, 0}},
	sideDown:  {{sideLeft, 1}, {sideRight, 3}, {sideFront, 0}, {sideBack, 2}},
	sideFront: {{sideLeft, 0}, {sideRight, 0}, {sideUp, 0}, {sideDown, 0}},
	sideBack:  {{sideRight, 0}, {sideLeft, 0}, {sideUp, 2}, {sideDown, 2}},
}

// wrap returns the face and the position for a position that can be outside its face.
//
// Parameters:
//   - side: the side of the cube.
//   - x, y: the position.
func (c *cubeLayout) wrap(side cubeSide, x, y float32) (face int, newX, newY float32) {
	x, y = rotateFace(x, y, -c.rotations[c.faces[side]])
	edge := -1
	outsideX, outsideY := x < -1 || x >= 1, y < -1 || y >= 1
	switch {
	case outsideX && outsideY: // There is no pixel after a corner.
	case x < -1:
		edge, x = 0, x+2
	case x >= 1:
		edge, x = 1, x-2
	case y < -1:
		edge, y = 2, y+2
	case y >= 1:
		edge, y = 3, y-2
	}
	if edge >= 0 {
		next := adjacentSides[side][edge]
		side = next.side
		x, y = rotateFace(x, y, next.turns)
	}
	face = c.faces[side]
	x, y = rotateFace(x, y, c.rotations[face])
	return face, x, y
}

// cubeProjection returns the projection for a cube.
//
// Parameters:
//   - name: the name.
//   - columns, rows: the number of faces.
//   - horizontal, vertical: refer to [projection].
func cubeProjection(name string, columns, rows int, horizontal, vertical ratio) projection {
	return projection{
		names: name, minWidth: columns, minHeight: rows, columns: columns, rows: rows, horizontal: horizontal, vertical: vertical,
		toSphere: func(s *sphereSide, x, y, width, height int) (vector, bool) {
			faceWidth, faceHeight := float32(width)/float32(columns), float32(height)/float32(rows)
			column, row := int(floor(float32(x)/faceWidth)), int(floor(float32(y)/faceHeight))
			area := faceArea(row*columns+column, columns, faceWidth, faceHeight)
			return s.cube.direction(row*columns+column, centered(x-area.left, float32(area.width))/s.used(faceWidth),
				centered(y-area.top, float32(area.height))/s.used(faceHeight)), true
		},
		fromSphere: func(s *sphereSide, v vector, width, height int) planePosition {
			faceWidth, faceHeight := float32(width)/float32(columns), float32(height)/float32(rows)
			side, x, y := s.cube.position(v)
			area := faceArea(s.cube.faces[side], columns, faceWidth, faceHeight)
			x = float32(float32(.5*float32(area.width))*(float32(x*s.used(faceWidth))+1)) - .5
			y = float32(float32(.5*float32(area.height))*(float32(y*s.used(faceHeight))+1)) - .5
			return planePosition{x: x, y: y, area: area, outside: otherFaceInside + outsideRule(side), visible: true}
		},
	}
}

// faceArea returns the area of a face. The sizes of the faces can be different if the size of the plane is not a multiple of their number.
//
// Parameters:
//   - face: the index of the face.
//   - columns: the number of faces in a row.
//   - width, height: the mean size of a face.
func faceArea(face, columns int, width, height float32) planeArea {
	column, row := face%columns, face/columns
	left, top := int(ceiling(float32(width*float32(column)))), int(ceiling(float32(height*float32(row))))
	return planeArea{left, top, int(ceiling(float32(width*float32(column+1)))) - left, int(ceiling(float32(height*float32(row+1)))) - top}
}

// otherFace returns the pixel for a position outside a face of a cube.
//
// Parameters:
//   - side: the side of the cube.
//   - area: the area of the face.
//   - x, y: the position in the area.
//   - width, height: the size of the plane.
func (s *sphereSide) otherFace(side cubeSide, area planeArea, x, y, width, height int) (int, int) {
	faceWidth, faceHeight := float32(width)/float32(s.columns), float32(height)/float32(s.rows)
	usedX, usedY := s.used(faceWidth), s.used(faceHeight)
	face, column, row := s.cube.wrap(side, (float32(2*float32(x))/float32(area.width)-1)/usedX, (float32(2*float32(y))/float32(area.height)-1)/usedY)
	area = faceArea(face, s.columns, faceWidth, faceHeight)
	pixel := func(x float32, size int) int {
		return min(max(int(math.RoundToEven(float64(float32(float32(.5*float32(size))*(x+1))))), 0), size-1)
	}
	return area.left + pixel(float32(column*usedX), area.width), area.top + pixel(float32(row*usedY), area.height)
}

// equiAngularCube is the layout of the projection eac.
var equiAngularCube, _ = parseCubeLayout("lfrdbu", "000313")

// equiAngularBorder is the number of unused pixels at the border of the projection eac.
const equiAngularBorder = 2

// equiAngularToSphere implements [projection.toSphere].
func equiAngularToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	borderX, borderY := equiAngularBorder/float32(width), equiAngularBorder/float32(height)
	column := float32(3*((float32(x)+.5)/float32(width)-borderX)) / (1 - float32(2*borderX))
	face := 0
	switch {
	case column < 0:
		column -= .5
	case column >= 3:
		face = 2
		column -= 2.5
	default:
		whole := floor(column)
		face = int(whole)
		column = column - whole - .5
	}
	row := (float32(y) + .5) / float32(height)
	half := floor(float32(row * 2))
	row = (row-borderY-float32(.5*half))/(.5-float32(2*borderY)) - .5
	stretch := func(x float32) float32 {
		if x >= -.5 && x < .5 {
			return libm.Tan32(float32(math.Pi / 2 * float64(x)))
		}
		return float32(2 * x)
	}
	return equiAngularCube.direction(face+3*int(half), stretch(column), stretch(row)), true
}

// sphereToEquiAngular implements [projection.fromSphere].
func sphereToEquiAngular(_ *sphereSide, v vector, width, height int) planePosition {
	borderX, borderY := equiAngularBorder/float32(width), equiAngularBorder/float32(height)
	side, x, y := equiAngularCube.position(v)
	face := equiAngularCube.faces[side]
	shrink := func(x float32) float32 { return float32(float64(2/math.Pi*float64(libm.Atan32(x))) + .5) }
	x = float32((shrink(x)+float32(face%3))*(1-float32(2*borderX)))/3 + borderX
	y = float32(shrink(y)*(.5-float32(2*borderY))) + borderY + float32(.5*float32(face/3))
	return everywhere(float32(x*float32(width))-.5, float32(y*float32(height))-.5, width, height)
}

// barrelScale is the used part of the faces in the projection barrel.
const barrelScale = float32(.99)

// barrelToSphere implements [projection.toSphere].
func barrelToSphere(_ *sphereSide, x, y, width, height int) (vector, bool) {
	if side := 4 * width / 5; x < side {
		return turnTo(float32(float64(float64(centered(x, float32(side)))*math.Pi)/float64(barrelScale)),
			float32(centered(y, float32(height))*quarterPi)/barrelScale), true
	}
	faceWidth, faceHeight := width/5, height/2
	column := centered(x-4*faceWidth, float32(faceWidth)) / barrelScale
	if y < faceHeight {
		return vector{column, -1, centered(y, float32(faceHeight)) / barrelScale}, true
	}
	return vector{column, 1, -(centered(y-faceHeight, float32(faceHeight)) / barrelScale)}, true
}

// sphereToBarrel implements [projection.fromSphere].
func sphereToBarrel(_ *sphereSide, v vector, width, height int) planePosition {
	latitude := libm.Asin32(v[1])
	if latitude > -quarterPi && latitude < quarterPi {
		side := 4 * width / 5
		x := float32(float64((float64(float64(v.longitude())/math.Pi*float64(barrelScale))+1)*float64(side)) / 2)
		y := float32((float32(latitude/quarterPi*barrelScale)+1)*float32(height)) / 2
		return everywhere(x, y, side, height)
	}
	area := planeArea{4 * (width / 5), 0, width / 5, height / 2}
	x, y := v[0]/v[1], -v[2]/v[1]
	if latitude < 0 {
		x = -x
	} else {
		area.top = area.height
	}
	return planePosition{
		x:    float32(float32(.5*float32(area.width)) * (float32(x*barrelScale) + 1)),
		y:    float32(float32(.5*float32(area.height)) * (float32(y*barrelScale) + 1)),
		area: area, visible: true,
	}
}

// splitBarrelToSphere implements [projection.toSphere].
func splitBarrelToSphere(s *sphereSide, x, y, width, height int) (vector, bool) {
	column, row := (float32(x)+.5)/float32(width), (float32(y)+.5)/float32(height)
	w, h := float32(width), float32(height)
	if column < twoThirds {
		back := floor(float32(row * 2))
		longitude := float32(float64((float32(1.5*column)-.5)/s.used(float32(w*2)/3)-back) * math.Pi)
		latitude := float32(float64((row-.25-float32(.5*back))/s.used(h/2)) * math.Pi)
		return turnTo(longitude, latitude), true
	}
	usedX, usedY := s.used(w/3), s.used(h/4)
	quarter := floor(float32(row * 4))
	column = float32(column*3) - 2
	if quarter < 2 {
		column = 1 - column
		row = (.5-float32(2*row))/usedY + quarter
	} else {
		row = (float32(row*2)-1.5)/usedY + 3 - quarter
	}
	side := float32(-1)
	if int(quarter)%2 == 1 {
		side = 1
	}
	v := vector{(.5 - column) / usedX, float32(.5 * side), float32((row-.5)*side) / usedY}
	return v, float32(float32(float32(v[0]*v[0])*usedX)*usedX)+float32(float32(float32(v[2]*v[2])*usedY)*usedY) < .25
}

// sphereToSplitBarrel implements [projection.fromSphere].
func sphereToSplitBarrel(s *sphereSide, v vector, width, height int) planePosition {
	longitude, latitude := v.longitude(), libm.Asin32(v[1])
	w, h := float32(width), float32(height)
	remainder := func(x, y float32) float32 { return float32(math.Mod(float64(x), float64(y))) }
	if latitude >= -quarterPi && latitude <= quarterPi {
		area := planeArea{width: width / 3 * 2, height: height / 2}
		x := float32(float64(remainder(longitude, halfPi)) / (math.Pi / 2))
		if float64(longitude) >= math.Pi/2 || float64(longitude) < -math.Pi/2 {
			area.top = area.height
			if x >= 0 {
				x = remainder(x-1, 1)
			} else {
				x = remainder(x+1, 1)
			}
		}
		y := float32(float64(latitude) / (math.Pi / 4))
		return planePosition{
			x: float32((float32(x*s.used(float32(w*2)/3))+1)*w) / 3, y: float32((float32(y*s.used(h/2))+1)*h) / 4, area: area, visible: true,
		}
	}
	usedX, usedY := s.used(w/3), s.used(h/4)
	area := planeArea{left: 2 * (width / 3), width: width / 3, height: height / 4}
	x, y := float32(v[0]/v[1]*usedX), float32(v[2]/v[1]*usedY)
	front, position := float64(longitude) <= math.Pi/2 && float64(longitude) >= -math.Pi/2, float32(0)
	switch top := latitude <= 0; {
	case front && top:
		x, y = -x, float32(-(y+1)*usedY)+1
	case front:
		y, position = float32(-(y-1)*usedY), .25
	case top:
		y, position = float32((y-1)*usedY)+1, .5
	default:
		x, y, position = -x, float32((y+1)*usedY), .75
	}
	area.top = int(float32(h * position))
	return planePosition{x: float32(float32(.5*w) / 3 * (x + 1)), y: float32(y * float32(h*.25)), area: area, visible: true}
}

// pyramidToSphere implements [projection.toSphere]. The left half of the picture shows the front.
func pyramidToSphere(_ *sphereSide, i, j, width, height int) (vector, bool) {
	const depth, rest = float32(.1875), float32(.375) // The size of the inclined faces.
	x, y := (float32(i)+.5)/float32(width), (float32(j)+.5)/float32(height)
	top, center, bottom := y < .375, y >= .375 && y < .625, y >= .625
	switch {
	case x < .5:
		return vector{float32(x*4) - 1, float32(y*2) - 1, 1}, true
	case x >= .6875 && x < .8125 && center:
		return vector{float32(-(x-.6875)*16) + 1, float32((y-.375)*8) - 1, -1}, true
	case x < .6875 && (top && y >= float32(2*(x-.5)) || center || bottom && y <= float32(2*(1-x))):
		return vector{1, float32(2*(y-float32(2*x)+1))/(3-float32(4*x)) - 1, float32(-2*(x-.5))/depth + 1}, true
	case x >= .8125 && (top && x >= 1-float32(y/2) || center || bottom && y <= float32(2*x)-1):
		return vector{-1, float32(2*(y+float32(2*x)-2))/(float32(4*x)-3) - 1, float32(2*(x-.8125))/depth - 1}, true
	case top:
		return vector{float32(2*(1-x-float32(.5*y)))/(.5-y) - 1, -1, float32(2*(.375-y))/rest - 1}, true
	}
	return vector{float32(2*(.5-x+float32(.5*y)))/(y-.5) - 1, 1, float32(-2*(1-y))/rest + 1}, true
}

// sphereToPyramid implements [projection.fromSphere].
func sphereToPyramid(s *sphereSide, v vector, width, height int) planePosition {
	side, x, y := s.cube.position(v)
	x, y = float32((x+1)*.5), float32((y+1)*.5)
	switch side {
	case sideUp:
		x = float32(.1875*y) - float32(float32(.375*x)*y) - float32(.125*x) + .8125
		y = .375 - float32(.375*y)
	case sideFront:
		x = float32(.5 * x)
	case sideDown:
		x = 1 - float32(.1875*y) - float32(.5*x) + float32(float32(.375*x)*y)
		y = 1 - float32(.375*y)
	case sideLeft:
		y = float32(.25*y) + float32(float32(.75*x)*y) - float32(.375*x) + .375
		x = float32(.1875*x) + .8125
	case sideRight:
		y = float32(.375*x) - float32(float32(.75*x)*y) + y
		x = float32(.1875*x) + .5
	case sideBack:
		x, y = float32(.125*x)+.6875, float32(.25*y)+.375
	}
	p := everywhere(float32(x*float32(width)), float32(y*float32(height)), width, height)
	p.outside = mirroredInside
	return p
}
