// PNM image format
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

// Ported to Go from libavcodec/pnm.c and libavcodec/pnmdec.c in FFmpeg 9.1.

// Package pnm decodes the portable images of the Netpbm programs: PBM, PGM, PPM, PAM, PFM and PHM.
package pnm

import (
	"encoding/binary"
	"math"
	"math/bits"

	"github.com/avsuite-go/ffmpeg/avcodec/picture"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
	"github.com/avsuite-go/ffmpeg/internal/cscan"
	"github.com/avsuite-go/ffmpeg/internal/half"
)

func init() {
	for name, longName := range map[string]string{
		"pam":    "PAM (Portable AnyMap) image",
		"pbm":    "PBM (Portable BitMap) image",
		"pgm":    "PGM (Portable GrayMap) image",
		"pgmyuv": "PGMYUV (Portable GrayMap YUV) image",
		"ppm":    "PPM (Portable PixelMap) image",
		"pfm":    "PFM (Portable FloatMap) image",
		"phm":    "PHM (Portable HalfFloatMap) image",
	} {
		picture.RegisterFunction(name, longName, read)
	}
}

// yuvID is the codec in which a gray image contains the three planes of a color image.
const yuvID = "pgmyuv"

// header contains the information about the image that is not in the stream.
type header struct {
	kind    byte // The character after "P".
	largest int  // The largest value of a sample.

	// The next values are only for images with floating point numbers.
	scale float32
	order binary.ByteOrder
}

// text tells if the samples are decimal numbers.
func (h *header) text() bool { return h.kind >= '1' && h.kind <= '3' }

// read reads an image. Refer to [picture.Function].
func read(b *picture.Base, data []byte) (*avutil.Frame, error) {
	r := bitio.NewBytes(data)
	h, err := readHeader(b, &r)
	if err != nil {
		return nil, err
	}
	s := &b.Stream
	if s.Width*s.Height/8 > r.Left() {
		return nil, picture.Invalid("size of the image")
	}
	f, err := b.NewFrame()
	if err != nil {
		return nil, err
	}
	s.BitsPerRawSample = bits.Len(uint(h.largest))

	floating := s.PixelFormat.Descriptor().Flags&avutil.PixelFloat != 0
	size, _ := avutil.ImageSize(s.PixelFormat, s.Width, s.Height)
	if floating && (h.kind == 'H' || h.kind == 'h') {
		size /= 2
	}
	if size > r.Left() {
		return nil, picture.Invalid("size of the image")
	}
	switch {
	case floating:
		h.readFloats(f, &r)
	case h.text() || h.kind == '7' && s.PixelFormat == avutil.PixelFormatMONOBLACK:
		return f, h.readNumbers(f, &r)
	default:
		h.readSamples(f, &r)
	}
	return f, nil
}

// readHeader reads the header and sets the properties of the stream.
//
// Parameters:
//   - b: the decoder.
//   - r: the file. Its position becomes the start of the samples.
func readHeader(b *picture.Base, r *bitio.Bytes) (h header, err error) {
	if r.Left() < 3 || r.Byte() != 'P' {
		return h, picture.Invalid("start of the file")
	}
	h.kind = r.PeekByte()
	r.Seek(0)
	word(r)
	s := &b.Stream
	switch h.kind {
	case '1', '4':
		s.PixelFormat = avutil.PixelFormatMONOWHITE
	case '2', '5':
		s.PixelFormat = avutil.PixelFormatGRAY8
		if s.ID == yuvID {
			s.PixelFormat, s.Color.Range = avutil.PixelFormatYUV420P, avutil.RangeLimited
		}
	case '3', '6':
		s.PixelFormat = avutil.PixelFormatRGB24
	case 'F', 'H':
		s.PixelFormat = avutil.PixelFormatGBRPF32LE
	case 'f', 'h':
		s.PixelFormat = avutil.PixelFormatGRAYF32LE
	case '7':
		return h, h.readTags(b, r)
	default:
		return h, picture.Invalid("type of the image")
	}

	width, height := number(r), number(r)
	if err := b.SetSize(width, height); err != nil {
		return h, err
	}
	if r.Left() == 0 {
		return h, picture.Invalid("size of the image")
	}
	h.largest = 1
	switch s.PixelFormat {
	case avutil.PixelFormatGBRPF32LE, avutil.PixelFormatGRAYF32LE:
		if err := h.readScale(r); err != nil {
			return h, err
		}
	case avutil.PixelFormatMONOWHITE:
	default:
		if h.largest = number(r); h.largest <= 0 || h.largest > math.MaxUint16 {
			h.largest = math.MaxUint8
		}
		if h.largest > math.MaxUint8 {
			s.PixelFormat = h.wide(s.PixelFormat)
		}
	}
	if !afterSpace(r) {
		return h, picture.Invalid("end of the header")
	}
	if s.PixelFormat.Descriptor().ChromaShiftY != 0 {
		// The two chroma planes are side by side below the luma plane.
		if s.Width&1 != 0 || s.Height*2%3 != 0 {
			return h, picture.Invalid("size of the image")
		}
		s.Height = s.Height * 2 / 3
	}
	return h, nil
}

