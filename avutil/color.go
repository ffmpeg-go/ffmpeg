// color properties of video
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

// Ported to Go from libavutil/pixdesc.c and libavutil/pixfmt.h in FFmpeg 9.1.

package avutil

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
)

// Color contains the color properties of a video frame. The zero value shows that no property is known.
type Color struct {
	Space     ColorSpace
	Range     ColorRange
	Primaries ColorPrimaries
	Transfer  ColorTransfer
	Location  ChromaLocation
	Alpha     AlphaMode
}

// Override replaces the properties that are known in a different set. It does not replace the alpha mode.
//
// Parameters:
//   - other: the set that has priority.
func (c *Color) Override(other Color) {
	if other.Space != SpaceUnspecified {
		c.Space = other.Space
	}
	if other.Range != 0 {
		c.Range = other.Range
	}
	if other.Primaries != PrimariesUnspecified {
		c.Primaries = other.Primaries
	}
	if other.Transfer != TransferUnspecified {
		c.Transfer = other.Transfer
	}
	if other.Location != ChromaUnspecified {
		c.Location = other.Location
	}
}

// colorNames connects the values of a color property with their FFmpeg names.
type colorNames map[int]string

// name returns the name of a value.
func (n colorNames) name(v int) string {
	if name, ok := n[v]; ok {
		return name
	}
	return strconv.Itoa(v)
}

// parse returns the value with a name or a number.
//
// Parameters:
//   - s: the text.
//   - code: true if a number is a code of H.273, in which 0 and 2 have a different meaning.
func (n colorNames) parse(s string, code bool) (int, error) {
	for _, v := range slices.Sorted(maps.Keys(n)) {
		if n[v] == s {
			return v, nil
		}
	}
	if v, err := strconv.Atoi(s); err == nil {
		if code {
			v = int(FromColorCode[ColorSpace](v))
		}
		if _, ok := n[v]; ok {
			return v, nil
		}
	}
	return 0, fmt.Errorf("unknown color property %q", s)
}

// FromColorCode converts a code of ITU-T H.273, which files use, to a color property.
//
// Parameters:
//   - code: the code.
func FromColorCode[T ColorPrimaries | ColorTransfer | ColorSpace](code int) T {
	if code == 0 || code == 2 {
		return T(2 - code)
	}
	return T(code)
}

// KnownColor is the same as [FromColorCode], but the result is the unspecified value if FFmpeg has no name for the code.
//
// Parameters:
//   - code: the code.
func KnownColor[T ColorPrimaries | ColorTransfer | ColorSpace](code int) T {
	v := FromColorCode[T](code)
	var names colorNames
	switch any(v).(type) {
	case ColorPrimaries:
		names = colorPrimariesNames
	case ColorTransfer:
		names = colorTransferNames
	case ColorSpace:
		names = colorSpaceNames
	}
	if _, known := names[int(v)]; !known {
		return T(0)
	}
	return v
}

// ColorCode converts a color property to the code of ITU-T H.273.
//
// Parameters:
//   - v: the property.
func ColorCode[T ColorPrimaries | ColorTransfer | ColorSpace](v T) int {
	return int(FromColorCode[T](int(v)))
}

// ColorPrimaries is the colors of the red, green and blue light.
//
// The values are the codes of ITU-T H.273 with one change: 0 is the code 2 (not known), and 2 is the code 0.
type ColorPrimaries int

// These are the values of [ColorPrimaries].
const (
	PrimariesBT709       ColorPrimaries = 1
	PrimariesUnspecified ColorPrimaries = 0
	PrimariesBT470M      ColorPrimaries = 4
	PrimariesBT470BG     ColorPrimaries = 5
	PrimariesSMPTE170M   ColorPrimaries = 6
	PrimariesSMPTE240M   ColorPrimaries = 7
	PrimariesFilm        ColorPrimaries = 8
	PrimariesBT2020      ColorPrimaries = 9
	PrimariesSMPTE428    ColorPrimaries = 10
	PrimariesSMPTE431    ColorPrimaries = 11
	PrimariesSMPTE432    ColorPrimaries = 12
	PrimariesEBU3213     ColorPrimaries = 22
	PrimariesVGamut      ColorPrimaries = 256
)

