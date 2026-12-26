// Demuxer and muxer for KTX files
// Copyright (c) 2026 Jun Zhao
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

// Ported to Go from libavformat/ktxdec.c and libavformat/ktxenc.c in FFmpeg 9.1.

package astc

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	ktxMark       = "\xABKTX 11\xBB\r\n\x1A\n"
	ktxHeaderSize = 64
	byteOrder     = 0x04030201 // The value of this field shows the byte order of the file.
	baseFormat    = 0x1908     // The code of OpenGL for the colors red, green, blue and alpha.
	linearFormat  = 0x93B0     // The code of OpenGL for the first block size and linear colors.
	srgbFormat    = 0x93D0     // The code of OpenGL for the first block size and sRGB colors.

	orientationKey = "KTXorientation"
)

// ktxBlocks lists the block sizes in the sequence of the codes of OpenGL.
var ktxBlocks = []block{
	{4, 4, 1}, {5, 4, 1}, {5, 5, 1}, {6, 5, 1}, {6, 6, 1}, {8, 5, 1}, {8, 6, 1}, {8, 8, 1}, {10, 5, 1}, {10, 6, 1}, {10, 8, 1},
	{10, 10, 1}, {12, 10, 1}, {12, 12, 1},
}

// These are the profiles of the codec. They tell which colors the blocks can have.
const (
	profileUnknown   = 0
	profileSRGB      = 1
	profileLinear    = 2
	profileHDR       = 3 // The alpha channel has the usual range.
	profileHDRAlpha  = 4
	profileAnyLinear = 5
)

// These are the values of the option "srgb".
const (
	colorsAuto = iota - 1
	colorsLinear
	colorsSRGB
)

var colorNames = map[string]int{"auto": colorsAuto, "linear": colorsLinear, "srgb": colorsSRGB}

func init() {
	register(avformat.Descriptor{
		Name: "ktx", LongName: "KTX 1.0 (Khronos Texture) for ASTC", Extensions: []string{"ktx"},
	}, func(start []byte) int {
		if len(start) >= 32 && bytes.HasPrefix(start, []byte(ktxMark)) {
			if _, _, found := findFormat(little.Uint32(start[28:])); found {
				return avformat.ProbeScoreMax - 1 // The demuxer can read only the KTX files with this compression.
			}
		}
		return 0
	}, openKTX, []string{"srgb"}, newKTXMuxer)
}

// findFormat returns the block size for a code of OpenGL. The result srgb tells which colors the picture has.
//
// Parameters:
//   - code: the code.
func findFormat(code uint32) (b block, srgb, found bool) {
	for _, first := range []uint32{linearFormat, srgbFormat} {
		if i := code - first; i < uint32(len(ktxBlocks)) {
			return ktxBlocks[i], first == srgbFormat, true
		}
	}
	return b, false, false
}

// openKTX reads the header of a KTX file.
//
// Parameters:
//   - in: the input.
func openKTX(in *avformat.Input) (size int64, err error) {
	h, err := in.Reader.Bytes(ktxHeaderSize)
	if err != nil || string(h[:len(ktxMark)]) != ktxMark {
		return 0, fmt.Errorf("this is not a KTX file: %w", avutil.ErrInvalidData)
	}
	field := func(position int) uint32 { return little.Uint32(h[position:]) }
	if field(12) != byteOrder {
		return 0, fmt.Errorf("the byte order of the KTX file is not supported: %w", avutil.ErrInvalidData)
	}
	width, height := field(36), field(40)
	// The other fields must be those of one compressed picture with two dimensions.
	isPicture := field(16) == 0 && field(20) == 1 && field(24) == 0 && field(32) == baseFormat && field(44) == 0 && field(48) == 0 &&
		field(52) == 1 && field(56) == 1
	if !isPicture || width == 0 || height == 0 || width > mostSize || height > mostSize {
		return 0, fmt.Errorf("the layout of the KTX texture is not supported: %w", avutil.ErrInvalidData)
	}
	b, srgb, found := findFormat(field(28))
	if !found {
		return 0, fmt.Errorf("the OpenGL format 0x%X is not supported: %w", field(28), avutil.ErrInvalidData)
	}
	mirrored, reversed, err := readOrientation(in, field(60))
	if err != nil {
		return 0, err
	}
	sizeField, err := in.Reader.Bytes(4)
	if err != nil {
		return 0, fmt.Errorf("the file has no picture: %w", avutil.ErrInvalidData)
	}
	size = int64(little.Uint32(sizeField))
	if want := b.dataSize(int(width), int(height)); size != want || size > math.MaxInt32 {
		return 0, fmt.Errorf("the size of the picture is %d and not %d bytes: %w", size, want, avutil.ErrInvalidData)
	}
	header := append([]byte(mark), byte(b.width), byte(b.height), 1)
	header = append(header, h[36:39]...)
	header = append(header, h[40:43]...)
	header = append(header, 1, 0, 0)
	s := addStream(in, int(width), int(height), avutil.PixelFormatRGBAF16LE, header)
	s.Profile = avcodec.KnownGrade(profileAnyLinear)
	if srgb {
		s.Profile, s.PixelFormat = avcodec.KnownGrade(profileSRGB), avutil.PixelFormatRGBA
	}
	if mirrored || reversed {
		m := avcodec.NewRotation(0)
		m.Flip(mirrored, reversed)
		s.SideData.Set(avcodec.SideDisplayMatrix, avcodec.PackSideData(m))
	}
	return size, nil
}

