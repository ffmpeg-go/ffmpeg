// The metadata of Dolby Vision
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

// Ported to Go from libavutil/dovi_meta.h and libavcodec/dovi_rpu.c in FFmpeg 9.1.

// Package dovi reads and writes the metadata of Dolby Vision. A program calls the metadata of one picture an RPU (reference
// processing unit). It contains the functions that restore the original brightness and colors, and the information about the
// scene that a display needs.
package dovi

import "github.com/avsuite-go/ffmpeg/avutil"

// Metadata is the metadata of one picture.
type Metadata struct {
	Header  Header
	Mapping Mapping
	Color   Color
	Blocks  []Block // The information for the display.
}

// FrameDataName implements [avutil.FrameData].
func (*Metadata) FrameDataName() string { return "Dolby Vision Metadata" }

// DependsOnChannels implements [avutil.FrameData].
func (*Metadata) DependsOnChannels() bool { return false }

// Header describes the format of the other parts.
type Header struct {
	Type                         int
	Format                       int
	Profile, Level               int
	ChromaResamplingExplicit     bool
	CoefficientType              int // Refer to coefficientFixed and coefficientFloat.
	CoefficientBits              int // The number of bits after the binary point of each coefficient in a [Mapping].
	NormalizedIDC                int
	FullRange                    bool // The base layer uses the full range of the numbers.
	BaseDepth, EnhancementDepth  int  // The number of bits in a sample of each layer.
	Depth                        int  // The number of bits in a sample of the result.
	SpatialResampling            bool
	EnhancementSpatialResampling bool
	NoResidual                   bool // The stream has no enhancement layer that corrects the result.
	ExtendedMapping              int
}

// mostPieces is the largest number of pieces in a [Curve].
const mostPieces = 8

// Curve is a function that has several pieces. Each piece applies to the values between two pivots.
type Curve struct {
	PivotCount int
	Pivots     [mostPieces + 1]int // In increasing order.
	Pieces     [mostPieces]Piece
}

// These are the values of the field Method in a [Piece].
const (
	MethodPolynomial   = 0
	MethodRegression   = 1 // Multivariate multiple regression (MMR), which uses the three components of a pixel.
	mostOrders         = 3
	coefficientsInMMR  = 7
	componentsInPixels = 3
)

// Piece is one part of a [Curve]. The coefficients are numbers with a binary point at the position that the [Header] gives.
type Piece struct {
	Method          int
	PolynomialOrder int
	Polynomial      [3]int64 // For x to the power of 0, 1 and 2.
	RegressionOrder int
	Constant        int64
	Regression      [mostOrders][coefficientsInMMR]int64
}

// These are the values of the field EnhancementMethod in a [Mapping].
const (
	EnhancementNone     = -1
	EnhancementDeadzone = 0
)

// Enhancement tells how to use one component of the enhancement layer.
type Enhancement struct {
	Offset           int
	Most             int64
	Slope, Threshold int64 // For values that are not in the dead zone.
}

// Mapping contains the functions that change the base layer to the original picture.
type Mapping struct {
	ID                       int
	ColorSpace, ChromaFormat int
	Curves                   [componentsInPixels]Curve

	EnhancementMethod                        int
	EnhancementPivots                        [2]int
	Enhancements                             [componentsInPixels]Enhancement
	HorizontalPartitions, VerticalPartitions int
}

// Color describes the colors of the original picture.
type Color struct {
	ID           int
	SceneRefresh int // It is not zero at the start of a scene.

	ToRGB  [9]avutil.Rational // The matrix that changes the components to RGB, before the transfer function.
	Offset [3]avutil.Rational // The components of black, for this matrix.
	ToLMS  [9]avutil.Rational // The matrix that changes linear RGB to LMS.

	Transfer           int
	TransferParameters [3]int
	Depth              int
	Space              int
	ChromaFormat       int
	Range              int
	MinPQ, MaxPQ       int // The limits of the brightness of the display for the source.
	Diagonal           int // The size of this display in inches.
}

// fractions returns numbers with the same denominator.
//
// Parameters:
//   - denominator: the denominator.
//   - numerators: the numerators.
func fractions(denominator int, numerators ...int) (list [9]avutil.Rational) {
	for i, n := range numerators {
		list[i] = avutil.Rational{Num: n, Den: denominator}
	}
	return list
}

