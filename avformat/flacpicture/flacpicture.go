// Raw FLAC picture parser
// Copyright (c) 2001 Fabrice Bellard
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

// Ported to Go from libavformat/flac_picture.c and libavformat/flacenc.c in FFmpeg 9.1.

// Package flacpicture reads and writes pictures in the form of the FLAC format. FLAC, Ogg and Matroska files contain them.
package flacpicture

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/avsuite-go/ffmpeg/avcodec"
	"github.com/avsuite-go/ffmpeg/avformat"
	"github.com/avsuite-go/ffmpeg/avformat/id3"
	"github.com/avsuite-go/ffmpeg/avutil"
)

const (
	minBlock     = 34                // The smallest size of a block with a picture.
	maxMediaType = 63                // The largest size of the name of the media type.
	afterPicture = 5 * 4             // The size of the fields after the description.
	maxTruncated = 500 * 1024 * 1024 // The largest size of a picture whose size in the block is incorrect.
	maxBlock     = 1<<24 - 1
)

// errShort is the error for a block that is too short for its contents.
var errShort = fmt.Errorf("attached picture metadata block too short: %w", avutil.ErrInvalidData)

// Read adds the picture in a block to an input. An incorrect block is not an error, unless the user selected the error
// detection "explode".
//
// Parameters:
//   - in: the input.
//   - block: the block.
//   - truncated: true if the size of the block can be too small, because some programs write only 24 bits of it. The
//     function then reads the remaining bytes from the input.
func Read(in *avformat.Input, block []byte, truncated bool) error {
	err := read(in, block, truncated)
	if err == nil || in.Detection&avformat.DetectExplode != 0 {
		return err
	}
	in.Warn(err.Error())
	return nil
}

// read is Read, but it returns all errors.
//
// Parameters: refer to Read.
func read(in *avformat.Input, block []byte, truncated bool) error {
	if len(block) < minBlock {
		return errShort
	}
	number := func() (v uint32) {
		v, block = binary.BigEndian.Uint32(block), block[4:]
		return v
	}
	kind := number()
	if kind >= uint32(len(id3.PictureTypes)) {
		if in.Detection&avformat.DetectExplode != 0 {
			return fmt.Errorf("invalid picture type %d: %w", kind, avutil.ErrInvalidData)
		}
		in.Warn(fmt.Sprintf("Invalid picture type: %d.", kind))
		kind = 0
	}
	size := int(number())
	if size == 0 || size > maxMediaType {
		return fmt.Errorf("could not read mimetype from an attached picture: %w", avutil.ErrInvalidData)
	}
	if size+4+afterPicture > len(block) {
		return errShort
	}
	mediaType, _, _ := strings.Cut(string(block[:size]), "\x00")
	block = block[size:]
	format := slices.IndexFunc(id3.PictureFormats, func(f id3.PictureFormat) bool { return f.Name == mediaType })
	if format < 0 {
		in.Warn("Unknown attached picture mimetype: " + mediaType + ".")
		return nil
	}
	size = int(number())
	if size > len(block)-afterPicture {
		return errShort
	}
	description, _, _ := strings.Cut(string(block[:size]), "\x00")
	block = block[size:]
	width, height := number(), number()
	number() // The number of bits in a pixel.
	number() // The number of colors.
	size = int(number())
	picture := block[:min(size, len(block))]
	if missing := size - len(picture); size == 0 || missing > 0 {
		if size > maxTruncated {
			return fmt.Errorf("attached picture metadata block too big %d: %w", size, avutil.ErrInvalidData)
		}
		if !truncated || in.Strict > avutil.ComplianceNormal || missing == 0 || size&maxBlock != len(picture) {
			return errShort
		}
		picture = slices.Grow(slices.Clone(picture), missing)[:size]
		if in.Reader.Read(picture[size-missing:]) < missing {
			return errShort
		}
	}
	id := id3.PictureFormats[format].ID
	if strings.HasPrefix(string(picture), "\x89PNG\r\n\x1a\n") {
		id = avcodec.PNG
	}
	s := in.AddPicture(id, picture)
	s.Width, s.Height = int(int32(width)), int(int32(height))
	s.Metadata.Set("comment", id3.PictureTypes[kind])
	if description != "" {
		s.Metadata.Set("title", description)
	}
	return nil
}

// Append adds a picture to data. It does not add a header of a metadata block.
//
// Parameters:
//   - dst: the data.
//   - s: the stream of the picture. The metadata "comment" is the type of the picture, and "title" is its description.
//   - picture: the encoded picture.
func Append(dst []byte, s *avformat.Stream, picture []byte) ([]byte, error) {
	mediaType := id3.MediaType(s.ID)
	if mediaType == "" {
		return dst, fmt.Errorf("no mimetype is known for stream %d, cannot write an attached picture: %w", s.Index, avutil.ErrInvalidData)
	}
	kind := id3.PictureType(s)
	if kind == id3.FileIcon && (s.ID != avcodec.PNG || s.Width != 32 || s.Height != 32) {
		return dst, errors.New("file icon attachment must be a 32x32 PNG")
	}
	description, _ := s.Metadata.Get("title")
	if size := minBlock - 2 + len(mediaType) + len(description) + len(picture); size > maxBlock {
		return dst, fmt.Errorf("picture block too big %d >= %d", size, maxBlock+1)
	}
	number := func(v int) { dst = binary.BigEndian.AppendUint32(dst, uint32(v)) }
	field := func(text string) {
		number(len(text))
		dst = append(dst, text...)
	}
	number(kind)
	field(mediaType)
	field(description)
	number(s.Width)
	number(s.Height)
	number(s.PixelFormat.Descriptor().BitsPerPixel())
	number(0)
	number(len(picture))
	return append(dst, picture...), nil
}
