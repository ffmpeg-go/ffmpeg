// Properties of FFV1 streams
// Copyright (c) 2003-2013 Michael Niedermayer <michaelni@gmx.at>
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

// Ported to Go from libavcodec/ffv1_parse.c and libavcodec/ffv1.c in FFmpeg 9.1.

package ffv1

import (
	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avcodec/rangecoder"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/avutil/crc"
)

// These are the color models.
const (
	colorYUV = iota
	colorRGB
	colorBayer
)

// These are the values of [header.coder].
const (
	coderRice    = 0
	coderDefault = 1 // The arithmetic coder with the default transitions.
	coderCustom  = 2 // The arithmetic coder with transitions from the stream.
)

// minor returns the number for the comparison of [header.version].
//
// Parameters:
//   - version, minor: the two parts of the version.
func minor(version, minor int) int { return version<<16 + minor }

// header has the properties of a stream. Streams with the versions 0 and 1 have them in each key frame.
type header struct {
	version        int // The first 16 bits are the main version. Refer to [minor].
	coder          int
	transitions    rangecoder.Transitions
	colors         int
	depth          int // The number of bits of a sample. If it is zero, the samples have 8 bits.
	hasChroma      bool
	shiftX, shiftY int // The chroma subsampling.
	hasAlpha       bool
	columns, rows  int // The largest number of slices in each direction.
	tables         []contextTable
	hasChecksum    bool
	firstChecksum  uint32
	isFloat        bool
}

// major returns the main version.
func (h *header) major() int { return h.version >> 16 }

// sampleDepth returns the number of bits of a sample.
func (h *header) sampleDepth() int { return max(h.depth, 8) }

// contextPlanes returns the number of planes that have different contexts.
func (h *header) contextPlanes() int {
	planes := 1
	for _, exists := range []bool{h.hasChroma || h.major() < 4, h.hasAlpha, h.colors == colorBayer} {
		if exists {
			planes++
		}
	}
	return planes
}

// trailerSize returns the number of bytes after the samples of a slice.
func (h *header) trailerSize() int {
	if h.hasChecksum {
		return 8
	}
	return 3
}

// readTransitions reads the transitions of the arithmetic coder, if the stream has them.
//
// Parameters:
//   - r: the bitstream.
//   - s: the states.
func (h *header) readTransitions(r *rangecoder.Decoder, s *rangecoder.States) error {
	h.transitions = rangecoder.Default
	if h.coder != coderCustom {
		return nil
	}
	for i := 1; i < len(h.transitions); i++ {
		next := r.Number(s, true) + int32(h.transitions[i])
		if h.major() < 2 && (next < 1 || next > 255) {
			return picture.Invalid("state transition")
		}
		h.transitions[i] = uint8(next)
	}
	return nil
}

// readColors reads the properties of the samples.
//
// Parameters:
//   - r: the bitstream.
//   - s: the states.
//   - depth: the number of bits in a sample for version 0, which does not have this number.
func (h *header) readColors(r *rangecoder.Decoder, s *rangecoder.States, depth int) {
	h.colors = int(r.Number(s, false))
	if h.depth = depth; h.version > 0 {
		h.depth = int(r.Number(s, false))
	}
	h.hasChroma = r.Bit(&s[0])
	h.shiftX, h.shiftY = int(r.Number(s, false)), int(r.Number(s, false))
	h.hasAlpha = r.Bit(&s[0])
}

// checkShifts makes sure that the chroma subsampling is possible.
func (h *header) checkShifts() error {
	const most = 4
	if min(h.shiftX, h.shiftY) < 0 || max(h.shiftX, h.shiftY) > most {
		return picture.Invalid("chroma subsampling")
	}
	return nil
}

