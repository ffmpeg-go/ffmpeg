// dav1d, types and constants
// Copyright © 2018, VideoLAN and dav1d authors
// Copyright © 2018, Two Orioles, LLC
// The file COPYING has the licence.

// Ported to Go from src/levels.h, include/common/intops.h and src/env.h in dav1d 1.6.0.

package dav1d

import "math/bits"

// integer is a type for calculations.
type integer interface{ ~int | ~int32 }

// clip changes a value to the nearest value between two limits.
//
// Parameters:
//   - v: the value.
//   - low, high: the limits.
func clip[T integer](v, low, high T) T { return min(max(v, low), high) }

// abs returns the absolute value.
//
// Parameters:
//   - v: the value.
func abs[T integer](v T) T { return max(v, -v) }

// withSign returns v with the sign of s. The value v is not negative.
//
// Parameters:
//   - v: the value.
//   - s: a number with the necessary sign.
func withSign[T integer](v, s T) T {
	if s < 0 {
		return -v
	}
	return v
}

// log2 returns the integer part of the binary logarithm.
//
// Parameters:
//   - v: a positive number.
func log2(v int) int { return bits.Len(uint(v)) - 1 }

// number returns 1 for true and 0 for false.
//
// Parameters:
//   - v: the condition.
func number(v bool) int {
	if v {
		return 1
	}
	return 0
}

// The sizes of a transform. The width is before the height.
const (
	size4x4 = iota
	size8x8
	size16x16
	size32x32
	size64x64
	size4x8
	size8x4
	size8x16
	size16x8
	size16x32
	size32x16
	size32x64
	size64x32
	size4x16
	size16x4
	size8x32
	size32x8
	size16x64
	size64x16
	transformSizes

	squareSizes = size64x64 + 1
)

// The levels of the block tree.
const (
	level128 = iota
	level64
	level32
	level16
	level8
	blockLevels
)

// The types of a transform. The vertical transform is before the horizontal transform.
const (
	cosineCosine = iota
	sineCosine
	cosineSine
	sineSine
	flipCosine
	cosineFlip
	flipFlip
	sineFlip
	flipSine
	identityIdentity
	cosineIdentity
	identityCosine
	sineIdentity
	identitySine
	flipIdentity
	identityFlip
	transformTypes
	walshWalsh = transformTypes
)

// The classes of the transform types. The class selects the order of the coefficients.
const (
	classSquare = iota
	classHorizontal
	classVertical
)

// The modes of the prediction from adjacent samples.
const (
	modeMean = iota
	modeVertical
	modeHorizontal
	modeDownLeft
	modeDownRight
	modeVerticalRight
	modeHorizontalDown
	modeHorizontalUp
	modeVerticalLeft
	modeSmooth
	modeSmoothVertical
	modeSmoothHorizontal
	modePaeth
	intraModes
	modeFromLuma     = intraModes
	chromaModes      = intraModes + 1
	modeFilter       = intraModes
	implementedModes = chromaModes

	// The bitstream does not contain these modes. The decoder finds them from the other modes and the available samples.
	modeLeftMean  = modeDownLeft
	modeAboveMean = modeDownRight
	modeMiddle    = modeVerticalRight
	modeAngle1    = modeHorizontalDown // An angle of less than 90 degrees.
	modeAngle2    = modeHorizontalUp   // An angle between 90 and 180 degrees.
	modeAngle3    = modeVerticalLeft   // An angle of more than 180 degrees.
)

// The modes for a mix of the prediction from other frames and from adjacent samples.
const (
	mixMean = iota
	mixVertical
	mixHorizontal
	mixSmooth
)

// The partitions of a block.
const (
	partitionNone = iota
	partitionHorizontal
	partitionVertical
	partitionSplit
	partitionTopSplit
	partitionBottomSplit
	partitionLeftSplit
	partitionRightSplit
	partitionHorizontal4
	partitionVertical4
	partitions
)

// The sizes of a block. The width is before the height.
const (
	block128x128 = iota
	block128x64
	block64x128
	block64x64
	block64x32
	block64x16
	block32x64
	block32x32
	block32x16
	block32x8
	block16x64
	block16x32
	block16x16
	block16x8
	block16x4
	block8x32
	block8x16
	block8x8
	block8x4
	block4x16
	block4x8
	block4x4
	blockSizes
)

// The pairs of interpolation filters. The horizontal filter is before the vertical filter.
const (
	filterRegular = iota
	filterRegularSmooth
	filterRegularSharp
	filterSharpRegular
	filterSharpSmooth
	filterSharp
	filterSmoothRegular
	filterSmooth
	filterSmoothSharp
	filterLinear
	filterPairs
)

// The interpolation filters in the bitstream.
const (
	tapsRegular = iota
	tapsSmooth
	tapsSharp
	tapsLinear
	tapsSwitchable
	tapFilters  = tapsSwitchable
	tapsUnknown = tapsLinear // The block has no filter that the bitstream selects.
)

// The components of the difference of a vector that are not zero.
const (
	jointZero = iota
	jointHorizontal
	jointVertical
	jointBoth
)

// The modes of the prediction from one reference.
const (
	vectorNearest = iota
	vectorNear
	vectorGlobal
	vectorNew
	vectorModes
)

// The modes of the prediction from two references.
const (
	pairNearestNearest = iota
	pairNearNear
	pairNearestNew
	pairNewNearest
	pairNearNew
	pairNewNear
	pairGlobalGlobal
	pairNewNew
	pairModes
)

// The methods to mix two predictions.
const (
	mixNone = iota
	mixWeighted
	mixAverage
	mixSegments
	mixWedge
)

// The methods to mix a prediction from another frame with a prediction from adjacent samples.
const (
	interIntraNone = iota
	interIntraBlend
	interIntraWedge
)

// The types of motion of a block.
const (
	motionTranslation = iota
	motionOverlapped
	motionWarped
)

// vector is the distance to a block in another frame. The unit is one eighth of a sample.
type vector struct{ y, x int16 }

// invalidVector shows that a vector is not known.
var invalidVector = vector{y: -0x8000}

// isInvalid tells if the vector is not known.
func (v vector) isInvalid() bool { return v.y == -0x8000 }
