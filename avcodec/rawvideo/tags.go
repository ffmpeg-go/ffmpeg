// Tags of raw video
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavcodec/raw_pix_fmt_tags.h, libavcodec/raw.c in FFmpeg 9.1.

package rawvideo

import (
	"encoding/binary"

	"github.com/avsuite-go/ffmpeg/avutil"
)

// Tag returns the code of a pixel format in files with raw video, or zero if it has no code.
//
// Parameters:
//   - format: the pixel format.
func Tag(format avutil.PixelFormat) uint32 {
	for _, t := range tags {
		if t.format == format {
			return binary.LittleEndian.Uint32([]byte(t.tag))
		}
	}
	return 0
}

// Format returns the pixel format for a code in a file with raw video, or avutil.PixelNone.
//
// Parameters:
//   - tag: the code.
func Format(tag uint32) avutil.PixelFormat {
	text := string(binary.LittleEndian.AppendUint32(nil, tag))
	for _, t := range tags {
		if t.tag == text {
			return t.format
		}
	}
	return avutil.PixelNone
}

// AVIFormat returns the pixel format for a number of bits in an AVI file without a code, or avutil.PixelNone.
//
// Parameters:
//   - bits: the number of bits for one pixel.
func AVIFormat(bits int) avutil.PixelFormat {
	switch bits {
	case 1, 2, 4, 8:
		return avutil.PixelFormatPAL8
	case 12:
		return avutil.PixelFormatRGB444LE
	case 15, 16:
		return avutil.PixelFormatRGB555LE
	case 24:
		return avutil.PixelFormatBGR24
	case 32:
		return avutil.PixelFormatBGRA
	}
	return avutil.PixelNone
}

// MOVFormat returns the pixel format for a number of bits in a QuickTime file, or avutil.PixelNone.
//
// Parameters:
//   - bits: the number of bits for one pixel.
func MOVFormat(bits int) avutil.PixelFormat {
	switch bits {
	case 1, 2, 4, 8, 33:
		return avutil.PixelFormatPAL8
	case 16:
		return avutil.PixelFormatRGB555BE
	case 24:
		return avutil.PixelFormatRGB24
	case 32:
		return avutil.PixelFormatARGB
	}
	return avutil.PixelNone
}