// readExtradata reads the header that the streams have since version 2.
//
// Parameters:
//   - data: the bytes.
//   - width, height: the size of the picture.
func (h *header) readExtradata(data []byte, width, height int) error {
	const (
		newest    = 4
		checksum  = 4 // The size of the checksum.
		mostSlice = 1024
		mostTable = 8
	)
	r, s := rangecoder.NewDecoder(data), rangecoder.NewStates()
	version := int(r.Number(&s, false))
	if version < 2 {
		return picture.Invalid("version")
	} else if version > newest {
		return picture.Unsupported("this version of FFV1")
	}
	h.version = minor(version, 0)
	if version > 2 {
		r.SetData(r.Data()[:max(len(r.Data())-checksum, 0)])
		v := int(r.Number(&s, false))
		if v < 0 || v > 0xffff {
			return picture.Invalid("version")
		}
		h.version += v
	}
	h.coder = int(r.Number(&s, false))
	if err := h.readTransitions(r, &s); err != nil {
		return err
	}
	h.readColors(r, &s, 0)
	if h.colors == colorBayer && r.Number(&s, false) != 0 {
		return picture.Unsupported("this order of the sensor colors")
	}
	h.columns, h.rows = 1+int(r.Number(&s, false)), 1+int(r.Number(&s, false))
	if err := h.checkShifts(); err != nil {
		return err
	}
	if h.columns < 1 || h.rows < 1 || h.columns > width || h.rows > height {
		return picture.Invalid("number of slices")
	} else if h.columns > mostSlice/h.rows {
		return picture.Unsupported("this number of slices")
	}

	count := r.Number(&s, false)
	if count < 1 || count > mostTable {
		return picture.Invalid("number of context tables")
	}
	h.tables = make([]contextTable, count)
	for i := range h.tables {
		if err := h.tables[i].read(r); err != nil {
			return err
		}
	}
	h.readInitialStates(r, &s)
	if version == 2 {
		return nil
	}

	mode := r.Number(&s, false)
	h.hasChecksum = mode != 0
	if mode >= 2 {
		h.firstChecksum = 0x79408c7a
	}
	if h.version >= minor(3, 3) {
		r.Number(&s, false) // This tells if all frames are key frames.
	}
	if h.version >= minor(4, 4) {
		h.isFloat = r.Number(&s, false) != 0
	}
	if len(data) < checksum || !isCorrect(data, h.firstChecksum) {
		return picture.Invalid("checksum of the header")
	}
	return nil
}

// readInitialStates reads the states of the arithmetic coder at the start of a slice.
//
// Parameters:
//   - r: the bitstream.
//   - s: the states.
func (h *header) readInitialStates(r *rangecoder.Decoder, s *rangecoder.States) {
	differences := make([]rangecoder.States, len(s))
	for i := range differences {
		differences[i].Reset()
	}
	for i := range h.tables {
		if !r.Bit(&s[0]) {
			continue
		}
		t := &h.tables[i]
		t.initial = make([]rangecoder.States, t.count)
		previous := rangecoder.NewStates()
		for c := range t.initial {
			for k := range previous {
				previous[k] += uint8(r.Number(&differences[k], true))
			}
			t.initial[c] = previous
		}
	}
}

// read reads the table.
//
// Parameters:
//   - r: the bitstream.
func (t *contextTable) read(r *rangecoder.Decoder) error {
	const most = 32768
	count := 1
	for i := range t.values {
		values, s := &t.values[i], rangecoder.NewStates()
		level := 0
		for at := 0; at < 128; level++ {
			length := int(r.Number(&s, false)) + 1
			if length < 1 || length > 128-at {
				return picture.Invalid("context table")
			}
			for range length {
				values[at] = int16(count * level)
				at++
			}
		}
		for j := 1; j < 128; j++ {
			values[256-j] = -values[j]
		}
		values[128] = -values[127]
		if count *= 2*level - 1; count > most {
			return picture.Invalid("context table")
		}
	}
	t.count = (count + 1) / 2
	return nil
}

