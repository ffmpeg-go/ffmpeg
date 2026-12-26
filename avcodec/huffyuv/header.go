// Copyright (c) 2002-2014 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/huffyuvdec.c in FFmpeg 9.1.

package huffyuv

import (
	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/losslessvideo"
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// These are the predictions of a sample.
const (
	predictLeft = iota
	predictPlane
	predictMedian
)

// headerSize is the number of bytes in the extradata before the tables.
const headerSize = 4

// header has the properties of all pictures in the stream.
type header struct {
	version       int // From 0 to 3. Before version 2, a stream has no tables. Version 3 has separate planes.
	predictor     int
	isInterlaced  bool
	hasTables     bool // Each packet has its own tables.
	isDecorrelate bool // The blue and the red samples are differences from the green ones.
	bitsPerPixel  int  // For versions before 3.
	format        avutil.PixelFormat

	// These are the properties of version 3.
	depth          int
	hasChroma      bool
	hasAlpha       bool
	shiftX, shiftY int
}

// planes returns the number of planes in version 3.
func (h *header) planes() int {
	planes := 1
	if h.hasChroma {
		planes += 2
	}
	if h.hasAlpha {
		planes++
	}
	return planes
}

// readHeader reads the properties of the stream.
//
// Parameters:
//   - stream: the properties from the container.
func (h *header) readHeader(stream *avcodec.Parameters) error {
	extradata, coded := stream.Extradata, stream.BitsPerCodedSample
	const largestField = 288 // A higher picture is usually interlaced.
	h.isInterlaced = stream.Height > largestField
	h.depth, h.hasChroma = 8, true
	switch {
	case len(extradata) == 0:
	case coded&7 != 0 && coded != 12:
		h.version = 1
	case len(extradata) >= headerSize && extradata[3] == 0:
		h.version = 2
	default:
		h.version = 3
	}
	if h.version < 2 {
		h.setOld(coded)
		return h.setOldFormat()
	}
	if len(extradata) < headerSize {
		return picture.Invalid("size of the extradata")
	}
	method, layout, flags := extradata[0], int(extradata[1]), extradata[2]
	h.predictor, h.isDecorrelate = int(method&63), method&64 != 0
	if h.predictor > predictMedian {
		return picture.Unsupported("prediction")
	}
	switch flags >> 4 & 3 {
	case 1:
		h.isInterlaced = true
	case 2:
		h.isInterlaced = false
	}
	h.hasTables = flags&0x40 != 0
	if h.version == 2 {
		if h.bitsPerPixel = layout; layout == 0 {
			h.bitsPerPixel = coded &^ 7
		}
		return h.setOldFormat()
	}
	h.depth = layout>>4 + 1
	h.shiftX, h.shiftY = layout&3, layout>>2&3
	h.hasChroma, h.hasAlpha = flags&3 != 0, flags&4 != 0
	h.format = h.planarFormat(flags&1 != 0)
	if h.format == avutil.PixelNone {
		return picture.Unsupported("pixel format")
	}
	return nil
}

// setOld sets the prediction of a stream that has no header.
//
// Parameters:
//   - coded: the number of bits of a pixel from the container. The lowest three bits show the prediction.
func (h *header) setOld(coded int) {
	h.bitsPerPixel = coded &^ 7
	switch coded & 7 {
	case 2:
		h.isDecorrelate = true
	case 3:
		h.predictor, h.isDecorrelate = predictPlane, coded >= 24
	case 4:
		h.predictor = predictMedian
	}
}

// setOldFormat finds the pixel format of the versions before 3.
func (h *header) setOldFormat() error {
	switch h.bitsPerPixel {
	case 12:
		h.format = avutil.PixelFormatYUV420P
		h.shiftX, h.shiftY = 1, 1
	case 16:
		h.format = avutil.PixelFormatYUV422P
		h.shiftX = 1
	case 24:
		h.format = avutil.PixelFormatBGR0
	case 32:
		h.format = avutil.PixelFormatBGRA
	default:
		return picture.Invalid("number of bits for a pixel")
	}
	if h.bitsPerPixel >= 24 && h.predictor == predictMedian {
		return picture.Unsupported("median prediction for RGB")
	}
	return nil
}

// planarFormat returns the pixel format of version 3, or [avutil.PixelNone].
//
// Parameters:
//   - isYUV: true if the format has luma and chroma.
func (h *header) planarFormat(isYUV bool) avutil.PixelFormat {
	switch h.depth {
	case 8, 9, 10, 16:
	case 12, 14:
		if h.hasAlpha {
			return avutil.PixelNone
		}
	default:
		return avutil.PixelNone
	}
	is420 := h.shiftX == 1 && h.shiftY == 1
	switch {
	case !h.hasChroma:
		if h.shiftX|h.shiftY == 0 && !h.hasAlpha {
			switch h.depth {
			case 8:
				return avutil.PixelFormatGRAY8
			case 16:
				return avutil.PixelFormatGRAY16LE
			}
		}
	case !isYUV:
		if h.shiftX|h.shiftY == 0 && (!h.hasAlpha || h.depth == 8) {
			return picture.PlanarRGBFormat(h.depth, h.hasAlpha)
		}
	case h.shiftY == 0 && h.shiftX < 2 || is420 || h.depth == 8 && !h.hasAlpha:
		// The other subsamplings are possible only with 8 bits.
		return picture.PlanarFormat(h.depth, h.shiftX, h.shiftY, h.hasAlpha)
	}
	return avutil.PixelNone
}

// mostSymbols is the largest number of codes in a table.
const mostSymbols = 1 << 14

// tables has the codes for all components.
type tables struct {
	codes   [4]*bitio.VLC // The codes for Y, U, V and alpha, or for blue, green and red.
	bytes   [4]*losslessvideo.Table[uint8]
	numbers [4]*losslessvideo.Table[uint16]
	pairs   [3]*losslessvideo.Joint // A pair has one luma and one chroma sample. The first one is not used.
	pixels  *losslessvideo.Joint    // A pixel has blue, green and red, or green, blue and red.
}

// read reads the codes and returns the size of their description.
//
// Parameters:
//   - h: the properties of the stream.
//   - data: the data that starts with the description.
func (t *tables) read(h *header, data []byte) (int, error) {
	src := bitio.NewBytes(data)
	count := 3
	if h.version > 2 {
		count = h.planes()
	}
	lengths := make([]uint8, min(1<<h.depth, mostSymbols))
	for i := range count {
		if !readLengths(lengths, &src) {
			return 0, picture.Invalid("Huffman table")
		}
		var err error
		if t.codes[i], err = losslessvideo.NewCodes(lengths, false); err != nil {
			return 0, err
		}
	}
	t.join(h)
	return src.Position(), nil
}

// setClassic sets the codes for a stream that has no description of them.
//
// Parameters:
//   - h: the properties of the stream.
func (t *tables) setClassic(h *header) error {
	var err error
	for i := range 3 {
		packed, codes := classicChromaLengths[:], classicChromaCodes[:]
		if i == 0 || h.bitsPerPixel >= 24 {
			packed, codes = classicLumaLengths[:], classicLumaCodes[:]
		}
		var lengths [256]uint8
		src := bitio.NewBytes(packed)
		readLengths(lengths[:], &src)
		if t.codes[i], err = bitio.NewVLC(12, bitio.Codes(lengths[:], codes)); err != nil {
			return err
		}
	}
	t.join(h)
	return nil
}

// readLengths reads the lengths of the codes for one component.
//
// Parameters:
//   - lengths: gets the lengths.
//   - src: the description. The highest three bits of a byte are the number of equal lengths.
func readLengths(lengths []uint8, src *bitio.Bytes) bool {
	for i := 0; i < len(lengths); {
		if src.Left() == 0 {
			return false
		}
		b := src.Byte()
		repeat, length := int(b>>5), b&31
		if repeat == 0 {
			if src.Left() == 0 {
				return false
			}
			repeat = int(src.Byte())
		}
		if i+repeat > len(lengths) {
			return false
		}
		for range repeat {
			lengths[i] = length
			i++
		}
	}
	return true
}

// join makes the tables that find some symbols at the same time.
//
// Parameters:
//   - h: the properties of the stream.
func (t *tables) join(h *header) {
	switch {
	case h.version > 2:
		for i := range h.planes() {
			if h.depth == 8 {
				t.bytes[i] = losslessvideo.NewTable[uint8](t.codes[i])
			} else {
				t.numbers[i] = losslessvideo.NewTable[uint16](t.codes[i])
			}
		}
	case h.bitsPerPixel < 24:
		t.bytes[0] = losslessvideo.NewTable[uint8](t.codes[0])
		t.pairs[1] = losslessvideo.NewJoint(t.codes[0], t.codes[1])
		t.pairs[2] = losslessvideo.NewJoint(t.codes[0], t.codes[2])
	case h.isDecorrelate:
		t.pixels = losslessvideo.NewJoint(t.codes[1], t.codes[0], t.codes[2])
	default:
		t.pixels = losslessvideo.NewJoint(t.codes[0], t.codes[1], t.codes[2])
	}
}