// wide returns the pixel format for samples that have more than eight bits.
//
// Parameters:
//   - format: the format for samples with eight bits.
func (h *header) wide(format avutil.PixelFormat) avutil.PixelFormat {
	switch {
	case format == avutil.PixelFormatGRAY8:
		return avutil.PixelFormatGRAY16LE
	case format == avutil.PixelFormatRGB24:
		return avutil.PixelFormatRGB48LE
	case h.largest < 1<<9:
		return avutil.PixelFormatYUV420P9LE
	case h.largest < 1<<10:
		return avutil.PixelFormatYUV420P10LE
	}
	return avutil.PixelFormatYUV420P16LE
}

// readScale reads the factor of floating point samples. Its sign tells the order of the bytes.
//
// Parameters:
//   - r: the file.
func (h *header) readScale(r *bitio.Bytes) error {
	h.largest = math.MaxUint32
	if cscan.Scan(word(r), "%f", &h.scale) != 1 || h.scale == 0 || math.IsInf(float64(h.scale), 0) || h.scale != h.scale {
		return picture.Invalid("scale")
	}
	h.order = binary.BigEndian
	if h.scale < 0 {
		h.scale, h.order = -h.scale, binary.LittleEndian
	}
	h.scale = 1 / h.scale
	return nil
}

// tagFormats gives the pixel formats of a PAM image. The first index is the number of samples in a pixel. The second index is
// 1 if a sample has more than eight bits.
var tagFormats = [...][2]avutil.PixelFormat{
	1: {avutil.PixelFormatGRAY8, avutil.PixelFormatGRAY16LE},
	2: {avutil.PixelFormatYA8, avutil.PixelFormatYA16LE},
	3: {avutil.PixelFormatRGB24, avutil.PixelFormatRGB48LE},
	4: {avutil.PixelFormatRGBA, avutil.PixelFormatRGBA64LE},
}

// readTags reads the header of a PAM image. Each value has a name.
//
// Parameters:
//   - b: the decoder.
//   - r: the file.
func (h *header) readTags(b *picture.Base, r *bitio.Bytes) error {
	var (
		width, height, depth int
		kind                 string
	)
	for more := true; more; {
		switch word(r) {
		case "WIDTH":
			width = number(r)
		case "HEIGHT":
			height = number(r)
		case "DEPTH":
			depth = number(r)
		case "MAXVAL":
			h.largest = number(r)
		case "TUPLTYPE", "TUPLETYPE": // Old versions of FFmpeg wrote the second name.
			kind = word(r)
		case "ENDHDR":
			more = false
		default:
			return picture.Invalid("name in the header")
		}
	}
	if !afterSpace(r) || r.Left() == 0 || kind == "" {
		return picture.Invalid("end of the header")
	}
	if h.largest <= 0 || h.largest > math.MaxUint16 || depth <= 0 || depth >= len(tagFormats) {
		return picture.Invalid("format of the samples")
	}
	if err := b.SetSize(width, height); err != nil {
		return err
	}
	wide := 0
	if h.largest > math.MaxUint8 {
		wide = 1
	}
	b.Stream.PixelFormat = tagFormats[depth][wide]
	if depth == 1 && h.largest == 1 {
		b.Stream.PixelFormat = avutil.PixelFormatMONOBLACK
	}
	return nil
}

// isSpace tells if a character separates two words.
func isSpace(c byte) bool { return c == ' ' || c == '\n' || c == '\r' || c == '\t' }

// afterSpace tells if the previous byte separates two words.
//
// Parameters:
//   - r: the file.
func afterSpace(r *bitio.Bytes) bool {
	r.Skip(-1)
	return isSpace(r.Byte())
}

// word reads the next word and the byte after it. It ignores comments. A long word becomes two words.
//
// Parameters:
//   - r: the file.
func word(r *bitio.Bytes) string {
	const longest = 31
	c := byte(' ')
	for r.Left() > 0 {
		if c = r.Byte(); c == '#' {
			for c != '\n' && r.Left() > 0 {
				c = r.Byte()
			}
		} else if !isSpace(c) {
			break
		}
	}
	var text []byte
	for r.Left() > 0 && !isSpace(c) && len(text) < longest {
		text = append(text, c)
		c = r.Byte()
	}
	return string(text)
}

// number reads a decimal number.
//
// Parameters:
//   - r: the file.
func number(r *bitio.Bytes) int {
	n, _ := cscan.Integer(word(r), 10)
	return int(int32(n))
}

