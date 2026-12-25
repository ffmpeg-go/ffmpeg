// pixel format descriptor
// Copyright (c) 2009 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavutil/pixdesc.c in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"slices"
	"strings"
)

// PixelFormat is the arrangement of the pixels in a video frame.
type PixelFormat int

// PixelNone is the value of a pixel format that is not known.
const PixelNone PixelFormat = 0

// PixelFlags gives properties of a pixel format.
type PixelFlags uint

const (
	PixelBigEndian PixelFlags = 1 << iota
	PixelPalette              // The second plane is a palette of 256 colors with 32 bits each.
	PixelBitstream            // The values are not aligned to bytes.
	PixelHardware             // The frame is in the memory of a device.
	PixelPlanar               // At least one component has its own plane.
	PixelRGB
	PixelAlpha
	PixelBayer
	PixelFloat
	PixelXYZ
)

// PixelComponent tells where the values of one component are.
type PixelComponent struct {
	Plane  int // The index of the plane.
	Step   int // The distance between two horizontal values, in bytes, or in bits for a bitstream format.
	Offset int // The position of the first value, in the same unit as Step.
	Shift  int // The number of low bits to remove.
	Depth  int // The number of bits in a value.
}

// PixelDescriptor describes a pixel format.
type PixelDescriptor struct {
	Name         string
	Aliases      string // Other names, with a comma between them.
	Components   int    // The number of components, from 1 to 4.
	ChromaShiftX int    // The base-2 logarithm of the horizontal chroma subsampling.
	ChromaShiftY int    // The base-2 logarithm of the vertical chroma subsampling.
	Flags        PixelFlags
	Component    [4]PixelComponent
}

// ParsePixelFormat returns the format with an FFmpeg name. If the byte order is not in the name, the result
// has the byte order of the machine.
//
// Parameters:
//   - name: the name, such as "yuv420p" or "rgb565".
func ParsePixelFormat(name string) (PixelFormat, error) {
	little := View[uint16]([]byte{1, 0, 0, 0, 0, 0, 0, 0})[0] == 1
	order, rgb32, bgr32 := "be", "argb", "abgr"
	if little {
		order, rgb32, bgr32 = "le", "bgra", "rgba"
	}
	switch name {
	case "rgb32":
		name = rgb32
	case "bgr32":
		name = bgr32
	}
	for _, candidate := range []string{name, name + order} {
		for f, d := range pixelDescriptors {
			if name != "" && (d.Name == candidate || slices.Contains(strings.Split(d.Aliases, ","), candidate)) {
				return PixelFormat(f), nil
			}
		}
	}
	return PixelNone, fmt.Errorf("unknown pixel format %q", name)
}

// Descriptor returns the description of a format. For an unknown format, the description is empty.
func (f PixelFormat) Descriptor() *PixelDescriptor {
	if f < 0 || int(f) >= len(pixelDescriptors) {
		f = PixelNone
	}
	return &pixelDescriptors[f]
}

// String returns the FFmpeg name of the format.
func (f PixelFormat) String() string {
	if name := f.Descriptor().Name; name != "" {
		return name
	}
	return "none"
}

// PixelFormats returns all pixel formats.
func PixelFormats() []PixelFormat {
	formats := make([]PixelFormat, 0, len(pixelDescriptors))
	for f := range pixelDescriptors[1:] {
		formats = append(formats, PixelFormat(f+1))
	}
	return formats
}

// BitsPerPixel returns the mean number of bits for one pixel, without padding bits.
func (d *PixelDescriptor) BitsPerPixel() int {
	subsampling := d.ChromaShiftX + d.ChromaShiftY
	bits := 0
	for c, component := range d.Component[:d.Components] {
		if c == 1 || c == 2 {
			bits += component.Depth
		} else {
			bits += component.Depth << subsampling
		}
	}
	return bits >> subsampling
}

// Planes returns the number of planes, without a palette.
func (d *PixelDescriptor) Planes() int {
	planes := 0
	for _, component := range d.Component[:d.Components] {
		planes = max(planes, component.Plane+1)
	}
	return planes
}
