// predicates and support tables for pixel formats
// Copyright (C) 2001-2012 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libswscale/swscale_internal.h and libswscale/format.c in FFmpeg 9.1.

package swscale

import (
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// format is a pixel format with its description and the questions that the scaler asks about it.
type format struct {
	avutil.PixelFormat
	*avutil.PixelDescriptor
}

// describe makes a format.
//
// Parameters:
//   - f: the pixel format.
func describe(f avutil.PixelFormat) format { return format{f, f.Descriptor()} }

// depth returns the number of bits in a value of the first component.
func (f format) depth() int { return f.Component[0].Depth }

// has tells if the format has all flags.
//
// Parameters:
//   - flags: the flags.
func (f format) has(flags avutil.PixelFlags) bool { return f.Flags&flags == flags }

func (f format) is16Bit() bool     { return f.depth() == 16 }
func (f format) is32Bit() bool     { return f.depth() == 32 }
func (f format) is9To14Bit() bool  { return f.depth() >= 9 && f.depth() <= 14 }
func (f format) isBigEndian() bool { return f.has(avutil.PixelBigEndian) }
func (f format) isFloat() bool     { return f.has(avutil.PixelFloat) }
func (f format) isBayer() bool     { return f.has(avutil.PixelBayer) }
func (f format) isRGB() bool       { return f.has(avutil.PixelRGB) }
func (f format) isYUV() bool       { return !f.isRGB() && f.Components >= 2 }
func (f format) isPlanar() bool    { return f.has(avutil.PixelPlanar) && f.Components >= 2 }
func (f format) isPlanarYUV() bool { return f.isPlanar() && f.isYUV() }
func (f format) isPlanarRGB() bool { return f.has(avutil.PixelPlanar | avutil.PixelRGB) }
func (f format) isPackedRGB() bool { return f.isRGB() && !f.has(avutil.PixelPlanar) }
func (f format) isPalette() bool   { return f.has(avutil.PixelPalette) }

// isMono tells if each pixel is one bit.
func (f format) isMono() bool {
	return f.PixelFormat == avutil.PixelFormatMONOBLACK || f.PixelFormat == avutil.PixelFormatMONOWHITE
}

// isAnyRGB tells if the format is RGB or black and white.
func (f format) isAnyRGB() bool { return f.isRGB() || f.isMono() }

// isGray tells if the format has only luma, and possibly alpha.
func (f format) isGray() bool {
	return !f.isPalette() && !f.has(avutil.PixelHardware) && f.Components <= 2 && !f.isMono()
}

// hasAlpha tells if the format has alpha. The colors of a palette also have alpha.
func (f format) hasAlpha() bool { return f.has(avutil.PixelAlpha) || f.isPalette() }

// isPacked tells if all components are in one plane.
func (f format) isPacked() bool {
	return f.Components >= 2 && !f.has(avutil.PixelPlanar) || f.isPalette() || f.isMono()
}

// isSemiPlanar tells if the two chroma components share a plane.
func (f format) isSemiPlanar() bool {
	return f.isPlanarYUV() && f.Component[1].Plane == f.Component[2].Plane
}

// inHighBits tells if the values are in the high bits of their words, with zeros below them.
func (f format) inHighBits() bool {
	if f.Flags&(avutil.PixelBitstream|avutil.PixelHardware) != 0 {
		return false
	}
	for _, c := range f.Component[:f.Components] {
		if c.Shift == 0 || (c.Shift+c.Depth)&7 != 0 {
			return false
		}
	}
	return true
}

// swapsChroma tells if V comes before U.
func (f format) swapsChroma() bool {
	if !f.isYUV() || f.Components < 3 || f.has(avutil.PixelAlpha) && f.Components < 4 {
		return false
	}
	u, v := f.Component[1], f.Component[2]
	if !f.isPlanarYUV() || f.isSemiPlanar() {
		return u.Offset > v.Offset
	}
	return u.Plane > v.Plane
}

// readsPalette tells if the scaler reads the format through a table of 256 colors.
func (f format) readsPalette() bool {
	switch f.PixelFormat {
	case avutil.PixelFormatPAL8, avutil.PixelFormatBGR4BYTE, avutil.PixelFormatBGR8, avutil.PixelFormatGRAY8,
		avutil.PixelFormatRGB4BYTE, avutil.PixelFormatRGB8:
		return true
	}
	return false
}

// isRGBInt tells if red is in the high bits when a pixel is an integer in the order of its format.
func (f format) isRGBInt() bool { return f.isMono() || rgbInts[f.PixelFormat] }

// isBGRInt tells if blue is in the high bits when a pixel is an integer in the order of its format.
func (f format) isBGRInt() bool { return f.isMono() || bgrInts[f.PixelFormat] }

// withOrder returns the format with the same components and the given byte order.
//
// Parameters:
//   - big: true for the big-endian format.
func (f format) withOrder(big bool) avutil.PixelFormat {
	name := f.Name
	if order := map[bool]string{false: "le", true: "be"}; strings.HasSuffix(name, order[!big]) {
		name = name[:len(name)-2] + order[big]
	}
	if other, err := avutil.ParsePixelFormat(name); err == nil {
		return other
	}
	return f.PixelFormat
}

// little returns the little-endian format with the same components.
func (f format) little() avutil.PixelFormat { return f.withOrder(false) }

// differsInOrder tells if the byte order is the only difference between two formats.
//
// Parameters:
//   - other: the second format.
func (f format) differsInOrder(other format) bool {
	return f.PixelFormat != other.PixelFormat && f.little() == other.little()
}

// planeShifts returns the base-2 logarithm of the subsampling of a plane.
//
// Parameters:
//   - plane: the index of the plane.
func (f format) planeShifts(plane int) (x, y int) {
	if plane == 1 || plane == 2 {
		return f.ChromaShiftX, f.ChromaShiftY
	}
	return 0, 0
}

// planes returns the number of planes, with the palette.
func (f format) planes() int {
	if f.isPalette() {
		return 2
	}
	return f.Planes()
}

// formatSet makes a set of formats from their names.
//
// Parameters:
//   - names: the names, with spaces between them. A name that ends with "+" is for the two byte orders.
func formatSet(names string) map[avutil.PixelFormat]bool {
	set := map[avutil.PixelFormat]bool{}
	add := func(name string) {
		f, err := avutil.ParsePixelFormat(name)
		if err != nil {
			panic("swscale: " + err.Error())
		}
		set[f] = true
	}
	for _, name := range strings.Fields(names) {
		if base, both := strings.CutSuffix(name, "+"); both {
			add(base + "le")
			add(base + "be")
		} else {
			add(name)
		}
	}
	return set
}

var (
	rgbInts = formatSet("rgb48+ bgra abgr rgb24 rgb565+ rgb555+ rgb444+ rgb8 rgb4 rgb4_byte rgba64+")
	bgrInts = formatSet("bgr48+ rgba argb bgr24 bgr565+ bgr555+ bgr444+ bgr8 bgr4 bgr4_byte bgra64+")

	// These formats are possible for the input and for the output.
	bothWays = formatSet(`yuv420p yuyv422 rgb24 bgr24 yuv422p yuv444p yuv410p yuv411p gray monow monob
		yuvj420p yuvj411p yuvj422p yuvj444p yvyu422 uyvy422 bgr8 bgr4_byte rgb8 rgb4_byte nv12 nv21
		argb rgba abgr bgra 0rgb rgb0 0bgr bgr0 gray9+ gray10+ gray12+ gray14+ gray16+
		yuv440p yuvj440p yuv440p10+ yuv440p12+ yuva420p yuva422p yuva444p yuva420p9+ yuva422p9+ yuva444p9+
		yuva420p10+ yuva422p10+ yuva444p10+ yuva420p16+ yuva422p16+ yuva444p16+ yuva422p12+ yuva444p12+
		rgb48+ rgba64+ rgb565+ rgb555+ bgr565+ bgr555+ rgb444+ bgr444+ bgr48+ bgra64+ ya8 ya16+
		yuv420p9+ yuv420p10+ yuv420p12+ yuv420p14+ yuv420p16+ yuv422p9+ yuv422p10+ yuv422p12+ yuv422p14+
		yuv422p16+ yuv444p9+ yuv444p10+ yuv444p12+ yuv444p14+ yuv444p16+ yuv444p10msb+ yuv444p12msb+
		gbrp gbrp9+ gbrp10+ gbrap10+ gbrp10msb+ gbrp12+ gbrp12msb+ gbrap12+ gbrp14+ gbrap14+ gbrp16+
		gbrpf32+ gbrapf32+ gbrap gbrap16+ xyz12+ ayuv64+ p010+ p012+ p016+ grayf32+ nv24 nv42
		y210le y212le y216le x2rgb10le x2bgr10le nv20+ p210+ p212+ p410+ p412+ p216+ p416+ nv16
		vuya vuyx xv30le xv36+ xv48+ ayuv uyva vyu444 v30xle`)

	inputOnly = formatSet(`pal8 uyyvyy411 gbrpf16+ gbrapf16+ grayf16+ yaf32+ yaf16+ rgbaf16+ rgbf16+ rgbf32+
		bayer_bggr8 bayer_rggb8 bayer_gbrg8 bayer_grbg8 bayer_bggr16+ bayer_rggb16+ bayer_gbrg16+ bayer_grbg16+`)

	outputOnly = formatSet("bgr4 rgb4")
)

// SupportsInput tells if a picture with a pixel format can be the source.
//
// Parameters:
//   - f: the pixel format.
func SupportsInput(f avutil.PixelFormat) bool { return bothWays[f] || inputOnly[f] }

// SupportsOutput tells if a picture with a pixel format can be the destination.
//
// Parameters:
//   - f: the pixel format.
func SupportsOutput(f avutil.PixelFormat) bool { return bothWays[f] || outputOnly[f] }

// SupportsSpace tells if the scaler can use a color matrix.
//
// Parameters:
//   - s: the matrix.
func SupportsSpace(s avutil.ColorSpace) bool {
	switch s {
	case avutil.SpaceUnspecified, avutil.SpaceRGB, avutil.SpaceBT709, avutil.SpaceBT470BG, avutil.SpaceSMPTE170M,
		avutil.SpaceFCC, avutil.SpaceSMPTE240M, avutil.SpaceBT2020NCL:
		return true
	}
	return false
}

// SupportsPrimaries tells if the scaler can use color primaries.
//
// Parameters:
//   - p: the primaries.
func SupportsPrimaries(p avutil.ColorPrimaries) bool {
	_, ok := p.Gamut()
	return ok || p == avutil.PrimariesUnspecified
}

// SupportsTransfer tells if the scaler can use a transfer function.
//
// Parameters:
//   - t: the transfer function.
func SupportsTransfer(t avutil.ColorTransfer) bool {
	_, ok := t.Display(1, 0)
	return ok || t == avutil.TransferUnspecified
}