// eachRow calls a function for each row in the order of the file. The rows of the two chroma planes alternate.
//
// Parameters:
//   - f: the frame.
//   - read: reads the visible part of a row.
func eachRow(f *avutil.Frame, read func(row []byte)) {
	sizes, _ := avutil.ImageLinesizes(f.PixelFormat, f.Width)
	for y := range f.Height {
		read(picture.Row(f, 0, y)[:sizes[0]])
	}
	descriptor := f.PixelFormat.Descriptor()
	for y := range descriptor.PlaneHeight(1, f.Height) {
		for plane := 1; plane < descriptor.Planes(); plane++ {
			read(picture.Row(f, plane, y)[:sizes[plane]])
		}
	}
}

// readSamples reads binary samples. The function increases them if their largest value is not the largest one of the pixel
// format.
//
// Parameters:
//   - f: the frame.
//   - r: the samples.
func (h *header) readSamples(f *avutil.Frame, r *bitio.Bytes) {
	largest := uint32(h.largest)
	depth := f.PixelFormat.Descriptor().Component[0].Depth
	switch wide := h.largest > math.MaxUint8; {
	case wide && depth == 16:
		factor := (math.MaxUint16<<15 + largest/2) / largest
		eachRow(f, func(row []byte) {
			src := r.Next(len(row))
			for x, dst := 0, avutil.View[uint16](row); x < len(dst); x++ {
				dst[x] = uint16((uint32(binary.BigEndian.Uint16(src[2*x:]))*factor + 1<<14) >> 15)
			}
		})
	case wide:
		eachRow(f, func(row []byte) {
			src := r.Next(len(row))
			for x, dst := 0, avutil.View[uint16](row); x < len(dst); x++ {
				dst[x] = binary.BigEndian.Uint16(src[2*x:])
			}
		})
	case (f.PixelFormat == avutil.PixelFormatGRAY8 || f.PixelFormat == avutil.PixelFormatRGB24) && largest < math.MaxUint8:
		factor := (math.MaxUint8<<7 + largest/2) / largest
		eachRow(f, func(row []byte) {
			for x, v := range r.Next(len(row)) {
				row[x] = byte((uint32(v)*factor + 1<<6) >> 7)
			}
		})
	default:
		eachRow(f, func(row []byte) { r.Read(row) })
	}
}

// readNumbers reads decimal numbers, and also the images with one byte for each bit.
//
// Parameters:
//   - f: the frame, which has one plane.
//   - r: the samples.
func (h *header) readNumbers(f *avutil.Frame, r *bitio.Bytes) error {
	descriptor := f.PixelFormat.Descriptor()
	count, depth := f.Width*descriptor.Components, descriptor.Component[0].Depth
	for y := range f.Height {
		row := picture.Row(f, 0, y)
		for x := range count {
			v, err := h.number(r, depth == 1)
			if err != nil {
				return err
			}
			v = ((1<<depth-1)*v + h.largest/2) / h.largest
			switch depth {
			case 16:
				binary.LittleEndian.PutUint16(row[2*x:], uint16(v))
			case 8:
				row[x] = byte(v)
			case 1:
				row[x/8] |= byte(v << (7 - x%8))
			}
		}
	}
	return nil
}

// number reads one sample.
//
// Parameters:
//   - r: the samples.
//   - single: the sample has only one character.
func (h *header) number(r *bitio.Bytes, single bool) (int, error) {
	const mostDigits = 5
	for h.text() && r.Left() > 0 && (r.PeekByte() < '0' || r.PeekByte() > '9') {
		r.Skip(1)
	}
	if r.Left() == 0 {
		return 0, picture.Invalid("size of the image")
	}
	if single {
		return int(r.Byte() & 1), nil
	}
	v := 0
	for digits := 0; ; digits++ {
		c := r.Byte() - '0' // The function also reads the byte after the number.
		if c > 9 || digits == mostDigits {
			break
		}
		v = 10*v + int(c)
	}
	if v > h.largest {
		return 0, picture.Invalid("value of a sample")
	}
	return v, nil
}

// readFloats reads floating point samples. The first row of the file is the last row of the image.
//
// Parameters:
//   - f: the frame.
//   - r: the samples.
func (h *header) readFloats(f *avutil.Frame, r *bitio.Bytes) {
	size, sample := 4, func(b []byte) float32 { return math.Float32frombits(h.order.Uint32(b)) }
	if h.kind == 'H' || h.kind == 'h' {
		size, sample = 2, func(b []byte) float32 { return half.Float32(h.order.Uint16(b)) }
	}
	descriptor := f.PixelFormat.Descriptor()
	components := descriptor.Component[:descriptor.Components]
	for y := f.Height - 1; y >= 0; y-- {
		src := r.Next(f.Width * len(components) * size)
		for i, c := range components {
			for x, dst := 0, avutil.View[float32](picture.Row(f, c.Plane, y))[:f.Width]; x < len(dst); x++ {
				dst[x] = sample(src[(x*len(components)+i)*size:]) * h.scale
			}
		}
	}
}
