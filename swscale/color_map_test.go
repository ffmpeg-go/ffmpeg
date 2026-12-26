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

package swscale

import (
	"testing"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// alignWords copies each 16-bit value of an image to another image if the difference is very small. The C library and the
// Go library do not round the results of the power function in the same way. Near black, some of the inverse transfer
// functions are so steep that the difference is larger.
//
// Parameters:
//   - dst, src: the images.
func alignWords(dst, src []byte) {
	a, b := avutil.View[uint16](dst), avutil.View[uint16](src)
	for i := range a {
		low, high := min(a[i], b[i]), max(a[i], b[i])
		if high-low == 1 || high < 128 {
			a[i] = b[i]
		}
	}
}

// TestColorMap compares the conversion of the primaries and of the transfer function for all methods.
func TestColorMap(t *testing.T) {
	var list []conversion
	for _, options := range []string{
		"intent=perceptual:in_primaries=bt2020:in_transfer=smpte2084:out_primaries=bt709:out_transfer=bt709",
		"intent=relative_colorimetric:in_primaries=bt2020:in_transfer=arib-std-b67:out_primaries=bt709:out_transfer=iec61966-2-1",
		"intent=saturation:in_primaries=bt709:in_transfer=bt709:out_primaries=bt2020:out_transfer=smpte2084",
		"intent=absolute_colorimetric:in_primaries=smpte432:in_transfer=bt470m:out_primaries=smpte170m:out_transfer=bt470bg",
		"intent=absolute_colorimetric:in_primaries=film:in_transfer=linear:out_primaries=smpte428:out_transfer=smpte428",
		"intent=perceptual:in_primaries=smpte431:in_transfer=bt709:out_primaries=bt470m:out_transfer=arib-std-b67",
	} {
		list = append(list, conversion{"rgba64le", 96, 64, exact + ":threads=4:" + options})
	}
	compareAll(t, "rgba64le", 96, 64, list)
	compareAll(t, "yuv420p", 96, 64, list[2:3])
}

// BenchmarkColorCube measures the calculation of the table for each method.
func BenchmarkColorCube(b *testing.B) {
	from := avutil.Color{Primaries: avutil.PrimariesBT2020, Transfer: avutil.TransferSMPTE2084}
	to := avutil.Color{Primaries: avutil.PrimariesBT709, Transfer: avutil.TransferBT709}
	for i, name := range []string{"perceptual", "relative", "saturation", "absolute"} {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				newColorCube(newColorMapper(from, to, Intent(i)), 4)
			}
		})
	}
}

// BenchmarkColorLookup measures the conversion of a picture with the table.
func BenchmarkColorLookup(b *testing.B) {
	const width, height = 1920, 1080
	from := avutil.Color{Primaries: avutil.PrimariesBT709, Transfer: avutil.TransferBT709}
	to := avutil.Color{Primaries: avutil.PrimariesBT2020, Transfer: avutil.TransferSMPTE2084}
	src, _ := newPicture(avutil.PixelFormatRGBA64LE, width, height)
	dst, _ := newPicture(avutil.PixelFormatRGBA64LE, width, height)
	values := avutil.View[uint16](src.data[0])
	for i := range values {
		values[i] = uint16(i * 40503)
	}
	s := cubeStep(cubeFor(from, to, IntentSaturation, 4))
	b.SetBytes(width * height * 8)
	for b.Loop() {
		s.run(0, dst, src, 0, height)
	}
}