// readFrameHeader reads the header in a key frame of the versions 0 and 1.
//
// Parameters:
//   - r: the bitstream.
//   - s: the states.
//   - depth: the number of bits of a sample in the properties of the stream.
func (h *header) readFrameHeader(r *rangecoder.Decoder, s *rangecoder.States, depth int) error {
	version := r.Number(s, false)
	if version < 0 || version >= 2 {
		return picture.Invalid("version")
	}
	n := header{version: minor(int(version), 0), coder: int(r.Number(s, false)), columns: 1, rows: 1}
	if err := n.readTransitions(r, s); err != nil {
		return err
	}
	n.readColors(r, s, depth)
	if h.tables != nil && (n.colors != h.colors || n.depth != h.depth || n.hasChroma != h.hasChroma || n.shiftX != h.shiftX ||
		n.shiftY != h.shiftY || n.hasAlpha != h.hasAlpha) {
		return picture.Invalid("change of the properties")
	}
	if err := n.checkShifts(); err != nil {
		return err
	}
	n.tables = make([]contextTable, 1)
	*h = n
	return nil
}

// isCorrect tells if data has the correct checksum. The checksum is at the end of the data.
//
// Parameters:
//   - data: the bytes.
//   - first: the first value of the checksum.
func isCorrect(data []byte, first uint32) bool {
	return crc.IEEE32.Update(first, data) == first
}

// format returns the pixel format.
func (h *header) format() avutil.PixelFormat {
	switch h.colors {
	case colorRGB:
		if h.shiftX != 0 || h.shiftY != 0 {
			return avutil.PixelNone
		}
		return h.formatRGB()
	case colorBayer:
		if h.depth == 16 {
			return avutil.PixelFormatBAYERRGGB16LE
		}
	case colorYUV:
		switch {
		case h.hasChroma:
			return picture.PlanarFormat(h.sampleDepth(), h.shiftX, h.shiftY, h.hasAlpha)
		case !h.hasAlpha:
			return h.formatGray()
		case h.depth <= 8 && !h.isFloat:
			return avutil.PixelFormatYA8
		case h.depth == 16 && h.isFloat:
			return avutil.PixelFormatYAF16LE
		}
	}
	return avutil.PixelNone
}

// formatGray returns the pixel format for pictures without color.
func (h *header) formatGray() avutil.PixelFormat {
	formats := map[int]avutil.PixelFormat{
		9: avutil.PixelFormatGRAY9LE, 10: avutil.PixelFormatGRAY10LE, 12: avutil.PixelFormatGRAY12LE, 14: avutil.PixelFormatGRAY14LE,
	}
	switch f, exists := formats[h.depth]; {
	case exists:
		return f
	case h.depth <= 8:
		return avutil.PixelFormatGRAY8
	case h.depth == 16 && h.isFloat:
		return avutil.PixelFormatGRAYF16LE
	case h.depth <= 16:
		return avutil.PixelFormatGRAY16LE
	}
	return avutil.PixelNone
}

// formatRGB returns the pixel format for pictures with red, green and blue samples.
func (h *header) formatRGB() avutil.PixelFormat {
	type variant struct {
		depth             int
		hasAlpha, isFloat bool
	}
	// Only the formats with 16 and 32 bits can have floating-point numbers.
	v := variant{h.sampleDepth(), h.hasAlpha, h.isFloat && h.depth >= 16}
	return map[variant]avutil.PixelFormat{
		{8, false, false}:  avutil.PixelFormatBGR0,
		{8, true, false}:   avutil.PixelFormatBGRA,
		{9, false, false}:  avutil.PixelFormatGBRP9LE,
		{10, false, false}: avutil.PixelFormatGBRP10LE,
		{10, true, false}:  avutil.PixelFormatGBRAP10LE,
		{12, false, false}: avutil.PixelFormatGBRP12LE,
		{12, true, false}:  avutil.PixelFormatGBRAP12LE,
		{14, false, false}: avutil.PixelFormatGBRP14LE,
		{14, true, false}:  avutil.PixelFormatGBRAP14LE,
		{16, false, false}: avutil.PixelFormatGBRP16LE,
		{16, true, false}:  avutil.PixelFormatGBRAP16LE,
		{16, false, true}:  avutil.PixelFormatGBRPF16LE,
		{16, true, true}:   avutil.PixelFormatGBRAPF16LE,
		{32, false, true}:  avutil.PixelFormatGBRPF32LE,
		{32, true, true}:   avutil.PixelFormatGBRAPF32LE,
	}[v]
}
