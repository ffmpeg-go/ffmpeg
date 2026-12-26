// Contents of side data
// Copyright (c) 2013 Vittorio Giovara <vittorio.giovara@gmail.com>
// Copyright (c) 2014 Vittorio Giovara <vittorio.giovara@gmail.com>
// Copyright (c) 2016 Vittorio Giovara <vittorio.giovara@gmail.com>
// Copyright (c) 2016 Neil Birkbeck <neil.birkbeck@gmail.com>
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

// Ported to Go from libavutil/stereo3d.c, libavutil/spherical.c, libavutil/display.c and
// libavutil/mastering_display_metadata.h in FFmpeg 9.1.

package avcodec

import (
	"encoding/binary"
	"math"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// SideRational is a rational number in side data.
type SideRational struct{ Num, Den int32 }

// Rational returns the number in the usual type.
func (r SideRational) Rational() avutil.Rational {
	return avutil.Rational{Num: int(r.Num), Den: int(r.Den)}
}

// NewSideRational makes a number for side data.
//
// Parameters:
//   - r: the number.
func NewSideRational(r avutil.Rational) SideRational { return SideRational{int32(r.Num), int32(r.Den)} }

// PackSideData returns the bytes of a structure for side data.
//
// Parameters:
//   - value: the structure, such as [Stereo3D]. All its fields must have a constant size.
func PackSideData[T any](value T) []byte {
	data, err := binary.Append(nil, binary.LittleEndian, value)
	if err != nil {
		panic(err) // The type is not correct. Thus the program is not correct.
	}
	return data
}

// UnpackSideData reads a structure from side data. The second result is false if the data is too short.
//
// Parameters:
//   - data: the side data.
func UnpackSideData[T any](data []byte) (value T, correct bool) {
	if len(data) == 0 {
		return value, false // Most packets do not have the data. The decoder is slow, also if it finds nothing.
	}
	_, err := binary.Decode(data, binary.LittleEndian, &value)
	return value, err == nil
}

// Stereo3D is the contents of [SideStereo3D]: how a video contains the views for the two eyes.
type Stereo3D struct {
	Type       StereoType
	Flags      int32 // 1 if the views are in the inverse order.
	View       StereoView
	PrimaryEye StereoEye
	Baseline   uint32 // The distance between the lenses in micrometers.

	DisparityAdjustment SideRational // The shift of the views. The range is from -1 to 1.
	FieldOfView         SideRational // The horizontal field of view in degrees.
}

// NewStereo3D returns a value for a type.
//
// Parameters:
//   - t: the type.
func NewStereo3D(t StereoType) Stereo3D {
	return Stereo3D{Type: t, DisparityAdjustment: SideRational{0, 1}, FieldOfView: SideRational{0, 1}}
}

// StereoType is the position of the two views.
type StereoType int32

// These are the values of [StereoType].
const (
	Stereo2D StereoType = iota
	StereoSideBySide
	StereoTopBottom
	StereoFrameSequence
	StereoCheckerboard
	StereoSideBySideQuincunx
	StereoLines
	StereoColumns
	StereoUnspecified
)

// StereoView tells which views the stream contains.
type StereoView int32

// These are the values of [StereoView].
const (
	ViewPacked StereoView = iota // Both views.
	ViewLeft
	ViewRight
	ViewUnspecified
)

// StereoEye is one of the eyes.
type StereoEye int32

// These are the values of [StereoEye].
const (
	EyeNone StereoEye = iota
	EyeLeft
	EyeRight
)

// nameOf returns an element of a list of names.
//
// Parameters:
//   - names: the names.
//   - i: the position.
func nameOf[T ~int32](names []string, i T) string {
	if i < 0 || int(i) >= len(names) {
		return "unknown"
	}
	return names[i]
}

// StereoTypeNames contains the FFmpeg names of the types.
var StereoTypeNames = []string{
	"2D", "side by side", "top and bottom", "frame alternate", "checkerboard", "side by side (quincunx subsampling)",
	"interleaved lines", "interleaved columns", "unspecified",
}

// String returns the name in FFmpeg.
func (t StereoType) String() string { return nameOf(StereoTypeNames, t) }

// String returns the name in FFmpeg.
func (v StereoView) String() string {
	return nameOf([]string{"packed", "left", "right", "unspecified"}, v)
}

// String returns the name in FFmpeg.
func (e StereoEye) String() string { return nameOf([]string{"none", "left", "right"}, e) }

// Spherical is the contents of [SideSpherical]: how a picture covers a sphere.
type Spherical struct {
	Projection       Projection
	Yaw, Pitch, Roll int32 // The rotation in degrees, multiplied by 65536.

	// These are the parts that a tile does not have, as fractions of the full picture, multiplied by 1<<32.
	Left, Top, Right, Bottom uint32

	Padding uint32 // The number of pixels around the faces of a cube.
}

// Projection is a method to put a sphere on a plane.
type Projection int32

// These are the values of [Projection].
const (
	ProjectionEquirectangular Projection = iota
	ProjectionCubeMap
	ProjectionEquirectangularTile
	ProjectionHalfEquirectangular
	ProjectionRectilinear
	ProjectionFisheye
	ProjectionParametricImmersive
)

// String returns the name in FFmpeg.
func (p Projection) String() string {
	return nameOf([]string{
		"equirectangular", "cubemap", "tiled equirectangular", "half equirectangular", "rectilinear", "fisheye",
		"parametric immersive",
	}, p)
}

// TileBounds returns the number of pixels of the full picture that are outside a tile, for each side.
//
// Parameters:
//   - width, height: the size of the tile.
func (s *Spherical) TileBounds(width, height int) (left, top, right, bottom uint64) {
	// bounds calculates the two sides for one direction.
	bounds := func(size uint64, before, after uint32) (uint64, uint64) {
		full := size * math.MaxUint32 / uint64(max(math.MaxUint32-after-before, 1))
		first := (full*uint64(before) + math.MaxUint32 - 1) / math.MaxUint32
		return first, full - size - first
	}
	left, right = bounds(uint64(width), s.Left, s.Right)
	top, bottom = bounds(uint64(height), s.Top, s.Bottom)
	return left, top, right, bottom
}

// MasteringDisplay is the contents of [SideMasteringDisplay]: the properties of the display on which the video was made.
type MasteringDisplay struct {
	Primaries    [3][2]SideRational // The positions of red, green and blue.
	WhitePoint   [2]SideRational
	MinLuminance SideRational // In candelas for each square meter.
	MaxLuminance SideRational
	HasPrimaries int32 // 1 if the primaries and the white point are known.
	HasLuminance int32 // 1 if the luminance is known.
}

// NewMasteringDisplay returns a structure without information.
func NewMasteringDisplay() (d MasteringDisplay) {
	zero := SideRational{0, 1}
	for i := range d.Primaries {
		d.Primaries[i] = [2]SideRational{zero, zero}
	}
	d.WhitePoint = [2]SideRational{zero, zero}
	d.MinLuminance, d.MaxLuminance = zero, zero
	return d
}

// ContentLight is the contents of [SideContentLightLevel], in candelas for each square meter.
type ContentLight struct {
	Max        uint32 // The largest value of a pixel.
	MaxAverage uint32 // The largest mean value of a frame.
}

// AmbientViewing is the contents of [SideAmbientViewing]: the light around the display.
type AmbientViewing struct{ Illuminance, X, Y SideRational }

// DolbyVision is the contents of [SideDolbyVision].
type DolbyVision struct {
	Major, Minor    uint8
	Profile, Level  uint8
	HasRPU          uint8 // 1 if the stream has this type of data.
	HasEnhancement  uint8
	HasBase         uint8
	Compatibility   uint8 // The format of the base layer.
	MetadataPacking uint8 // The compression of the metadata.
}

// CodedPicture is the contents of [SideCPBProperties]: the limits of the bit rate.
type CodedPicture struct {
	MaxRate, MinRate, AverageRate int64
	BufferSize                    int64
	Delay                         uint64 // The largest value if it is not known.
}

// QualityStats is the contents of [SideQualityStats]: the quality of an encoded picture.
type QualityStats struct {
	Lambda        int // The Lagrange factor. It is the quantizer multiplied by 118 for most codecs.
	Picture       avutil.PictureType
	SquaredErrors []int // The sum of the squared errors of each plane. It is empty if the user does not need it.
}

// Pack returns the bytes of the side data.
func (q QualityStats) Pack() []byte {
	data := binary.LittleEndian.AppendUint32(nil, uint32(q.Lambda))
	data = append(data, byte(max(0, strings.IndexByte("?IPB", byte(q.Picture)))), byte(len(q.SquaredErrors)), 0, 0)
	for _, v := range q.SquaredErrors {
		data = binary.LittleEndian.AppendUint64(data, uint64(v))
	}
	return data
}

// ProducerTime is the contents of [SideProducerTime]: the time at which the producer made a packet.
type ProducerTime struct {
	Wallclock int64 // In microseconds since 1970.
	Flags     int32
}

// DisplayMatrix is the contents of [SideDisplayMatrix]: a change of the position of each pixel.
type DisplayMatrix [9]int32

// one is the value 1 in a matrix.
const one = 1 << 16

// NewRotation returns the matrix for a rotation.
//
// Parameters:
//   - angle: the angle in degrees, clockwise.
func NewRotation(angle float64) (m DisplayMatrix) {
	radians := float64(-angle*math.Pi) / 180
	c, s := math.Cos(radians), math.Sin(radians)
	m[0], m[1] = int32(c*one), int32(-s*one)
	m[3], m[4] = int32(s*one), int32(c*one)
	m[8] = 1 << 30
	return m
}

// Rotation returns the angle of the rotation in degrees, counterclockwise. The result is not a number if the matrix is
// not a rotation.
func (m *DisplayMatrix) Rotation() float64 {
	first := math.Hypot(float64(m[0])/one, float64(m[3])/one)
	second := math.Hypot(float64(m[1])/one, float64(m[4])/one)
	if first == 0 || second == 0 {
		return math.NaN()
	}
	return -(math.Atan2(float64(m[1])/one/second, float64(m[0])/one/first) * 180 / math.Pi)
}

// Flip changes the matrix so that it also inverts the picture.
//
// Parameters:
//   - horizontal, vertical: they select the directions.
func (m *DisplayMatrix) Flip(horizontal, vertical bool) {
	for i := range m {
		if horizontal && i%3 == 0 || vertical && i%3 == 1 {
			m[i] = -m[i]
		}
	}
}
