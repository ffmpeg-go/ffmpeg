// RTP input of JPEG, VC-2 and raw video
// Copyright (c) 2012 Samuel Pitoiset
// Copyright (c) 2015 Savoir-faire Linux, Inc
// Copyright (c) 2016 Thomas Volkert <thomas@netzeal.de>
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

// Ported to Go from libavformat/rtpdec_jpeg.c, rtpdec_rfc4175.c and rtpdec_vc2hq.c in FFmpeg 9.1.

package rtp

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avcodec/dirac"
	"github.com/avsuite-go/ffmpeg/avcodec/mjpeg"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// jpegTableSize is the size of a quantization table.
const jpegTableSize = 64

// jpegQuantizers contains the tables of RFC 2435, appendix A, in the zigzag order: first for the luma, then for the chroma.
var jpegQuantizers = [2 * jpegTableSize]int{
	16, 11, 12, 14, 12, 10, 16, 14, 13, 14, 18, 17, 16, 19, 24, 40,
	26, 24, 22, 22, 24, 49, 35, 37, 29, 40, 58, 51, 61, 60, 57, 51,
	56, 55, 64, 72, 92, 78, 64, 68, 87, 69, 55, 56, 80, 109, 81, 87,
	95, 98, 103, 104, 103, 62, 77, 113, 121, 112, 100, 120, 92, 101, 103, 99,
	17, 18, 18, 24, 21, 24, 47, 26, 26, 47, 99, 66, 56, 66, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
	99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99, 99,
}

// jpegUnpacker receives JPEG. The packets do not contain the usual header of a JPEG file. Refer to RFC 2435.
type jpegUnpacker struct {
	*Receiver
	assembly
	header int             // The size of the header of the open picture.
	tables map[byte][]byte // The quantization tables for each quality that a sender gave.
}

// newJPEGUnpacker makes a [jpegUnpacker].
//
// Parameters:
//   - r: the receiver.
func newJPEGUnpacker(r *Receiver) (unpacker, error) {
	return &jpegUnpacker{Receiver: r, tables: map[byte][]byte{}}, nil
}

// unpack implements [unpacker].
func (j *jpegUnpacker) unpack(a *arrival) error {
	const hasRestarts = 0x40
	data := a.data
	if len(data) < 8 {
		return errShort
	}
	offset := int(binary.BigEndian.Uint32(data) & 0xFFFFFF)
	kind, quality, width, height := data[4], data[5], int(data[6]), int(data[7]) // The size is a number of blocks.
	interval := 0
	data = data[8:]
	if kind&hasRestarts != 0 {
		if len(data) < 4 {
			return errShort
		}
		interval, data = int(binary.BigEndian.Uint16(data)), data[4:]
		kind &^= hasRestarts
	}
	if kind > 1 {
		return fmt.Errorf("JPEG type %d: %w", kind, avutil.ErrUnsupported)
	}
	if offset == 0 {
		tables, rest, err := j.readTables(quality, data)
		if err != nil {
			j.open = false
			return err
		}
		data = rest
		j.Stream.Width, j.Stream.Height = width*8, height*8
		header := jpegFileHeader(kind, width*8, height*8, interval, tables)
		j.start(a.time, header)
		j.header = len(header)
	}
	if j.open && j.time == a.time && offset != len(j.data)-j.header {
		j.open = false
		return errors.New("a part of a JPEG picture is missing")
	}
	if err := j.add(a.time, data); err != nil || !a.marker {
		return err
	}
	j.emit(j.close(), []byte{0xFF, 0xD9})
	return nil
}