// usualColor is the description for a picture that has none.
var usualColor = Color{
	ToRGB:    fractions(8192, 9575, 0, 14742, 9575, 1754, 4383, 9575, 17372, 0),
	Offset:   [3]avutil.Rational{{Num: 1, Den: 4}, {Num: 2, Den: 1}, {Num: 2, Den: 1}},
	ToLMS:    fractions(16384, 5845, 9702, 837, 2568, 12256, 1561, 0, 679, 15705),
	Transfer: 39322, TransferParameters: [3]int{15867, 228, 1383604},
	Depth: 14, Range: 1, MinPQ: 62, MaxPQ: 3696, Diagonal: 42,
}

// UsualColor returns the description for a picture that has none.
func UsualColor() Color { return usualColor }

// Block is a part of the information for a display. Its type is a pointer to one of the structures below.
type Block interface {
	// Number returns the number that identifies the type. Dolby calls it the level.
	Number() int
}

// These are the types of [Block]. All values of brightness are 12-bit codes of the PQ function, if there is no other unit.
type (
	// Level1 contains the brightness of the picture.
	Level1 struct{ Min, Max, Average int }

	// Level2 contains the corrections for a display with a given brightness.
	Level2 struct {
		TargetMax                                              int
		Slope, Offset, Power, ChromaWeight, Saturation, Weight int
	}

	// Level3 contains corrections for the values in a [Level1].
	Level3 struct{ Min, Max, Average int }

	// Level4 contains values to change the brightness slowly.
	Level4 struct{ Anchor, Power int }

	// Level5 contains the sizes of the black bars.
	Level5 struct{ Left, Right, Top, Bottom int }

	// Level6 contains the same values as HDR10, in candelas for each square meter. The unit of Min is 0.0001.
	Level6 struct{ Max, Min, MaxContentLight, MaxAverageLight int }

	// Level8 is a [Level2] with more corrections.
	Level8 struct {
		Display                                                int
		Slope, Offset, Power, ChromaWeight, Saturation, Weight int
		Contrast, Clip                                         int
		SaturationVector, HueVector                            [6]int
	}

	// Level9 contains the primary colors of the display for the source.
	Level9 struct {
		Index  int
		Colors Primaries // It is zero if Index gives the colors.
	}

	// Level10 describes a display to which other blocks refer.
	Level10 struct {
		Display  int
		Max, Min int
		Index    int
		Colors   Primaries
	}

	// Level11 describes the contents of the video.
	Level11 struct {
		Content, WhitePoint int
		IsReference         bool
	}

	// Level254 contains the version of the information.
	Level254 struct{ Mode, Version int }

	// Level255 is for tests.
	Level255 struct {
		Mode, Version int
		Debug         [4]int
	}

	// Unknown is a block that the program does not know.
	Unknown struct{ Level int }
)

// Primaries contains the positions of red, green, blue and white in the CIE 1931 diagram, multiplied by 32767.
type Primaries [4]struct{ X, Y int }

// Number implements [Block].
func (*Level1) Number() int { return 1 }

// Number implements [Block].
func (*Level2) Number() int { return 2 }

// Number implements [Block].
func (*Level3) Number() int { return 3 }

// Number implements [Block].
func (*Level4) Number() int { return 4 }

// Number implements [Block].
func (*Level5) Number() int { return 5 }

// Number implements [Block].
func (*Level6) Number() int { return 6 }

// Number implements [Block].
func (*Level8) Number() int { return 8 }

// Number implements [Block].
func (*Level9) Number() int { return 9 }

// Number implements [Block].
func (*Level10) Number() int { return 10 }

// Number implements [Block].
func (*Level11) Number() int { return 11 }

// Number implements [Block].
func (*Level254) Number() int { return 254 }

// Number implements [Block].
func (*Level255) Number() int { return 255 }

// Number implements [Block].
func (b *Unknown) Number() int { return b.Level }

// newBlock returns an empty block.
//
// Parameters:
//   - number: the number of the type.
func newBlock(number int) Block {
	switch number {
	case 1:
		return &Level1{}
	case 2:
		return &Level2{}
	case 3:
		return &Level3{}
	case 4:
		return &Level4{}
	case 5:
		return &Level5{}
	case 6:
		return &Level6{}
	case 8:
		return &Level8{}
	case 9:
		return &Level9{}
	case 10:
		return &Level10{}
	case 11:
		return &Level11{}
	case 254:
		return &Level254{}
	case 255:
		return &Level255{}
	}
	return &Unknown{Level: number}
}

// isStatic tells if a type of block does not change in a stream.
//
// Parameters:
//   - number: the number of the type.
func isStatic(number int) bool {
	switch number {
	case 6, 10, 32, 254, 255:
		return true
	}
	return false
}