// colorPrimariesNames gives the FFmpeg name of each value.
var colorPrimariesNames = colorNames{
	0:   "unknown",
	1:   "bt709",
	2:   "reserved",
	3:   "reserved",
	4:   "bt470m",
	5:   "bt470bg",
	6:   "smpte170m",
	7:   "smpte240m",
	8:   "film",
	9:   "bt2020",
	10:  "smpte428",
	11:  "smpte431",
	12:  "smpte432",
	22:  "ebu3213",
	256: "vgamut",
}

// String returns the FFmpeg name.
func (v ColorPrimaries) String() string { return colorPrimariesNames.name(int(v)) }

// ParseColorPrimaries returns the value with an FFmpeg name or with a code of H.273.
func ParseColorPrimaries(s string) (ColorPrimaries, error) {
	v, err := colorPrimariesNames.parse(s, true)
	return ColorPrimaries(v), err
}

// ColorTransfer is the function from light to values.
//
// The values are the codes of ITU-T H.273 with one change: 0 is the code 2 (not known), and 2 is the code 0.
type ColorTransfer int

// These are the values of [ColorTransfer].
const (
	TransferBT709       ColorTransfer = 1
	TransferUnspecified ColorTransfer = 0
	TransferGamma22     ColorTransfer = 4
	TransferGamma28     ColorTransfer = 5
	TransferSMPTE170M   ColorTransfer = 6
	TransferSMPTE240M   ColorTransfer = 7
	TransferLinear      ColorTransfer = 8
	TransferLog         ColorTransfer = 9
	TransferLogSqrt     ColorTransfer = 10
	TransferIEC6196624  ColorTransfer = 11
	TransferBT1361ECG   ColorTransfer = 12
	TransferIEC6196621  ColorTransfer = 13
	TransferBT202010    ColorTransfer = 14
	TransferBT202012    ColorTransfer = 15
	TransferSMPTE2084   ColorTransfer = 16
	TransferSMPTE428    ColorTransfer = 17
	TransferAribStdB67  ColorTransfer = 18
	TransferVLog        ColorTransfer = 256
)

// colorTransferNames gives the FFmpeg name of each value.
var colorTransferNames = colorNames{
	0:   "unknown",
	1:   "bt709",
	2:   "reserved",
	3:   "reserved",
	4:   "bt470m",
	5:   "bt470bg",
	6:   "smpte170m",
	7:   "smpte240m",
	8:   "linear",
	9:   "log100",
	10:  "log316",
	11:  "iec61966-2-4",
	12:  "bt1361e",
	13:  "iec61966-2-1",
	14:  "bt2020-10",
	15:  "bt2020-12",
	16:  "smpte2084",
	17:  "smpte428",
	18:  "arib-std-b67",
	256: "vlog",
}

// String returns the FFmpeg name.
func (v ColorTransfer) String() string { return colorTransferNames.name(int(v)) }

// ParseColorTransfer returns the value with an FFmpeg name or with a code of H.273.
func ParseColorTransfer(s string) (ColorTransfer, error) {
	v, err := colorTransferNames.parse(s, true)
	return ColorTransfer(v), err
}

// ColorSpace is the matrix that converts RGB to YUV.
//
// The values are the codes of ITU-T H.273 with one change: 0 is the code 2 (not known), and 2 is the code 0.
type ColorSpace int

// These are the values of [ColorSpace].
const (
	SpaceRGB              ColorSpace = 2
	SpaceBT709            ColorSpace = 1
	SpaceUnspecified      ColorSpace = 0
	SpaceFCC              ColorSpace = 4
	SpaceBT470BG          ColorSpace = 5
	SpaceSMPTE170M        ColorSpace = 6
	SpaceSMPTE240M        ColorSpace = 7
	SpaceYCgCo            ColorSpace = 8
	SpaceBT2020NCL        ColorSpace = 9
	SpaceBT2020CL         ColorSpace = 10
	SpaceSMPTE2085        ColorSpace = 11
	SpaceChromaDerivedNCL ColorSpace = 12
	SpaceChromaDerivedCL  ColorSpace = 13
	SpaceICtCp            ColorSpace = 14
	SpaceIPTC2            ColorSpace = 15
	SpaceYCgCoRe          ColorSpace = 16
	SpaceYCgCoRo          ColorSpace = 17
)