// readTables returns the quantization tables of a picture.
//
// Parameters:
//   - quality: the number in the header. From 128, the packet can contain the tables.
//   - data: the data after the header.
//
// The second result is the data after the tables.
func (j *jpegUnpacker) readTables(quality byte, data []byte) (tables, rest []byte, err error) {
	const firstOwn, neverStored = 128, 255
	if quality < firstOwn {
		if quality == 0 || quality > 99 {
			return nil, nil, fmt.Errorf("the JPEG quality %d is not correct", quality)
		}
		return usualJPEGTables(int(quality)), data, nil
	}
	if len(data) < 4 {
		return nil, nil, errShort
	}
	size := int(binary.BigEndian.Uint16(data[2:]))
	if data = data[4:]; size == 0 {
		if tables = j.tables[quality]; tables == nil {
			return nil, nil, fmt.Errorf("the tables for the JPEG quality %d did not arrive", quality)
		}
		return tables, data, nil
	}
	if size > len(data) || size%jpegTableSize != 0 || size > 4*jpegTableSize {
		return nil, nil, errSize
	}
	if tables, data = data[:size], data[size:]; quality != neverStored && j.tables[quality] == nil {
		j.tables[quality] = slices.Clone(tables)
	}
	return tables, data, nil
}

// usualJPEGTables returns the quantization tables for a quality.
//
// Parameters:
//   - quality: a value from 1 to 99.
func usualJPEGTables(quality int) []byte {
	scale := 200 - quality*2
	if quality < 50 {
		scale = 5000 / quality
	}
	tables := make([]byte, len(jpegQuantizers))
	for i, q := range jpegQuantizers {
		tables[i] = byte(min(max((q*scale+50)/100, 1), 255))
	}
	return tables
}

// jpegFileHeader returns the start of a JPEG file.
//
// Parameters:
//   - kind: zero if the chroma has the full height, or 1 if it has half of the height.
//   - width, height: the size of the picture.
//   - interval: the number of blocks between two restart markers, or zero.
//   - tables: the quantization tables.
func jpegFileHeader(kind byte, width, height, interval int, tables []byte) []byte {
	const interchange = "\xFF\xD8\xFF\xE0\x00\x10JFIF\x00\x01\x02\x00\x00\x01\x00\x01\x00\x00"
	b := []byte(interchange)
	if interval > 0 {
		b = binary.BigEndian.AppendUint16(append(b, 0xFF, 0xDD, 0, 4), uint16(interval))
	}
	count := len(tables) / jpegTableSize
	b = binary.BigEndian.AppendUint16(append(b, 0xFF, 0xDB), uint16(2+count*(1+jpegTableSize)))
	for i := range count {
		b = append(append(b, byte(i)), tables[i*jpegTableSize:][:jpegTableSize]...)
	}
	b = append(b, mjpeg.UsualTables...)
	b = binary.BigEndian.AppendUint16(append(b, 0xFF, 0xC0, 0, 17, 8), uint16(height))
	b = binary.BigEndian.AppendUint16(b, uint16(width))
	chroma := byte(0) // The number of the quantization table for the chroma.
	if count == 2 {
		chroma = 1
	}
	b = append(b, 3, 1, 2<<4|(1+kind), 0, 2, 0x11, chroma, 3, 0x11, chroma)
	return append(b, 0xFF, 0xDA, 0, 12, 3, 1, 0, 2, 0x11, 3, 0x11, 0, 63, 0)
}

// lineUnpacker receives raw video. Each packet has parts of lines. Refer to RFC 4175.
type lineUnpacker struct {
	*Receiver
	group         pixelGroup
	sampling      string
	depth         int
	width, height int
	rate          avutil.Rational
	interlaced    bool

	frame  []byte // The open frame, or nil.
	time   uint32
	second bool // The last packet belongs to the second field.
}

// newLineUnpacker makes a [lineUnpacker].
//
// Parameters:
//   - r: the receiver.
func newLineUnpacker(r *Receiver) (unpacker, error) {
	if len(r.format.Parameters) == 0 {
		return nil, errors.New("the description of the raw video has no parameters")
	}
	return &lineUnpacker{Receiver: r}, nil
}

