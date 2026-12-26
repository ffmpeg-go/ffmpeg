// MJPEG encoder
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

// Ported to Go from libavcodec/mjpegenc_common.c in FFmpeg 9.1.

package mjpeg

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avutil"
)

// These are the markers that only the encoders write.
const (
	markerLossless = 0xC3 // SOF3
	markerRestart  = 0xD0 // The first of eight markers.
	markerEnd      = 0xD9
	markerInterval = 0xDD
	markerAPP2     = 0xE2
	markerComment  = 0xFE
)

// StartOfPicture and EndOfPicture are the first and the last two bytes of a picture.
var (
	StartOfPicture = []byte{0xFF, markerStart}
	EndOfPicture   = []byte{0xFF, markerEnd}
)

// RestartMarker returns the marker after a part of a picture.
//
// Parameters:
//   - index: the number of the part. The first part has the number zero.
func RestartMarker(index int) []byte { return []byte{0xFF, markerRestart + byte(index&7)} }

const (
	largestSize    = 65500 // The largest width and height that the encoders accept.
	largestSegment = 0xFFFF
	profileName    = "ICC_PROFILE\x00"
	gainMapName    = "urn:iso:std:iso:ts:21496:-1\x00"
)

// Picture has the properties of a picture that an encoder writes to the header.
type Picture struct {
	Format     *avcodec.Parameters
	BitExact   bool // Do not write the name of the library.
	SideData   avutil.FrameDataList
	Matrices   *[2][64]byte // The matrices for the luma and the chroma in the order of the bitstream. Nil if the picture is lossless.
	Tables     *Tables
	IsSplit    bool // Each row of blocks has a restart marker after it.
	RepeatsAll bool // Write the matrix for the chroma, even if it is the same as for the luma.
	Prediction byte // The number of the prediction of a lossless picture.
	GainMapXMP Choice
}

// Choice is an option that the encoder can select.
type Choice int8

// These are the values of [Choice].
const (
	Automatic Choice = iota - 1
	Never
	Always
)

// CheckFormat finds formats that the encoders do not support.
//
// Parameters:
//   - format: the format of the pictures.
//   - compliance: the value of the option "strict".
func CheckFormat(format *avcodec.Parameters, compliance avutil.Compliance) error {
	if compliance > avutil.ComplianceUnofficial && !isFullRange(format) && (isLimitedFormat(format) || format.Color.Range == avutil.RangeLimited) {
		return errors.New("Non full-range YUV is non-standard, set strict_std_compliance to at most unofficial to use it.")
	}
	if format.Width > largestSize || format.Height > largestSize {
		return fmt.Errorf("JPEG does not support resolutions above %dx%[1]d", largestSize)
	}
	return nil
}

// isFullRange tells if the pixels use the full range.
//
// Parameters:
//   - format: the format of the pictures.
func isFullRange(format *avcodec.Parameters) bool {
	return format.Color.Range == avutil.RangeFull || format.PixelFormat.Descriptor().ForcedFullRange()
}

// isLimitedFormat tells if the pixel format usually has the limited range.
//
// Parameters:
//   - format: the format of the pictures.
func isLimitedFormat(format *avcodec.Parameters) bool {
	switch format.PixelFormat {
	case avutil.PixelFormatYUV420P, avutil.PixelFormatYUV422P, avutil.PixelFormatYUV444P:
		return true
	}
	return false
}

// component is the size of a component in a group of blocks.
type component struct{ columns, rows int }

// components returns the sizes of the components.
//
// Parameters:
//   - format: the format of the pictures.
func components(format *avcodec.Parameters) []component {
	d := format.PixelFormat.Descriptor()
	switch {
	case d.Flags&avutil.PixelRGB != 0 && d.Flags&avutil.PixelAlpha != 0:
		return []component{{1, 1}, {1, 1}, {1, 1}, {1, 1}}
	case d.Flags&avutil.PixelRGB != 0:
		return []component{{1, 1}, {1, 1}, {1, 1}}
	case d.ChromaShiftX+d.ChromaShiftY == 0:
		return []component{{1, 2}, {1, 2}, {1, 2}}
	}
	chroma := component{2 >> d.ChromaShiftX, 2 >> d.ChromaShiftY}
	return []component{{2, 2}, chroma, chroma}
}

