// Lagarith lossless encoder
// Copyright (c) 2011 Ben Greenwood
//
// This file is part of ffmpeg-go.
//
// ffmpeg-go is free software; you can redistribute it and/or modify
// it under the terms of the GNU General Public License as published by
// the Free Software Foundation; either version 2 of the License, or
// (at your option) any later version.
//
// ffmpeg-go is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU General Public License for more details.

// Ported to Go from prediction.cpp in Lagarith 1.3.27.

package lagarith

// predictor calculates the differences between the pixels of a plane and their predictions. The pixels are one long row, thus
// the pixel before the first pixel of a row is the last pixel of the row before.
//
// Parameters:
//   - dst: the differences.
//   - src: the pixels. Their number is a multiple of the width.
//   - width: the width of the plane.
//   - isLuma: the plane is the first one of the pixel format.
type predictor func(dst, src []byte, width int, isLuma bool)

// differences subtracts the pixel at the left side from each pixel.
//
// Parameters:
//   - dst: the differences.
//   - src: the pixels.
//   - left: the pixel before the first one.
func differences(dst, src []byte, left byte) {
	for i, v := range src {
		dst[i] = v - left
		left = v
	}
}

// These are the masks for the gradient in [medians].
const (
	fullGradient    = -1   // The gradient can be negative or more than 255.
	wrappedGradient = 0xFF // The gradient has only 8 bits.
)

// medians subtracts the median of the pixel at the left side, the pixel in the row before and the gradient of these pixels.
//
// Parameters:
//   - dst, src, width: refer to [predictor].
//   - start: the index of the first pixel. It is larger than width.
//   - mask: the bits of the gradient.
func medians(dst, src []byte, width, start, mask int) {
	left, corner := src[start-1], src[start-width-1]
	above := src[start-width : len(src)-width]
	src, dst = src[start:][:len(above)], dst[start:][:len(above)]
	for i, top := range above {
		gradient := (int(left) + int(top) - int(corner)) & mask
		v := src[i]
		dst[i] = v - byte(min(max(gradient, int(min(left, top))), int(max(left, top))))
		left, corner = v, top
	}
}

// predictRGB is the [predictor] for the RGB formats. The prediction for the first pixel of the second row is the pixel in the
// row before.
func predictRGB(dst, src []byte, width int, _ bool) {
	differences(dst[:width], src[:width], 0)
	if len(src) > width {
		dst[width] = src[width] - src[0]
		medians(dst, src, width, width+1, fullGradient)
	}
}

// predictYV12 is the [predictor] for YV12.
func predictYV12(dst, src []byte, width int, _ bool) {
	differences(dst[:width], src[:width], 0)
	if len(src) > width {
		dst[width] = src[width] - src[width-1]
		medians(dst, src, width, width+1, fullGradient)
	}
}

// predictYUY2 is the [predictor] for YUY2. The first pixels of the second row have the same prediction as the first row.
func predictYUY2(dst, src []byte, width int, isLuma bool) {
	start := width + 2
	if isLuma {
		start = width + 4
	}
	differences(dst[:width], src[:width], 0)
	if isLuma {
		dst[1] = src[1] // The original encoder does not change the first two pixels.
	}
	if len(src) > width {
		differences(dst[width:start], src[width:start], src[width-1])
		medians(dst, src, width, start, wrappedGradient)
	}
}
