// RTP packetization of JPEG, VC-2 and raw video
// Copyright (c) 2012 Samuel Pitoiset
// Copyright (c) 2016 Thomas Volkert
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

// Ported to Go from libavformat/rtpenc_jpeg.c, rtpenc_vc2hq.c and rtpenc_rfc4175.c in FFmpeg 9.1.

package rtp

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	"github.com/avsuite-go/ffmpeg/avutil"
	"github.com/avsuite-go/ffmpeg/internal/bitio"
)

// jpegPacker sends Motion JPEG. Refer to RFC 2435. The packets do not contain the header of the picture, but only its important values.
type jpegPacker struct {
	immediate
	*muxer
}

// newJPEGPacker makes a [jpegPacker].
//
// Parameters:
//   - m: the muxer.
func newJPEGPacker(m *muxer) (packer, error) { return &jpegPacker{muxer: m}, nil }

// jpegHeader is the size of the header in each payload, without the quantization tables.
const jpegHeader = 8

// quantizerSize is the size of a quantization table with 8 bits for each value.
const quantizerSize = 64

// jpegPicture has the values from the header of a picture.
type jpegPicture struct {
	kind       int    // 0 for 4:2:2 and 1 for 4:2:0, or -1 if it is not known.
	quantizers []byte // The quantization tables.
	scan       []byte // The compressed data.
}

// readJPEG reads the header of a picture.
//
// Parameters:
//   - data: the picture.
func readJPEG(data []byte) (j jpegPicture, err error) {
	const (
		frame     = 0xC0
		huffman   = 0xC4
		quantizer = 0xDB
		scan      = 0xDA
		firstWith = 0xC0 // The first marker that has a segment.
		start     = 0xD8
	)
	j.kind = -1
	for len(data) >= 4 {
		marker := data[1]
		if data[0] != 0xFF || marker < firstWith || marker == start || marker == 0xFF {
			data = data[1:]
			continue
		}
		size := int(binary.BigEndian.Uint16(data[2:]))
		if size < 2 || size+2 > len(data) {
			break
		}
		segment := data[4 : size+2]
		data = data[size+2:]
		switch marker {
		case frame:
			const usual = 15 // The size of a header with three components.
			if len(segment) < usual || segment[5] != 3 || segment[10] != 0x11 || segment[13] != 0x11 {
				return j, fmt.Errorf("RTP supports only JPEG with a chroma sampling of 1x1: %w", avutil.ErrInvalidData)
			}
			switch segment[7] {
			case 0x21:
				j.kind = 0
			case 0x22:
				j.kind = 1
			default:
				return j, fmt.Errorf("RTP supports only JPEG with the pixel formats 4:2:0 and 4:2:2: %w", avutil.ErrInvalidData)
			}
		case quantizer:
			for ; len(segment) > quantizerSize; segment = segment[1+quantizerSize:] {
				if segment[0]&0xF0 != 0 {
					return j, fmt.Errorf("RTP supports only JPEG with 8 bits: %w", avutil.ErrInvalidData)
				}
				j.quantizers = append(j.quantizers, segment[1:1+quantizerSize]...)
			}
		case huffman:
			if !hasUsualTables(segment) {
				return j, errors.New("RTP needs the standard Huffman tables for JPEG: use the encoder option -huffman default")
			}
		case scan:
			if j.kind < 0 || len(j.quantizers) > 4*quantizerSize {
				return j, fmt.Errorf("the JPEG header is not correct: %w", avutil.ErrInvalidData)
			}
			j.scan = data
			for i := len(data) - 2; i >= 0; i-- {
				if data[i] == 0xFF && data[i+1] == 0xD9 { // The end of the picture.
					j.scan = data[:i]
					break
				}
			}
			return j, nil
		}
	}
	return j, fmt.Errorf("the JPEG header is not complete: %w", avutil.ErrInvalidData)
}

// hasUsualTables tells if a segment contains only the Huffman tables of the standard.
//
// Parameters:
//   - segment: the segment.
func hasUsualTables(segment []byte) bool {
	const start = 17 // The number of the table and the number of codes for each length.
	for len(segment) >= start {
		size := start
		for _, count := range segment[1:start] {
			size += int(count)
		}
		if size > len(segment) || !strings.Contains(mjpeg.UsualTables, string(segment[:size])) {
			return false
		}
		segment = segment[size:]
	}
	return true
}