// colorSpaceNames gives the FFmpeg name of each value.
var colorSpaceNames = colorNames{
	0:  "unknown",
	1:  "bt709",
	2:  "gbr",
	3:  "reserved",
	4:  "fcc",
	5:  "bt470bg",
	6:  "smpte170m",
	7:  "smpte240m",
	8:  "ycgco",
	9:  "bt2020nc",
	10: "bt2020c",
	11: "smpte2085",
	12: "chroma-derived-nc",
	13: "chroma-derived-c",
	14: "ictcp",
	15: "ipt-c2",
	16: "ycgco-re",
	17: "ycgco-ro",
}

// String returns the FFmpeg name.
func (v ColorSpace) String() string { return colorSpaceNames.name(int(v)) }

// ParseColorSpace returns the value with an FFmpeg name or with a code of H.273.
func ParseColorSpace(s string) (ColorSpace, error) {
	v, err := colorSpaceNames.parse(s, true)
	return ColorSpace(v), err
}

// ColorRange is the part of the numbers that the values use. The limited range is 16 to 235 for 8-bit luma, and 16 to 240 for 8-bit chroma.
type ColorRange int

// These are the values of [ColorRange].
const (
	RangeUnknown ColorRange = 0
	RangeLimited ColorRange = 1
	RangeFull    ColorRange = 2
)

// colorRangeNames gives the FFmpeg name of each value.
var colorRangeNames = colorNames{
	0: "unknown",
	1: "tv",
	2: "pc",
}

// String returns the FFmpeg name.
func (v ColorRange) String() string { return colorRangeNames.name(int(v)) }

// ParseColorRange returns the value with an FFmpeg name or number.
func ParseColorRange(s string) (ColorRange, error) {
	v, err := colorRangeNames.parse(s, false)
	return ColorRange(v), err
}

// ChromaLocation is the position of a chroma sample relative to the luma samples.
type ChromaLocation int

// These are the values of [ChromaLocation].
const (
	ChromaUnspecified ChromaLocation = 0
	ChromaLeft        ChromaLocation = 1
	ChromaCenter      ChromaLocation = 2
	ChromaTopleft     ChromaLocation = 3
	ChromaTop         ChromaLocation = 4
	ChromaBottomleft  ChromaLocation = 5
	ChromaBottom      ChromaLocation = 6
)

// chromaLocationNames gives the FFmpeg name of each value.
var chromaLocationNames = colorNames{
	0: "unspecified",
	1: "left",
	2: "center",
	3: "topleft",
	4: "top",
	5: "bottomleft",
	6: "bottom",
}

// String returns the FFmpeg name.
func (v ChromaLocation) String() string { return chromaLocationNames.name(int(v)) }

// ParseChromaLocation returns the value with an FFmpeg name or number.
func ParseChromaLocation(s string) (ChromaLocation, error) {
	v, err := chromaLocationNames.parse(s, false)
	return ChromaLocation(v), err
}

// AlphaMode is the relation between the alpha component and the colors.
type AlphaMode int

// These are the values of [AlphaMode].
const (
	AlphaUnspecified   AlphaMode = 0
	AlphaPremultiplied AlphaMode = 1
	AlphaStraight      AlphaMode = 2
)

// alphaModeNames gives the FFmpeg name of each value.
var alphaModeNames = colorNames{
	0: "unspecified",
	1: "premultiplied",
	2: "straight",
}

// String returns the FFmpeg name.
func (v AlphaMode) String() string { return alphaModeNames.name(int(v)) }

// ParseAlphaMode returns the value with an FFmpeg name or number.
func ParseAlphaMode(s string) (AlphaMode, error) {
	v, err := alphaModeNames.parse(s, false)
	return AlphaMode(v), err
}

// ColorSpaces returns all color spaces, in the order of their codes. Reserved codes are not included.
func ColorSpaces() []ColorSpace {
	var all []ColorSpace
	for v, name := range colorSpaceNames {
		if name != "reserved" {
			all = append(all, ColorSpace(v))
		}
	}
	slices.Sort(all)
	return all
}
