// Channels of the AAC encoder
// Copyright (C) 2008 Konstantin Shishkov
// Copyright (C) 2015 Rostislav Pehlivanov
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

// Ported to Go from libavcodec/aacenc.h and libavcodec/aacenc_utils.h in FFmpeg 9.1.

package aac

import "math"

// bandStride is the distance between the bands of two windows in a table. A long window uses more entries than that.
const bandStride = 16

// maxBands is the number of bands in the tables of a channel.
const maxBands = 8 * bandStride

// bandTable has one value for each band. The index is bandStride*window + band. If windows are in a group, the values of the
// first window apply to the group.
type bandTable[T any] [maxBands]T

// bandGrid describes the windows and the bands of a channel.
type bandGrid struct {
	sequence, previous     windowSequence
	kaiser, previousKaiser bool     // True for the Kaiser-Bessel-derived window, or false for the sine window.
	windows                int      // The number of windows, which is 1 or 8.
	groups                 [8]uint8 // For the first window of each group, the number of windows in the group. The others are 0.
	bands                  int      // The number of bands that the sample rate has.
	coded                  int      // The number of bands in the stream.
	starts                 []uint16 // The first coefficient of each band, and the end of the last band.
	shaped                 int      // The number of bands that the temporal noise shaping can change.
	clips                  [8]bool  // True for each window with samples that are near the maximum.
	attenuation            float32  // The factor that prevents clipping.
}

// isShort reports whether the channel has eight short windows.
func (g *bandGrid) isShort() bool { return g.windows == 8 }

// width returns the number of coefficients in a band of one window.
//
// Parameters:
//   - band: the band.
func (g *bandGrid) width(band int) int { return int(g.starts[band+1]) - int(g.starts[band]) }

// window returns the first window of the group that contains a band.
//
// Parameters:
//   - index: the index of the band in a [bandTable]. It comes from [bandGrid.each].
func (g *bandGrid) window(index int) int {
	if g.isShort() {
		return index / bandStride
	}
	return 0 // The bands of a long window use more than one row of a table.
}

// spans calls a function for each group of windows.
//
// Parameters:
//   - yield: gets the first window of the group and the number of windows. It returns false to stop.
func (g *bandGrid) spans(yield func(first, count int) bool) {
	for w := 0; w < g.windows; w += int(g.groups[w]) {
		if !yield(w, int(g.groups[w])) {
			return
		}
	}
}

// each calls a function for each band of each group.
//
// Parameters:
//   - yield: gets the index in a [bandTable] and the band. It returns false to stop.
func (g *bandGrid) each(yield func(index, band int) bool) {
	for w := 0; w < g.windows; w += int(g.groups[w]) {
		for b := range g.bands {
			if !yield(w*bandStride+b, b) {
				return
			}
		}
	}
}

// shapingLimit is the largest number of coefficients in a filter of the encoder.
const shapingLimit = 7

// noiseShaper contains the filters of the temporal noise shaping for one channel.
type noiseShaper struct {
	isUsed  bool
	counts  [8]int            // The number of filters of each window.
	filters [8][2]noiseFilter // The filters of each window, from the highest band to the lowest one.
}

// noiseFilter is a filter that shapes the noise in a range of bands.
type noiseFilter struct {
	bands       int // The number of bands.
	order       int // The number of coefficients, or 0 if the filter does nothing.
	isDown      bool
	symbols     [shapingLimit]uint8   // The coefficients in the stream.
	reflections [shapingLimit]float32 // The values of the coefficients.
}

// codedChannel contains the state of one channel in the encoder.
type codedChannel struct {
	bandGrid
	shaper       noiseShaper
	kinds        bandTable[bandType]
	scales       bandTable[int]     // The scale factors.
	isEmpty      bandTable[bool]    // True for each band that is not in the stream.
	allowsNoise  bandTable[bool]    // True for each band that noise can replace.
	stereoGain   bandTable[float32] // The gain for intensity stereo.
	noiseEnergy  bandTable[float32]
	original     [1024]float32 // The coefficients after the transform.
	coefficients [1024]float32
	windowed     [2048]float32 // The samples after the window.
}

// codedElement contains the state of one element in the encoder.
type codedElement struct {
	kind         elementType
	isCommon     bool // True if the two channels have the same grid.
	midSideMode  int  // 0 if no band uses mid/side stereo, 1 if some bands use it, or 2 if all bands use it.
	hasIntensity bool
	midSide      bandTable[bool]
	intensity    bandTable[bool]
	channels     []codedChannel
}

const (
	// maxScaleStep is the largest difference between the scale factors of two bands.
	maxScaleStep = 60

	// unitScale is the scale factor for a gain of 1.
	unitScale = 104

	// neutralScale is the scale factor of bands without data.
	neutralScale = 140

	// maxScale is the largest scale factor.
	maxScale = 255
)

// nextBands contains the band with data that follows each band. The last band refers to itself.
type nextBands bandTable[uint8]

// find fills the table.
//
// Parameters:
//   - c: the channel.
func (n *nextBands) find(c *codedChannel) {
	for i := range n {
		n[i] = uint8(i)
	}
	previous := uint8(0)
	for i := range c.each {
		if !c.isEmpty[i] && c.kinds[i] < bandReserved {
			n[previous] = uint8(i)
			previous = uint8(i)
		}
	}
	n[previous] = previous
}

// canRemove reports whether the encoder can remove a band and still write the differences between the scale factors.
//
// Parameters:
//   - c: the channel.
//   - previous: the scale factor of the previous band with data, or a negative number.
//   - band: the index of the band.
func (n *nextBands) canRemove(c *codedChannel, previous, band int) bool {
	next := c.scales[n[band]]
	return previous >= 0 && next >= previous-maxScaleStep && next <= previous+maxScaleStep
}

// canReplace reports whether the encoder can change the scale factor of a band and still write the differences.
//
// Parameters:
//   - c: the channel.
//   - previous: the scale factor of the previous band with data.
//   - scale: the new scale factor.
//   - band: the index of the band.
func (n *nextBands) canReplace(c *codedChannel, previous, scale, band int) bool {
	next := c.scales[n[band]]
	return scale >= previous-maxScaleStep && scale <= previous+maxScaleStep &&
		next >= scale-maxScaleStep && next <= scale+maxScaleStep
}

// clip limits a number. If the number is NaN, the result is low.
//
// Parameters:
//   - v: the number.
//   - low, high: the limits.
func clip(v, low, high float32) float32 { return minimum(maximum(v, low), high) }

// absolute returns the number without its sign.
//
// Parameters:
//   - v: the number.
func absolute(v float32) float32 { return math.Float32frombits(math.Float32bits(v) &^ (1 << 31)) }

// root returns the square root.
//
// Parameters:
//   - v: the number.
func root(v float32) float32 { return float32(math.Sqrt(float64(v))) }

// energy returns the sum of the squares.
//
// Parameters:
//   - v: the numbers.
func energy(v []float32) float32 {
	sum := float32(0)
	for _, x := range v {
		sum += float32(x * x)
	}
	return sum
}

// truncate converts a number to an integer without its fraction. If the number is too large, the result is the smallest integer,
// as on x86 processors.
//
// Parameters:
//   - v: the number.
func truncate(v float32) int {
	if !(v > math.MinInt32 && v < math.MaxInt32) {
		return math.MinInt32
	}
	return int(v)
}

// roundAway returns the nearest integer. It rounds half away from zero. Refer to [truncate] for large numbers.
//
// Parameters:
//   - v: the number.
func roundAway(v float32) int { return truncate(float32(math.Round(float64(v)))) }