// AppendHeader writes all segments up to the coded pixels.
//
// Parameters:
//   - data: the output.
func (p *Picture) AppendHeader(data []byte) ([]byte, error) {
	data = append(data, StartOfPicture...)
	data, err := p.appendInformation(data)
	if err != nil {
		return data, err
	}
	sizes, matrix := components(p.Format), byte(0)
	if p.Matrices != nil {
		if p.Matrices[0] != p.Matrices[1] {
			matrix = 1
		}
		matrices := append([]byte{0}, p.Matrices[0][:]...)
		if matrix == 1 || p.RepeatsAll {
			matrices = append(append(matrices, 1), p.Matrices[1][:]...)
		}
		data = appendSegment(data, markerQuantizer, matrices)
	}
	width, height := uint16(p.Format.Width), uint16(p.Format.Height)
	if p.IsSplit {
		data = appendSegment(data, markerInterval, binary.BigEndian.AppendUint16(nil, uint16((p.Format.Width-1)/(8*sizes[0].columns)+1)))
	}
	var tables []byte
	for i, codes := range [4]*Codes{p.Tables.Means[0], p.Tables.Means[1], p.Tables.Details[0], p.Tables.Details[1]} {
		tables = codes.append(tables, byte(i>>1<<4|i&1))
	}
	data = appendSegment(data, markerHuffman, tables)

	marker, bits, lastCoefficient, details := byte(markerFirstFrame), byte(8), byte(63), byte(1)
	if p.Matrices == nil {
		marker, lastCoefficient, details = markerLossless, 0, 0
		if p.Format.PixelFormat.Descriptor().Flags&avutil.PixelRGB != 0 {
			bits = 9 // The differences of two colors have one more bit.
		}
	}
	frame := binary.BigEndian.AppendUint16([]byte{bits}, height)
	frame = append(binary.BigEndian.AppendUint16(frame, width), byte(len(sizes)))
	scan := []byte{byte(len(sizes))}
	for i, size := range sizes {
		selected, tables := byte(0), byte(0)
		if i == 1 || i == 2 {
			selected, tables = matrix, 1<<4|details
		}
		frame = append(frame, byte(i+1), byte(size.columns<<4|size.rows), selected)
		scan = append(scan, byte(i+1), tables)
	}
	data = appendSegment(data, marker, frame)
	return appendSegment(data, markerScan, append(scan, p.Prediction, lastCoefficient, 0)), nil
}

// appendSegment writes a segment.
//
// Parameters:
//   - data: the output.
//   - marker: the type of the segment.
//   - parts: the contents.
func appendSegment(data []byte, marker byte, parts ...[]byte) []byte {
	size := 2
	for _, part := range parts {
		size += len(part)
	}
	data = append(data, 0xFF, marker, byte(size>>8), byte(size))
	for _, part := range parts {
		data = append(data, part...)
	}
	return data
}

// appendInformation writes the segments that a decoder does not need to find the pixels.
//
// Parameters:
//   - data: the output.
func (p *Picture) appendInformation(data []byte) ([]byte, error) {
	if aspect := p.Format.SampleAspect; aspect.Num > 0 && aspect.Den > 0 {
		aspect, _ = avutil.Reduce(int64(aspect.Num), int64(aspect.Den), 0xFFFF)
		segment := []byte("JFIF\x00\x01\x02\x00") // This includes the version 1.2 and the unit for an aspect ratio.
		segment = binary.BigEndian.AppendUint16(segment, uint16(aspect.Num))
		segment = binary.BigEndian.AppendUint16(segment, uint16(aspect.Den))
		data = appendSegment(data, markerJFIF, append(segment, 0, 0)) // There is no small picture.
	}
	if profile, found := avutil.FindFrameData[avcodec.FrameICCProfile](p.SideData); found && profile.Data != "" {
		const limit = largestSegment - 2 - len(profileName) - 2
		rest := []byte(profile.Data)
		count := (len(rest) + limit - 1) / limit
		if count > 255 {
			return data, fmt.Errorf("Cannot store %d byte ICC profile: too large for JPEG", len(rest))
		}
		for i := range count {
			size := min(len(rest), limit)
			data = appendSegment(data, markerAPP2, []byte(profileName), []byte{byte(i + 1), byte(count)}, rest[:size])
			rest = rest[size:]
		}
	}
	if gain, found := avutil.FindFrameData[avcodec.FrameGainMap](p.SideData); found && p.Matrices != nil {
		var err error
		if data, err = p.appendGainMap(data, &gain.GainMap); err != nil {
			return data, err
		}
	}
	if !p.BitExact {
		data = appendSegment(data, markerComment, []byte(avcodec.Version+"\x00"))
	}
	if isLimitedFormat(p.Format) && !isFullRange(p.Format) || p.Format.Color.Range == avutil.RangeLimited {
		data = appendSegment(data, markerComment, []byte("CS=ITU601\x00"))
	}
	return data, nil
}

// appendGainMap writes the parameters of a gain map: as XMP for Ultra HDR, and as the data of ISO 21496-1.
//
// Parameters:
//   - data: the output.
//   - gain: the gain map.
func (p *Picture) appendGainMap(data []byte, gain *avcodec.GainMap) ([]byte, error) {
	binaryMap, err := gain.Append([]byte(gainMapName))
	if err != nil {
		return data, err
	}
	if p.GainMapXMP != Never {
		if xmp, ok := gain.XMP(); ok {
			data = appendSegment(data, markerAPP1, []byte("http://ns.adobe.com/xap/1.0/\x00"), []byte(xmp))
		} else if p.GainMapXMP == Always {
			return data, ErrGainMapXMP
		}
	}
	return appendSegment(data, markerAPP2, binaryMap), nil
}

// ErrGainMapXMP is the error for a gain map that XMP cannot describe.
var ErrGainMapXMP = errors.New("Gain map metadata is incompatible with Ultra HDR XMP")
