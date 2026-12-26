// The header of FITS pictures
// Copyright (c) 2017 Paras Chadha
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

// Ported to Go from libavcodec/fits.c in FFmpeg 9.1.

// Package fits reads the header of FITS files (Flexible Image Transport System), the format of pictures from telescopes.
package fits

import (
	"fmt"
	"math"
	"strconv"
	"strings"

	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
)

const (
	BlockSize = 2880 // The header and the data each use a number of full blocks.
	LineSize  = 80   // The number of bytes in a line of the header.

	mostAxes = 999
)

// step is the next line that the parser needs. The first lines of a header have a fixed sequence.
type step int

const (
	stepMark step = iota
	stepBits
	stepAxisCount
	stepAxes
	stepOther
)

// Header has the properties in the header of a picture or of a different part of a file. Use [NewHeader] to make one.
type Header struct {
	BitsPerValue   int // A negative number is the size of a floating-point value.
	Axes           []int
	ExtraValues    int  // The number of values after each group.
	GroupCount     int  // The number of groups.
	HasGroups      bool // The data consists of groups, not of a picture.
	IsRGB          bool
	ImageExtension bool // This part of the file is a picture after the first part.

	Scale, Zero float64  // The value on the display is the value in the file multiplied by Scale, plus Zero.
	Blank       *int64   // The value of the points without data. It is nil if the header does not have it.
	Min, Max    *float64 // The limits of the values. They are nil if the header does not have them.

	first     bool // The header is the first one in the file.
	next      step
	axisCount int
}

// NewHeader makes an empty header.
//
// Parameters:
//   - first: true for the first header in the file.
func NewHeader(first bool) *Header { return &Header{first: first, GroupCount: 1, Scale: 1} }

// split returns the keyword and the value in a line. A text value keeps its quotation marks.
//
// Parameters:
//   - line: the line.
func split(line string) (keyword, value string) {
	const equals = 8 // The position of the character "=".
	keyword, _, _ = strings.Cut(line[:equals], " ")
	if line[equals] != '=' {
		return cString(keyword), ""
	}
	value = strings.TrimLeft(line[equals+2:], " ")
	end := " /"
	if value != "" {
		switch value[0] {
		case '\'':
			end = "'"
		case '(':
			end = ")"
		}
	}
	if len(end) == 1 {
		text, _, _ := strings.Cut(value[1:], end)
		return cString(keyword), cString(value[:1] + text + end)
	}
	if value != "" {
		if i := strings.IndexAny(value[1:], end); i >= 0 {
			value = value[:1+i]
		}
	}
	return cString(keyword), cString(value)
}

// cString returns the text before the first zero.
//
// Parameters:
//   - text: the text.
func cString(text string) string {
	text, _, _ = strings.Cut(text, "\x00")
	return text
}

// ParseLine reads one line of the header. The result last is true for the last line.
//
// Parameters:
//   - line: the line, with [LineSize] bytes.
//   - metadata: receives the keywords and the values. It can be nil.
//   - warn: receives a warning.
func (h *Header) ParseLine(line []byte, metadata *avutil.Dict, warn func(message string)) (last bool, err error) {
	keyword, value := split(string(line[:LineSize]))
	switch h.next {
	case stepMark:
		// The metadata does not include this line.
		return false, h.parseMark(keyword, value, warn)
	case stepBits:
		if h.BitsPerValue, err = integer("BITPIX", keyword, value); err != nil {
			return false, err
		}
		switch h.BitsPerValue {
		case 8, 16, 32, 64, -32, -64:
		default:
			return false, fmt.Errorf("invalid value of BITPIX %d: %w", h.BitsPerValue, avutil.ErrInvalidData)
		}
		h.next = stepAxisCount
	case stepAxisCount:
		if h.axisCount, err = integer("NAXIS", keyword, value); err != nil {
			return false, err
		}
		if h.next = stepAxes; h.axisCount == 0 {
			h.next = stepOther
		}
	case stepAxes:
		if len(h.Axes) == mostAxes {
			return false, fmt.Errorf("the picture has too many dimensions: %w", avutil.ErrInvalidData)
		}
		size, err := integer("NAXIS"+strconv.Itoa(len(h.Axes)+1), keyword, value)
		if err != nil {
			return false, err
		}
		if h.Axes = append(h.Axes, size); len(h.Axes) == h.axisCount {
			h.next = stepOther
		}
	case stepOther:
		if keyword == "END" {
			return true, nil
		}
		if err := h.parseOther(keyword, value); err != nil {
			return false, err
		}
	}
	if metadata != nil {
		metadata.Set(keyword, value)
	}
	return false, nil
}

