// Parser for PNM pictures
// Copyright (c) 2002, 2003 Fabrice Bellard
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

// Ported to Go from libavcodec/pnm_parser.c and pnm.c in FFmpeg 9.1.

package pictureparse

import (
	"bytes"
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// pnm finds the end of a PNM, PAM, PFM or PHM picture.
type pnm struct {
	left     int // The number of bytes of the picture that are left.
	examined int // The number of bytes of a picture in the form of text that the parser examined.
}

// findEnd implements [finder].
func (n *pnm) findEnd(in *input) int {
	in.Pending()
	size := len(in.data)
	if n.left != 0 {
		used := min(n.left, size)
		if n.left -= used; n.left == 0 {
			return used
		}
		return avcodec.NotFound
	}

	next, skip := avcodec.NotFound, 0
	var h pnmHeader
	var isBuffered bool
	for {
		data := in.Collected()
		if isBuffered = len(data) > 0; !isBuffered {
			data = in.data[skip:max(size-skip, skip)] // As in FFmpeg, the end moves too.
		}
		h = pnmHeader{data: data}
		if h.read(in.stream) {
			break
		}
		if h.position >= len(data) {
			return avcodec.NotFound
		}
		if isBuffered {
			in.Discard()
			n.examined = 0
		} else {
			skip += max(1, h.position)
		}
	}

	if h.kind < 4 {
		next = n.findText(&h, isBuffered, skip)
	} else {
		next = h.position + skip
		if size, err := avutil.ImageSize(in.stream.PixelFormat, in.stream.Width, in.stream.Height); err == nil {
			if h.isHalf {
				size >>= 1
			}
			if next+size <= math.MaxInt32 {
				next += size
			}
		}
	}
	if next != avcodec.NotFound && isBuffered {
		next -= in.Buffered()
	}
	if next > size {
		n.left = next - size
		return avcodec.NotFound
	}
	return next
}

// findText finds the start of the next picture after a picture in the form of text.
//
// Parameters:
//   - h: the header.
//   - isBuffered: true if the data comes from the calls before this one.
//   - skip: the number of bytes before the picture.
func (n *pnm) findText(h *pnmHeader, isBuffered bool, skip int) int {
	at := h.position
	if isBuffered {
		at += n.examined
	}
	last := h.position
	for at < len(h.data) {
		last = at
		at++
		switch h.data[last] {
		case '#':
			end := bytes.IndexByte(h.data[at:], '\n')
			if end < 0 {
				n.examined = last - h.position + skip
				return avcodec.NotFound
			}
			at += end + 1
		case 'P':
			n.examined = 0
			return last + skip
		}
	}
	n.examined = last - h.position + skip
	return avcodec.NotFound
}

// pnmHeader reads the header of a picture.
type pnmHeader struct {
	data     []byte
	position int
	kind     int  // The number after the first letter. Below 4, the picture has the form of text.
	isHalf   bool // The samples have 16 bits.
}

// isSpace tells if a byte is between two words.
//
// Parameters:
//   - b: the byte.
func isSpace(b byte) bool { return b == ' ' || b == '\n' || b == '\r' || b == '\t' }

// word reads the next word.
func (h *pnmHeader) word() string {
	var b byte
	// next reads one byte. The result is false at the end of the data.
	next := func() bool {
		if h.position == len(h.data) {
			return false
		}
		b = h.data[h.position]
		h.position++
		return true
	}
	for next() {
		if b == '#' {
			for b != '\n' && next() {
			}
		} else if !isSpace(b) {
			break
		}
	}
	const longest = 31
	var word []byte
	for h.position < len(h.data) && !isSpace(b) && len(word) < longest {
		word = append(word, b)
		next()
	}
	text, _, _ := strings.Cut(string(word), "\x00")
	return text
}

// number reads the next word as a number. The result is zero if it does not start with one.
func (h *pnmHeader) number() int {
	text := h.word()
	end := 0
	for end < len(text) && (text[end] >= '0' && text[end] <= '9' || end == 0 && (text[0] == '-' || text[0] == '+')) {
		end++
	}
	n, _ := strconv.ParseInt(text[:end], 10, 64) // A number that is too large gives the largest one.
	return int(int32(n))
}

// read reads the header. The result is false if it is not complete or not correct.
//
// Parameters:
//   - stream: gets the format of the picture.
func (h *pnmHeader) read(stream *avcodec.Parameters) bool {
	if len(h.data) < 3 || h.data[0] != 'P' || !strings.ContainsRune("1234567fFhH", rune(h.data[1])) {
		h.position = min(2, len(h.data))
		return false
	}
	letter := h.word()[1]
	h.kind = int(letter) - '0'
	mono := false
	switch letter {
	case '1', '4':
		stream.PixelFormat, mono = avutil.PixelFormatMONOWHITE, true
	case '2', '5':
		stream.PixelFormat = avutil.PixelFormatGRAY8
		if stream.ID == "pgmyuv" {
			stream.PixelFormat, stream.Color.Range = avutil.PixelFormatYUV420P, avutil.RangeLimited
		}
	case '3', '6':
		stream.PixelFormat = avutil.PixelFormatRGB24
	case '7':
		return h.readPAM(stream)
	case 'F', 'H':
		stream.PixelFormat = avutil.PixelFormatGBRPF32LE
	case 'f', 'h':
		stream.PixelFormat = avutil.PixelFormatGRAYF32LE
	}
	h.isHalf = letter == 'h' || letter == 'H'

	width, height := h.number(), h.number()
	if avutil.CheckImageSize(width, height) != nil || h.position >= len(h.data) {
		return false
	}
	stream.Width, stream.Height = width, height
	switch {
	case letter > '9':
		var scale float32
		if n, _ := fmt.Sscanf(h.word(), "%g", &scale); n != 1 || scale == 0 || math.IsInf(float64(scale), 0) {
			return false
		}
	case !mono:
		largest := h.number()
		if largest <= 0 || largest > math.MaxUint16 {
			largest = 255
		}
		if largest >= 256 {
			stream.PixelFormat = deepFormat(stream.PixelFormat, largest)
		}
	}
	if !isSpace(h.data[h.position-1]) {
		return false
	}
	if stream.PixelFormat.Descriptor().Flags&avutil.PixelPlanar != 0 && letter < '9' {
		// The colors are below the picture.
		if width&1 != 0 || height*2%3 != 0 {
			return false
		}
		stream.Height = height * 2 / 3
	}
	return true
}

// deepFormat returns the format with more than 8 bits in a sample.
//
// Parameters:
//   - f: the format with 8 bits.
//   - largest: the largest value of a sample.
func deepFormat(f avutil.PixelFormat, largest int) avutil.PixelFormat {
	switch {
	case f == avutil.PixelFormatGRAY8:
		return avutil.PixelFormatGRAY16LE
	case f == avutil.PixelFormatRGB24:
		return avutil.PixelFormatRGB48LE
	case largest < 512:
		return avutil.PixelFormatYUV420P9LE
	case largest < 1024:
		return avutil.PixelFormatYUV420P10LE
	}
	return avutil.PixelFormatYUV420P16LE
}

// readPAM reads the rest of the header of a PAM picture, which has names for the values.
//
// Parameters:
//   - stream: gets the format of the picture.
func (h *pnmHeader) readPAM(stream *avcodec.Parameters) bool {
	width, height, largest, depth := -1, -1, -1, -1
	kind := ""
	for isComplete := false; !isComplete; {
		switch h.word() {
		case "WIDTH":
			width = h.number()
		case "HEIGHT":
			height = h.number()
		case "DEPTH":
			depth = h.number()
		case "MAXVAL":
			largest = h.number()
		case "TUPLTYPE", "TUPLETYPE": // Old versions of FFmpeg wrote the second name.
			kind = h.word()
		case "ENDHDR":
			isComplete = true
		default:
			return false
		}
	}
	if !isSpace(h.data[h.position-1]) || largest <= 0 || largest > math.MaxUint16 || depth <= 0 || kind == "" ||
		avutil.CheckImageSize(width, height) != nil || h.position >= len(h.data) {
		return false
	}
	stream.Width, stream.Height = width, height
	formats := [][2]avutil.PixelFormat{ // The formats with 8 bits and with 16 bits.
		{avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16LE},
		{avutil.PixelFormatYA8, avutil.PixelFormatYA16LE},
		{avutil.PixelFormatRGB24, avutil.PixelFormatRGB48LE},
		{avutil.PixelFormatRGBA, avutil.PixelFormatRGBA64LE},
	}
	if depth > len(formats) {
		return false
	}
	pair := formats[depth-1]
	if stream.PixelFormat = pair[0]; largest > 255 {
		stream.PixelFormat = pair[1]
	} else if depth == 1 && largest == 1 {
		stream.PixelFormat = avutil.PixelFormatMONOBLACK
	}
	return true
}