// pack implements [packer].
func (j *jpegPacker) pack(p *avcodec.Packet) error {
	picture, err := readJPEG(p.Data)
	if err != nil {
		return err
	}
	// The size has units of 8 pixels. The value zero is for a size that is too large.
	blocks := func(size int) byte {
		if size = (size + 7) / 8; size > 0xFF {
			return 0
		}
		return byte(size)
	}
	const ownTables = 255
	header := []byte{0, 0, 0, 0, byte(picture.kind), ownTables, blocks(j.stream.Width), blocks(j.stream.Height)}
	if size := len(picture.quantizers); size > 0 {
		header = append(append(header, 0, 0, byte(size>>8), byte(size)), picture.quantizers...)
	}
	if len(header) >= j.limit {
		return fmt.Errorf("the maximum payload size %d is too low for a JPEG header of %d bytes", j.limit, len(header))
	}
	j.time = j.now
	for position, rest := 0, picture.scan; len(rest) > 0; header = header[:jpegHeader] {
		header[1], header[2], header[3] = byte(position>>16), byte(position>>8), byte(position)
		n := min(len(rest), j.limit-len(header))
		payload := append(append(j.buffer[:0], header...), rest[:n]...)
		rest, position = rest[n:], position+n
		j.send(payload, len(rest) == 0)
	}
	return nil
}

// isInterlaced tells if the video has fields.
//
// Parameters:
//   - p: the format of the video.
func isInterlaced(p *avcodec.Parameters) bool { return p.FieldOrder > avcodec.FieldProgressive }

// linePacker sends video without compression. Refer to RFC 4175.
type linePacker struct {
	immediate
	*muxer
	group pixelGroup
}

// pixelGroup is the smallest number of pixels that uses full bytes.
type pixelGroup struct {
	pixels, bytes int
	sampling      string // The name in the description of the session.
	depth         int
}

// lineFormats lists the pixel formats.
var lineFormats = map[avutil.PixelFormat]pixelGroup{
	avutil.PixelFormatUYVY422:     {2, 4, "YCbCr-4:2:2", 8},
	avutil.PixelFormatYUV422P10LE: {2, 5, "YCbCr-4:2:2", 10},
	avutil.PixelFormatYUV420P:     {4, 6, "YCbCr-4:2:0", 8},
	avutil.PixelFormatRGB24:       {1, 3, "RGB", 8},
	avutil.PixelFormatBGR24:       {1, 3, "BGR", 8},
}

// lineHeader is the size of the header for each part of a line.
const lineHeader = 6

// newLinePacker makes a [linePacker].
//
// Parameters:
//   - m: the muxer.
func newLinePacker(m *muxer) (packer, error) {
	group, known := lineFormats[m.stream.PixelFormat]
	if !known || m.stream.PixelFormat == avutil.PixelFormatYUV420P && m.stream.ID == "rawvideo" {
		return nil, fmt.Errorf("RTP does not support raw video with the pixel format %s", m.stream.PixelFormat)
	}
	if m.limit < 2+lineHeader+group.bytes {
		return nil, fmt.Errorf("the maximum payload size %d is too low for raw video", m.limit)
	}
	return &linePacker{muxer: m, group: group}, nil
}

// pack implements [packer].
func (l *linePacker) pack(p *avcodec.Packet) error {
	if least := l.stream.Width * l.stream.Height * l.group.bytes / l.group.pixels; len(p.Data) < least {
		return fmt.Errorf("the picture has %d bytes, but it must have %d: %w", len(p.Data), least, avutil.ErrInvalidData)
	}
	l.time = l.now
	if !isInterlaced(&l.stream.Parameters) {
		l.field(p.Data, 0, 1)
		return nil
	}
	l.field(p.Data, 0, 2)
	l.field(p.Data, 1, 2)
	return nil
}

// field sends a picture or one of its two fields.
//
// Parameters:
//   - data: the picture.
//   - first: the first line, which is also the number of the field.
//   - step: the distance between the lines.
func (l *linePacker) field(data []byte, first, step int) {
	const isContinued = 0x80
	width, height := l.stream.Width, l.stream.Height
	size := func(pixels int) int { return pixels * l.group.bytes / l.group.pixels }
	for line, x := first, 0; line < height; {
		headers, body := l.buffer[:2], []byte(nil)
		headers[0], headers[1] = 0, 0 // The high bits of the packet number.
		left := l.limit - len(headers)
		for more := true; more; {
			left -= lineHeader
			pixels := min(width-x, min(left, 0xFFFF)/l.group.bytes*l.group.pixels)
			length, start := size(pixels), size(line*width+x)
			headers = binary.BigEndian.AppendUint16(headers, uint16(length))
			headers = binary.BigEndian.AppendUint16(headers, uint16(line/step&0x7FFF|first<<15))
			headers = binary.BigEndian.AppendUint16(headers, uint16(x))
			body = append(body, data[start:start+length]...)
			left -= length
			if x += pixels; x >= width {
				line, x = line+step, 0
			}
			if more = left > lineHeader+l.group.bytes && line < height; more {
				headers[len(headers)-2] |= isContinued
			}
		}
		l.send(append(headers, body...), line >= height)
	}
}