// parameter implements [configurable].
func (l *lineUnpacker) parameter(name, value string) (err error) {
	color := &l.Stream.Color
	switch name {
	case "width":
		l.width = number(value)
	case "height":
		l.height = number(value)
	case "sampling":
		l.sampling = value
	case "depth":
		l.depth = number(value)
	case "interlace":
		l.interlaced = true
	case "exactframerate":
		l.rate, err = avutil.ParseFrameRate(value)
	case "TCS":
		color.Transfer = map[string]avutil.ColorTransfer{
			"SDR": avutil.TransferBT709, "PQ": avutil.TransferSMPTE2084, "HLG": avutil.TransferAribStdB67,
			"LINEAR": avutil.TransferLinear, "ST428-1": avutil.TransferSMPTE428,
		}[value]
	case "colorimetry":
		switch {
		case strings.HasPrefix(value, "BT601"):
			color.Primaries, color.Space = avutil.PrimariesBT470BG, avutil.SpaceBT470BG
		case strings.HasPrefix(value, "BT709"):
			color.Primaries, color.Space = avutil.PrimariesBT709, avutil.SpaceBT709
		case strings.HasPrefix(value, "BT2020"):
			color.Primaries, color.Space = avutil.PrimariesBT2020, avutil.SpaceBT2020NCL
		}
	case "RANGE":
		color.Range = map[string]avutil.ColorRange{"NARROW": avutil.RangeLimited, "FULL": avutil.RangeFull}[value]
	}
	return err
}

// configure implements [configurable].
func (l *lineUnpacker) configure() error {
	const largestSide = 1 << 15
	if l.width <= 0 || l.height <= 0 || l.width >= largestSide || l.height >= largestSide {
		return fmt.Errorf("the size %dx%d of the raw video is not correct", l.width, l.height)
	}
	s := l.Stream
	for format, group := range lineFormats {
		if group.sampling == l.sampling && group.depth == l.depth {
			l.group, s.PixelFormat = group, format
		}
	}
	if l.group.bytes == 0 {
		return fmt.Errorf("raw video with the format %s and %d bits: %w", l.sampling, l.depth, avutil.ErrUnsupported)
	}
	s.ID, s.Tag = "rawvideo", map[string]uint32{
		"YCbCr-4:2:2": tag("UYVY"), "YCbCr-4:2:0": tag("I420"), "RGB": tag("RGB\x18"), "BGR": tag("BGR\x18"),
	}[l.sampling]
	if l.depth == 10 {
		s.ID = "bitpacked"
	}
	s.Width, s.Height = l.width, l.height
	s.BitsPerCodedSample = 8 * l.group.bytes / l.group.pixels
	if s.FieldOrder = avcodec.FieldProgressive; l.interlaced {
		s.FieldOrder = avcodec.FieldTopTop
	}
	if l.rate.Num > 0 && l.rate.Den > 0 {
		s.AverageRate = l.rate
		s.BitRate = avutil.Rescale(int64(l.size())*8, int64(l.rate.Num), int64(l.rate.Den), avutil.RoundZero)
	}
	return nil
}

// tag returns the number for a code of four letters.
//
// Parameters:
//   - name: the code.
func tag(name string) uint32 { return binary.LittleEndian.Uint32([]byte(name)) }

// size returns the number of bytes in a frame.
func (l *lineUnpacker) size() int { return l.width * l.height * l.group.bytes / l.group.pixels }

// unpack implements [unpacker].
func (l *lineUnpacker) unpack(a *arrival) error {
	const start, continues = 2, 0x80 // The first two bytes are the high part of the number of the packet.
	if l.frame != nil && l.time != a.time && (!l.interlaced || l.second) {
		l.endFrame() // The last packet of the frame did not arrive.
	}
	if l.frame == nil {
		l.frame = make([]byte, l.size())
	}
	l.time = a.time
	payload := start
	for more := true; more; payload += lineHeader {
		if len(a.data) < payload+lineHeader {
			return errShort
		}
		more = a.data[payload+4]&continues != 0
	}
	data := a.data[payload:]
	for header := a.data[start:payload]; len(header) > 0; header = header[lineHeader:] {
		size := int(binary.BigEndian.Uint16(header))
		line, column := int(binary.BigEndian.Uint16(header[2:])), int(binary.BigEndian.Uint16(header[4:])&0x7FFF)
		l.second = line&0x8000 != 0
		if line &= 0x7FFF; l.interlaced {
			if line *= 2; l.second {
				line++
			}
		}
		at := (line*l.width + column) * l.group.bytes / l.group.pixels
		if size%l.group.bytes != 0 || line >= l.height || at+min(size, len(data)) > len(l.frame) {
			return errSize
		}
		size = copy(l.frame[at:], data[:min(size, len(data))])
		data = data[size:]
	}
	if a.marker {
		if l.interlaced && !l.second {
			return nil
		}
		l.endFrame()
	}
	return nil
}