// parseMark examines the first line.
//
// Parameters:
//   - keyword, value: the contents of the line.
//   - warn: receives a warning.
func (h *Header) parseMark(keyword, value string, warn func(message string)) error {
	h.next = stepBits
	if !h.first {
		h.ImageExtension = value == "'IMAGE   '"
		return expect("XTENSION", keyword, value)
	}
	if err := expect("SIMPLE", keyword, value); err != nil {
		return err
	}
	switch {
	case strings.HasPrefix(value, "F"):
		warn("not a standard FITS file")
	case !strings.HasPrefix(value, "T"):
		return fmt.Errorf("invalid value of SIMPLE keyword, SIMPLE = %q: %w", value, avutil.ErrInvalidData)
	}
	return nil
}

// parseOther reads a line after the first ones. It ignores the keywords that it does not know.
//
// Parameters:
//   - keyword, value: the contents of the line.
func (h *Header) parseOther(keyword, value string) error {
	number, _, isInteger := cscan.Cut(value)
	decimal, isDecimal := cscan.Decimal(value)
	outside := number < 0 || number > math.MaxInt32
	switch {
	case keyword == "CTYPE3" && strings.HasPrefix(value, "'RGB"):
		h.IsRGB = true
	case keyword == "GROUPS" && value != "":
		h.HasGroups = value[0] == 'T'
	case (keyword == "GCOUNT" || keyword == "PCOUNT") && isInteger && outside, keyword == "BSCALE" && isDecimal && decimal <= 0:
		return fmt.Errorf("invalid value of %s keyword, %s: %w", keyword, value, avutil.ErrInvalidData)
	case keyword == "GCOUNT" && isInteger:
		h.GroupCount = int(number)
	case keyword == "PCOUNT" && isInteger:
		h.ExtraValues = int(number)
	case keyword == "BLANK" && isInteger:
		h.Blank = &number
	case keyword == "BSCALE" && isDecimal:
		h.Scale = decimal
	case keyword == "BZERO" && isDecimal:
		h.Zero = decimal
	case keyword == "DATAMAX" && isDecimal:
		h.Max = &decimal
	case keyword == "DATAMIN" && isDecimal:
		h.Min = &decimal
	}
	return nil
}

// expect returns an error if a line does not have the correct keyword.
//
// Parameters:
//   - want: the correct keyword.
//   - keyword, value: the contents of the line.
func expect(want, keyword, value string) error {
	if keyword != want {
		return fmt.Errorf("expected %s keyword, found %q = %q: %w", want, keyword, value, avutil.ErrInvalidData)
	}
	return nil
}

// integer returns the value of a line that must have a keyword and a number.
//
// Parameters:
//   - want: the correct keyword.
//   - keyword, value: the contents of the line.
func integer(want, keyword, value string) (int, error) {
	if err := expect(want, keyword, value); err != nil {
		return 0, err
	}
	number, _, found := cscan.Cut(value)
	if !found {
		return 0, fmt.Errorf("invalid value of %s keyword, %q: %w", keyword, value, avutil.ErrInvalidData)
	}
	return int(int32(number)), nil
}

// DataSize returns the number of bytes of the data after the header. It is a number of full blocks.
//
// The result isImage tells if the data is a picture. The error is not nil if the size is too large.
func (h *Header) DataSize() (size int64, isImage bool, err error) {
	isImage = (h.first || h.ImageExtension) && !h.HasGroups && len(h.Axes) > 0
	count := uint64(0)
	for i, axis := range h.Axes {
		value := uint64(int64(axis))
		switch {
		case i > 0:
			if count != 0 && value > math.MaxUint64/count {
				return 0, false, errTooLarge
			}
			count *= value
		case !h.HasGroups:
			count = value
		case len(h.Axes) > 1:
			count = 1 // The first dimension of groups is zero.
		}
	}
	if uint64(h.ExtraValues) > math.MaxUint64-count {
		return 0, false, errTooLarge
	}
	size = int64(count + uint64(h.ExtraValues))
	bytes := int64(max(h.BitsPerValue, -h.BitsPerValue)/8) * int64(h.GroupCount)
	if size != 0 && bytes > math.MaxInt64/size {
		return 0, false, errTooLarge
	}
	if size *= bytes; size == 0 {
		return 0, false, nil
	}
	if size > math.MaxInt64-BlockSize+1 {
		return 0, false, errTooLarge
	}
	return (size + BlockSize - 1) / BlockSize * BlockSize, isImage, nil
}

var errTooLarge = fmt.Errorf("the size of the picture is too large: %w", avutil.ErrInvalidData)