// readOrientation reads the list of properties, and finds the direction of the lines.
//
// Parameters:
//   - in: the input.
//   - size: the number of bytes in the list.
//
// The results tell if the points in a line, and the lines, have the opposite sequence.
func readOrientation(in *avformat.Input, size uint32) (mirrored, reversed bool, err error) {
	const longest = 256 // The program ignores longer properties.
	fault := fmt.Errorf("the properties in the KTX file are not correct: %w", avutil.ErrInvalidData)
	left := int64(size)
	for left >= 4 {
		used := int64(in.Reader.Uint32(little))
		padded := (used + 3) &^ 3
		if left -= 4; used == 0 || padded > left {
			return false, false, fault
		}
		left -= padded
		if used >= longest {
			if in.Reader.Skip(padded) != nil {
				return false, false, fault
			}
			continue
		}
		data, err := in.Reader.Bytes(used)
		if err != nil {
			return false, false, fault
		}
		key, value, _ := strings.Cut(string(data), "\x00")
		value, _, _ = strings.Cut(value, "\x00")
		if key == orientationKey {
			for direction := range strings.SplitSeq(value, ",") {
				switch {
				case len(direction) < 3:
				case strings.HasPrefix(direction, "S="):
					mirrored = direction[2] == 'l'
				case strings.HasPrefix(direction, "T="):
					reversed = direction[2] == 'u'
				}
			}
		}
		if in.Reader.Skip(padded-used) != nil {
			return false, false, fault
		}
	}
	if left != 0 {
		return false, false, fault // The start of the picture is not where the header tells.
	}
	return mirrored, reversed, nil
}

// ktxMuxer writes KTX files.
type ktxMuxer struct {
	picture
	colors int // The value of the option "srgb".
}

// newKTXMuxer makes the muxer.
//
// Parameters:
//   - out: the output.
//   - options: the private options.
func newKTXMuxer(out *avformat.Output, options *avutil.Options) (avformat.Muxer, error) {
	m := &ktxMuxer{picture{out: out}, options.NamedInt("srgb", colorsAuto, colorsAuto, colorsSRGB, colorNames)}
	return m, options.Err()
}

// WriteHeader implements [avformat.Muxer].
func (m *ktxMuxer) WriteHeader() error {
	s := m.out.Streams[0]
	h := s.Extradata
	if len(h) < headerSize {
		return errExtradata
	}
	if s.Width > mostSize || s.Height > mostSize {
		return fmt.Errorf("the dimensions %dx%d are too large", s.Width, s.Height)
	}
	if string(h[:len(mark)]) != mark || uint24(h[7:]) != s.Width || uint24(h[10:]) != s.Height || uint24(h[13:]) != 1 {
		return fmt.Errorf("the extradata does not agree with the picture: %w", avutil.ErrInvalidData)
	}
	first, err := m.firstFormat(s.Profile.Or(profileUnknown))
	if err != nil {
		return err
	}
	i := slices.Index(ktxBlocks, block{int(h[4]), int(h[5]), int(h[6])})
	if i < 0 {
		return fmt.Errorf("the block size %dx%dx%d is not possible in a KTX file", h[4], h[5], h[6])
	}
	orientation, err := orientationOf(s)
	if err != nil {
		return err
	}
	property := orientationKey + "\x00" + orientation + "\x00"
	padded := (len(property) + 3) &^ 3
	w := m.out.Writer
	w.WriteString(ktxMark)
	for _, field := range []uint32{
		byteOrder, 0, 1, 0, first + uint32(i), baseFormat, uint32(s.Width), uint32(s.Height), 0, 0, 1, 1, uint32(4 + padded), uint32(len(property)),
	} {
		w.Uint32(field)
	}
	w.WriteString(property)
	w.Zeros(padded - len(property))
	return w.Err()
}

// firstFormat returns the code of OpenGL for the colors of the stream and the first block size.
//
// Parameters:
//   - profile: the profile of the codec.
func (m *ktxMuxer) firstFormat(profile int) (uint32, error) {
	colors := colorsAuto
	switch profile {
	case profileHDR, profileHDRAlpha:
		return 0, errors.New("the muxer cannot write a picture with a high dynamic range; use an .astc file")
	case profileSRGB:
		colors = colorsSRGB
	case profileLinear, profileAnyLinear:
		colors = colorsLinear
	}
	switch {
	case colors == colorsAuto:
		colors = m.colors
	case m.colors != colorsAuto && m.colors != colors:
		return 0, errors.New("the option srgb does not agree with the profile of the encoder")
	}
	if colors == colorsLinear {
		return linearFormat, nil
	}
	return srgbFormat, nil
}

// orientationOf returns the value of the property for the direction of the lines.
//
// Parameters:
//   - s: the stream. It can have a display matrix.
func orientationOf(s *avformat.Stream) (string, error) {
	const one = 1 << 16
	m, found := avcodec.UnpackSideData[avcodec.DisplayMatrix](s.SideData.Get(avcodec.SideDisplayMatrix))
	if !found {
		return "S=r,T=d", nil
	}
	switch {
	case m[0] != one && m[0] != -one, m[4] != one && m[4] != -one, m[1]|m[2]|m[3]|m[5]|m[6]|m[7] != 0, m[8] != 1<<30:
		return "", errors.New("a KTX file can have only pictures that are inverted, not other display matrixes")
	}
	text := []byte("S=r,T=d")
	if m[0] < 0 {
		text[2] = 'l'
	}
	if m[4] < 0 {
		text[6] = 'u'
	}
	return string(text), nil
}

// WritePacket implements [avformat.Muxer].
func (m *ktxMuxer) WritePacket(p *avcodec.Packet) error {
	if !m.written {
		m.out.Writer.Uint32(uint32(len(p.Data)))
	}
	return m.writeData(p)
}
