// Headers of JPEG pictures
// Copyright (c) 2000, 2001 Fabrice Bellard
// Copyright (c) 2003 Alex Beregszaszi
// Copyright (c) 2003-2004 Michael Niedermayer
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

// Ported to Go from libavcodec/mjpegdec.c in FFmpeg 9.1.

package mjpeg

import (
	"encoding/binary"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the markers that are important here.
const (
	markerFirstFrame = 0xC0 // SOF0
	markerLastFrame  = 0xCF
	markerLossless   = 0xC3
	markerHuffman    = 0xC4
	markerExtension  = 0xC8
	markerArithmetic = 0xCC
	markerStart      = 0xD8
	markerScan       = 0xDA
	markerEnd        = 0xD9
	markerQuantizer  = 0xDB
	markerRestarts   = 0xDD
	markerJFIF       = 0xE0
	markerAPP1       = 0xE1
	markerAPP2       = 0xE2
	markerAdobe      = 0xEE
	markerAPP15      = 0xEF
	markerLS         = 0xF7 // SOF55
	markerParameters = 0xF8 // LSE
	markerComment    = 0xFE
	markerRestart    = 0xD0 // RST0
	lastRestart      = 0xD7
)

// header contains the properties of a picture.
type header struct {
	kind          byte // The marker of the header.
	bits          int
	width, height int
	components    string // The names of the components, with one byte for each.
	sampling      uint32 // The width and the height of the blocks of each component, with 4 bits for each number.
	aspect        avutil.Rational
	isRGB         bool // The picture has the colors red, green and blue.
}

// read reads the segments up to the first scan.
//
// Parameters:
//   - data: the picture.
func (h *header) read(data []byte) {
	*h = header{aspect: avutil.Rational{Den: 1}}
	for len(data) >= 4 {
		if data[0] != 0xFF || data[1] < markerFirstFrame || data[1] == markerStart || data[1] == 0xFF {
			data = data[1:]
			continue
		}
		size := int(binary.BigEndian.Uint16(data[2:]))
		segment := data[4:max(min(2+size, len(data)), 4)]
		switch marker := data[1]; {
		case marker == markerScan:
			return
		case marker == markerHuffman || marker == markerExtension || marker == markerArithmetic:
		case marker >= markerFirstFrame && marker <= markerLastFrame:
			h.readFrame(marker, segment)
		case marker == markerJFIF && len(segment) >= 12 && string(segment[:4]) == "JFIF":
			aspect := avutil.Rational{
				Num: int(binary.BigEndian.Uint16(segment[8:])), Den: int(binary.BigEndian.Uint16(segment[10:])),
			}
			if aspect.Num > 0 && aspect.Den > 0 {
				h.aspect = aspect
			}
		case marker == markerAdobe && len(segment) >= 12 && string(segment[:5]) == "Adobe":
			h.isRGB = segment[11] == 0
		}
		data = data[min(2+max(size, 2), len(data)):]
	}
}

// readFrame reads the header with the size of the picture.
//
// Parameters:
//   - marker: the marker of the segment.
//   - data: the segment.
func (h *header) readFrame(marker byte, data []byte) {
	if len(data) < 6 || len(data) < 6+3*int(data[5]) || data[5] == 0 || data[5] > 4 {
		return
	}
	h.kind, h.bits = marker, int(data[0])
	h.height, h.width = int(binary.BigEndian.Uint16(data[1:])), int(binary.BigEndian.Uint16(data[3:]))
	h.sampling = 0
	var names strings.Builder
	for i := range int(data[5]) {
		names.WriteByte(data[6+3*i])
		h.sampling |= uint32(data[7+3*i]) << (24 - 8*i)
	}
	if h.components = names.String(); h.components == "RGB" {
		h.isRGB = true
	}
}

// pictureFormats gives the pixel formats for each sampling: for 8 bits, and for 16 bits if it is possible. All other
// formats are not usual, and the program gets them only from the decoder.
var pictureFormats = map[uint32][2]avutil.PixelFormat{
	0x11000000: {avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16LE},
	0x11111100: {avutil.PixelFormatYUVJ444P, avutil.PixelFormatYUV444P16LE},
	0x12111100: {avutil.PixelFormatYUVJ440P, avutil.PixelNone},
	0x21111100: {avutil.PixelFormatYUVJ422P, avutil.PixelFormatYUV422P16LE},
	0x22111100: {avutil.PixelFormatYUVJ420P, avutil.PixelFormatYUV420P16LE},
	0x22121100: {avutil.PixelFormatYUVJ422P, avutil.PixelNone},
	0x41111100: {avutil.PixelFormatYUVJ411P, avutil.PixelNone},
}

// describe sets the properties of the stream. The result is false if the header does not contain them.
//
// Parameters:
//   - stream: the format of the stream.
func (h *header) describe(stream *avcodec.Parameters) bool {
	if h.width == 0 || h.height == 0 {
		return false
	}
	stream.Width, stream.Height, stream.SampleAspect = h.width, h.height, h.aspect
	stream.BitsPerRawSample = h.bits
	stream.Color.Location = avutil.ChromaCenter
	sampling := h.sampling
	// Find the smallest numbers with the same relation.
	for _, mask := range []uint32{0xF0F0F0F0, 0x0F0F0F0F} {
		if sampling&mask&^(mask&0x22222222) == 0 {
			sampling -= sampling & mask >> 1
		}
	}
	isBaseline := h.kind <= markerFirstFrame+2 // The other kinds have no loss.
	if formats, known := pictureFormats[sampling]; known && isBaseline {
		if stream.PixelFormat = formats[0]; h.bits > 8 {
			stream.PixelFormat = formats[1]
		}
		if h.isRGB && len(h.components) == 3 {
			stream.PixelFormat = avutil.PixelFormatGBRP
		} else if len(h.components) == 3 {
			stream.Color.Range = avutil.RangeFull
		}
	}
	if stream.Color.Space == avutil.SpaceUnspecified && len(h.components) == 3 && !h.isRGB {
		stream.Color.Space = avutil.SpaceBT470BG
	}
	stream.Profile = avcodec.KnownGrade(int(h.kind))
	return true
}