// endFrame makes a media packet from the open frame.
func (l *lineUnpacker) endFrame() {
	l.emitAt(l.time, true, l.frame)
	l.frame, l.second = nil, false
}

// vc2Unpacker receives VC-2, which is a profile of Dirac. Refer to RFC 8450.
type vc2Unpacker struct {
	*Receiver
	assembly
	picture  uint32 // The number of the open picture.
	started  bool   // The header of the sequence arrived.
	lastSize uint32 // The size of the unit before.
}

// newVC2Unpacker makes a [vc2Unpacker].
//
// Parameters:
//   - r: the receiver.
func newVC2Unpacker(r *Receiver) (unpacker, error) { return &vc2Unpacker{Receiver: r}, nil }

// vc2Prefix is the size of the header before each unit.
const vc2Prefix = 13

// prefix returns the header for a unit.
//
// Parameters:
//   - kind: the type of the unit.
//   - size: the size of the unit with its header, or zero for the last unit.
func (v *vc2Unpacker) prefix(kind byte, size int) []byte {
	b := append(make([]byte, 0, vc2Prefix), "BBCD"...)
	b = binary.BigEndian.AppendUint32(append(b, kind), uint32(size))
	b = binary.BigEndian.AppendUint32(b, v.lastSize)
	v.lastSize = uint32(size)
	return b
}

// unpack implements [unpacker].
func (v *vc2Unpacker) unpack(a *arrival) error {
	const headerSize, sequence, end, picturePart = 4, 0x00, 0x10, 0xEC
	if v.dropOld(a.time); len(a.data) < headerSize {
		return errShort
	}
	switch kind := a.data[3]; {
	case kind == sequence:
		v.describe(a.data[headerSize:])
		v.emit(v.prefix(kind, vc2Prefix+len(a.data)-headerSize), a.data[headerSize:]).Key = true
		v.started = true
	case !v.started:
	case kind == end:
		v.emit(v.prefix(kind, 0))
		v.started = false
	case kind == picturePart:
		return v.addPart(a)
	}
	return nil
}

// describe takes the properties of the stream from the header of the sequence, because the description of the session does not have them.
//
// Parameters:
//   - data: the header.
func (v *vc2Unpacker) describe(data []byte) {
	h, err := dirac.ReadSequenceHeader(data)
	if err != nil || v.Stream.Width == h.Width && v.Stream.Height == h.Height && v.Stream.PixelFormat == h.PixelFormat {
		return
	}
	v.Stream.Width, v.Stream.Height, v.Stream.PixelFormat, v.Stream.SampleAspect = h.Width, h.Height, h.PixelFormat, h.Aspect
	v.Stream.Changed()
}

// addPart reads a part of a picture. The first part has the parameters of the picture, and the other parts have slices.
//
// Parameters:
//   - a: the packet.
func (v *vc2Unpacker) addPart(a *arrival) error {
	const parameterHeader, sliceHeader, wholePicture = 16, 20, 0xE8
	if len(a.data) < parameterHeader {
		return errShort
	}
	picture, slices := a.data[4:8], binary.BigEndian.Uint16(a.data[14:])
	size := int(binary.BigEndian.Uint16(a.data[12:]))
	header := sliceHeader
	if slices == 0 {
		header = parameterHeader
	}
	if len(a.data) < header+size {
		return errShort
	}
	number := binary.BigEndian.Uint32(picture)
	if v.open && v.picture != number {
		v.open = false
	}
	if slices == 0 && !v.open {
		v.start(a.time, picture)
		v.picture = number
	}
	if err := v.add(a.time, a.data[header:][:size]); err != nil || slices == 0 || !a.marker {
		return err
	}
	data := v.close()
	v.emit(v.prefix(wholePicture, vc2Prefix+len(data)), bytes.Clone(data)).Key = true
	return nil
}