// tags connects the pixel formats with their codes, which have four bytes. The first code of a format is the usual one.
var tags = []struct {
	format avutil.PixelFormat
	tag    string
}{
	{avutil.PixelFormatYUV420P, "I420"},
	{avutil.PixelFormatYUV420P, "IYUV"},
	{avutil.PixelFormatYUV420P, "yv12"},
	{avutil.PixelFormatYUV420P, "YV12"},
	{avutil.PixelFormatYUV410P, "YUV9"},
	{avutil.PixelFormatYUV410P, "YVU9"},
	{avutil.PixelFormatYUV411P, "Y41B"},
	{avutil.PixelFormatYUV422P, "Y42B"},
	{avutil.PixelFormatYUV422P, "P422"},
	{avutil.PixelFormatYUV422P, "YV16"},
	{avutil.PixelFormatYUVJ420P, "I420"},
	{avutil.PixelFormatYUVJ420P, "IYUV"},
	{avutil.PixelFormatYUVJ420P, "YV12"},
	{avutil.PixelFormatYUVJ422P, "Y42B"},
	{avutil.PixelFormatYUVJ422P, "P422"},
	{avutil.PixelFormatGRAY8, "Y800"},
	{avutil.PixelFormatGRAY8, "Y8  "},
	{avutil.PixelFormatYUYV422, "YUY2"},
	{avutil.PixelFormatYUYV422, "Y422"},
	{avutil.PixelFormatYUYV422, "V422"},
	{avutil.PixelFormatYUYV422, "VYUY"},
	{avutil.PixelFormatYUYV422, "YUNV"},
	{avutil.PixelFormatYUYV422, "YUYV"},
	{avutil.PixelFormatYVYU422, "YVYU"},
	{avutil.PixelFormatUYVY422, "UYVY"},
	{avutil.PixelFormatUYVY422, "HDYC"},
	{avutil.PixelFormatUYVY422, "UYNV"},
	{avutil.PixelFormatUYVY422, "UYNY"},
	{avutil.PixelFormatUYVY422, "uyv1"},
	{avutil.PixelFormatUYVY422, "2Vu1"},
	{avutil.PixelFormatUYVY422, "AVRn"},
	{avutil.PixelFormatUYVY422, "AV1x"},
	{avutil.PixelFormatUYVY422, "AVup"},
	{avutil.PixelFormatUYVY422, "VDTZ"},
	{avutil.PixelFormatUYVY422, "auv2"},
	{avutil.PixelFormatUYVY422, "cyuv"},
	{avutil.PixelFormatUYYVYY411, "Y411"},
	{avutil.PixelFormatGRAY8, "GREY"},
	{avutil.PixelFormatNV12, "NV12"},
	{avutil.PixelFormatNV21, "NV21"},
	{avutil.PixelFormatVUYA, "AYUV"},
	{avutil.PixelFormatXV30LE, "Y410"},
	{avutil.PixelFormatXV48LE, "Y416"},
	{avutil.PixelFormatY210LE, "Y210"},
	{avutil.PixelFormatY216LE, "Y216"},
	{avutil.PixelFormatRGB555LE, "RGB\x0f"},
	{avutil.PixelFormatBGR555LE, "BGR\x0f"},
	{avutil.PixelFormatRGB565LE, "RGB\x10"},
	{avutil.PixelFormatBGR565LE, "BGR\x10"},
	{avutil.PixelFormatRGB555BE, "\x0fBGR"},
	{avutil.PixelFormatBGR555BE, "\x0fRGB"},
	{avutil.PixelFormatRGB565BE, "\x10BGR"},
	{avutil.PixelFormatBGR565BE, "\x10RGB"},
	{avutil.PixelFormatRGB444LE, "RGB\x0c"},
	{avutil.PixelFormatBGR444LE, "BGR\x0c"},
	{avutil.PixelFormatRGB444BE, "\x0cBGR"},
	{avutil.PixelFormatBGR444BE, "\x0cRGB"},
	{avutil.PixelFormatRGBA64LE, "RBA\x40"},
	{avutil.PixelFormatBGRA64LE, "BRA\x40"},
	{avutil.PixelFormatRGBA64BE, "\x40RBA"},
	{avutil.PixelFormatBGRA64BE, "\x40BRA"},
	{avutil.PixelFormatRGBA, "RGBA"},
	{avutil.PixelFormatRGB0, "RGB\x00"},
	{avutil.PixelFormatBGRA, "BGRA"},
	{avutil.PixelFormatBGR0, "BGR\x00"},
	{avutil.PixelFormatABGR, "ABGR"},
	{avutil.PixelFormat0BGR, "\x00BGR"},
	{avutil.PixelFormatARGB, "ARGB"},
	{avutil.PixelFormat0RGB, "\x00RGB"},
	{avutil.PixelFormatRGB24, "RGB\x18"},
	{avutil.PixelFormatBGR24, "BGR\x18"},
	{avutil.PixelFormatYUV411P, "411P"},
	{avutil.PixelFormatYUV422P, "422P"},
	{avutil.PixelFormatYUVJ422P, "422P"},
	{avutil.PixelFormatYUV440P, "440P"},
	{avutil.PixelFormatYUVJ440P, "440P"},
	{avutil.PixelFormatYUV444P, "444P"},
	{avutil.PixelFormatYUVJ444P, "444P"},
	{avutil.PixelFormatMONOWHITE, "B1W0"},
	{avutil.PixelFormatMONOBLACK, "B0W1"},
	{avutil.PixelFormatBGR8, "BGR\x08"},
	{avutil.PixelFormatRGB8, "RGB\x08"},
	{avutil.PixelFormatBGR4, "BGR\x04"},
	{avutil.PixelFormatRGB4, "RGB\x04"},
	{avutil.PixelFormatRGB4BYTE, "B4BY"},
	{avutil.PixelFormatBGR4BYTE, "R4BY"},
	{avutil.PixelFormatRGB48LE, "RGB\x30"},
	{avutil.PixelFormatRGB48BE, "\x30RGB"},
	{avutil.PixelFormatBGR48LE, "BGR\x30"},
	{avutil.PixelFormatBGR48BE, "\x30BGR"},
	{avutil.PixelFormatGRAY9LE, "Y1\x00\x09"},
	{avutil.PixelFormatGRAY9BE, "\x09\x001Y"},
	{avutil.PixelFormatGRAY10LE, "Y1\x00\x0a"},
	{avutil.PixelFormatGRAY10BE, "\x0a\x001Y"},
	{avutil.PixelFormatGRAY12LE, "Y1\x00\x0c"},
	{avutil.PixelFormatGRAY12BE, "\x0c\x001Y"},
	{avutil.PixelFormatGRAY14LE, "Y1\x00\x0e"},
	{avutil.PixelFormatGRAY14BE, "\x0e\x001Y"},
	{avutil.PixelFormatGRAY16LE, "Y1\x00\x10"},
	{avutil.PixelFormatGRAY16BE, "\x10\x001Y"},
	{avutil.PixelFormatYUV420P9LE, "Y3\x0b\x09"},
	{avutil.PixelFormatYUV420P9BE, "\x09\x0b3Y"},
	{avutil.PixelFormatYUV422P9LE, "Y3\x0a\x09"},
	{avutil.PixelFormatYUV422P9BE, "\x09\x0a3Y"},
	{avutil.PixelFormatYUV444P9LE, "Y3\x00\x09"},
	{avutil.PixelFormatYUV444P9BE, "\x09\x003Y"},
	{avutil.PixelFormatYUV420P10LE, "Y3\x0b\x0a"},
	{avutil.PixelFormatYUV420P10BE, "\x0a\x0b3Y"},
	{avutil.PixelFormatYUV422P10LE, "Y3\x0a\x0a"},
	{avutil.PixelFormatYUV422P10BE, "\x0a\x0a3Y"},
	{avutil.PixelFormatYUV444P10LE, "Y3\x00\x0a"},
	{avutil.PixelFormatYUV444P10BE, "\x0a\x003Y"},
	{avutil.PixelFormatYUV420P12LE, "Y3\x0b\x0c"},
	{avutil.PixelFormatYUV420P12BE, "\x0c\x0b3Y"},
	{avutil.PixelFormatYUV422P12LE, "Y3\x0a\x0c"},
	{avutil.PixelFormatYUV422P12BE, "\x0c\x0a3Y"},
	{avutil.PixelFormatYUV444P12LE, "Y3\x00\x0c"},
	{avutil.PixelFormatYUV444P12BE, "\x0c\x003Y"},
	{avutil.PixelFormatYUV420P14LE, "Y3\x0b\x0e"},
	{avutil.PixelFormatYUV420P14BE, "\x0e\x0b3Y"},
	{avutil.PixelFormatYUV422P14LE, "Y3\x0a\x0e"},
	{avutil.PixelFormatYUV422P14BE, "\x0e\x0a3Y"},
	{avutil.PixelFormatYUV444P14LE, "Y3\x00\x0e"},
	{avutil.PixelFormatYUV444P14BE, "\x0e\x003Y"},
	{avutil.PixelFormatYUV420P16LE, "Y3\x0b\x10"},
	{avutil.PixelFormatYUV420P16BE, "\x10\x0b3Y"},
	{avutil.PixelFormatYUV422P16LE, "Y3\x0a\x10"},
	{avutil.PixelFormatYUV422P16BE, "\x10\x0a3Y"},
	{avutil.PixelFormatYUV444P16LE, "Y3\x00\x10"},
	{avutil.PixelFormatYUV444P16BE, "\x10\x003Y"},
	{avutil.PixelFormatYUVA420P, "Y4\x0b\x08"},
	{avutil.PixelFormatYUVA422P, "Y4\x0a\x08"},
	{avutil.PixelFormatYUVA444P, "Y4\x00\x08"},
	{avutil.PixelFormatYA8, "Y2\x00\x08"},
	{avutil.PixelFormatPAL8, "PAL\x08"},
	{avutil.PixelFormatYUVA420P9LE, "Y4\x0b\x09"},
	{avutil.PixelFormatYUVA420P9BE, "\x09\x0b4Y"},
	{avutil.PixelFormatYUVA422P9LE, "Y4\x0a\x09"},
	{avutil.PixelFormatYUVA422P9BE, "\x09\x0a4Y"},
	{avutil.PixelFormatYUVA444P9LE, "Y4\x00\x09"},
	{avutil.PixelFormatYUVA444P9BE, "\x09\x004Y"},
	{avutil.PixelFormatYUVA420P10LE, "Y4\x0b\x0a"},
	{avutil.PixelFormatYUVA420P10BE, "\x0a\x0b4Y"},
	{avutil.PixelFormatYUVA422P10LE, "Y4\x0a\x0a"},
	{avutil.PixelFormatYUVA422P10BE, "\x0a\x0a4Y"},
	{avutil.PixelFormatYUVA444P10LE, "Y4\x00\x0a"},
	{avutil.PixelFormatYUVA444P10BE, "\x0a\x004Y"},
	{avutil.PixelFormatYUVA422P12LE, "Y4\x0a\x0c"},
	{avutil.PixelFormatYUVA422P12BE, "\x0c\x0a4Y"},
	{avutil.PixelFormatYUVA444P12LE, "Y4\x00\x0c"},
	{avutil.PixelFormatYUVA444P12BE, "\x0c\x004Y"},
	{avutil.PixelFormatYUVA420P16LE, "Y4\x0b\x10"},
	{avutil.PixelFormatYUVA420P16BE, "\x10\x0b4Y"},
	{avutil.PixelFormatYUVA422P16LE, "Y4\x0a\x10"},
	{avutil.PixelFormatYUVA422P16BE, "\x10\x0a4Y"},
	{avutil.PixelFormatYUVA444P16LE, "Y4\x00\x10"},
	{avutil.PixelFormatYUVA444P16BE, "\x10\x004Y"},
	{avutil.PixelFormatGBRP, "G3\x00\x08"},
	{avutil.PixelFormatGBRP9LE, "G3\x00\x09"},
	{avutil.PixelFormatGBRP9BE, "\x09\x003G"},
	{avutil.PixelFormatGBRP10LE, "G3\x00\x0a"},
	{avutil.PixelFormatGBRP10BE, "\x0a\x003G"},
	{avutil.PixelFormatGBRP12LE, "G3\x00\x0c"},
	{avutil.PixelFormatGBRP12BE, "\x0c\x003G"},
	{avutil.PixelFormatGBRP14LE, "G3\x00\x0e"},
	{avutil.PixelFormatGBRP14BE, "\x0e\x003G"},
	{avutil.PixelFormatGBRP16LE, "G3\x00\x10"},
	{avutil.PixelFormatGBRP16BE, "\x10\x003G"},
	{avutil.PixelFormatGBRPF16LE, "G3\x00\x11"},
	{avutil.PixelFormatGBRPF16BE, "\x11\x003G"},
	{avutil.PixelFormatGBRPF32LE, "G3\x00\x21"},
	{avutil.PixelFormatGBRPF32BE, "\x21\x003G"},
	{avutil.PixelFormatGBRAP, "G4\x00\x08"},
	{avutil.PixelFormatGBRAP10LE, "G4\x00\x0a"},
	{avutil.PixelFormatGBRAP10BE, "\x0a\x004G"},
	{avutil.PixelFormatGBRAP12LE, "G4\x00\x0c"},
	{avutil.PixelFormatGBRAP12BE, "\x0c\x004G"},
	{avutil.PixelFormatGBRAP14LE, "G4\x00\x0e"},
	{avutil.PixelFormatGBRAP14BE, "\x0e\x004G"},
	{avutil.PixelFormatGBRAP16LE, "G4\x00\x10"},
	{avutil.PixelFormatGBRAP16BE, "\x10\x004G"},
	{avutil.PixelFormatGBRAPF16LE, "G4\x00\x11"},
	{avutil.PixelFormatGBRAPF16BE, "\x11\x004G"},
	{avutil.PixelFormatGBRAPF32LE, "G4\x00\x21"},
	{avutil.PixelFormatGBRAPF32BE, "\x21\x004G"},
	{avutil.PixelFormatXYZ12LE, "XYZ\x24"},
	{avutil.PixelFormatXYZ12BE, "\x24ZYX"},
	{avutil.PixelFormatBAYERBGGR8, "\xbaBG\x08"},
	{avutil.PixelFormatBAYERBGGR16LE, "\xbaBG\x10"},
	{avutil.PixelFormatBAYERBGGR16BE, "\x10GB\xba"},
	{avutil.PixelFormatBAYERRGGB8, "\xbaRG\x08"},
	{avutil.PixelFormatBAYERRGGB16LE, "\xbaRG\x10"},
	{avutil.PixelFormatBAYERRGGB16BE, "\x10GR\xba"},
	{avutil.PixelFormatBAYERGBRG8, "\xbaGB\x08"},
	{avutil.PixelFormatBAYERGBRG16LE, "\xbaGB\x10"},
	{avutil.PixelFormatBAYERGBRG16BE, "\x10BG\xba"},
	{avutil.PixelFormatBAYERGRBG8, "\xbaGR\x08"},
	{avutil.PixelFormatBAYERGRBG16LE, "\xbaGR\x10"},
	{avutil.PixelFormatBAYERGRBG16BE, "\x10RG\xba"},
	{avutil.PixelFormatYUV420P, "R420"},
	{avutil.PixelFormatYUV411P, "R411"},
	{avutil.PixelFormatUYVY422, "2vuy"},
	{avutil.PixelFormatUYVY422, "2Vuy"},
	{avutil.PixelFormatUYVY422, "AVUI"},
	{avutil.PixelFormatUYVY422, "bxyv"},
	{avutil.PixelFormatYUYV422, "yuv2"},
	{avutil.PixelFormatYUYV422, "yuvs"},
	{avutil.PixelFormatYUYV422, "DVOO"},
	{avutil.PixelFormatVYU444, "v308"},
	{avutil.PixelFormatUYVA, "v408"},
	{avutil.PixelFormatV30XLE, "v410"},
	{avutil.PixelFormatAYUV, "y408"},
	{avutil.PixelFormatRGB555LE, "L555"},
	{avutil.PixelFormatRGB565LE, "L565"},
	{avutil.PixelFormatRGB565BE, "B565"},
	{avutil.PixelFormatBGR24, "24BG"},
	{avutil.PixelFormatBGR24, "bxbg"},
	{avutil.PixelFormatBGRA, "BGRA"},
	{avutil.PixelFormatRGBA, "RGBA"},
	{avutil.PixelFormatRGB24, "bxrg"},
	{avutil.PixelFormatABGR, "ABGR"},
	{avutil.PixelFormatGRAY16BE, "b16g"},
	{avutil.PixelFormatRGB48BE, "b48r"},
	{avutil.PixelFormatRGBA64BE, "b64a"},
	{avutil.PixelFormatBAYERRGGB16BE, "BGGR"},
	{avutil.PixelFormatYUV410P, "I410"},
	{avutil.PixelFormatYUV411P, "I411"},
	{avutil.PixelFormatYUV422P, "I422"},
	{avutil.PixelFormatYUV440P, "I440"},
	{avutil.PixelFormatYUV444P, "I444"},
	{avutil.PixelFormatYUVJ420P, "J420"},
	{avutil.PixelFormatYUVJ422P, "J422"},
	{avutil.PixelFormatYUVJ440P, "J440"},
	{avutil.PixelFormatYUVJ444P, "J444"},
	{avutil.PixelFormatYUVA444P, "YUVA"},
	{avutil.PixelFormatYUVA420P, "I40A"},
	{avutil.PixelFormatYUVA422P, "I42A"},
	{avutil.PixelFormatRGB8, "RGB2"},
	{avutil.PixelFormatRGB555LE, "RV15"},
	{avutil.PixelFormatRGB565LE, "RV16"},
	{avutil.PixelFormatBGR24, "RV24"},
	{avutil.PixelFormatBGR0, "RV32"},
	{avutil.PixelFormatRGBA, "AV32"},
	{avutil.PixelFormatYUV420P9LE, "I09L"},
	{avutil.PixelFormatYUV420P9BE, "I09B"},
	{avutil.PixelFormatYUV422P9LE, "I29L"},
	{avutil.PixelFormatYUV422P9BE, "I29B"},
	{avutil.PixelFormatYUV444P9LE, "I49L"},
	{avutil.PixelFormatYUV444P9BE, "I49B"},
	{avutil.PixelFormatYUV420P10LE, "I0AL"},
	{avutil.PixelFormatYUV420P10BE, "I0AB"},
	{avutil.PixelFormatYUV422P10LE, "I2AL"},
	{avutil.PixelFormatYUV422P10BE, "I2AB"},
	{avutil.PixelFormatYUV444P10LE, "I4AL"},
	{avutil.PixelFormatYUV444P10BE, "I4AB"},
	{avutil.PixelFormatYUV420P12LE, "I0CL"},
	{avutil.PixelFormatYUV420P12BE, "I0CB"},
	{avutil.PixelFormatYUV422P12LE, "I2CL"},
	{avutil.PixelFormatYUV422P12BE, "I2CB"},
	{avutil.PixelFormatYUV444P12LE, "I4CL"},
	{avutil.PixelFormatYUV444P12BE, "I4CB"},
	{avutil.PixelFormatYUV420P16LE, "I0FL"},
	{avutil.PixelFormatYUV420P16BE, "I0FB"},
	{avutil.PixelFormatYUV444P16LE, "I4FL"},
	{avutil.PixelFormatYUV444P16BE, "I4FB"},
	{avutil.PixelFormatRGB565LE, "\x03\x00\x00\x00"},
	{avutil.PixelFormatYUV444P, "YV24"},
}