// These are the types of data units in VC-2 that are important here.
const (
	vc2Sequence = 0x00
	vc2End      = 0x10
	vc2Extra    = 0x20
	vc2Padding  = 0x30
	vc2Picture  = 0xE8
	vc2Fragment = 0xEC
	vc2Header   = 13 // The size of the header of a data unit.
)

// vc2Packer sends VC-2 with the profile for a high quality. Refer to RFC 8450.
type vc2Packer struct {
	immediate
	*muxer
}

// newVC2Packer makes a [vc2Packer].
//
// Parameters:
//   - m: the muxer.
func newVC2Packer(m *muxer) (packer, error) { return &vc2Packer{muxer: m}, nil }

// pack implements [packer].
func (v *vc2Packer) pack(p *avcodec.Packet) error {
	v.time = v.now
	for data := p.Data; len(data) >= vc2Header; {
		size := int(binary.BigEndian.Uint32(data[5:]))
		if size == 0 {
			size = len(data)
		}
		if size < vc2Header || size > len(data) {
			break
		}
		kind, body := data[4], data[vc2Header:size]
		data = data[size:]
		var err error
		switch kind {
		case vc2Sequence, vc2End:
			err = v.unit(kind, 0, nil, body, false)
		case vc2Picture:
			err = v.picture(body)
		case vc2Extra, vc2Padding:
		default:
			v.out.Warn(fmt.Sprintf("RTP does not support the VC-2 data unit %#x", kind))
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// unit sends one payload.
//
// Parameters:
//   - kind: the type of the data unit.
//   - field: the bits for an interlaced picture and for the second field.
//   - header: the header of the type.
//   - body: the data.
//   - last: true for the end of a picture.
func (v *vc2Packer) unit(kind, field byte, header, body []byte, last bool) error {
	payload := append(binary.BigEndian.AppendUint16(v.buffer[:0], v.overflow), field, kind)
	if payload = append(append(payload, header...), body...); len(payload) > v.limit {
		return errors.New("a VC-2 data unit is too large for a packet")
	}
	v.send(payload, last)
	return nil
}

// picture sends a picture. The first payload has the parameters, and the next payloads have the slices.
//
// Parameters:
//   - data: the picture with its number.
func (v *vc2Packer) picture(data []byte) error {
	const (
		interlaced  = 2
		secondField = 1
		slicePart   = 16 // The size of the header for a part of the slices.
		numberSize  = 4
	)
	errPicture := fmt.Errorf("the VC-2 picture is not correct: %w", avutil.ErrInvalidData)
	if len(data) < numberSize {
		return errPicture
	}
	number, data := data[:numberSize], data[numberSize:]
	field := byte(0)
	if isInterlaced(&v.stream.Parameters) {
		field = interlaced | number[3]&secondField
	}
	r := bitio.NewReader(data)
	r.InterleavedUE() // The type of the wavelet.
	depth := r.InterleavedUE()
	r.InterleavedUE() // The number of slices in the two directions.
	r.InterleavedUE()
	prefix, scale := r.InterleavedUE(), r.InterleavedUE()
	if r.Flag() {
		// There is a quantization matrix.
		for i := uint32(0); i <= 3*depth && r.Left() > 0; i++ {
			r.InterleavedUE()
		}
	}
	r.Align()
	size := r.Position() / 8
	if r.Left() < 0 || prefix > 0xFFFF || scale > 0xFFFF || size > 0xFFFF {
		return errPicture
	}
	header := slices.Clone(number)
	for _, value := range []int{int(prefix), int(scale), size, 0} {
		header = binary.BigEndian.AppendUint16(header, uint16(value))
	}
	if err := v.unit(vc2Fragment, field, header, data[:size], false); err != nil {
		return err
	}
	// The payloads have no information about the positions of the slices. Thus each one tells that it has one slice at the position 0.
	header = append(header, 0, 0, 0, 0)
	const sliceCount = 11
	header[sliceCount] = 1
	for rest := data[size:]; len(rest) > 0; {
		n := min(len(rest), v.limit-4-slicePart, 0xFFFF)
		binary.BigEndian.PutUint16(header[8:], uint16(n))
		if err := v.unit(vc2Fragment, field, header, rest[:n], n == len(rest)); err != nil {
			return err
		}
		rest = rest[n:]
	}
	return nil
}
